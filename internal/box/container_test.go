package box

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func inContainer(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(imageFile); err != nil || os.Getenv("FLOW_REFUSED") != "" {
		t.Skip("needs the flow container")
	}
}

func agent(t *testing.T, n int) User {
	t.Helper()
	inContainer(t)
	u, err := Agent(n)
	must(t, err)
	must(t, u.Clean(t.Context()))
	must(t, u.Prepare(t.Context()))
	t.Cleanup(func() { must(t, u.Clean(context.Background())) })
	return u
}

func (u User) output(t *testing.T, script string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := u.Script(t.Context(), nil, &out, script, args...); err != nil {
		t.Fatalf("%s: %v", script, err)
	}
	return strings.TrimSpace(out.String())
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out waiting for", what)
}

func TestCheckRefused(t *testing.T) {
	want := os.Getenv("FLOW_REFUSED")
	if want == "" {
		t.Skip("set FLOW_REFUSED")
	}
	u, err := Agent(1)
	must(t, err)
	if err := Check(t.Context(), u); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestCheckPasses(t *testing.T) {
	inContainer(t)
	for _, n := range []int{1, 32} {
		u, err := Agent(n)
		must(t, err)
		for _, r := range Checks(t.Context(), u) {
			if r.Err != nil {
				t.Errorf("%s: %v", r.Name, r.Err)
			}
		}
	}
}

func TestIsolation(t *testing.T) {
	a, b := agent(t, 31), agent(t, 32)
	must(t, os.WriteFile("/home/flow/secret-test", []byte("x"), 0o666))
	defer os.Remove("/home/flow/secret-test")
	b.output(t, `echo x >open; chmod 0777 open; chmod 0777 . 2>/dev/null || true; echo x >/tmp/of-b`)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		defer close(done)
		b.With("MARK=hidden").Exec(ctx, "RUNB", "touch started; sleep 100", nil, nil, &bytes.Buffer{}, &bytes.Buffer{})
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "the other task", func() bool { return b.output(t, "ls") != "open\nrun\ntmp" })
	pid := b.output(t, "cat run/RUNB.pid")
	for name, script := range map[string]string{
		"read flow files":        `cat /home/flow/secret-test`,
		"list flow state":        `ls /var/lib/flow`,
		"write flow files":       `touch /home/flow/x`,
		"read other task":        `cat /tasks/32/open`,
		"read other tmp file":    `cat /tmp/of-b`,
		"other task environment": `cat /proc/` + pid + `/environ`,
		"end other task":         `kill -9 ` + pid,
		"end flow":               fmt.Sprintf(`kill -9 %d`, os.Getpid()),
		"flow environment":       fmt.Sprintf(`cat /proc/%d/environ`, os.Getpid()),
		"sudo":                   `sudo -n -u flow true || sudo -n true || sudo -n -u agent-32 true`,
		"change own directory":   `chmod 0777 /tasks/31`,
		"change programs":        `touch /usr/local/bin/x || echo >>/usr/local/bin/flow || touch /opt/flow-tools/x`,
		"mount":                  `mount -t tmpfs x tmp || unshare -rm mount -t tmpfs x tmp`,
		"tmux of flow":           `ls /home/flow/.tmux`,
	} {
		if err := a.Script(t.Context(), nil, &bytes.Buffer{}, script); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
	if caps := a.output(t, `grep -E '^(CapEff|NoNewPrivs)' /proc/self/status | tr -d '\t\n'`); caps != "CapEff:0000000000000000NoNewPrivs:1" {
		t.Error(caps)
	}
}

func TestExec(t *testing.T) {
	u := agent(t, 31)
	var out, errOut bytes.Buffer
	code, err := u.Exec(t.Context(), "RUN1", `read -r a; echo "$a|$1|$2|$PWD|$TMPDIR" >&2; cat; exit 5`, []string{"x y", "$(z)'"},
		strings.NewReader("line\nrest\x00\xff"), &out, &errOut)
	if code != 5 || err != nil || out.String() != "rest\x00\xff" || errOut.String() != "line|x y|$(z)'|/tasks/31|/tasks/31/tmp\n" {
		t.Fatalf("%d, %v, %q, %q", code, err, &out, &errOut)
	}
	for cmd, want := range map[string]int{"echo 'a b'; echo c >&2": 0, "exit 3": 3, "no-such-command": 127, "exit 97": 97, "kill -9 $$": 137} {
		out.Reset()
		code, err := u.RunTests(t.Context(), "RUN1", ".", cmd, &out)
		if err != nil || code != want {
			t.Fatalf("%s: %d, %v", cmd, code, err)
		}
		if want == 0 && out.String() != "a b\nc\n" {
			t.Fatalf("output: %q", &out)
		}
	}
	if _, err := u.RunTests(t.Context(), "RUN1", ".", "kill -9 -1", &out); !errors.Is(err, engine.ErrContainer) {
		t.Fatal("a command without an exit code:", err)
	}
	if _, err := u.RunTests(t.Context(), "../x", ".", "true", &out); err == nil {
		t.Fatal("bad identifier")
	}
	if left := u.output(t, "ls run"); left != "" {
		t.Fatal(left)
	}
}

func TestSecretOnlyOnStdin(t *testing.T) {
	u := agent(t, 31)
	var out bytes.Buffer
	code, err := u.Exec(t.Context(), "RUN1", `read -r KEY; export KEY; cat /proc/[0-9]*/cmdline | tr "\0" " "`, nil, strings.NewReader("s3cr3t\n"), &out, &bytes.Buffer{})
	if code > 1 || err != nil || strings.Contains(out.String(), "s3cr3t") || !strings.Contains(out.String(), "agent-31") {
		t.Fatal(code, err, out.String())
	}
}

func TestNothingSurvives(t *testing.T) {
	a, b := agent(t, 31), agent(t, 32)
	alive := func(u User) string {
		t.Helper()
		out, _ := exec.Command("ps", "-o", "args=", "-u", u.Name).Output()
		var list []string
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "sleep") {
				list = append(list, line)
			}
		}
		return strings.Join(list, ",")
	}
	ctx, stop := context.WithCancel(t.Context())
	other := make(chan struct{})
	go func() {
		defer close(other)
		b.Exec(ctx, "RUNB", "sleep 1001", nil, nil, &bytes.Buffer{}, &bytes.Buffer{})
	}()
	defer func() { stop(); <-other }()
	waitFor(t, "the other task", func() bool { return alive(b) != "" })

	if code, err := a.RunTests(t.Context(), "RUN1", ".", "setsid sleep 1002 & sleep 1003 & true", &bytes.Buffer{}); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	if left := alive(a); left != "" {
		t.Fatal("after a normal end:", left)
	}

	for name, script := range map[string]string{
		"obedient": "setsid sleep 1004 & sleep 1005",
		"stubborn": "trap '' INT TERM; setsid sleep 1004 & while :; do sleep 1005; done",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				_, err := a.RunTests(ctx, "RUN2", ".", script, &bytes.Buffer{})
				done <- err
			}()
			waitFor(t, "the command", func() bool { return strings.Contains(alive(a), "1005") })
			start := time.Now()
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) || errors.Is(err, engine.ErrContainer) {
				t.Fatal(err)
			}
			if took := time.Since(start); name == "obedient" && took > 5*time.Second || name == "stubborn" && took < 2*interruptWait {
				t.Errorf("ended after %s", took)
			}
			if left := alive(a); left != "" {
				t.Fatal(left)
			}
		})
	}
	if alive(b) == "" {
		t.Fatal("the other task was ended")
	}
}

func TestCancelBlocksLateStart(t *testing.T) {
	u := agent(t, 31)
	must(t, u.last(t.Context(), &bytes.Buffer{}, signalScript, "RUN1", "INT"))
	code, err := u.RunTests(t.Context(), "RUN1", ".", "touch started", &bytes.Buffer{})
	if err == nil || u.output(t, "ls -d started || true") != "" {
		t.Fatal(code, err)
	}
}

func TestProcessLimit(t *testing.T) {
	u := agent(t, 31)
	var out bytes.Buffer
	if _, err := u.RunTests(t.Context(), "RUN1", ".", "ulimit -p; cat /proc/self/oom_score_adj", &out); err != nil || out.String() != "1500\n500\n" {
		t.Fatal(err, out.String())
	}
}

func TestResetClaudeAndClean(t *testing.T) {
	u := agent(t, 31)
	u.output(t, `mkdir -p .claude/hooks project .config/git; chmod 0500 .claude/hooks; touch .claude.json CLAUDE.md .mcp.json .gitconfig .config/git/config project/keep; ln -s project link`)
	must(t, u.ResetClaude(t.Context()))
	if got := u.output(t, `find . -mindepth 1 | LC_ALL=C sort | tr '\n' ' '`); got != "./.claude ./.config ./project ./project/keep ./run ./tmp" {
		t.Fatal(got)
	}
	if err := u.Prepare(t.Context()); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatal(err)
	}
	u.output(t, `mkdir -p /tmp/a/b; touch /tmp/a/b/c /dev/shm/x; chmod 0 /tmp/a/b project; setsid sleep 1006 >/dev/null 2>&1 &`)
	must(t, u.Clean(t.Context()))
	if got := u.output(t, `ls -A; find /tmp /dev/shm -user "$(id -u)" 2>/dev/null || true`); got != "" {
		t.Fatal(got)
	}
	must(t, u.Prepare(t.Context()))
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

func clone(t *testing.T) (c Clone, bare, start string) {
	t.Helper()
	u := agent(t, 31)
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
	c = Clone{User: u, Dir: u.Dir + "/project", Git: source{gitx.Repo{Root: bare, GitDir: bare, Common: bare}}, Tmp: filepath.Join(dir, "tmp")}
	must(t, c.Create(t.Context(), branch, start, "main"))
	return c, bare, start
}

func TestCloneAndImport(t *testing.T) {
	c, bare, start := clone(t)
	ctx := t.Context()
	in := func(script string) string { t.Helper(); return c.User.output(t, "cd project && "+script) }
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
	in(`mkdir -p .git/hooks && printf '#!/bin/sh\ntouch /tasks/31/hook\nexit 1\n' >.git/hooks/pre-commit && chmod +x .git/hooks/pre-commit`)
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
	if out := c.User.output(t, "ls hook 2>/dev/null || true"); out != "" {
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
	if _, err := c.Import(ctx, branch, head); err == nil || errors.Is(err, engine.ErrContainer) {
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
	if got := c.User.output(t, "cd project && git rev-parse origin/main HEAD"); got != next+"\n"+start {
		t.Fatal(got)
	}
}
