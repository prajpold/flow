package sandbox_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

const name = "flow-test"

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
	must(t, b.Create(t.Context(), sandbox.Limits{Memory: "4g", CPUs: 4, Timeout: time.Minute}, []string{"repo.example.com:443"}, nil))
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

func TestName(t *testing.T) {
	valid := regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)
	for slug, want := range map[string]string{
		"add-login-a1b2c3":                   "flow-add-login-a1b2c3",
		"feat-v1.2_x-a1b2c3":                 "flow-feat-v1.2-x-a1b2c3",
		"-..a_.-b-.-a1b2c3":                  "flow-a.b-a1b2c3",
		"___-a1b2c3":                         "flow-a1b2c3",
		strings.Repeat("x", 200) + "-a1b2c3": "flow-" + strings.Repeat("x", 51) + "-a1b2c3",
	} {
		if got := sandbox.Name(slug); got != want || !valid.MatchString(got) || len(got) > 63 {
			t.Errorf("%s: %s, want %s", slug, got, want)
		}
	}
}

func TestLifecycle(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/x")
	t.Setenv("GH_TOKEN", "x")
	t.Setenv("ANTHROPIC_API_KEY", "x")
	f, b := create(t)
	ctx := t.Context()
	want := `["--no-input","create","--name","flow-test","--memory","4g","--cpus","4","--skills","off","--static-mcp","none","--deny-network","mcp-proxy.anthropic.com","--deny-network","bridge.claudeusercontent.com","claude"]`
	if !slices.Contains(f.Calls(), want) {
		t.Fatal(f.Calls())
	}
	if !slices.Contains(f.Calls(), `["--no-input","policy","allow","network","--sandbox","flow-test","repo.example.com:443"]`) {
		t.Fatal(f.Calls())
	}
	if err := b.Create(ctx, sandbox.Limits{Timeout: time.Minute}, nil, nil); err == nil {
		t.Fatal("created twice")
	}
	must(t, b.Stop(ctx))
	must(t, b.Stop(ctx))
	if f.Status(name) != "stopped" {
		t.Fatal(f.Status(name))
	}
	if got := output(t, b, `echo "$FLOW_TASK $DISABLE_AUTOUPDATER$GH_TOKEN$GITHUB_TOKEN"`); got != "task 1" || f.Status(name) != "running" {
		t.Fatal(got, f.Status(name))
	}
	must(t, b.Remove(ctx))
	must(t, b.Remove(ctx))
	must(t, b.Stop(ctx))
	if err := b.Script(ctx, nil, &bytes.Buffer{}, "true"); !errors.Is(err, engine.ErrSandbox) {
		t.Fatal(err)
	}
}

func TestFailedCreateLeavesNothing(t *testing.T) {
	f := sbxtest.New(t)
	f.Set("fail-policy", "refused")
	err := f.Box(name).Create(t.Context(), sandbox.Limits{Memory: "4g", CPUs: 1, Timeout: time.Minute}, []string{"a.example.com"}, nil)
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
	if err := b.Remove(t.Context()); err == nil || !strings.Contains(err.Error(), "was not removed") {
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
	output(t, b, "rm -f .flow/run/RUN1.pid")
	if left := output(t, b, "ls .flow/run"); left != "" {
		t.Fatal(left)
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

func TestStubbornCommandStopsTheSandbox(t *testing.T) {
	_, f, took := interrupt(t, "trap '' INT TERM; touch started; while :; do sleep 0.1; done")
	if took < 20*time.Second || f.Status(name) != "stopped" {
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
	output(t, b, `mkdir -p .claude workspace/app; echo '{"a":1}' >.claude/settings.json`)
	saved, err := b.SaveClaudeHome(ctx)
	must(t, err)
	output(t, b, `echo bad >.claude/settings.json; mkdir -p .claude/hooks workspace/.claude; echo bad >.claude.json; touch CLAUDE.md workspace/CLAUDE.md workspace/.mcp.json workspace/app/CLAUDE.md`)
	must(t, b.RestoreClaudeHome(ctx, saved))
	if got := output(t, b, `cat .claude/settings.json .claude.json; find .claude workspace CLAUDE.md 2>/dev/null | LC_ALL=C sort | tr '\n' ' '`); got !=
		`{"a":1}`+"\n{}\n.claude .claude/settings.json workspace workspace/app workspace/app/CLAUDE.md" {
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
	c = sandbox.Clone{Box: b, Dir: b.Dir("project"), Git: source{gitx.Bare(bare, gitx.Remote{})}, Tmp: filepath.Join(dir, "tmp")}
	must(t, c.Create(t.Context(), branch, start, "main"))
	return c, bare, start
}

func TestCloneAndImport(t *testing.T) {
	c, bare, start := clone(t)
	ctx := t.Context()
	in := func(script string) string { t.Helper(); return output(t, c.Box, "cd workspace/project && "+script) }
	if refs := in("git for-each-ref --format='%(refname)'; git remote; git status --porcelain"); refs != "refs/heads/"+branch+"\nrefs/remotes/origin/main" {
		t.Fatal(refs)
	}
	if got, err := c.Import(ctx, branch, start); got != start || err != nil {
		t.Fatal(got, err)
	}
	must(t, c.WriteFile(ctx, ".env", strings.NewReader("A=1\n")))
	for _, name := range []string{".env", "file", "other"} {
		if err := c.WriteFile(ctx, name, strings.NewReader("x")); err == nil {
			t.Error("written over or not ignored:", name)
		}
	}
	in(`mkdir -p .git/hooks && printf '#!/bin/sh\ntouch "$HOME/hook"\nexit 1\n' >.git/hooks/pre-commit && chmod +x .git/hooks/pre-commit`)
	in(`echo a >>file && git commit -q --no-verify -am one && echo b >>file && git commit -q --no-verify -am two && git branch main && echo rest >"rest file"`)
	if _, changes, err := c.State(ctx); err != nil || len(changes) != 1 || !strings.Contains(changes[0], "rest file") {
		t.Fatal(changes, err)
	}
	must(t, c.CommitLeftovers(ctx, "flow: remaining"))
	must(t, c.CommitLeftovers(ctx, "nothing new"))
	head, changes, err := c.State(ctx)
	if err != nil || len(changes) != 0 {
		t.Fatal(changes, err)
	}
	got, err := c.Import(ctx, branch, start)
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

	in(`git update-index --assume-unchanged file && echo hidden >>file && mkdir -p .git/info && echo '*' >.git/info/exclude && echo x >unseen`)
	if _, changes, err := c.State(ctx); err != nil || len(changes) != 2 {
		t.Fatal("hidden changes:", changes, err)
	}
	in(`git checkout -q -f HEAD && rm -f unseen && mkdir nested && cd nested && git init -q && git -c user.name=x -c user.email=x@example.com commit -q --allow-empty -m x`)
	if err := c.CommitLeftovers(ctx, "x"); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatal(err)
	}
	in(`rm -rf nested && git switch -q --orphan foreign && git commit -q --no-verify --allow-empty -m foreign`)
	if _, err := c.Import(ctx, branch, head); err == nil || errors.Is(err, engine.ErrSandbox) {
		t.Fatal(err)
	}
	if git(t, bare, "rev-parse", "refs/heads/"+branch) != head {
		t.Fatal("a rejected import moved the branch")
	}
	in(`mv .git ../elsewhere && ln -s ../elsewhere .git`)
	if _, _, err := c.State(ctx); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatal(err)
	}
}

func TestUpdateBase(t *testing.T) {
	c, bare, start := clone(t)
	next := git(t, bare, "commit-tree", "-p", start, "-m", "upstream", start+"^{tree}")
	git(t, bare, "update-ref", "refs/remotes/origin/main", next)
	must(t, c.UpdateBase(t.Context(), "main"))
	if got := output(t, c.Box, "cd workspace/project && git rev-parse origin/main HEAD"); got != next+"\n"+start {
		t.Fatal(got)
	}
}
