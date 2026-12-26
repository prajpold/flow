package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/termtext"
)

type Env struct {
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	Interactive bool

	Host   host.Host
	Engine func(ctx context.Context, t host.Target) (*engine.Engine, error)
	New    func(ctx context.Context, n host.NewTask) (*host.Created, error)
	TUI    func(ctx context.Context) error
}

type app struct {
	Env
	out     io.Writer
	err     io.Writer
	logs    io.Writer
	task    string
	started bool
	child   atomic.Bool
	working atomic.Bool
}

func Run(ctx context.Context, env Env, args []string) int {
	a := &app{
		Env: env,
		out: termtext.NewWriter(env.Stdout), err: termtext.NewWriter(env.Stderr),
		logs: termtext.NewWriter(env.Stdout),
	}
	ctx, stop := a.handleSignals(ctx)
	defer stop()

	root := a.root()
	root.SetArgs(args)
	root.SetOut(a.out)
	root.SetErr(a.err)
	err := root.ExecuteContext(ctx)
	if err != nil && !a.started {
		err = &engine.UsageError{Message: err.Error()}
	}
	if err != nil {
		a.report(err)
	}
	return engine.ExitCode(err)
}

func (a *app) report(err error) {
	var blocked *engine.BlockedError
	switch {
	case errors.As(err, &blocked):
		fmt.Fprintln(a.err, "flow:", blocked)
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(a.err, "flow: interrupted")
	default:
		fmt.Fprintln(a.err, "flow:", err)
	}
}

func (a *app) handleSignals(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-ch:
				if s == os.Interrupt && a.child.Load() {
					continue
				}
				if ctx.Err() == nil && a.working.Load() {
					fmt.Fprintln(a.err, "\nInterrupting. Stopping the work in the sandbox may take a moment.")
				}
				cancel()
			case <-done:
				return
			}
		}
	}()
	return ctx, func() {
		signal.Stop(ch)
		close(done)
		cancel()
	}
}

const usageTemplate = `Usage:
  {{.UseLine}}{{if .HasAvailableSubCommands}}

Commands:{{range .Commands}}{{if .IsAvailableCommand}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableFlags}}

Options:
{{.Flags.FlagUsages | trimTrailingWhitespaces}}{{end}}
`

func (a *app) root() *cobra.Command {
	root := &cobra.Command{
		Use:   "flow <command>",
		Short: "Takes Claude Code from a plan to a merge. A human makes the decisions.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q, for a list run: flow --help", args[0])
			}
			return nil
		},
		RunE:                  func(c *cobra.Command, _ []string) error { return c.Help() },
		PersistentPreRun:      func(*cobra.Command, []string) { a.started = true },
		SilenceErrors:         true,
		SilenceUsage:          true,
		DisableFlagsInUseLine: true,
		CompletionOptions:     cobra.CompletionOptions{HiddenDefaultCmd: true},
	}
	root.SetUsageTemplate(usageTemplate)
	root.PersistentFlags().BoolP("help", "h", false, "shows help")
	root.PersistentFlags().StringVar(&a.task, "task", "", "works on the given task from flow status --all, needed when there are several")
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return fmt.Errorf("bad options (%w), for help run: %s --help", err, c.CommandPath())
	})
	root.SetHelpCommand(&cobra.Command{
		Use: "help [command]", Hidden: true, DisableFlagsInUseLine: true,
		RunE: func(c *cobra.Command, args []string) error {
			target, rest, err := root.Find(args)
			if err != nil || len(rest) > 0 {
				return &engine.UsageError{Message: fmt.Sprintf("unknown command %q", strings.Join(args, " "))}
			}
			return target.Help()
		},
	})
	cobra.EnableCommandSorting = false
	a.addCommands(root)
	return root
}

func (a *app) engine(ctx context.Context, action state.Action) (*engine.Engine, error) {
	return a.Engine(ctx, host.Target{Task: a.task, Action: action})
}

func command(use, short string, min, max int, run func(ctx context.Context, args []string) error) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: short, DisableFlagsInUseLine: true,
		Args: func(c *cobra.Command, args []string) error {
			switch {
			case len(args) < min:
				return fmt.Errorf("too few arguments, usage: %s", c.UseLine())
			case len(args) > max && max > 0:
				return fmt.Errorf("too many arguments, quote text that contains spaces: %s", c.UseLine())
			case len(args) > max:
				return fmt.Errorf("this command takes no arguments, usage: %s", c.UseLine())
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error { return run(c.Context(), args) },
	}
}
