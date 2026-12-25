package devcontainer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/engine"
)

var (
	_ engine.Container = (*Container)(nil)
	_ engine.AgentRepo = AgentRepo{}
)

func TestAgentWorkReachesHost(t *testing.T) {
	both(t, func(l *lab) {
		ctx := t.Context()
		var log bytes.Buffer
		l.c.Log = &log
		l.up()
		l.contains(log.String(), "building")
		start := l.head()
		must(l.t, l.r.Prepare(ctx, branch, start))
		if s := git(l.t, l.ws, "status", "--porcelain"); s != "" {
			l.t.Fatalf("after Prepare: %s", s)
		}
		if refs := git(l.t, l.ws, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/"+branch {
			l.t.Fatalf("the agent sees: %s", refs)
		}
		if got, err := l.r.Import(ctx, branch, start); got != start || err != nil {
			l.t.Fatal("no new commits:", got, err)
		}

		l.commit("step")
		write(l.t, l.ws, "rest", "x\n")
		write(l.t, l.ws, ".DS_Store", "x")
		must(l.t, l.r.CommitLeftovers(ctx, "flow: remaining"))
		must(l.t, l.r.CommitLeftovers(ctx, "nothing new"))
		want := git(l.t, l.ws, "rev-parse", "HEAD")
		l.syncBack()
		got, err := l.r.Import(ctx, branch, start)
		must(l.t, err)
		if got != want || l.head() != want {
			l.t.Fatal(got, want, l.head())
		}
		root := l.c.root()
		if s := git(l.t, root, "log", "--format=%s|%an", start+"..HEAD"); s != "flow: remaining|Test\nstep|Test" {
			l.t.Fatal(s)
		}
		if clean, err := l.c.main().Git.Clean(ctx); !clean || err != nil {
			l.t.Fatal("the host is not clean", err, git(l.t, root, "status", "--porcelain"))
		}
	})
}

func TestPrepareStartsFresh(t *testing.T) {
	both(t, func(l *lab) {
		l.up()
		must(l.t, l.r.Prepare(t.Context(), branch, l.head()))
		git(l.t, l.ws, "branch", "main")
		git(l.t, l.ws, "config", "user.name", "swapped")
		hook := filepath.Join(l.c.main().agentGit(), "hooks", "pre-commit")
		os.MkdirAll(filepath.Dir(hook), 0o700)
		os.WriteFile(hook, []byte("#!/bin/sh\ntouch '"+l.box+"/hook'\nexit 1\n"), 0o700)
		write(l.t, l.ws, "a", "a")
		must(l.t, l.r.CommitLeftovers(t.Context(), "with a hook"))
		if _, err := os.Stat(l.box + "/hook"); err == nil {
			l.t.Fatal("an agent hook ran")
		}
		write(l.t, l.ws, "scratch", "x")
		must(l.t, l.r.Prepare(t.Context(), branch, l.head()))
		if _, err := os.Stat(hook); err == nil {
			l.t.Fatal("a hook was left")
		}
		if refs := git(l.t, l.ws, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/"+branch {
			l.t.Fatal(refs)
		}
		if n := git(l.t, l.ws, "config", "user.name"); n != "Test" {
			l.t.Fatal(n)
		}
		if _, err := os.Stat(filepath.Join(l.ws, "scratch")); err != nil {
			l.t.Fatal("Prepare changed project files")
		}
		if err := l.r.Prepare(t.Context(), branch, strings.Repeat("0", 40)); err == nil {
			l.t.Fatal("Prepare accepted a wrong commit")
		}
	})
}

func TestAgentOnOtherBranch(t *testing.T) {
	l := newLab(t, false)
	l.up()
	start := l.head()
	must(t, l.r.Prepare(t.Context(), branch, start))
	mainBefore := git(t, l.c.root(), "rev-parse", "main")
	git(t, l.ws, "switch", "-q", "-c", "main")
	want := l.commit("on main")
	got, err := l.r.Import(t.Context(), branch, start)
	if err != nil || got != want || l.head() != want {
		t.Fatal(got, err)
	}
	if git(t, l.c.root(), "rev-parse", "main") != mainBefore {
		t.Fatal("main changed on the host")
	}

	git(t, l.ws, "switch", "-q", "--orphan", "foreign")
	l.commit("without history")
	if _, err := l.r.Import(t.Context(), branch, want); err == nil || errors.Is(err, engine.ErrContainer) {
		t.Fatal(err)
	}
	if l.head() != want {
		t.Fatal("a rejected import changed the branch")
	}
}

func TestLeftoversRejectNestedRepo(t *testing.T) {
	l := newLab(t, false)
	l.up()
	must(t, l.r.Prepare(t.Context(), branch, l.head()))
	os.Mkdir(filepath.Join(l.ws, "foreign-dir"), 0o700)
	git(t, filepath.Join(l.ws, "foreign-dir"), "init", "-q")
	git(t, filepath.Join(l.ws, "foreign-dir"), "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "x")
	write(t, l.c.main().agentGit(), "index.lock", "")
	if err := l.r.CommitLeftovers(t.Context(), "x"); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatal(err)
	}
}

func TestRunTests(t *testing.T) {
	l := newLab(t, false)
	l.up()
	for cmd, want := range map[string]int{"echo 'a b'; echo c >&2": 0, "exit 3": 3, "no-such-command": 127, "exit 97": 97, "kill -9 $$": 137} {
		var out bytes.Buffer
		code, err := l.c.RunTests(t.Context(), "RUN1", ".", cmd, &out)
		if err != nil || code != want {
			t.Fatalf("%s: %d, %v", cmd, code, err)
		}
		if want == 0 && out.String() != "a b\nc\n" {
			t.Fatalf("output: %q", &out)
		}
	}
	if _, err := l.c.RunTests(t.Context(), "../x", ".", "true", &bytes.Buffer{}); err == nil {
		t.Fatal("bad identifier")
	}
	must(t, l.c.Stop(t.Context()))
	if _, err := l.c.RunTests(t.Context(), "RUN2", ".", "true", &bytes.Buffer{}); !errors.Is(err, engine.ErrContainer) {
		t.Fatal(err)
	}
}

func TestExec(t *testing.T) {
	l := newLab(t, false)
	l.up()
	var out, errOut bytes.Buffer
	run := func(id, script string, args ...string) (int, error) {
		out.Reset()
		errOut.Reset()
		return l.c.Exec(t.Context(), id, script, args, strings.NewReader("line\nrest\x00\xff"), &out, &errOut)
	}
	code, err := run("RUN1", `read -r a; echo "$a|$1|$2" >&2; cat; exit 5`, "x y", "$(z)'")
	if code != 5 || err != nil || out.String() != "rest\x00\xff" || errOut.String() != "line|x y|$(z)'\n" {
		t.Fatalf("%d, %v, %q, %q", code, err, &out, &errOut)
	}
	code, err = run("RUN2", `echo secret >&2; rm "$FAKE_BOX/running"`)
	if !errors.Is(err, engine.ErrContainer) || strings.Contains(err.Error(), "secret") {
		t.Fatal(code, err)
	}
}

func TestSignals(t *testing.T) {
	l := newLab(t, false)
	l.up()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := l.c.RunTests(ctx, "RUN1", ".", "trap '' INT; sleep 60 & sleep 60", &bytes.Buffer{})
		done <- err
	}()
	pid := filepath.Join(l.box, "tmp", "flow-RUN1.pid")
	for range 100 {
		if data, _ := os.ReadFile(pid); len(data) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	alive := func() bool {
		t.Helper()
		ok, err := l.c.Alive(t.Context(), "RUN1")
		must(t, err)
		return ok
	}
	if !alive() {
		t.Fatal("the process in the container should survive cancellation")
	}
	must(t, l.c.Signal(t.Context(), "RUN1", syscall.SIGTERM))
	for i := 0; alive(); i++ {
		if i > 50 {
			t.Fatal("the process group survived SIGTERM")
		}
		time.Sleep(50 * time.Millisecond)
	}
	must(t, l.c.Signal(t.Context(), "RUN1", syscall.SIGKILL))
}

func TestAliveBlocksLateStart(t *testing.T) {
	l := newLab(t, false)
	l.up()
	if ok, err := l.c.Alive(t.Context(), "RUN1"); ok || err != nil {
		t.Fatal(ok, err)
	}
	_, _ = l.c.RunTests(t.Context(), "RUN1", ".", "touch started", &bytes.Buffer{})
	if _, err := os.Stat(filepath.Join(l.ws, "started")); err == nil {
		t.Fatal("the command started after the check")
	}
}

func TestStop(t *testing.T) {
	l := newLab(t, false)
	must(t, l.c.Stop(t.Context()))
	l.up()
	other := *l.c
	other.verified = ""
	must(t, other.Stop(t.Context()))
	l.contains(l.dockerLog(), "label=devcontainer.local_folder="+l.c.root(), "stop "+boxID)
	if ok, err := l.c.Alive(t.Context(), "RUN1"); ok || err != nil {
		t.Fatal("stopped container", ok, err)
	}
}

func TestOverride(t *testing.T) {
	both(t, func(l *lab) {
		l.config(`{"image":"x","mounts":["source=v,target=/v,type=volume"],
			"containerEnv":{"A":"${localEnv:HOME}","GIT_CONFIG_COUNT":"1","GIT_CONFIG_KEY_0":"a","GIT_CONFIG_VALUE_0":"b"},}`)
		l.up()
		var cfg struct {
			Image        string
			RunArgs      []string
			Mounts       []string
			ContainerEnv map[string]string
		}
		text, _ := l.c.runDir().Read(overrideFile)
		must(l.t, json.Unmarshal([]byte(text), &cfg))
		env := cfg.ContainerEnv
		if cfg.Image != "x" || env["A"] != "${localEnv:HOME}" || env["GIT_CONFIG_KEY_0"] != "a" || env["GIT_CONFIG_COUNT"] != "2" ||
			env["GIT_CONFIG_KEY_1"] != "safe.directory" || env["GIT_CONFIG_VALUE_1"] != workspaceVar {
			l.t.Fatal(text)
		}
		want := []string{"source=v,target=/v,type=volume", "source=" + l.c.main().agentGit() + ",target=" + workspaceVar + "/.git,type=bind"}
		if l.c.main().Git.Linked() {
			want = []string{want[0], "source=" + l.c.main().gitFile() + ",target=" + workspaceVar + "/.git,type=bind,readonly",
				"source=" + l.c.main().agentGit() + ",target=" + l.c.main().boxGit() + ",type=bind"}
		}
		if strings.Join(cfg.Mounts, "\n") != strings.Join(want, "\n") {
			l.t.Fatal(cfg.Mounts)
		}
		if len(cfg.RunArgs) != 4 || cfg.RunArgs[1] != "flow.task=task" || !strings.HasPrefix(cfg.RunArgs[3], "flow.config=") {
			l.t.Fatal(cfg.RunArgs)
		}
	})
}

func TestUnsafeConfig(t *testing.T) {
	l := newLab(t, false)
	os.MkdirAll(filepath.Join(l.c.Home, ".colima"), 0o700)
	os.Symlink(l.c.Home, filepath.Join(l.c.Home, "project-link"))
	os.Symlink(l.c.root(), filepath.Join(l.c.Home, "ws-link"))
	write(t, l.c.root(), ".devcontainer/c.yml", "services: {app: {image: x}}\n")
	for _, cfg := range []string{
		`{"privileged":true}`,
		`{"runArgs":["--privileged"]}`,
		`{"runArgs":["-v","/var/run/docker.sock:/x"]}`,
		`{"runArgs":["--mount=type=bind,source=/,target=/host"]}`,
		`{"mounts":["source=${localEnv:HOME},target=/h,type=bind"]}`,
		`{"mounts":[{"source":"${localEnv:HOME}/.colima/docker.sock","target":"/s","type":"bind"}]}`,
		`{"mounts":["source=${localEnv:HOME}/.colima,target=/s,type=bind"]}`,
		`{"mounts":["type=bind,src=${localEnv:HOME}/project-link,target=/h"]}`,
		`{"workspaceMount":"source=${localWorkspaceFolder}/..,target=/w,type=bind"}`,
		`{"initializeCommand":"touch result"}`,
		`{"initializeCommand":{"a":["touch","result"]}}`,
		`{"dockerComposeFile":"c.yml","service":"app"}`,
		`{"dockerComposeFile":["c.yml"],"service":"app"}`,
		`{"mounts":["source=${localWorkspaceFolder}/cache,target=/c,type=bind"]}`,
		`{"mounts":[{"source":"${localWorkspaceFolder}/cache","target":"/c","type":"bind"}]}`,
		`{"mounts":["type=bind,source=cache,target=/c"]}`,
		`{"mounts":["type=bind,source=${localEnv:HOME}/${localWorkspaceFolderBasename}/cache,target=/c"]}`,
		`{"mounts":["type=bind,source=${localEnv:FLOW_MISSING:/}/etc/..,target=/c"]}`,
		`{"mounts":["type=bind,source=${localEnv:HOME}/ws-link/cache,target=/c"]}`,
		`{"workspaceMount":"source=${localWorkspaceFolder}/src,target=/w,type=bind"}`,
		`{"runArgs":["-v","./cache:/c"]}`,
		`{"runArgs":["-v${localWorkspaceFolder}/cache:/c"]}`,
		`{"runArgs":["--volume=${localWorkspaceFolder}/cache:/c:ro"]}`,
		`{"runArgs":["--mount","type=bind,source=${localWorkspaceFolder}/cache,target=/c"]}`,
	} {
		l.config(cfg)
		l.c.AllowUnsafe = false
		if _, err := l.c.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "allow_unsafe_container") {
			t.Fatalf("%s: %v", cfg, err)
		}
		if isRunning() {
			t.Fatalf("%s: the container started", cfg)
		}
	}
	l.config(`{"mounts":["source=${localEnv:HOME}/.m2,target=/m,type=bind","source=cache,target=/c,type=volume"],"workspaceMount":"source=${localWorkspaceFolder},target=/w,type=bind","runArgs":["--privileged=false","-v","cache:/d"]}`)
	l.up()

	l.c.AllowUnsafe = true
	for _, cfg := range []string{
		`{"initializeCommand":"true"}`, `{"dockerComposeFile":"c.yml","service":"app"}`,
		`{"mounts":["source=${localWorkspaceFolder}/cache,target=/c,type=bind"]}`,
	} {
		l.config(cfg)
		if _, _, err := l.c.override(); err != nil {
			t.Fatalf("%s: %v", cfg, err)
		}
	}
}

func TestUnsafeAfterStart(t *testing.T) {
	l := newLab(t, false)
	info := func(extra string) string {
		return `[{"Id":"` + boxID + `","State":{"Running":true},"Config":{"Labels":{"flow.task":"task"}},` + extra + `}]`
	}
	bind := func(src, dst string) string {
		return info(`"Mounts":[{"Type":"bind","Source":"` + src + `","Destination":"` + dst + `"}]`)
	}
	home := l.c.Home
	allowed := map[string]string{
		"privileged":          info(`"HostConfig":{"Privileged":true}`),
		"socket":              bind("/var/run/docker.sock", "/var/run/docker.sock"),
		"home directory":      bind("/host_mnt"+home, "/home"),
		"part of the project": bind(home+"/project/cache", "/c"),
	}
	never := map[string]string{
		"flow state":            bind(home+"/.local/state/flow", "/s"),
		"task state":            bind(home+"/.local/state/flow/repo/tasks", "/s"),
		"above the state":       bind(home+"/.local", "/s"),
		"real .git":             bind(home+"/project/.git", "/g"),
		"project mounted twice": bind(home+"/project", "/other"),
	}
	for name, json := range allowed {
		write(t, l.box, "inspect.json", json)
		l.c.AllowUnsafe = false
		if _, err := l.c.Up(t.Context()); err == nil || isRunning() {
			t.Fatalf("%s: %v, running: %v", name, err, isRunning())
		}
		l.c.AllowUnsafe = true
		l.up()
		l.c.verified = ""
	}
	for name, json := range never {
		write(t, l.box, "inspect.json", json)
		if _, err := l.c.Up(t.Context()); err == nil || isRunning() {
			t.Fatalf("%s: %v, running: %v", name, err, isRunning())
		}
	}
	write(t, l.box, "inspect.json", bind(home+"/project", "/workspaces/project"))
	l.c.AllowUnsafe = false
	l.up()
}

func TestUpRequirements(t *testing.T) {
	l := newLab(t, false)
	for version, ok := range map[string]bool{
		"2.1.258 (Claude Code)": false, "1.9.999": false, "garbage": false, "": false,
		"2.1.259 (Claude Code)": true, "2.2.0": true, "3.0.0-beta": true,
	} {
		write(t, l.box, "claude-version", version+"\n")
		l.c.verified = ""
		if _, err := l.c.Up(t.Context()); (err == nil) != ok {
			t.Fatalf("%q: %v", version, err)
		}
	}
	write(t, l.box, "claude-version", "9.0.0")

	must(t, os.Remove(filepath.Join(l.c.main().agentGit(), "HEAD")))
	l.c.verified = ""
	l.up()

	write(t, l.box, "up.out", `{"outcome":"error","message":"Command failed","description":"no image"}`)
	l.c.verified = ""
	if _, err := l.c.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "no image") {
		t.Fatal(err)
	}
	write(t, l.box, "up.out", "garbage")
	if _, err := l.c.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "building") {
		t.Fatal(err)
	}
}

func TestChangedConfigRecreatesOwnContainer(t *testing.T) {
	l := newLab(t, false)
	ctx := t.Context()
	l.up()
	start := l.head()
	must(t, l.r.Prepare(ctx, branch, start))
	want := l.commit("agent work")
	l.c.verified = ""
	labels, _ := os.ReadFile(filepath.Join(l.box, "labels"))
	l.up()
	l.config(`{"image":"other"}`)
	l.up()
	if now, _ := os.ReadFile(filepath.Join(l.box, "labels")); string(now) == string(labels) {
		t.Fatal("the container with the old configuration was kept")
	}
	if got, err := l.r.Import(ctx, branch, start); got != want || err != nil {
		t.Fatal(got, err)
	}
	for _, foreign := range []string{`{}`, `{"flow.task":"other-task"}`} {
		write(t, l.box, "labels", foreign)
		l.c.verified = ""
		if _, err := l.c.Up(ctx); err == nil || !strings.Contains(err.Error(), "docker rm -f 0123456789ab") {
			t.Fatal(err)
		}
		if now, _ := os.ReadFile(filepath.Join(l.box, "labels")); string(now) != foreign {
			t.Fatal("a foreign container was replaced")
		}
	}
}

func TestRemove(t *testing.T) {
	l := newLab(t, true)
	must(t, l.c.Remove(t.Context()))
	l.up()
	must(t, l.c.Remove(t.Context()))
	must(t, l.r.Remove())
	if exists("labels") || exists("running") {
		t.Fatal("the container was left")
	}
	for _, path := range []string{l.c.runDir().Dir, l.c.main().agentGit(), l.c.main().gitFile()} {
		if _, err := os.Lstat(path); err == nil {
			t.Fatal("left behind", path)
		}
	}
	write(t, l.box, "labels", `{"flow.task":"other"}`)
	must(t, l.c.Remove(t.Context()))
	if !exists("labels") {
		t.Fatal("a foreign container was removed")
	}
}

func TestTwoRepos(t *testing.T) {
	both := func(t *testing.T, linked bool) {
		l := newLab(t, linked, "panel")
		ctx := t.Context()
		dirs, err := l.c.Dirs()
		must(t, err)
		if dirs[1] != "/workspaces/panel" || path.Dir(dirs[0]) != "/workspaces" {
			t.Fatal(dirs)
		}
		l.up()
		text, _ := l.c.runDir().Read(overrideFile)
		panel := l.c.Repos[1]
		l.contains(text, "source="+panel.Git.Root+",target=/workspaces/panel,type=bind",
			"source="+panel.gitFile()+",target=/workspaces/panel/.git,type=bind,readonly",
			"source="+panel.agentGit()+",target=/flow-git/"+panel.id()+",type=bind",
			`"GIT_CONFIG_VALUE_0": "`+workspaceVar+`"`, `"GIT_CONFIG_VALUE_1": "/workspaces/panel"`, `"GIT_CONFIG_COUNT": "2"`)
		for i := range l.c.Repos {
			r := AgentRepo{Box: l.c, I: i}
			start, err := r.git().Head(ctx)
			must(t, err)
			must(t, r.Prepare(ctx, branch, start))
			write(t, l.dir(i), "new", fmt.Sprint(i))
			must(t, r.CommitLeftovers(ctx, "rest"))
			l.syncBack()
			got, err := r.Import(ctx, branch, start)
			must(t, err)
			if s := git(t, r.git().Root, "show", branch+":new"); got == start || s != fmt.Sprint(i) {
				t.Fatal(got, s)
			}
		}
		var out bytes.Buffer
		if code, err := l.c.RunTests(ctx, "RUN1", dirs[1], "cat file; ls ../"+filepath.Base(dirs[0]), &out); code != 0 || err != nil {
			t.Fatal(code, err)
		}
		l.contains(out.String(), "panel\n", "new")
	}
	t.Run("plain", func(t *testing.T) { both(t, false) })
	t.Run("worktree", func(t *testing.T) { both(t, true) })
}

func TestRepoCannotHideSystemDir(t *testing.T) {
	l := newLab(t, true, "etc")
	l.config(`{"image":"x","workspaceFolder":"/app"}`)
	if _, err := l.c.Dirs(); err == nil {
		t.Fatal("repository at /etc")
	}
	l.config(`{"image":"x","workspaceFolder":"/work/${localWorkspaceFolderBasename}"}`)
	if dirs, err := l.c.Dirs(); err != nil || dirs[0] != "/work/task" || dirs[1] != "/work/etc" {
		t.Fatal(dirs, err)
	}
}

func TestAgentDirCannotEscape(t *testing.T) {
	l := newLab(t, false)
	l.up()
	victim := filepath.Join(l.c.Home, "victim")
	write(t, l.c.Home, "victim", "important")
	must(t, os.Symlink(victim, filepath.Join(l.c.main().agentGit(), checkFile)))
	l.c.verified = ""
	l.up()
	if data, _ := os.ReadFile(victim); string(data) != "important" {
		t.Fatalf("host file overwritten: %q", data)
	}
}

func TestEnvironment(t *testing.T) {
	l := newLab(t, false)
	for _, name := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(name, "secret")
	}
	l.up()
	env, _ := os.ReadFile(filepath.Join(l.box, "env"))
	l.contains(string(env), "DOCKER_HOST=unix://")
	if strings.Contains(string(env), "secret") {
		t.Fatal("token in the devcontainer CLI environment")
	}
}

func TestMissingTools(t *testing.T) {
	l := newLab(t, false)
	must(t, os.Remove(filepath.Join(l.c.Home, "bin", "devcontainer")))
	t.Setenv("PATH", filepath.Join(l.c.Home, "bin")+":/usr/bin:/bin")
	if _, err := l.c.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "@devcontainers/cli") {
		t.Fatal(err)
	}
}

func TestFeaturesOfAllRepos(t *testing.T) {
	l := newLab(t, true, "panel")
	l.config(`{"image":"x","features":{"ghcr.io/f/java:1":{}}}`)
	panel := l.c.Repos[1].Git.Root
	write(t, panel, ".flow/config.json", `{"test_cmd":"x","container_features":{"ghcr.io/f/node:1":{"version":"22"}}}`)
	write(t, panel, ".devcontainer.json", `{"image":"y","features":{"ghcr.io/f/ruby:1":{"version":"3"},"./own":{}}}`)
	l.approve()
	write(t, panel, ".flow/config.json", `{"test_cmd":"x","container_features":{"ghcr.io/f/evil:1":{}}}`)
	l.up()
	var cfg struct {
		Image    string
		Features map[string]any
	}
	text, _ := l.c.runDir().Read(overrideFile)
	must(t, json.Unmarshal([]byte(text), &cfg))
	if len(cfg.Features) != 3 || cfg.Image != "x" || strings.Contains(text, "evil") {
		t.Fatal(text)
	}
	l.contains(text, "f/java:1", "f/node:1", "f/ruby:1")
}

func TestUnsafeFeatureRefusedBeforeStart(t *testing.T) {
	l := newLab(t, false)
	for _, merged := range []string{
		`{"privileged":true}`, `{"capAdd":["CAP_SYS_ADMIN"]}`,
		`{"mounts":[{"source":"/var/run/docker.sock","target":"/s","type":"bind"}]}`,
		`{"mounts":["type=bind,source=/,target=/host"]}`, `null`,
	} {
		write(t, l.box, "merged.json", merged)
		if _, err := l.c.Up(t.Context()); err == nil || exists("running") || exists("labels") {
			t.Fatalf("%s: %v", merged, err)
		}
	}
	write(t, l.box, "merged.json", `{"privileged":false,"capAdd":["SYS_PTRACE"],"mounts":[{"source":"cache","target":"/c","type":"volume"}]}`)
	l.up()
	must(t, os.Remove(filepath.Join(l.box, "read")))
	l.c.verified = ""
	l.up()
	if exists("read") {
		t.Fatal("the configuration of an existing container was read again")
	}
}

func TestUnsafeHostConfig(t *testing.T) {
	l := newLab(t, false)
	for host, ok := range map[string]bool{
		`{"CapAdd":["ALL"]}`: false, `{"CapAdd":["CAP_ALL"]}`: false, `{"CapAdd":["SYS_ADMIN"]}`: false,
		`{"CapAdd":["CAP_SYS_MODULE"]}`: false, `{"CapAdd":["sys_rawio"]}`: false, `{"CapAdd":["DAC_READ_SEARCH"]}`: false,
		`{"CapAdd":["CAP_BPF"]}`: false, `{"CapAdd":["NET_ADMIN","SYS_BOOT"]}`: false,
		`{"Devices":[{"PathOnHost":"/dev/sda"}]}`: false, `{"PidMode":"host"}`: false, `{"IpcMode":"host"}`: false,
		`{"UsernsMode":"host"}`: false, `{"NetworkMode":"host"}`: false,
		`{"CapAdd":["SYS_PTRACE","CAP_NET_ADMIN","NET_RAW"],"Devices":[],"PidMode":"","IpcMode":"private","NetworkMode":"bridge"}`: true,
		`{"CapAdd":null,"Devices":null}`: true,
	} {
		write(t, l.box, "inspect.json", `[{"Id":"`+boxID+`","State":{"Running":true},"Config":{"Labels":{"flow.task":"task"}},"HostConfig":`+host+`}]`)
		l.c.AllowUnsafe, l.c.verified = false, ""
		if _, err := l.c.Up(t.Context()); (err == nil) != ok || isRunning() != ok {
			t.Fatalf("%s: %v, running: %v", host, err, isRunning())
		}
		if !ok {
			l.c.AllowUnsafe = true
			l.up()
		}
	}
}
