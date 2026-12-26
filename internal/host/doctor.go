package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/gitx"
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
	list = append(list, checks...)
	if checks[0].Err == nil {
		add("Claude login", h.Sbx.ClaudeLogin(ctx))
		add("no sandboxes without a task", h.orphans(ctx))
	}
	return list
}

func (h Host) orphans(ctx context.Context) error {
	boxes, err := h.Sbx.List(ctx)
	if err != nil {
		return err
	}
	states, err := h.Store().States()
	if err != nil {
		return err
	}
	var names []string
	for _, st := range states {
		names = append(names, st.Sandbox)
	}
	var lost []string
	for _, b := range boxes {
		if strings.HasPrefix(b.Name, sandbox.Prefix) && !slices.Contains(names, b.Name) {
			lost = append(lost, "sbx rm "+b.Name)
		}
	}
	if len(lost) > 0 {
		return fmt.Errorf("flow does not need them any more, check and remove: %s", strings.Join(lost, "; "))
	}
	return nil
}

const (
	loginBox      = sandbox.Prefix + "login"
	loginCheckBox = sandbox.Prefix + "login-check"
	loginTimeout  = 5 * time.Minute
)

func (h Host) Login(ctx context.Context, in, out, errOut *os.File) error {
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
	program, instruction := provider.LoginProgram()
	fmt.Fprintf(errOut, "Opening Claude Code in a temporary sandbox. %s\n", instruction)
	err = h.temporary(ctx, loginBox, errOut, func(b sandbox.Box) error {
		return b.Terminal(ctx, b.Dir(""), in, out, errOut, program...)
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(errOut, "Checking the login in a new sandbox with one short question.")
	return h.temporary(ctx, loginCheckBox, errOut, func(b sandbox.Box) error {
		ctx, cancel := context.WithTimeout(ctx, loginTimeout)
		defer cancel()
		var answer bytes.Buffer
		if err := b.Script(ctx, nil, &answer, loginCheck); err != nil {
			return fmt.Errorf("Claude is not logged in, run flow login again: %w", err)
		}
		return nil
	})
}

const loginCheck = `
claude -p --no-session-persistence --tools '' "Answer with one word: ok" </dev/null >answer 2>&1 && exit 0
tail -c 1000 answer >&2
exit 1
`

func (h Host) temporary(ctx context.Context, name string, log io.Writer, use func(sandbox.Box) error) (err error) {
	user, err := h.Config()
	if err != nil {
		return err
	}
	lock, err := h.Store().Lock(name)
	if err != nil {
		return err
	}
	defer lock.Release()
	b := h.box(name, name)
	if err := b.Remove(ctx); err != nil {
		return err
	}
	if err := b.Create(ctx, h.limits(user), nil, log); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, b.Remove(context.WithoutCancel(ctx))) }()
	if err := b.Check(ctx); err != nil {
		return err
	}
	return use(b)
}
