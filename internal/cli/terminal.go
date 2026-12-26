package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/termtext"
)

func (a *app) needTerminal(name string) error {
	if a.Interactive {
		return nil
	}
	return &engine.UsageError{Message: fmt.Sprintf("flow %s needs a human confirmation in an interactive terminal", name)}
}

func (a *app) confirm(ctx context.Context, question string) error {
	fmt.Fprintf(a.out, "%s Type yes: ", question)
	answer, err := await(ctx, func() (string, error) { return readLine(a.Stdin) })
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "yes") {
		return fmt.Errorf("not confirmed: %w", context.Canceled)
	}
	return nil
}

func await[T any](ctx context.Context, read func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := read()
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

func readLine(r io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, 64<<10)).ReadString('\n')
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return line, err
}

func (a *app) files(name string) (in, out, errOut *os.File, err error) {
	if err := a.needTerminal(name); err != nil {
		return nil, nil, nil, err
	}
	in, inOK := a.Stdin.(*os.File)
	out, outOK := a.Stdout.(*os.File)
	errOut, errOK := a.Stderr.(*os.File)
	if !inOK || !outOK || !errOK {
		return nil, nil, nil, errors.New("this command needs a real terminal")
	}
	return in, out, errOut, nil
}

func (a *app) page(ctx context.Context, text string) error {
	if a.Interactive {
		cmd := exec.CommandContext(ctx, "less")
		cmd.Env = append(os.Environ(), "LESSSECURE=1", "LESS=")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(termtext.Strip(text)), a.Stdout, a.Stderr
		if err := a.runCmd(ctx, cmd); !errors.Is(err, exec.ErrNotFound) {
			return err
		}
	}
	_, err := io.WriteString(a.out, text)
	return err
}

func (a *app) runChild(ctx context.Context, dir string, argv []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Stdin, a.Stdout, a.Stderr
	return a.runCmd(ctx, cmd)
}

func (a *app) runCmd(ctx context.Context, cmd *exec.Cmd) error {
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	a.child.Store(true)
	defer a.child.Store(false)
	err := cmd.Run()
	if err == nil || errors.Is(err, exec.ErrNotFound) {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGINT {
			return context.Canceled
		}
	}
	return fmt.Errorf("program %s: %w", cmd.Args[0], err)
}
