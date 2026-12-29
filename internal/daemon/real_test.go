package daemon_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/client"
	"github.com/prajpold/flow/internal/daemon/daemontest"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/tui"
)

func window(root string) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, "tui.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		return err
	}
	c := &client.Client{Home: filepath.Join(root, "home"), Build: daemontest.Build, Program: program}
	return tui.Run(context.Background(), client.NewWindow(c), os.Stdin, os.Stdout)
}

type terminal struct {
	keys io.WriteCloser
	pid  int
	gone chan struct{}
	mu   sync.Mutex
	out  []byte
}

func (w *terminal) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.out = append(w.out, data...)
	return len(data), nil
}

func (w *terminal) shows(l *daemontest.Lab, text string) {
	l.T.Helper()
	l.Until("the window shows "+text, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return bytes.Contains(w.out, []byte(text))
	})
}

func openWindow(t *testing.T, l *daemontest.Lab) *terminal {
	t.Helper()
	program, err := os.Executable()
	daemontest.Must(t, err)
	pid := filepath.Join(l.Root, "tui.pid")
	os.Remove(pid)
	cmd := exec.Command("script", "-q", "/dev/null", "/bin/sh", "-c", `stty rows 40 cols 120; exec "$0" tui`, program)
	if runtime.GOOS == "linux" {
		cmd = exec.Command("script", "-qec", `stty rows 40 cols 120; exec "`+program+`" tui`, "/dev/null")
	}
	cmd.Env = append(os.Environ(), l.Client().Env...)
	cmd.Env = append(cmd.Env, "TERM=xterm-256color")
	w := &terminal{gone: make(chan struct{})}
	cmd.Stdout = w
	w.keys, err = cmd.StdinPipe()
	daemontest.Must(t, err)
	daemontest.Must(t, cmd.Start())
	go func() {
		cmd.Wait()
		close(w.gone)
	}()
	l.Until("the window is open", func() bool {
		data, _ := os.ReadFile(pid)
		w.pid, _ = strconv.Atoi(string(data))
		h, err := l.Client().Hello(t.Context())
		return w.pid > 1 && err == nil && h.Windows > 0
	})
	t.Cleanup(func() {
		w.kill()
		if t.Failed() {
			t.Logf("the end of the window: %q", ansi.Strip(string(w.out[max(0, len(w.out)-6000):])))
		}
	})
	return w
}

func (w *terminal) kill() {
	select {
	case <-w.gone:
		return
	default:
	}
	syscall.Kill(w.pid, syscall.SIGKILL)
	w.keys.Close()
	<-w.gone
}

func (w *terminal) press(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		_, err := io.WriteString(w.keys, k)
		daemontest.Must(t, err)
		time.Sleep(500 * time.Millisecond)
	}
}

func killedInTheMiddle(t *testing.T, l *daemontest.Lab) {
	t.Helper()
	c := l.Client()
	latest, _ := watch(t, c)
	l.Until("the other window is connected", func() bool { return latest().Known })
	one := openWindow(t, l)
	start := time.Now()
	slug := l.Create(c, "Say hello", "me/api")
	t.Logf("task up to the plan: %.1f s", time.Since(start).Seconds())
	l.Until("the plan is shown", func() bool { o := latest(); return len(o.Items) == 1 && o.Items[0].Group == api.GroupBlocked })

	l.Hold("code")
	one.press(t, "l", "G", "a", "y")
	l.Reached("code")
	one.kill()
	time.Sleep(time.Second)
	if o := latest(); len(o.Items) != 1 || o.Items[0].Group != api.GroupWorking || o.Link.Down {
		t.Fatalf("the work ended with its window: %+v", o)
	}
	l.Kill()
	l.Phase(slug, api.Blocked)
	if st := l.State(slug); st.Blocked.Reason != api.Interrupted {
		t.Fatalf("%+v", st.Blocked)
	}
	l.Until("the other window is connected again", func() bool {
		o := latest()
		return !o.Link.Down && len(o.Items) == 1 && o.Items[0].Group == api.GroupBlocked
	})
	two := openWindow(t, l)
	two.shows(l, "stuck")
	two.press(t, "l")
	two.shows(l, "retry")
	two.press(t, "r")
	l.Until("the work is resumed", func() bool { return latest().Items[0].Group == api.GroupWorking })
	l.Free("code")
	l.Phase(slug, api.HumanReview)
	l.Until("the other window shows the code", func() bool { return latest().Items[0].Group == api.GroupBlocked })
	two.press(t, "q", "q")
	select {
	case <-two.gone:
	case <-time.After(5 * time.Second):
		t.Fatal("q did not close the window")
	}
	if got := l.Git(l.Remote("api"), "for-each-ref", "--format=%(refname)"); got != "refs/heads/main" {
		t.Fatal("something reached the remote before the approval:", got)
	}
}

func TestKilledWindowAndDaemon(t *testing.T) {
	t.Parallel()
	killedInTheMiddle(t, daemontest.New(t, "api"))
}

func deletedWhileWorking(t *testing.T, l *daemontest.Lab, c *client.Client) {
	t.Helper()
	kept, deleted := l.Create(c, "Keep me", "me/api"), l.Create(c, "Delete me", "me/api")
	ended := make(chan error, 1)
	l.Hold("code")
	ref := planRef(t, c, kept)
	go func() { ended <- act(l.Client(), t.Context(), api.Act{Task: kept, Action: api.ActApprove, Plan: ref}) }()
	l.Reached("code")
	l.Hold("code")
	ref = planRef(t, c, deleted)
	go act(l.Client(), t.Context(), api.Act{Task: deleted, Action: api.ActApprove, Plan: ref})
	l.Reached("code")
	st := l.State(deleted)
	start := time.Now()
	_, err := c.Run(t.Context(), api.KindDelete, deletion(l, deleted), nil)
	daemontest.Must(t, err)
	t.Logf("deleting a working task: %.1f s", time.Since(start).Seconds())
	if l.State(deleted).Exists() {
		t.Fatal("the task still exists")
	}
	left := `ls -d tasks/` + deleted + ` .flow/` + deleted + ` 2>/dev/null; git --git-dir="$(ls -d repos/*.git)" for-each-ref --format='%(refname:short)' 'refs/heads/` + st.Branch + `'; true`
	if got := l.InBox(left); got != "" {
		t.Fatalf("left in the sandbox: %q", got)
	}
	if got := l.Git(l.Store().RepoGit(st.Repos[0].ID), "log", "-1", "--format=%s", st.Branch); got != "agent work" {
		t.Fatal("the commits were lost:", got)
	}
	l.Free("code")
	daemontest.Must(t, <-ended)
	l.Phase(kept, api.HumanReview)
}

func TestKilledTaskIsDeletedNextToAnother(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	deletedWhileWorking(t, l, l.Client())
}

func TestRealDaemon(t *testing.T) {
	l := daemontest.NewReal(t, "api")
	t.Setenv("SSH_AUTH_SOCK", "/somewhere/agent")
	killedInTheMiddle(t, l)
	if env := l.BoxFile("env"); env == "" || strings.Contains(env, "SSH_AUTH_SOCK") {
		t.Fatal("the agent sees SSH_AUTH_SOCK")
	}
	c := l.Client()

	data := host.DataDir(l.Home)
	script := `ls -d '` + data + `' '` + l.Root + `' '` + os.Getenv("REAL_HOME") + `' 2>/dev/null; sudo find / -name daemon.sock -not -path '/proc/*' 2>/dev/null; grep -E ' (/Users|/private)' /proc/mounts; true`
	if got := l.InBox(script); got != "" {
		t.Fatalf("the sandbox sees the computer: %q", got)
	}
	out, _ := exec.Command("lsof", "-nP", "-a", "-p", strconv.Itoa(l.PID()), "-i").Output()
	if text := strings.TrimSpace(string(out)); l.PID() == 0 || text != "" {
		t.Fatalf("the daemon uses the network: %s", text)
	}

	killedMerge(t, l, c, "pre-receive", 1)
	l.Until("the unused sandbox stops", func() bool {
		out, err := exec.Command(l.Host.Sbx.Program, "ls").Output()
		daemontest.Must(t, err)
		for _, line := range strings.Split(string(out), "\n") {
			if f := strings.Fields(line); len(f) > 0 && f[0] == l.Sandbox {
				return strings.Contains(line, "stopped")
			}
		}
		return false
	})
	start := time.Now()
	killedMerge(t, l, c, "post-receive", 2)
	t.Logf("a merge from a stopped sandbox: %.1f s", time.Since(start).Seconds())
	deletedWhileWorking(t, l, c)
}
