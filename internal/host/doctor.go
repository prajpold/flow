package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/sandbox"
)

func (h Host) Doctor(ctx context.Context) (list []sandbox.Result) {
	add := func(name string, err error) { list = append(list, sandbox.Result{Name: name, Err: err}) }
	_, err := h.Config()
	add("flow configuration", err)
	add("Git version", gitx.CheckVersion(ctx))
	_, _, err = gitx.Identity(ctx)
	add("Git commit author", err)
	_, err = h.Catalog().Refresh(ctx)
	add("GitHub login (gh)", err)
	free, err := h.free()
	if err == nil && free < lowDisk {
		err = fmt.Errorf("only %d GB is free, flow warns below %d GB", free>>30, uint64(lowDisk)>>30)
	}
	add("disk space", err)
	checks := h.Sbx.Checks(ctx)
	if checks[0].Err != nil {
		return append(list, checks...)
	}
	info, found, err := h.known(ctx)
	if found {
		checks = h.box("", 0).Checks(ctx)
	}
	list = append(list, checks...)
	add("Claude login", h.Sbx.ClaudeLogin(ctx))
	if err == nil && info.Ready && !found {
		if open, openErr := h.open(); openErr != nil {
			err = openErr
		} else if len(open) > 0 {
			err = fmt.Errorf("the sandbox %s is gone, build it again with its tasks: flow sandbox reset", info.Name)
		}
	}
	add("sandbox "+h.sandboxName(), err)
	skills, err := h.Store().Skills(openspec.Version)
	name := "OpenSpec " + openspec.Version
	if err == nil && skills == nil {
		name += " (installed with the next new task)"
	}
	add(name, err)
	return list
}

const loginTimeout = 5 * time.Minute

func (h Host) Login(ctx context.Context, in, out, errOut *os.File) (err error) {
	user, err := h.Config()
	if err != nil {
		return err
	}
	provider, err := auth.New(user.AuthMode)
	if err != nil {
		return err
	}
	if err := h.Sbx.Check(ctx); err != nil {
		return fmt.Errorf("%w; for details run: flow doctor", err)
	}
	lock, err := h.Store().Lock(loginTask)
	if err != nil {
		return err
	}
	defer lock.Release()
	leave, err := h.Use(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, leave()) }()
	if err := h.setUp(ctx, func() error { _, err := h.ensure(ctx, user, "", errOut); return err }); err != nil {
		return err
	}
	b := h.box(loginTask, 0)
	if err := b.Check(ctx); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, b.End(ctx)) }()
	program, instruction := provider.LoginProgram()
	fmt.Fprintf(errOut, "Opening Claude Code in the sandbox. %s\n", instruction)
	if err := b.Terminal(ctx, b.HomeDir()+"/tasks", in, out, errOut, append([]string{"/usr/bin/env", "-u", "CLAUDE_CONFIG_DIR"}, program...)...); err != nil {
		return err
	}
	if err := h.setUp(ctx, func() error { return h.saveLogin(ctx, b) }); err != nil {
		return err
	}
	fmt.Fprintln(errOut, "Checking the login with one short question.")
	home, err := h.Store().ClaudeHome()
	if err != nil {
		return err
	}
	if err := b.RestoreClaudeHome(ctx, home); err != nil {
		return err
	}
	limited, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	if err := b.Script(limited, nil, io.Discard, loginCheck); err != nil {
		return fmt.Errorf("Claude is not logged in, run flow login again: %w", err)
	}
	return nil
}

func (h Host) setUp(ctx context.Context, do func() error) error {
	release, err := h.Setup(ctx)
	if err != nil {
		return err
	}
	defer release()
	return do()
}

func (h Host) saveLogin(ctx context.Context, b sandbox.Box) error {
	home, err := h.Store().ClaudeHome()
	if err != nil {
		return err
	}
	if home, err = b.UpdateLogin(ctx, home); err != nil {
		return err
	}
	return h.Store().SaveClaudeHome(home)
}

const loginCheck = `
cd "$TMPDIR" || exit 1
claude -p --no-session-persistence --strict-mcp-config --tools '' "Answer with one word: ok" </dev/null >answer 2>&1 && exit 0
tail -c 1000 answer >&2
exit 1
`
