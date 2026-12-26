package host

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/sandbox"
	"github.com/prajpold/flow/internal/state"
)

const realSbx = `#!/bin/bash
export HOME="$REAL_HOME"
unset XDG_CONFIG_HOME GIT_CONFIG_NOSYSTEM
[ "$2" = create ] || exec sbx "$@"
name=
for ((i = 1; i < $#; i++)); do
	next=$((i + 1))
	[ "${!i}" != --name ] || name=${!next}
done
echo "$name" >>"$LAB/created"
sbx "$@" || exit
sbx --no-input exec -i --no-progress "$name" -- sh -c '
rm -f "$HOME/.local/bin/claude" && cat >"$HOME/.local/bin/claude" && chmod 755 "$HOME/.local/bin/claude" &&
	rm -rf "$HOME/.local/share/claude" && [ "$(command -v claude)" = "$HOME/.local/bin/claude" ] && claude --version' <"$LAB/claude" >&2
`

func newRealLab(t *testing.T) *lab {
	t.Helper()
	if os.Getenv("FLOW_REAL_SBX") != "1" {
		t.Skip("set FLOW_REAL_SBX=1 to create real sandboxes")
	}
	t.Setenv("REAL_HOME", os.Getenv("HOME"))
	l := newLab(t)
	t.Setenv("LAB", l.root)
	program := filepath.Join(l.root, "sbx")
	must(t, os.WriteFile(program, []byte(realSbx), 0o700))
	must(t, os.WriteFile(filepath.Join(l.root, "claude"), []byte("#!/bin/sh\n"+fakeClaude), 0o700))
	l.Sbx, l.BoxHome = sandbox.CLI{Program: program}, nil
	t.Cleanup(func() {
		names, _ := os.ReadFile(filepath.Join(l.root, "created"))
		for _, name := range strings.Fields(string(names)) {
			if err := (sandbox.Box{CLI: l.Sbx, Name: name}).Remove(context.Background()); err != nil {
				t.Error(err)
			}
		}
	})
	return l
}

func (l *lab) inBox(c *Created, script string) string {
	l.t.Helper()
	var out bytes.Buffer
	must(l.t, sandbox.Box{CLI: l.Sbx, Name: c.New.Sandbox, Task: c.Slug}.Script(l.t.Context(), nil, &out, script))
	return strings.TrimSpace(out.String())
}

func (l *lab) timed(what string, f func() error) {
	l.t.Helper()
	start := time.Now()
	must(l.t, f())
	l.t.Logf("%s: %.1f s", what, time.Since(start).Seconds())
}

func TestRealSandbox(t *testing.T) {
	l := newRealLab(t)
	ctx := t.Context()
	l.repo("me", "api", `{"tools":{"node":"22"},"setup_cmd":"mkdir build && node --version >build/node","copy_files":["secret.env"],
		"test_cmd":"if [ -e $HOME/block ]; then touch $HOME/blocked; sleep 300; fi; grep v22 build/node && node --version | grep v22 && [ -z \"$GH_TOKEN$GITHUB_TOKEN\" ] && grep change file"}`)
	l.repo("me", "web", `{"test_cmd":"grep change file"}`)
	e, err := l.Repo(ctx, "api")
	must(t, err)
	must(t, l.SetFile(e.ID, "secret.env", strings.NewReader("A=1\n")))

	task := "Add change " + strings.Repeat("na\u00efve \u65e5\u672c\u8a9e ", 3000) + "THE-END"
	c := l.create(task, "api", "web")
	l.timed("create, setup and plan", func() error { return c.Plan(ctx, task) })
	l.timed("implement, test, review, fix", func() error { return c.Approve(ctx) })
	st, _, err := c.Status(ctx)
	must(t, err)
	if st.Phase != state.HumanReview || st.LoopCount != 2 || st.LastTests != state.Pass {
		t.Fatalf("%+v", st)
	}
	if log, _ := c.Store.Task(c.Slug).Read(state.AgentLog); strings.Contains(log, "planted settings") {
		t.Fatal("the settings planted by the agent reached the next call")
	}
	if got := l.inBox(c, `cat workspace/api/secret.env; grep -c THE-END seen/plan; tr '\0' '\n' </proc/1/environ | grep -c FLOW_ || true`); got != "A=1\n1\n0" {
		t.Fatalf("%q", got)
	}
	for _, name := range []string{"me/api", "me/web"} {
		if got := l.git(l.remote(name), "for-each-ref", "--format=%(refname)"); got != "refs/heads/main" || l.git(l.remote(name), "show", "main:file") != "start" {
			t.Fatal("something reached the remote before the approval:", got)
		}
	}
	l.timed("verify", func() error { return c.Verify(ctx) })
	l.timed("done", func() error { return c.Done(ctx, false) })
	info, err := c.MergePreview(ctx)
	must(t, err)
	l.timed("merge", func() error { _, err := c.Merge(ctx, info); return err })
	for _, name := range []string{"me/api", "me/web"} {
		if got := l.git(l.remote(name), "show", "main:file"); got != "start\nchange\nfix" {
			t.Fatalf("%s: %q", name, got)
		}
	}
	l.clean(c)
}

func (l *lab) clean(c *Created) {
	l.t.Helper()
	e, err := l.Engine(l.t.Context(), Target{Task: c.Slug, Action: state.ActClean})
	must(l.t, err)
	l.timed("clean", func() error { return e.Clean(l.t.Context()) })
	out, err := exec.Command(l.Sbx.Program, "--no-input", "ls", "--json").Output()
	if err != nil || strings.Contains(string(out), c.New.Sandbox) {
		l.t.Fatal("the sandbox is still there", err)
	}
}

func TestRealCancel(t *testing.T) {
	l := newRealLab(t)
	ctx := t.Context()
	l.repo("me", "api", `{"test_cmd":"trap '' INT; touch $HOME/blocked; sleep 300; true"}`)
	c := l.create("Cancel", "api")
	l.timed("create and plan", func() error { return c.Plan(ctx, "Cancel") })
	result := make(chan error, 1)
	go func() { result <- c.Approve(ctx) }()
	for i := 0; l.inBox(c, `[ ! -e blocked ] || echo yes`) != "yes"; i++ {
		if i == 60 {
			t.Fatal("the tests did not start")
		}
		time.Sleep(500 * time.Millisecond)
	}
	start := time.Now()
	must(t, c.Engine.Cancel())
	if err := <-result; !errors.Is(err, context.Canceled) && engine.ExitCode(err) != 130 {
		t.Fatal(err)
	}
	t.Logf("cancel: %.1f s", time.Since(start).Seconds())
	if left := l.inBox(c, `ps -eo args | grep '[s]leep 300' || true`); left != "" {
		t.Fatal("still running:", left)
	}
	must(t, c.Reset(ctx, true))
	l.clean(c)
}
