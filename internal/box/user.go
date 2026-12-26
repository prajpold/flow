package box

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
	MaxAgents = 32
	basePath  = "/usr/local/bin:/usr/bin:/bin"
	imageFile = "/etc/flow-image"
	refused   = 97

	interruptWait = 10 * time.Second
	killWait      = 30 * time.Second
	pipeWait      = 3 * time.Second
)

type User struct {
	Name string
	ID   int
	Dir  string
	Env  []string
}

func Agent(n int) (User, error) {
	if n < 1 || n > MaxAgents {
		return User{}, fmt.Errorf("bad agent number %d", n)
	}
	return User{Name: fmt.Sprintf("agent-%02d", n), ID: 2000 + n, Dir: fmt.Sprintf("/tasks/%02d", n)}, nil
}

func Installer() User { return User{Name: "flow-tools", ID: 1500, Dir: "/opt/flow-tools"} }

func (u User) With(env ...string) User {
	u.Env = append(append([]string{}, u.Env...), env...)
	return u
}

const prelude = `umask 077
{ echo 500 >/proc/self/oom_score_adj; } 2>/dev/null
fail() { printf 'flow: %s\n' "$1" >&2; exit 97; }
cd "$HOME" || fail "cannot enter $HOME"
`

func (u User) argv(script string, args ...string) []string {
	argv := []string{
		"-n", "-H", "-u", u.Name, "--", "/usr/bin/setpriv", "--no-new-privs", "--", "/usr/bin/env", "-i",
		"HOME=" + u.Dir, "USER=" + u.Name, "LOGNAME=" + u.Name, "SHELL=/bin/bash", "LANG=C.UTF-8",
		"PATH=" + basePath, "TMPDIR=" + u.Dir + "/tmp",
	}
	argv = append(argv, u.Env...)
	return append(append(argv, "/bin/sh", "-c", prelude+script, "flow"), args...)
}

func (u User) command(script string, args ...string) (*exec.Cmd, error) {
	if _, err := os.Stat(imageFile); err != nil {
		return nil, fmt.Errorf("%w: flow runs only inside its own container", engine.ErrContainer)
	}
	cmd := exec.Command("/usr/bin/sudo", u.argv(script, args...)...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=" + basePath, "LANG=C.UTF-8"}
	cmd.WaitDelay = pipeWait
	return cmd, nil
}

func (u User) run(ctx context.Context, stop func(done <-chan struct{}), in io.Reader, out, errOut io.Writer, script string, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd, err := u.command(script, args...)
	if err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	if err := cmd.Start(); err != nil {
		return err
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
		return ctx.Err()
	case <-time.After(killWait):
		return errors.Join(ctx.Err(), fmt.Errorf("%w: a process of %s did not end", engine.ErrContainer, u.Name))
	}
}

func (u User) Script(ctx context.Context, in io.Reader, out io.Writer, script string, args ...string) error {
	stop := func(<-chan struct{}) { _ = u.KillAll(context.WithoutCancel(ctx)) }
	return u.script(ctx, stop, in, out, script, args...)
}

func (u User) script(ctx context.Context, stop func(<-chan struct{}), in io.Reader, out io.Writer, script string, args ...string) error {
	errOut := &tail{max: 8 << 10}
	err := u.run(ctx, stop, in, out, errOut, script, args...)
	if err == nil || ctx.Err() != nil {
		return err
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == refused {
		if _, text, ok := strings.Cut(errOut.String(), "flow: "); ok {
			return errors.New(strings.TrimSpace(text))
		}
	}
	return fmt.Errorf("%w: %w: %s", engine.ErrContainer, err, errOut)
}

const killAll = `
[ "$(id -u)" = "$1" ] && [ "$1" -ge 1500 ] || fail "refusing to end processes of another user"
tries=0
while :; do
	kill -9 -1 2>/dev/null
	left=
	for s in /proc/[0-9]*/status; do
		pid= state= uid=
		while read -r key value rest; do
			case $key in
			State:) state=$value ;;
			Pid:) pid=$value ;;
			Uid:) uid=$value; break ;;
			esac
		done 2>/dev/null <"$s"
		[ "$uid" != "$1" ] || [ "$pid" = $$ ] || [ "$state" = Z ] || left="$left $pid"
	done 2>/dev/null
	[ -n "$left" ] || break
	tries=$((tries + 1))
	[ $tries -lt 100 ] || fail "processes of $USER did not end:$left"
	sleep 0.1
done
`

func (u User) KillAll(ctx context.Context) error {
	return u.last(ctx, io.Discard, killAll, strconv.Itoa(u.ID))
}

func (u User) last(ctx context.Context, out io.Writer, script string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), killWait)
	defer cancel()
	return u.script(ctx, func(<-chan struct{}) {}, nil, out, script, args...)
}

const runScript = `
ulimit -p 1500
mkdir -p run tmp
f=run/$1; shift
exec setsid -w sh -c '
f=$1 script=$2; shift 2
trap : INT TERM HUP
echo $$ >"$f.pid"
[ ! -e "$f.cancel" ] || exit 130
sh -c "$script" flow "$@"
c=$?
echo $c >"$HOME/$f.exit"
exit $c' flow "$f" "$@"
`

const finishScript = killAll + `
f=run/$2
[ ! -f "$f.exit" ] || head -c 16 "$f.exit"
rm -f "$f.exit" "$f.pid" "$f.cancel"
`

const signalScript = `
mkdir -p run
f=run/$1
[ -e "$f.pid" ] || : >"$f.cancel"
p=$(head -c 16 "$f.pid" 2>/dev/null)
case $p in ''|0|1|*[!0-9]*) exit 0;; esac
kill -s "$2" -- "-$p" 2>/dev/null || true
`

func (u User) Exec(ctx context.Context, runID, script string, args []string, in io.Reader, out, errOut io.Writer) (int, error) {
	if err := validRunID(runID); err != nil {
		return 0, err
	}
	runErr := u.run(ctx, func(done <-chan struct{}) {
		for _, sig := range []string{"INT", "TERM"} {
			_ = u.last(ctx, io.Discard, signalScript, runID, sig)
			select {
			case <-done:
				return
			case <-time.After(interruptWait):
			}
		}
		_ = u.KillAll(ctx)
	}, in, out, errOut, runScript, append([]string{runID, script}, args...)...)
	var text bytes.Buffer
	err := u.last(ctx, &text, finishScript, strconv.Itoa(u.ID), runID)
	if ctx.Err() != nil {
		return 0, errors.Join(ctx.Err(), err)
	}
	if err != nil {
		return 0, fmt.Errorf("%w: %w", engine.ErrContainer, err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(text.String()))
	if err != nil || code < 0 || code > 255 {
		return 0, fmt.Errorf("%w: unknown how the command ended: %v", engine.ErrContainer, runErr)
	}
	return code, nil
}

func (u User) RunTests(ctx context.Context, runID, dir, cmd string, out io.Writer) (int, error) {
	errOut := &tail{max: 2 << 10}
	code, err := u.Exec(ctx, runID, `cd "$2" && exec sh -c "$1" </dev/null 2>&1`, []string{cmd, dir}, nil, out, errOut)
	if errors.Is(err, engine.ErrContainer) && errOut.String() != "" {
		err = fmt.Errorf("%w: %s", err, errOut)
	}
	return code, err
}

func (u User) Shell(ctx context.Context, dir string, in, out, errOut *os.File) error {
	cmd, err := u.command(`ulimit -p 1500; mkdir -p tmp; cd "$1" || fail "cannot enter $1"; exec bash`, dir)
	if err != nil {
		return err
	}
	cmd.Env = append(cmd.Env, "TERM="+os.Getenv("TERM"))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() != refused {
		err = nil
	}
	return errors.Join(err, u.KillAll(ctx))
}

func validRunID(id string) error {
	if id == "" || strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
		return fmt.Errorf("bad run identifier %q", id)
	}
	return nil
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
