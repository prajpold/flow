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
		l.contains(log.String(), "buduję")
		start := l.head()
		must(l.t, l.r.Prepare(ctx, branch, start))
		if s := git(l.t, l.ws, "status", "--porcelain"); s != "" {
			l.t.Fatalf("po Prepare: %s", s)
		}
		if refs := git(l.t, l.ws, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/"+branch {
			l.t.Fatalf("agent widzi: %s", refs)
		}
		if got, err := l.r.Import(ctx, branch, start); got != start || err != nil {
			l.t.Fatal("brak nowych commitów:", got, err)
		}

		l.commit("krok")
		write(l.t, l.ws, "reszta", "x\n")
		write(l.t, l.ws, ".DS_Store", "x")
		must(l.t, l.r.CommitLeftovers(ctx, "flow: pozostałe"))
		must(l.t, l.r.CommitLeftovers(ctx, "nic nowego"))
		want := git(l.t, l.ws, "rev-parse", "HEAD")
		l.syncBack()
		got, err := l.r.Import(ctx, branch, start)
		must(l.t, err)
		if got != want || l.head() != want {
			l.t.Fatal(got, want, l.head())
		}
		root := l.c.root()
		if s := git(l.t, root, "log", "--format=%s|%an", start+"..HEAD"); s != "flow: pozostałe|Test\nkrok|Test" {
			l.t.Fatal(s)
		}
		if clean, err := l.c.main().Git.Clean(ctx); !clean || err != nil {
			l.t.Fatal("host nie jest czysty", err, git(l.t, root, "status", "--porcelain"))
		}
	})
}

// Prepare usuwa wszystko po poprzednim zadaniu, ale nie rusza plików projektu.
func TestPrepareStartsFresh(t *testing.T) {
	both(t, func(l *lab) {
		l.up()
		must(l.t, l.r.Prepare(t.Context(), branch, l.head()))
		git(l.t, l.ws, "branch", "main")
		git(l.t, l.ws, "config", "user.name", "podmieniony")
		hook := filepath.Join(l.c.main().agentGit(), "hooks", "pre-commit")
		os.MkdirAll(filepath.Dir(hook), 0o700)
		os.WriteFile(hook, []byte("#!/bin/sh\ntouch '"+l.box+"/hook'\nexit 1\n"), 0o700)
		write(l.t, l.ws, "a", "a")
		must(l.t, l.r.CommitLeftovers(t.Context(), "z hookiem")) // hook nie działa także tu
		if _, err := os.Stat(l.box + "/hook"); err == nil {
			l.t.Fatal("hook agenta się uruchomił")
		}
		write(l.t, l.ws, "roboczy", "x")
		must(l.t, l.r.Prepare(t.Context(), branch, l.head()))
		if _, err := os.Stat(hook); err == nil {
			l.t.Fatal("został hook")
		}
		if refs := git(l.t, l.ws, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/"+branch {
			l.t.Fatal(refs)
		}
		if n := git(l.t, l.ws, "config", "user.name"); n != "Test" {
			l.t.Fatal(n)
		}
		if _, err := os.Stat(filepath.Join(l.ws, "roboczy")); err != nil {
			l.t.Fatal("Prepare zmienił pliki projektu")
		}
		if err := l.r.Prepare(t.Context(), branch, strings.Repeat("0", 40)); err == nil {
			l.t.Fatal("Prepare przyjął zły commit")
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
	want := l.commit("na main")
	got, err := l.r.Import(t.Context(), branch, start)
	if err != nil || got != want || l.head() != want {
		t.Fatal(got, err)
	}
	if git(t, l.c.root(), "rev-parse", "main") != mainBefore {
		t.Fatal("main na hoście się zmienił")
	}

	git(t, l.ws, "switch", "-q", "--orphan", "obcy")
	l.commit("bez historii")
	if _, err := l.r.Import(t.Context(), branch, want); err == nil || errors.Is(err, engine.ErrContainer) {
		t.Fatal(err)
	}
	if l.head() != want {
		t.Fatal("odrzucony import zmienił branch")
	}
}

func TestLeftoversRejectNestedRepo(t *testing.T) {
	l := newLab(t, false)
	l.up()
	must(t, l.r.Prepare(t.Context(), branch, l.head()))
	os.Mkdir(filepath.Join(l.ws, "obce"), 0o700)
	git(t, filepath.Join(l.ws, "obce"), "init", "-q")
	git(t, filepath.Join(l.ws, "obce"), "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "x")
	// Blokada po zabitym agencie nie może zatrzymać flow.
	write(t, l.c.main().agentGit(), "index.lock", "")
	if err := l.r.CommitLeftovers(t.Context(), "x"); err == nil || !strings.Contains(err.Error(), "zagnieżdżone") {
		t.Fatal(err)
	}
}

func TestRunTests(t *testing.T) {
	l := newLab(t, false)
	l.up()
	for cmd, want := range map[string]int{"echo 'a b'; echo c >&2": 0, "exit 3": 3, "nie-ma-takiej-komendy": 127, "exit 97": 97, "kill -9 $$": 137} {
		var out bytes.Buffer
		code, err := l.c.RunTests(t.Context(), "RUN1", ".", cmd, &out)
		if err != nil || code != want {
			t.Fatalf("%s: %d, %v", cmd, code, err)
		}
		if want == 0 && out.String() != "a b\nc\n" {
			t.Fatalf("wyjście: %q", &out)
		}
	}
	if _, err := l.c.RunTests(t.Context(), "../x", ".", "true", &bytes.Buffer{}); err == nil {
		t.Fatal("zły identyfikator")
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
		return l.c.Exec(t.Context(), id, script, args, strings.NewReader("linia\nreszta\x00\xff"), &out, &errOut)
	}
	code, err := run("RUN1", `read -r a; echo "$a|$1|$2" >&2; cat; exit 5`, "x y", "$(z)'")
	if code != 5 || err != nil || out.String() != "reszta\x00\xff" || errOut.String() != "linia|x y|$(z)'\n" {
		t.Fatalf("%d, %v, %q, %q", code, err, &out, &errOut)
	}
	// Kontener znika w trakcie: kod wyjścia jest nieznany, a stderr nie
	// trafia do błędu, bo mógłby zawierać token.
	code, err = run("RUN2", `echo tajne >&2; rm "$FAKE_BOX/running"`)
	if !errors.Is(err, engine.ErrContainer) || strings.Contains(err.Error(), "tajne") {
		t.Fatal(code, err)
	}
}

func TestSignals(t *testing.T) {
	l := newLab(t, false)
	l.up()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		// Odporne na INT dziecko w tle: sygnał musi trafić do całej grupy.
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
		t.Fatal("proces w kontenerze powinien przeżyć anulowanie")
	}
	must(t, l.c.Signal(t.Context(), "RUN1", syscall.SIGTERM))
	for i := 0; alive(); i++ {
		if i > 50 {
			t.Fatal("grupa procesów przeżyła SIGTERM")
		}
		time.Sleep(50 * time.Millisecond)
	}
	must(t, l.c.Signal(t.Context(), "RUN1", syscall.SIGKILL))
}

// Ctrl+C tuż po starcie: sprawdzona komenda nie może ruszyć później.
func TestAliveBlocksLateStart(t *testing.T) {
	l := newLab(t, false)
	l.up()
	if ok, err := l.c.Alive(t.Context(), "RUN1"); ok || err != nil {
		t.Fatal(ok, err)
	}
	_, _ = l.c.RunTests(t.Context(), "RUN1", ".", "touch uruchomione", &bytes.Buffer{})
	if _, err := os.Stat(filepath.Join(l.ws, "uruchomione")); err == nil {
		t.Fatal("komenda ruszyła po sprawdzeniu")
	}
}

func TestStop(t *testing.T) {
	l := newLab(t, false)
	must(t, l.c.Stop(t.Context())) // nic nie działa
	l.up()
	// Nowy proces flow nie zna identyfikatora i szuka po etykiecie.
	other := *l.c
	other.verified = ""
	must(t, other.Stop(t.Context()))
	l.contains(l.dockerLog(), "label=devcontainer.local_folder="+l.c.root(), "stop "+boxID)
	if ok, err := l.c.Alive(t.Context(), "RUN1"); ok || err != nil {
		t.Fatal("zatrzymany kontener", ok, err)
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
		if len(cfg.RunArgs) != 4 || cfg.RunArgs[1] != "flow.task=zadanie" || !strings.HasPrefix(cfg.RunArgs[3], "flow.config=") {
			l.t.Fatal(cfg.RunArgs)
		}
	})
}

func TestUnsafeConfig(t *testing.T) {
	l := newLab(t, false)
	os.MkdirAll(filepath.Join(l.c.Home, ".colima"), 0o700)
	os.Symlink(l.c.Home, filepath.Join(l.c.Home, "projekt-link"))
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
		`{"mounts":["type=bind,src=${localEnv:HOME}/projekt-link,target=/h"]}`,
		`{"workspaceMount":"source=${localWorkspaceFolder}/..,target=/w,type=bind"}`,
		`{"initializeCommand":"touch wynik"}`,
		`{"initializeCommand":{"a":["touch","wynik"]}}`,
		`{"dockerComposeFile":"c.yml","service":"app"}`,
		`{"dockerComposeFile":["c.yml"],"service":"app"}`,
		`{"mounts":["source=${localWorkspaceFolder}/cache,target=/c,type=bind"]}`,
		`{"mounts":[{"source":"${localWorkspaceFolder}/cache","target":"/c","type":"bind"}]}`,
		`{"mounts":["type=bind,source=cache,target=/c"]}`,
		`{"mounts":["type=bind,source=${localEnv:HOME}/${localWorkspaceFolderBasename}/cache,target=/c"]}`,
		`{"mounts":["type=bind,source=${localEnv:FLOW_NIE_MA:/}/etc/..,target=/c"]}`,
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
			t.Fatalf("%s: kontener wystartował", cfg)
		}
	}
	l.config(`{"mounts":["source=${localEnv:HOME}/.m2,target=/m,type=bind","source=cache,target=/c,type=volume"],"workspaceMount":"source=${localWorkspaceFolder},target=/w,type=bind","runArgs":["--privileged=false","-v","cache:/d"]}`)
	l.up()

	// Świadomy wyjątek włącza wszystko naraz.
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

// Compose i features widać dopiero po starcie.
func TestUnsafeAfterStart(t *testing.T) {
	l := newLab(t, false)
	info := func(extra string) string {
		return `[{"Id":"` + boxID + `","State":{"Running":true},"Config":{"Labels":{"flow.task":"zadanie"}},` + extra + `}]`
	}
	bind := func(src, dst string) string {
		return info(`"Mounts":[{"Type":"bind","Source":"` + src + `","Destination":"` + dst + `"}]`)
	}
	home := l.c.Home
	allowed := map[string]string{
		"privileged":     info(`"HostConfig":{"Privileged":true}`),
		"gniazdo":        bind("/var/run/docker.sock", "/var/run/docker.sock"),
		"katalog domu":   bind("/host_mnt"+home, "/home"),
		"część projektu": bind(home+"/projekt/cache", "/c"),
	}
	never := map[string]string{
		"stan flow":         bind(home+"/.local/state/flow", "/s"),
		"stan zadań":        bind(home+"/.local/state/flow/repo/tasks", "/s"),
		"nad stanem":        bind(home+"/.local", "/s"),
		"prawdziwe .git":    bind(home+"/projekt/.git", "/g"),
		"projekt drugi raz": bind(home+"/projekt", "/inny"),
	}
	for name, json := range allowed {
		write(t, l.box, "inspect.json", json)
		l.c.AllowUnsafe = false
		if _, err := l.c.Up(t.Context()); err == nil || isRunning() {
			t.Fatalf("%s: %v, działa: %v", name, err, isRunning())
		}
		l.c.AllowUnsafe = true
		l.up()
		l.c.verified = ""
	}
	for name, json := range never {
		write(t, l.box, "inspect.json", json)
		if _, err := l.c.Up(t.Context()); err == nil || isRunning() {
			t.Fatalf("%s: %v, działa: %v", name, err, isRunning())
		}
	}
	write(t, l.box, "inspect.json", bind(home+"/projekt", "/workspaces/projekt"))
	l.c.AllowUnsafe = false
	l.up()
}

func TestUpRequirements(t *testing.T) {
	l := newLab(t, false)
	for version, ok := range map[string]bool{
		"2.1.258 (Claude Code)": false, "1.9.999": false, "śmieci": false, "": false,
		"2.1.259 (Claude Code)": true, "2.2.0": true, "3.0.0-beta": true,
	} {
		write(t, l.box, "claude-version", version+"\n")
		l.c.verified = ""
		if _, err := l.c.Up(t.Context()); (err == nil) != ok {
			t.Fatalf("%q: %v", version, err)
		}
	}
	write(t, l.box, "claude-version", "9.0.0")

	// Uszkodzone repozytorium agenta naprawia git init w kontenerze.
	must(t, os.Remove(filepath.Join(l.c.main().agentGit(), "HEAD")))
	l.c.verified = ""
	l.up()

	write(t, l.box, "up.out", `{"outcome":"error","message":"Command failed","description":"brak obrazu"}`)
	l.c.verified = ""
	if _, err := l.c.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "brak obrazu") {
		t.Fatal(err)
	}
	write(t, l.box, "up.out", "śmieci")
	if _, err := l.c.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "buduję") {
		t.Fatal(err)
	}
}

func TestChangedConfigRecreatesOwnContainer(t *testing.T) {
	l := newLab(t, false)
	ctx := t.Context()
	l.up()
	start := l.head()
	must(t, l.r.Prepare(ctx, branch, start))
	want := l.commit("praca agenta")
	// Nowy proces bez zmian konfiguracji podnosi ten sam kontener.
	l.c.verified = ""
	labels, _ := os.ReadFile(filepath.Join(l.box, "labels"))
	l.up()
	l.config(`{"image":"inny"}`)
	l.up()
	if now, _ := os.ReadFile(filepath.Join(l.box, "labels")); string(now) == string(labels) {
		t.Fatal("został kontener ze starą konfiguracją")
	}
	// Nieprzeniesione commity przeżyły.
	if got, err := l.r.Import(ctx, branch, start); got != want || err != nil {
		t.Fatal(got, err)
	}
	for _, foreign := range []string{`{}`, `{"flow.task":"inne-zadanie"}`} {
		write(t, l.box, "labels", foreign)
		l.c.verified = ""
		if _, err := l.c.Up(ctx); err == nil || !strings.Contains(err.Error(), "docker rm -f 0123456789ab") {
			t.Fatal(err)
		}
		if now, _ := os.ReadFile(filepath.Join(l.box, "labels")); string(now) != foreign {
			t.Fatal("cudzy kontener został zastąpiony")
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
		t.Fatal("kontener został")
	}
	for _, path := range []string{l.c.runDir().Dir, l.c.main().agentGit(), l.c.main().gitFile()} {
		if _, err := os.Lstat(path); err == nil {
			t.Fatal("został", path)
		}
	}
	write(t, l.box, "labels", `{"flow.task":"inne"}`)
	must(t, l.c.Remove(t.Context()))
	if !exists("labels") {
		t.Fatal("usunięto cudzy kontener")
	}
}

// Praca agenta w dwóch repozytoriach trafia osobno do każdego.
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
			write(t, l.dir(i), "nowy", fmt.Sprint(i))
			must(t, r.CommitLeftovers(ctx, "reszta"))
			l.syncBack()
			got, err := r.Import(ctx, branch, start)
			must(t, err)
			if s := git(t, r.git().Root, "show", branch+":nowy"); got == start || s != fmt.Sprint(i) {
				t.Fatal(got, s)
			}
		}
		var out bytes.Buffer
		if code, err := l.c.RunTests(ctx, "RUN1", dirs[1], "cat plik; ls ../"+filepath.Base(dirs[0]), &out); code != 0 || err != nil {
			t.Fatal(code, err)
		}
		l.contains(out.String(), "panel\n", "nowy")
	}
	t.Run("zwykłe", func(t *testing.T) { both(t, false) })
	t.Run("worktree", func(t *testing.T) { both(t, true) })
}

func TestRepoCannotHideSystemDir(t *testing.T) {
	l := newLab(t, true, "etc")
	l.config(`{"image":"x","workspaceFolder":"/app"}`)
	if _, err := l.c.Dirs(); err == nil {
		t.Fatal("repozytorium w /etc")
	}
	l.config(`{"image":"x","workspaceFolder":"/praca/${localWorkspaceFolderBasename}"}`)
	if dirs, err := l.c.Dirs(); err != nil || dirs[0] != "/praca/zadanie" || dirs[1] != "/praca/etc" {
		t.Fatal(dirs, err)
	}
}

// Agent może podłożyć w swoim katalogu dowiązanie do pliku hosta.
func TestAgentDirCannotEscape(t *testing.T) {
	l := newLab(t, false)
	l.up()
	victim := filepath.Join(l.c.Home, "ofiara")
	write(t, l.c.Home, "ofiara", "ważne")
	must(t, os.Symlink(victim, filepath.Join(l.c.main().agentGit(), checkFile)))
	l.c.verified = ""
	l.up()
	if data, _ := os.ReadFile(victim); string(data) != "ważne" {
		t.Fatalf("plik hosta nadpisany: %q", data)
	}
}

func TestEnvironment(t *testing.T) {
	l := newLab(t, false)
	for _, name := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(name, "tajny")
	}
	l.up()
	env, _ := os.ReadFile(filepath.Join(l.box, "env"))
	l.contains(string(env), "DOCKER_HOST=unix://")
	if strings.Contains(string(env), "tajny") {
		t.Fatal("token w środowisku devcontainer CLI")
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
