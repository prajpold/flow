package host

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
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
	l.Sandbox = "flow-trial-" + strconv.Itoa(os.Getpid())
	t.Cleanup(func() {
		if created, _ := os.ReadFile(filepath.Join(l.root, "created")); len(created) == 0 {
			return
		}
		if err := l.box("", 0).Delete(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return l
}

func (l *lab) inBox(c *Created, script string) string {
	l.t.Helper()
	var out bytes.Buffer
	must(l.t, l.box(c.Slug, 0).Script(l.t.Context(), nil, &out, script))
	return strings.TrimSpace(out.String())
}

func (l *lab) timed(what string, f func() error) {
	l.t.Helper()
	start := time.Now()
	must(l.t, f())
	l.t.Logf("%s: %.1f s", what, time.Since(start).Seconds())
}

func (l *lab) phase(c *Created, want state.Phase) {
	l.t.Helper()
	if st, _, err := c.Status(l.t.Context()); err != nil || st.Phase != want {
		l.t.Fatalf("%+v %v", st, err)
	}
}

func TestRealSandbox(t *testing.T) {
	l := newRealLab(t)
	ctx := t.Context()
	l.repo("me", "api", `{"tools":{"node":"22"},"setup_cmd":"mkdir build && node --version >build/node","copy_files":["secret.env"],
		"test_cmd":"touch $HOME/tests-$FLOW_TASK; if [ -e $HOME/block-$FLOW_TASK ]; then (setsid sleep 301 &); trap '' INT; sleep 300; fi; grep v22 build/node && node --version | grep v22 && [ -z \"$GH_TOKEN$GITHUB_TOKEN\" ] && grep change file"}`)
	e, err := l.Repo(ctx, "api")
	must(t, err)
	must(t, l.SetFile(e.ID, "secret.env", strings.NewReader("A=1\n")))

	task := "Add change " + strings.Repeat("na\u00efve \u65e5\u672c\u8a9e ", 3000) + "THE-END"
	a, b := l.create(task, "api"), l.create("Other", "api")
	l.timed("sandbox, setup and plan of the first task", func() error { return a.Plan(ctx, task) })
	l.timed("setup and plan of the second task", func() error { return b.Plan(ctx, "Other") })
	for _, c := range l.box("", 0).Checks(ctx) {
		if c.Err != nil {
			t.Error(c.Name, c.Err)
		}
	}
	if got := l.inBox(a, `cat "tasks/$FLOW_TASK/api/secret.env"; grep -c THE-END "seen/$FLOW_TASK/plan"; tr '\0' '\n' </proc/1/environ | grep -c FLOW_ || true
awk '/MemTotal/ {print ($2 > 7000000 && $2 < 8500000)}' /proc/meminfo; ls .flow/mise/data/installs/node | wc -l`); !strings.HasPrefix(got, "A=1\n1\n0\n1\n") {
		t.Fatalf("%q", got)
	}

	l.inBox(a, `touch "block-$FLOW_TASK"`)
	errA, errB := make(chan error, 1), make(chan error, 1)
	start := time.Now()
	go func() { errA <- a.Approve(ctx) }()
	go func() { errB <- b.Approve(ctx) }()
	for i := 0; l.inBox(a, `[ ! -e "tests-$FLOW_TASK" ] || echo yes`) != "yes"; i++ {
		if i == 120 {
			t.Fatal("the tests did not start")
		}
		time.Sleep(500 * time.Millisecond)
	}
	if got := l.inBox(a, `cg=$(find /sys/fs/cgroup -type d -name "*$FLOW_TASK*" | head -1); awk '{print ($1 > 5000000000 && $1 < 6800000000)}' "$cg/memory.max"`); got != "1" {
		t.Errorf("the memory limit of the task: %q", got)
	}
	stopped := time.Now()
	must(t, a.Engine.Cancel())
	if err := <-errA; engine.ExitCode(err) != 130 {
		t.Fatal(err)
	}
	t.Logf("cancel: %.1f s", time.Since(stopped).Seconds())
	must(t, <-errB)
	t.Logf("two tasks at once: %.1f s", time.Since(start).Seconds())
	l.phase(b, state.HumanReview)
	if left := l.inBox(a, `ps -eo args | grep '[s]leep 30[01]' || true`); left != "" {
		t.Fatal("still running:", left)
	}

	hungry, other := l.box(a.Slug, 0), l.box(b.Slug, 0)
	calm := make(chan int, 1)
	go func() {
		code, _ := other.RunCommand(ctx, "CALM", ".", "sleep 20", io.Discard)
		calm <- code
	}()
	code, err := hungry.RunCommand(ctx, "HUNGRY", ".", "tail /dev/zero", io.Discard)
	if err != nil || code == 0 {
		t.Fatal("a command took all the memory:", code, err)
	}
	if code := <-calm; code != 0 {
		t.Fatal("the other task lost its command:", code)
	}

	l.timed("reset of the sandbox with two tasks", func() error { return l.ResetSandbox(ctx, true, os.Stderr) })
	l.timed("tests and review of the first task", func() error { return a.Resume(ctx, "") })
	l.phase(a, state.HumanReview)
	if log, _ := a.Store.Task(a.Slug).Read(state.AgentLog); strings.Contains(log, "planted settings") {
		t.Fatal("the settings planted by the agent reached the next call")
	}
	if got := l.git(l.remote("me/api"), "for-each-ref", "--format=%(refname)"); got != "refs/heads/main" || l.git(l.remote("me/api"), "show", "main:file") != "start" {
		t.Fatal("something reached the remote before the approval:", got)
	}
	l.timed("verify after reset", func() error { return b.Verify(ctx) })
	must(t, b.Done(ctx, false))
	info, err := b.MergePreview(ctx)
	must(t, err)
	l.timed("merge", func() error { _, err := b.Merge(ctx, info); return err })
	if got := l.git(l.remote("me/api"), "show", "main:file"); got != "start\nchange\nfix" {
		t.Fatalf("%q", got)
	}
	l.timed("clean", func() error { return b.Clean(ctx) })
	if got := l.inBox(a, `ls tasks | grep -v login; git -C "tasks/$FLOW_TASK/api" for-each-ref --format='%(refname:short)' refs/heads`); got != a.Slug+"\n"+a.New.Branch {
		t.Fatalf("after clean: %q", got)
	}
}
