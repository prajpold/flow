package sandbox_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/sandbox"
	"github.com/prajpold/flow/internal/sandbox/sbxtest"
)

func TestMain(m *testing.M) { sbxtest.Main(m) }

const (
	name = "flow-test"
	run  = ".flow/task-a1b2c3"
)

var small = sandbox.Limits{Memory: "8g", CPUs: 6, Disk: "30g", DockerDisk: "15g", Timeout: time.Minute}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func create(t *testing.T) (*sbxtest.Fake, sandbox.Box) {
	t.Helper()
	f := sbxtest.New(t)
	b := f.Box(name)
	must(t, b.Create(t.Context(), small, nil))
	must(t, b.Allow(t.Context(), []string{"repo.example.com:443"}))
	return f, b
}

func output(t *testing.T, b sandbox.Box, script string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := b.Script(t.Context(), nil, &out, script, args...); err != nil {
		t.Fatalf("%s: %v", script, err)
	}
	return strings.TrimSpace(out.String())
}

func TestLifecycle(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/x")
	t.Setenv("GH_TOKEN", "x")
	t.Setenv("ANTHROPIC_API_KEY", "x")
	f, b := create(t)
	ctx := t.Context()
	want := `["--no-input","create","--name","flow-test","--memory","8g","--cpus","6","--skills","off","--static-mcp","none","--deny-network","mcp-proxy.anthropic.com","--deny-network","bridge.claudeusercontent.com","claude"]`
	if !slices.Contains(f.Calls(), want) {
		t.Fatal(f.Calls())
	}
	if !slices.Contains(f.Calls(), `["--no-input","policy","allow","network","--sandbox","flow-test","repo.example.com:443"]`) {
		t.Fatal(f.Calls())
	}
	if err := b.Create(ctx, small, nil); err == nil {
		t.Fatal("created twice")
	}
	must(t, b.Stop(ctx))
	must(t, b.Stop(ctx))
	if f.Status(name) != "stopped" {
		t.Fatal(f.Status(name))
	}
	if got := output(t, b, `echo "$FLOW_TASK $FLOW_PORT $COMPOSE_PROJECT_NAME ${TMPDIR#"$HOME/"} ${CLAUDE_CONFIG_DIR#"$HOME/"} $GRADLE_OPTS $DISABLE_AUTOUPDATER$GH_TOKEN$GITHUB_TOKEN"`); got !=
		"task-a1b2c3 20100 flow-a1b2c3 "+run+"/tmp "+run+"/claude -Dorg.gradle.daemon=false 1" || f.Status(name) != "running" {
		t.Fatal(got, f.Status(name))
	}
	if free, err := b.Free(ctx); err != nil || free>>30 != 27 {
		t.Fatal(free, err)
	}
	must(t, b.Disallow(ctx, "repo.example.com:443"))
	must(t, b.Delete(ctx))
	must(t, b.Delete(ctx))
	must(t, b.Stop(ctx))
	if err := b.Script(ctx, nil, &bytes.Buffer{}, "true"); !errors.Is(err, engine.ErrSandbox) {
		t.Fatal(err)
	}
}

func TestFailedCreateLeavesNothing(t *testing.T) {
	f := sbxtest.New(t)
	f.Set("fail-exec", "refused")
	err := f.Box(name).Create(t.Context(), small, nil)
	if !errors.Is(err, engine.ErrSandbox) || !strings.Contains(err.Error(), "refused") || f.Status(name) != "" {
		t.Fatal(err, f.Status(name))
	}
}

func TestStopAndRemoveAreVerified(t *testing.T) {
	f, b := create(t)
	f.Set("fail-stop", "busy")
	if err := b.Stop(t.Context()); !errors.Is(err, engine.ErrSandbox) || !strings.Contains(err.Error(), "still running") {
		t.Fatal(err)
	}
	f.Set("fail-rm", "busy")
	if err := b.Delete(t.Context()); err == nil || !strings.Contains(err.Error(), "was not removed") {
		t.Fatal(err)
	}
}

func TestChecks(t *testing.T) {
	host := t.TempDir()
	for what, c := range map[string]struct{ file, content, want string }{
		"good":             {"x", "", ""},
		"old version":      {"version", `{"version":"0.54.9"}`, "brew upgrade"},
		"no version":       {"version", `{}`, "no version"},
		"logged out":       {"diagnose", `{"checks":[{"id":"authentication","status":"fail"}]}`, "sbx login"},
		"login not known":  {"diagnose", `{"checks":[]}`, "unexpected answer"},
		"SSH agent":        {"setting-ssh.agentForwardingEnabled", "true", "sbx settings set ssh.agentForwardingEnabled false"},
		"Chrome":           {"setting-claude.chrome", "true", "claude.chrome"},
		"remote control":   {"setting-claude.remoteControl", "null", "claude.remoteControl"},
		"allow all":        {"policy", `{"rules":[{"resources":["a.example.com:443","**"]}]}`, "sbx policy init balanced"},
		"allow all ports":  {"policy", `{"rules":[{"resources":["**:443"]}]}`, "sbx policy init balanced"},
		"allow all IPv4":   {"policy", `{"rules":[{"resources":["0.0.0.0/0"]}]}`, "sbx policy init balanced"},
		"bad policy":       {"policy", `none`, "unexpected answer"},
		"no rules":         {"policy", `{"items":[]}`, "unexpected answer"},
		"empty rule":       {"policy", `{"rules":[{"id":"x"}]}`, "unexpected answer"},
		"probe allowed":    {"probe", `{"allowed":true}`, "sbx policy init balanced"},
		"probe unreadable": {"probe", `{}`, "unexpected answer"},
		"connectors open":  {"probe-mcp-proxy.anthropic.com:443", `{"allowed":true}`, "connectors of your Claude account"},
		"GitHub secret":    {"secret-github", "github", "GitHub account"},
		"API key":          {"secret-anthropic", `{"secrets":[{"scope":"global","type":"service","name":"anthropic","secret":"sk-ant-api"}]}`, "paid API key"},
		"Claude login":     {"secret-anthropic", `{"secrets":[{"scope":"global","type":"service","name":"anthropic","secret":"(oauth configured)"}]}`, ""},
		"login and key":    {"secret-anthropic", `{"secrets":[{"type":"service","name":"anthropic","secret":"(oauth configured)"},{"type":"service","name":"anthropic","secret":"(oauth configured) x"}]}`, "paid API key"},
		"workspace":        {"inspect", `{"workspace":"` + host + `"}`, "can reach " + host},
		"read-only mount":  {"inspect", `{"mounts":[{"source":"` + host + `","target":"/x"}]}`, "can reach"},
		"mount pair":       {"inspect", `{"binds":["` + host + `:/x:ro"]}`, "can reach"},
		"host mount":       {"inspect", `{"host_mounts":[{"container_target":"` + host + `","host_path":"` + host + `","read_only":false}],"runtime_mounts":[],"working_dir":""}`, "can reach " + host},
		"unknown mount":    {"inspect", `{"host_mounts":[{"id":"x"}],"runtime_mounts":[]}`, "has host_mounts"},
		"mounts not known": {"inspect", `{"name":"x"}`, "did not tell host_mounts"},
		"inner paths":      {"inspect", `{"host_mounts":[],"runtime_mounts":[],"mounts":[{"target":"/tmp"}],"effective_working_dir":"/home/agent/workspace","state":"/tmp"}`, ""},
	} {
		t.Run(what, func(t *testing.T) {
			f, b := create(t)
			f.Set(c.file, c.content)
			err := b.Check(t.Context())
			if c.want == "" {
				must(t, err)
				return
			}
			if !errors.Is(err, engine.ErrSandbox) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v, want %q", err, c.want)
			}
		})
	}
	f := sbxtest.New(t)
	must(t, f.CLI().ClaudeLogin(t.Context()))
	f.Set("secret-anthropic", `{"secrets":[]}`)
	if err := f.CLI().ClaudeLogin(t.Context()); err == nil || !strings.Contains(err.Error(), "flow login") {
		t.Fatal(err)
	}
	missing := sandbox.CLI{Program: "flow-no-such-sbx"}
	if err := missing.Check(t.Context()); err == nil || !strings.Contains(err.Error(), sandbox.Setup) {
		t.Fatal(err)
	}
}

func TestExec(t *testing.T) {
	f, b := create(t)
	b = b.With("EXTRA=a b")
	var out, errOut bytes.Buffer
	code, err := b.Exec(t.Context(), "RUN1", `read -r a; echo "$a|$1|$2|$PWD|$EXTRA" >&2; cat; exit 5`, []string{"x y", "$(z)'"},
		strings.NewReader("line\nrest\x00\xff"), &out, &errOut)
	if code != 5 || err != nil || out.String() != "rest\x00\xff" || errOut.String() != "line|x y|$(z)'|"+f.Home(name)+"|a b\n" {
		t.Fatalf("%d, %v, %q, %q", code, err, &out, &errOut)
	}
	for cmd, want := range map[string]int{"echo 'a b'; echo c >&2": 0, "exit 3": 3, "no-such-command": 127, "exit 97": 97, "exit 125": 125, "kill -9 $$": 137} {
		out.Reset()
		code, err := b.RunCommand(t.Context(), "RUN1", f.Home(name), cmd, &out)
		if err != nil || code != want {
			t.Fatalf("%s: %d, %v", cmd, code, err)
		}
		if want == 0 && out.String() != "a b\nc\n" {
			t.Fatalf("output: %q", &out)
		}
	}
	if _, err := b.RunCommand(t.Context(), "RUN1", f.Home(name), "kill -9 0", &out); !errors.Is(err, engine.ErrSandbox) {
		t.Fatal("a command without an exit code:", err)
	}
	if _, err := b.RunCommand(t.Context(), "../x", ".", "true", &out); err == nil {
		t.Fatal("bad identifier")
	}
	output(t, b, "rm -f "+run+"/run/RUN1.pid")
	if left := output(t, b, "ls "+run+"/run"); left != "" {
		t.Fatal(left)
	}
}

func TestProcessGroupIsRequired(t *testing.T) {
	f, b := create(t)
	f.Set("fail-join", "")
	var log bytes.Buffer
	if _, err := b.RunCommand(t.Context(), "RUN1", ".", "touch started", &log); !errors.Is(err, engine.ErrSandbox) || !strings.Contains(err.Error(), "process group") {
		t.Fatal(err)
	}
	if output(t, b, "ls") != "repos\ntasks" {
		t.Fatal("the command started without its process group")
	}
	f.Set("fail-end", "")
	if err := b.End(t.Context()); err == nil || !strings.Contains(err.Error(), "flow sandbox stop") {
		t.Fatal(err)
	}
}

func TestEndLeavesOtherTasks(t *testing.T) {
	f, a := create(t)
	b := a
	b.Task = "other-d4e5f6"
	const leave = `setsid sh -c 'echo $$ >"$FLOW_TASK.pid"; exec sleep 60' >/dev/null 2>&1; while [ ! -s "$FLOW_TASK.pid" ]; do sleep 0.05; done`
	for _, x := range []sandbox.Box{a, b} {
		if code, err := x.RunCommand(t.Context(), "RUN1", f.Home(name), leave, &bytes.Buffer{}); code != 0 || err != nil {
			t.Fatal(code, err)
		}
	}
	f.Program("docker", `echo "$*" >>"$FAKE_BOX/docker"; [ "$1" != ps ] || echo c1`)
	must(t, a.End(t.Context()))
	alive := `case $(ps -o stat= -p "$(cat "$FLOW_TASK.pid")") in ''|Z*) echo no ;; *) echo yes ;; esac`
	if output(t, a, alive) != "no" || output(t, b, alive) != "yes" {
		t.Fatal("wrong processes ended")
	}
	calls, _ := os.ReadFile(filepath.Join(f.Dir, "boxes", name, "docker"))
	if string(calls) != "ps -aq --filter label=com.docker.compose.project=flow-a1b2c3\nrm -f c1\n" {
		t.Fatalf("%s", calls)
	}
}

func TestSecretOnlyOnStdin(t *testing.T) {
	f, b := create(t)
	if _, err := b.Exec(t.Context(), "RUN1", `read -r KEY`, nil, strings.NewReader("s3cr3t\n"), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if calls := strings.Join(f.Calls(), "\n"); strings.Contains(calls, "s3cr3t") || strings.Contains(calls, "KEY=") {
		t.Fatal(calls)
	}
}

func TestBackgroundChildDoesNotHoldTheOutput(t *testing.T) {
	_, b := create(t)
	start := time.Now()
	code, err := b.RunCommand(t.Context(), "RUN1", ".", "sleep 60 & echo done", &bytes.Buffer{})
	if code != 0 || err != nil || time.Since(start) > 10*time.Second {
		t.Fatal(code, err, time.Since(start))
	}
}

func interrupt(t *testing.T, script string) (sandbox.Box, *sbxtest.Fake, time.Duration) {
	t.Helper()
	f, b := create(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := b.RunCommand(ctx, "RUN1", f.Home(name), script, &bytes.Buffer{})
		done <- err
	}()
	for i := 0; ; i++ {
		if _, err := os.Stat(filepath.Join(f.Home(name), "started")); err == nil {
			break
		}
		if i > 200 {
			t.Fatal("the command did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	start := time.Now()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || errors.Is(err, engine.ErrSandbox) {
		t.Fatal(err)
	}
	return b, f, time.Since(start)
}

func TestInterruptedCommandCanFinish(t *testing.T) {
	b, f, took := interrupt(t, "touch started; trap 'echo bye >stopped; exit 0' INT; while :; do sleep 0.1; done")
	if took > 5*time.Second || output(t, b, "cat stopped") != "bye" || f.Status(name) != "running" {
		t.Fatal(took, f.Status(name))
	}
}

func TestStubbornCommandIsKilled(t *testing.T) {
	_, f, took := interrupt(t, "trap '' INT TERM; touch started; while :; do sleep 0.1; done")
	if took < 20*time.Second || f.Status(name) != "running" {
		t.Fatal(took, f.Status(name))
	}
}

func TestClaudeHome(t *testing.T) {
	f, b := create(t)
	ctx := t.Context()
	version, err := b.ClaudeVersion(ctx)
	if version != "2.1.300" || err != nil {
		t.Fatal(version, err)
	}
	f.Program("claude", `echo "2.1.258 (Claude Code)"`)
	if _, err := b.ClaudeVersion(ctx); err == nil || !strings.Contains(err.Error(), "2.1.259") {
		t.Fatal(err)
	}
	output(t, b, `mkdir -p .claude/x; echo '{"a":1}' >.claude/settings.json; echo old >.claude/.credentials.json
echo '{"userID":"u","oauthAccount":{"emailAddress":"private"},"mcpServers":{"gateway":{}}}' >.claude.json`)
	saved, err := b.SaveClaudeHome(ctx)
	must(t, err)
	if bytes.Contains(saved, []byte("private")) {
		t.Fatal("the account data is saved")
	}
	output(t, b, `echo bad >.claude/settings.json; echo '"new"' >.claude/.credentials.json; echo rules >.claude/CLAUDE.md
mkdir -p "$CLAUDE_CONFIG_DIR/hooks" "tasks/$FLOW_TASK/app/.claude" tasks/.claude; echo bad >"$CLAUDE_CONFIG_DIR/.claude.json"
touch CLAUDE.md tasks/CLAUDE.md "tasks/$FLOW_TASK/.mcp.json" "tasks/$FLOW_TASK/app/CLAUDE.md"`)
	saved, err = b.UpdateLogin(ctx, saved)
	must(t, err)
	must(t, b.RestoreClaudeHome(ctx, saved))
	if got := output(t, b, `cd "$CLAUDE_CONFIG_DIR"; cat settings.json .claude.json .credentials.json; echo; find . -mindepth 1 | LC_ALL=C sort | tr '\n' ' '
cd; find .claude CLAUDE.md tasks -name '*.md' -o -name .claude -o -name .mcp.json 2>/dev/null | LC_ALL=C sort | tr '\n' ' '`); got !=
		`{"a":1}`+"\n"+`{"userID":"u"}"new"`+"\n\n./.claude.json ./.credentials.json ./settings.json ./x .claude tasks/task-a1b2c3/app/.claude tasks/task-a1b2c3/app/CLAUDE.md" {
		t.Fatal(got)
	}
	if err := b.RestoreClaudeHome(ctx, nil); err == nil {
		t.Fatal("restored nothing")
	}
}

const branch = "feat/x"

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type source struct{ gitx.Repo }

func (source) Identity(context.Context) (string, string, error) {
	return "Test", "t@example.com", nil
}

func clone(t *testing.T) (c sandbox.Clone, bare, start string) {
	t.Helper()
	_, b := create(t)
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	must(t, os.Mkdir(work, 0o700))
	git(t, work, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(work, "file"), []byte("start\n"), 0o600))
	must(t, os.WriteFile(filepath.Join(work, ".gitignore"), []byte(".env\n"), 0o600))
	git(t, work, "add", ".")
	git(t, work, "commit", "-q", "-m", "start")
	bare = filepath.Join(dir, "bare")
	git(t, dir, "init", "-q", "--bare", bare)
	git(t, bare, "fetch", "-q", work, "main:refs/remotes/origin/main", "main:refs/heads/"+branch)
	start = git(t, bare, "rev-parse", "refs/heads/"+branch)
	c = sandbox.Clone{Box: b, Dir: b.Dir("project"), Repo: b.Repo("project-1"), Branch: branch, Git: source{gitx.Bare(bare, gitx.Remote{})}, Tmp: filepath.Join(dir, "tmp")}
	must(t, c.Create(t.Context(), start, "main"))
	return c, bare, start
}

func TestCloneAndImport(t *testing.T) {
	c, bare, start := clone(t)
	ctx := t.Context()
	in := func(script string) string {
		t.Helper()
		return output(t, c.Box, "cd tasks/task-a1b2c3/project && "+script)
	}
	if refs := in("git for-each-ref --format='%(refname)'; git remote; git status --porcelain"); refs != "refs/heads/"+branch+"\nrefs/remotes/origin/main" {
		t.Fatal(refs)
	}
	if got, err := c.Import(ctx, start); got != start || err != nil {
		t.Fatal(got, err)
	}
	must(t, c.WriteFile(ctx, ".env", strings.NewReader("A=1\n")))
	for _, name := range []string{".env", "file", "other"} {
		if err := c.WriteFile(ctx, name, strings.NewReader("x")); err == nil {
			t.Error("written over or not ignored:", name)
		}
	}
	in(`h=$(git rev-parse --git-path hooks) && mkdir -p "$h" && printf '#!/bin/sh\ntouch "$HOME/hook"\nexit 1\n' >"$h/pre-commit" && chmod +x "$h/pre-commit"`)
	in(`echo a >>file && git commit -q --no-verify -am one && echo b >>file && git commit -q --no-verify -am two && git branch main && echo rest >"rest file"`)
	if w, err := c.State(ctx, start); err != nil || len(w.Changes) != 1 || !strings.Contains(w.Changes[0], "rest file") || len(w.Commits) != 2 || !strings.HasSuffix(w.Commits[0], " two") {
		t.Fatal(w, err)
	}
	must(t, c.CommitLeftovers(ctx, "flow: remaining"))
	must(t, c.CommitLeftovers(ctx, "nothing new"))
	w, err := c.State(ctx, start)
	head := w.Head
	if err != nil || len(w.Changes) != 0 || !w.OnBranch {
		t.Fatal(w, err)
	}
	got, err := c.Import(ctx, start)
	if err != nil || got != head {
		t.Fatal(got, head, err)
	}
	if log := git(t, bare, "log", "--format=%s|%an", start+".."+branch); log != "flow: remaining|Test\ntwo|Test\none|Test" {
		t.Fatal(log)
	}
	if refs := git(t, bare, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/"+branch+"\nrefs/remotes/origin/main" {
		t.Fatal(refs)
	}
	if out := output(t, c.Box, "ls hook 2>/dev/null || true"); out != "" {
		t.Fatal("a hook ran for flow")
	}
	if left, _ := filepath.Glob(c.Tmp + "/*"); len(left) != 0 {
		t.Fatal(left)
	}

	in(`git update-index --assume-unchanged file && echo hidden >>file && e=$(git rev-parse --git-path info/exclude) && mkdir -p "${e%/*}" && echo '*' >"$e" && echo x >unseen`)
	if w, err := c.State(ctx, head); err != nil || len(w.Changes) != 2 {
		t.Fatal("hidden changes:", w, err)
	}
	in(`git checkout -q -f HEAD && rm -f unseen && mkdir nested && cd nested && git init -q && git -c user.name=x -c user.email=x@example.com commit -q --allow-empty -m x`)
	if err := c.CommitLeftovers(ctx, "x"); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatal(err)
	}
	in(`rm -rf nested && git switch -q --orphan foreign && git commit -q --no-verify --allow-empty -m foreign`)
	if _, err := c.Import(ctx, head); err == nil || errors.Is(err, engine.ErrSandbox) {
		t.Fatal(err)
	}
	if git(t, bare, "rev-parse", "refs/heads/"+branch) != head {
		t.Fatal("a rejected import moved the branch")
	}
	in(`mv .git ../elsewhere && ln -s ../elsewhere .git`)
	if _, err := c.State(ctx, head); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatal(err)
	}
}

func TestTwoTasksShareTheRepository(t *testing.T) {
	a, bare, start := clone(t)
	ctx := t.Context()
	git(t, bare, "update-ref", "refs/heads/other", start)
	b := a
	b.Box.Task, b.Branch = "other-d4e5f6", "other"
	b.Dir = b.Box.Dir("project")
	must(t, b.Create(ctx, start, "main"))
	commit := func(c sandbox.Clone, text string) {
		t.Helper()
		output(t, c.Box, `cd "$1" && echo "$2" >>file && git commit -q -am "$2"`, c.Dir, text)
	}
	commit(a, "from a")
	commit(b, "from b")
	for _, c := range []sandbox.Clone{a, b} {
		_, err := c.Import(ctx, start)
		must(t, err)
	}
	if got := git(t, bare, "log", "--format=%s", start+".."+branch) + "|" + git(t, bare, "log", "--format=%s", start+"..other"); got != "from a|from b" {
		t.Fatal(got)
	}
	head := git(t, bare, "rev-parse", "other")
	output(t, a.Box, `cd "$1" && git update-ref refs/heads/other HEAD`, a.Dir)
	if w, err := b.State(ctx, head); err != nil || w.Head == head || len(w.Commits) != 1 || !strings.HasSuffix(w.Commits[0], "from a") {
		t.Fatal(w, err)
	}
	output(t, a.Box, `cd "$1" && git update-ref refs/heads/other "$2" && git switch -q --detach`, a.Dir, head)
	if w, err := a.State(ctx, start); err != nil || w.OnBranch {
		t.Fatal(w, err)
	}
	if _, err := a.Import(ctx, git(t, bare, "rev-parse", branch)); err != nil {
		t.Fatal(err)
	}
	if w, err := a.State(ctx, start); err != nil || !w.OnBranch {
		t.Fatal("the task did not return to its branch:", w, err)
	}
	must(t, a.Remove(ctx))
	must(t, a.Box.Remove(ctx))
	if got := output(t, b.Box, `cd "$1" && git for-each-ref --format='%(refname)' refs/heads && ls "$HOME/tasks" "$HOME/.flow"`, b.Dir); got !=
		"refs/heads/other\n"+b.Box.HomeDir()+"/.flow:\nother-d4e5f6\ntools\n\n"+b.Box.HomeDir()+"/tasks:\nother-d4e5f6" {
		t.Fatal(got)
	}
	if w, err := a.State(ctx, start); err == nil {
		t.Fatal("the removed task still has a project", w)
	}
	output(t, b.Box, `cd "$1" && git switch -q --detach && git branch -q -D other`, b.Dir)
	if w, err := b.State(ctx, head); err != nil || w.Head != "" {
		t.Fatal(w, err)
	}
}

func TestUpdateBase(t *testing.T) {
	c, bare, start := clone(t)
	next := git(t, bare, "commit-tree", "-p", start, "-m", "upstream", start+"^{tree}")
	git(t, bare, "update-ref", "refs/remotes/origin/main", next)
	must(t, c.UpdateBase(t.Context(), "main"))
	if got := output(t, c.Box, "cd tasks/task-a1b2c3/project && git rev-parse origin/main HEAD"); got != next+"\n"+start {
		t.Fatal(got)
	}
}
