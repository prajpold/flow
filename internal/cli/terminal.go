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

	"golang.org/x/term"

	"github.com/prajpold/flow/internal/engine"
)

func (a *app) needTerminal(name string) error {
	if a.Interactive {
		return nil
	}
	return &engine.UsageError{Message: fmt.Sprintf("flow %s wymaga potwierdzenia człowieka w interaktywnym terminalu", name)}
}

// confirm czeka na wpisanie "tak". Każda inna odpowiedź to rezygnacja.
func (a *app) confirm(ctx context.Context, question string) error {
	fmt.Fprintf(a.out, "%s Wpisz tak: ", question)
	answer, err := await(ctx, func() (string, error) { return readLine(a.Stdin) })
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "tak") {
		return fmt.Errorf("brak zgody: %w", context.Canceled)
	}
	return nil
}

// await przerywa czekanie na człowieka po anulowaniu ctx. Odczyt zostaje w tle,
// ale proces i tak zaraz się kończy.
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

// readToken czyta token ze stdin: z terminala bez echa, z potoku zwyczajnie.
func readToken(ctx context.Context) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return await(ctx, func() (string, error) { return readLine(os.Stdin) })
	}
	before, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	// Po Ctrl+C odczyt zostaje w tle, więc echo trzeba przywrócić tutaj.
	defer term.Restore(fd, before)
	return await(ctx, func() (string, error) {
		data, err := term.ReadPassword(fd)
		return string(data), err
	})
}

// runChild oddaje terminal programowi człowieka.
func (a *app) runChild(ctx context.Context, dir string, argv []string, stdout io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Stdin, stdout, a.Stderr
	return a.runCmd(ctx, cmd)
}

func (a *app) runCmd(ctx context.Context, cmd *exec.Cmd) error {
	// SIGTERM pozwala edytorowi zapisać plik odzyskiwania i oddać terminal.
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
