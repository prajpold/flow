package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/engine"
)

const (
	Home   = "/home/agent"
	Prefix = "flow-"

	refused       = 97
	maxName       = 63
	interruptWait = 10 * time.Second
	endWait       = 30 * time.Second
)

type Box struct {
	CLI  CLI
	Name string
	Task string
	Home string
	Env  []string
}

func Name(slug string) string {
	clean := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' {
			return r
		}
		return '-'
	}, slug)
	hash := ""
	if i := strings.LastIndexByte(clean, '-'); i >= 0 {
		clean, hash = clean[:i], clean[i:]
	}
	if room := maxName - len(Prefix) - len(hash); len(clean) > room {
		clean = clean[:max(room, 0)]
	}
	var parts []string
	for _, part := range strings.Split(clean, ".") {
		if part = strings.Trim(part, "-"); part != "" {
			parts = append(parts, part)
		}
	}
	return Prefix + strings.TrimPrefix(strings.Join(parts, ".")+hash, "-")
}

func (b Box) home() string {
	if b.Home == "" {
		return Home
	}
	return b.Home
}

func (b Box) Dir(repo string) string { return b.home() + "/workspace/" + repo }

func (b Box) With(env ...string) Box {
	b.Env = append(append([]string{}, b.Env...), env...)
	return b
}

type Limits struct {
	Memory  string
	CPUs    int
	Timeout time.Duration
}

func (b Box) Create(ctx context.Context, l Limits, hosts []string, log io.Writer) error {
	if _, found, err := b.CLI.find(ctx, b.Name); err != nil {
		return err
	} else if found {
		return fmt.Errorf("%w: sandbox %s already exists", engine.ErrContainer, b.Name)
	}
	err := b.CLI.create(ctx, l.Timeout, log, b.Name, l.Memory, l.CPUs)
	if err == nil {
		err = b.CLI.allow(ctx, b.Name, hosts)
	}
	if err == nil {
		err = b.Script(ctx, nil, io.Discard, `mkdir -p workspace .flow/run`)
	}
	if err != nil {
		return errors.Join(err, b.Remove(ctx))
	}
	return nil
}

func (b Box) Allow(ctx context.Context, hosts []string) error { return b.CLI.allow(ctx, b.Name, hosts) }

func (b Box) Exists(ctx context.Context) (bool, error) {
	_, found, err := b.CLI.find(ctx, b.Name)
	return found, err
}

func (b Box) Stop(ctx context.Context) error {
	return b.CLI.stop(context.WithoutCancel(ctx), b.Name)
}

func (b Box) Remove(ctx context.Context) error {
	return b.CLI.remove(context.WithoutCancel(ctx), b.Name)
}

const prelude = `umask 022
fail() { printf 'flow: %s\n' "$1" >&2; exit 97; }
cd "$HOME" || fail "cannot enter $HOME"
`

func (b Box) argv(program ...string) []string {
	if len(b.Env) == 0 {
		return program
	}
	return append(append([]string{"/usr/bin/env"}, b.Env...), program...)
}

func (b Box) run(ctx context.Context, stop func(done <-chan struct{}), in io.Reader, out, errOut io.Writer, script string, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	argv := b.argv(append([]string{"/bin/sh", "-c", prelude + script, "flow"}, args...)...)
	cmd := b.CLI.exec(context.WithoutCancel(ctx), b.Name, b.home(), b.Task, false, argv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: %w", engine.ErrContainer, err)
	}
	var result error
	done := make(chan struct{})
	go func() {
		defer close(done)
		result = cmd.Wait()
	}()
	select {
	case <-done:
		return result
	case <-ctx.Done():
	}
	stop(done)
	select {
	case <-done:
	case <-time.After(pipeWait):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	return ctx.Err()
}

func (b Box) Script(ctx context.Context, in io.Reader, out io.Writer, script string, args ...string) error {
	errOut := &tail{max: 8 << 10}
	err := b.run(ctx, func(<-chan struct{}) {}, in, out, errOut, script, args...)
	if err == nil || ctx.Err() != nil {
		return err
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == refused {
		if _, text, ok := strings.Cut(errOut.String(), "flow: "); ok {
			return errors.New(text)
		}
	}
	return fmt.Errorf("%w: %w: %s", engine.ErrContainer, err, errOut)
}

func (b Box) last(ctx context.Context, out io.Writer, script string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endWait)
	defer cancel()
	return b.Script(ctx, nil, out, script, args...)
}

const runScript = `
mkdir -p .flow/run
f=$HOME/.flow/run/$1; shift
exec setsid -w /bin/sh -c '
f=$1 script=$2; shift 2
trap : INT TERM HUP
echo $$ >"$f.pid"
[ ! -e "$f.cancel" ] || exit 130
/bin/sh -c "$script" flow "$@"
c=$?
echo $c >"$f.exit"
trap "" TERM
kill -s TERM -- "-$$" 2>/dev/null
sleep 0.2
kill -s KILL -- "-$$"' flow "$f" "$@"
`

const finishScript = `
f=.flow/run/$1
[ ! -f "$f.exit" ] || head -c 16 "$f.exit"
rm -f "$f.exit" "$f.pid" "$f.cancel"
`

const signalScript = `
mkdir -p .flow/run
f=.flow/run/$1
[ -e "$f.pid" ] || : >"$f.cancel"
p=$(head -c 16 "$f.pid" 2>/dev/null)
case $p in ''|0|1|*[!0-9]*) exit 0;; esac
kill -s "$2" -- "-$p" 2>/dev/null || true
`

func (b Box) Exec(ctx context.Context, runID, script string, args []string, in io.Reader, out, errOut io.Writer) (int, error) {
	if runID == "" || strings.Trim(runID, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
		return 0, fmt.Errorf("bad run identifier %q", runID)
	}
	var stopErr error
	stopped := false
	runErr := b.run(ctx, func(done <-chan struct{}) {
		for _, sig := range []string{"INT", "TERM"} {
			_ = b.last(ctx, io.Discard, signalScript, runID, sig)
			select {
			case <-done:
				return
			case <-time.After(interruptWait):
			}
		}
		stopped, stopErr = true, b.Stop(ctx)
	}, in, out, errOut, runScript, append([]string{runID, script}, args...)...)
	if ctx.Err() != nil {
		if !stopped {
			_ = b.last(ctx, io.Discard, finishScript, runID)
		}
		return 0, errors.Join(ctx.Err(), stopErr)
	}
	var text bytes.Buffer
	if err := b.last(ctx, &text, finishScript, runID); err != nil {
		return 0, fmt.Errorf("%w: %w", engine.ErrContainer, err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(text.String()))
	if err != nil || code < 0 || code > 255 {
		return 0, fmt.Errorf("%w: unknown how the command ended: %v", engine.ErrContainer, runErr)
	}
	return code, nil
}

func (b Box) RunCommand(ctx context.Context, runID, dir, cmd string, out io.Writer) (int, error) {
	errOut := &tail{max: 2 << 10}
	code, err := b.Exec(ctx, runID, `cd "$2" && exec /bin/sh -c "$1" </dev/null 2>&1`, []string{cmd, dir}, nil, out, errOut)
	if errors.Is(err, engine.ErrContainer) && errOut.String() != "" {
		err = fmt.Errorf("%w: %s", err, errOut)
	}
	return code, err
}

func (b Box) Shell(ctx context.Context, dir string, ports []int, in, out, errOut *os.File) (err error) {
	if len(ports) > 0 {
		release, err := b.hold(ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	for _, port := range ports {
		address, err := b.CLI.publish(ctx, b.Name, port)
		defer b.CLI.unpublish(context.WithoutCancel(ctx), b.Name, port)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Port %d of the sandbox: http://%s\n", port, address)
	}
	return b.Terminal(ctx, dir, in, out, errOut, "bash")
}

func (b Box) Terminal(ctx context.Context, dir string, in, out, errOut *os.File, program ...string) error {
	cmd := b.CLI.exec(ctx, b.Name, dir, b.Task, true, b.argv(program...))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() != 125 && exit.ExitCode() != 127 {
		return nil
	}
	return err
}

func (b Box) hold(ctx context.Context) (release func(), err error) {
	cmd := b.CLI.exec(ctx, b.Name, b.home(), b.Task, false, []string{"cat"})
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrContainer, err)
	}
	return func() { in.Close(); _ = cmd.Wait() }, nil
}

type tail struct {
	max  int
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if extra := len(t.data) - t.max; extra > 0 {
		t.data = append(t.data[:0], t.data[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(strings.ToValidUTF8(string(t.data), "")) }

type capped struct {
	w    io.Writer
	left int64
}

func (l *capped) Write(p []byte) (int, error) {
	if l.left -= int64(len(p)); l.left < 0 {
		return 0, errors.New("the sandbox sent too much data")
	}
	return l.w.Write(p)
}
