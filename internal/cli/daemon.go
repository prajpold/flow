package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/client"
)

const stopPoll = 100 * time.Millisecond

func (a *app) daemonCommand() *cobra.Command {
	run := command("run", "runs the daemon in this process", 0, 0, func(ctx context.Context, _ []string) error { return a.Daemon(ctx) })
	run.Hidden = true
	return group("daemon", "shows or stops the background process that does the work",
		command("status", "shows the version, the windows and the work of the daemon", 0, 0, a.daemonStatus),
		command("stop", "stops the daemon and interrupts its work", 0, 0, a.daemonStop),
		run,
	)
}

func (a *app) daemon(ctx context.Context) (h api.Hello, running bool, err error) {
	h, err = a.Client.Hello(ctx)
	switch {
	case err == nil:
		return h, true, nil
	case !client.Running(err):
		fmt.Fprintln(a.out, "The flow daemon is not running. The next flow command starts it.")
		return h, false, nil
	}
	return h, false, err
}

func (a *app) daemonStatus(ctx context.Context, _ []string) error {
	h, running, err := a.daemon(ctx)
	if err != nil || !running {
		return err
	}
	fmt.Fprintf(a.out, "The flow daemon is running since %s, process %d\n", localTime(h.Started), h.PID)
	fmt.Fprintf(a.out, "Version: protocol %d, build %s", h.Protocol, h.Build)
	if h.Build != a.Client.Build {
		fmt.Fprint(a.out, ", another one than this flow")
	}
	fmt.Fprintf(a.out, "\nWindows: %d\n", h.Windows)
	if len(h.Work) == 0 {
		fmt.Fprintln(a.out, "Work: none")
		return nil
	}
	fmt.Fprintln(a.out, "Work:")
	for _, w := range h.Work {
		fmt.Fprintln(a.out, "  "+workLine(w))
	}
	return nil
}

func workLine(w api.Work) string {
	parts := []string{strings.ReplaceAll(w.Kind, "-", " ")}
	for _, s := range []string{w.Task, w.Text} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "  ") + ", since " + localTime(w.Since)
}

func (a *app) daemonStop(ctx context.Context, _ []string) error {
	if err := a.needTerminal("daemon stop"); err != nil {
		return err
	}
	h, running, err := a.daemon(ctx)
	if err != nil || !running {
		return err
	}
	for _, w := range h.Work {
		fmt.Fprintln(a.out, "Working now:", workLine(w))
	}
	question := "Stop the flow daemon?"
	if len(h.Work) > 0 {
		question = "Stop the flow daemon and interrupt its work? You can resume the tasks later."
	}
	if err := a.confirm(ctx, question); err != nil {
		return err
	}
	if err := a.Client.Stop(ctx, false); err != nil && client.Running(err) && api.CodeOf(err) != api.CodeClosing {
		return err
	}
	for {
		_, err := a.Client.Hello(ctx)
		if err != nil && !client.Running(err) {
			fmt.Fprintln(a.out, "The flow daemon is stopped.")
			return nil
		}
		select {
		case <-ctx.Done():
			return &viewEnded{"the flow daemon is still stopping, see: flow daemon status"}
		case <-time.After(stopPoll):
		}
	}
}
