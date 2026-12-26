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
	Home = "/home/agent"

	refused       = 97
	interruptWait = 10 * time.Second
	endWait       = time.Minute
)

type Box struct {
	CLI  CLI
	Name string
	Task string
	Port int
	Home string
	Env  []string
}

func (b Box) HomeDir() string {
	if b.Home == "" {
		return Home
	}
	return b.Home
}

func (b Box) Dir(repo string) string { return b.HomeDir() + "/tasks/" + b.Task + "/" + repo }

func (b Box) Repo(id string) string { return b.HomeDir() + "/repos/" + id + ".git" }

func (b Box) vars() []string {
	if b.Task == "" {
		return nil
	}
	dir := b.HomeDir() + "/.flow/" + b.Task
	vars := []string{
		"FLOW_TASK=" + b.Task, "COMPOSE_PROJECT_NAME=flow-" + b.Task[strings.LastIndexByte(b.Task, '-')+1:],
		"TMPDIR=" + dir + "/tmp", "CLAUDE_CONFIG_DIR=" + dir + "/claude", "GRADLE_OPTS=-Dorg.gradle.daemon=false",
	}
	if b.Port > 0 {
		vars = append(vars, "FLOW_PORT="+strconv.Itoa(b.Port))
	}
	return vars
}

func (b Box) With(env ...string) Box {
	b.Env = append(append([]string{}, b.Env...), env...)
	return b
}

type Limits struct {
	Memory     string
	CPUs       int
	Disk       string
	DockerDisk string
	Timeout    time.Duration
}

func (b Box) Create(ctx context.Context, l Limits, log io.Writer) error {
	if found, err := b.Exists(ctx); err != nil {
		return err
	} else if found {
		return fmt.Errorf("%w: sandbox %s already exists", engine.ErrSandbox, b.Name)
	}
	err := b.CLI.create(ctx, log, b.Name, l)
	if err == nil {
		err = b.Script(ctx, nil, io.Discard, `mkdir -p repos tasks .flow`)
	}
	if err != nil {
		return errors.Join(err, b.Delete(ctx))
	}
	return nil
}

func (b Box) Allow(ctx context.Context, hosts []string) error { return b.CLI.allow(ctx, b.Name, hosts) }

func (b Box) Disallow(ctx context.Context, host string) error {
	return b.CLI.disallow(ctx, b.Name, host)
}

func (b Box) Free(ctx context.Context) (uint64, error) {
	var out bytes.Buffer
	if err := b.Script(ctx, nil, &capped{w: &out, left: 4 << 10}, `df -Pk "$HOME"`); err != nil {
		return 0, err
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 6 {
		return 0, fmt.Errorf("%w: unexpected answer of df", engine.ErrSandbox)
	}
	kilobytes, err := strconv.ParseUint(fields[3], 10, 50)
	return kilobytes << 10, err
}

func (b Box) Exists(ctx context.Context) (bool, error) {
	_, found, err := b.CLI.find(ctx, b.Name)
	return found, err
}

func (b Box) Stop(ctx context.Context) error {
	return b.CLI.stop(context.WithoutCancel(ctx), b.Name)
}

func (b Box) Delete(ctx context.Context) error {
	return b.CLI.remove(context.WithoutCancel(ctx), b.Name)
}

const prelude = `umask 022
fail() { printf 'flow: %s\n' "$1" >&2; exit 97; }
if [ -n "$FLOW_TASK" ]; then
	t=$HOME/.flow/$FLOW_TASK
	mkdir -p "$t/run" "$t/tmp" || fail "cannot create the directories of the task"
fi
`

const enterHome = `cd "$HOME" || fail "cannot enter $HOME"
`

const group = `sudo -n /bin/sh -c '
g=/sys/fs/cgroup/flow-$2
case $1 in
join)
	mkdir -p "$g" || exit 1
	[ -e "$g/memory.max" ] || echo +memory >/sys/fs/cgroup/cgroup.subtree_control
	m=$(sed -n "s/^MemTotal: *\([0-9]*\) kB$/\1/p" /proc/meminfo)
	echo "$((m / 4 * 3))K" >"$g/memory.max" && echo "$3" >"$g/cgroup.procs" ;;
end)
	for try in 1 2 3; do
		[ -d "$g" ] || exit 0
		echo 1 >"$g/cgroup.kill"
		for i in 1 2 3 4 5 6 7 8 9 10; do
			if grep -qx "populated 0" "$g/cgroup.events"; then
				find "$g" -depth -type d -exec rmdir {} +
				break
			fi
			sleep 0.2
		done
	done
	[ ! -d "$g" ] ;;
esac' flow-cgroup `

const join = group + `join "$FLOW_TASK" $$ || fail "cannot create the process group of the task, run: flow sandbox stop"
`

const endScript = group + `end "$FLOW_TASK" || fail "processes of the task are still running, run: flow sandbox stop"
l=label=com.docker.compose.project=$COMPOSE_PROJECT_NAME
i=0
until c=$(docker ps -aq --filter "$l" 2>/dev/null); do
	i=$((i + 1))
	[ $i -lt 50 ] || fail "Docker in the sandbox does not answer, run: flow sandbox stop"
	sleep 0.2
done
[ -z "$c" ] || docker rm -f $c >/dev/null || fail "containers of the task are still running, run: flow sandbox stop"
`

func (b Box) End(ctx context.Context) error { return b.last(ctx, io.Discard, endScript) }

const removeScript = endScript + `
for kind in network volume; do
	c=$(docker $kind ls -q --filter "$l") || fail "cannot list the Docker ${kind}s of the task"
	[ -z "$c" ] || docker $kind rm $c >/dev/null || fail "cannot remove a Docker $kind of the task"
done
sudo -n rm -rf "$HOME/tasks/$FLOW_TASK" "$t" || fail "cannot remove the files of the task"
`

func (b Box) Remove(ctx context.Context) error { return b.last(ctx, io.Discard, removeScript) }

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
	argv := b.argv(append([]string{"/bin/sh", "-c", prelude + enterHome + script, "flow"}, args...)...)
	cmd := b.CLI.exec(context.WithoutCancel(ctx), b.Name, b.HomeDir(), b.vars(), false, argv)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: %w", engine.ErrSandbox, err)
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
	return fmt.Errorf("%w: %w: %s", engine.ErrSandbox, err, explain(errOut.String()))
}

func (b Box) last(ctx context.Context, out io.Writer, script string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endWait)
	defer cancel()
	return b.Script(ctx, nil, out, script, args...)
}

const runScript = join + `
f=$t/run/$1; shift
exec 3>&2 2>/dev/null
exec setsid -w /bin/sh -c '
exec 2>&3 3>&-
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
f=$t/run/$1
[ ! -f "$f.exit" ] || head -c 16 "$f.exit"
rm -f "$f.exit" "$f.pid" "$f.cancel"
`

const signalScript = `
f=$t/run/$1
[ -e "$f.pid" ] || : >"$f.cancel"
p=$(head -c 16 "$f.pid" 2>/dev/null)
case $p in ''|0|1|*[!0-9]*) exit 0;; esac
kill -s "$2" -- "-$p" 2>/dev/null || true
`

func (b Box) Exec(ctx context.Context, runID, script string, args []string, in io.Reader, out, errOut io.Writer) (int, error) {
	if b.Task == "" {
		return 0, errors.New("a command needs a task")
	}
	if runID == "" || strings.Trim(runID, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
		return 0, fmt.Errorf("bad run identifier %q", runID)
	}
	var stopErr error
	runErr := b.run(ctx, func(done <-chan struct{}) {
		for _, sig := range []string{"INT", "TERM"} {
			_ = b.last(ctx, io.Discard, signalScript, runID, sig)
			select {
			case <-done:
				return
			case <-time.After(interruptWait):
			}
		}
		stopErr = b.End(ctx)
	}, in, out, errOut, runScript, append([]string{runID, script}, args...)...)
	if ctx.Err() != nil {
		_ = b.last(ctx, io.Discard, finishScript, runID)
		return 0, errors.Join(ctx.Err(), stopErr)
	}
	var text bytes.Buffer
	if err := b.last(ctx, &text, finishScript, runID); err != nil {
		return 0, fmt.Errorf("%w: %w", engine.ErrSandbox, err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(text.String()))
	if err != nil || code < 0 || code > 255 {
		return 0, fmt.Errorf("%w: unknown how the command ended: %v", engine.ErrSandbox, runErr)
	}
	return code, nil
}

func (b Box) RunCommand(ctx context.Context, runID, dir, cmd string, out io.Writer) (int, error) {
	errOut := &tail{max: 2 << 10}
	code, err := b.Exec(ctx, runID, `cd "$2" && exec /bin/sh -c "$1" </dev/null 2>&1`, []string{cmd, dir}, nil, out, errOut)
	if errors.Is(err, engine.ErrSandbox) && errOut.String() != "" {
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
	program = append([]string{"/bin/sh", "-c", prelude + join + `exec "$@"`, "flow"}, program...)
	cmd := b.CLI.exec(ctx, b.Name, dir, b.vars(), true, b.argv(program...))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() != 125 && exit.ExitCode() != 127 && exit.ExitCode() != refused {
		return nil
	}
	return err
}

func (b Box) hold(ctx context.Context) (release func(), err error) {
	cmd := b.CLI.exec(ctx, b.Name, b.HomeDir(), b.vars(), false, []string{"cat"})
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w: %w", engine.ErrSandbox, err)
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
