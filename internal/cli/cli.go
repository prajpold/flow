// Package cli to komendy terminalowe flow. Reguły pracy są w internal/engine,
// a tu tylko argumenty, potwierdzenia człowieka i wypisywanie wyników.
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
	"github.com/spf13/pflag"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/termtext"
	"github.com/prajpold/flow/internal/trust"
)

// Env to wszystko, czego komendy potrzebują od hosta. Testy podstawiają atrapy.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Interactive: człowiek siedzi przy terminalu i może coś potwierdzić.
	Interactive bool
	// ReadToken czyta token bez pokazywania go na ekranie.
	ReadToken func(ctx context.Context) (string, error)

	Tokens auth.TokenStore
	Config func() (config.User, error)
	// Engine buduje silnik zadania z katalogu dir. Pusty dir to bieżący
	// katalog.
	Engine func(ctx context.Context, dir string) (*engine.Engine, error)
	Trust  func(state.Repo) trust.Store
	Repos  repos.Index
}

type app struct {
	Env
	out  io.Writer   // stdout bez sekwencji sterujących
	err  io.Writer   // stderr bez sekwencji sterujących
	logs io.Writer   // logi agenta i testów; osobny, bo mogą się urwać w pół sekwencji
	repo *pflag.Flag // --repo
	// started: argumenty były poprawne i komenda ruszyła.
	started bool
	// child: terminal należy do edytora albo narzędzia do review.
	child atomic.Bool
	// working: pracuje agent, więc po przerwaniu trzeba po nim posprzątać.
	working atomic.Bool
}

// Run wykonuje jedną komendę i zwraca kod wyjścia z engine.ExitCode.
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
		// Błąd z cobry: nieznana komenda, flaga albo zła liczba argumentów.
		err = &engine.UsageError{Message: err.Error()}
	}
	if err != nil {
		a.report(err)
	}
	return engine.ExitCode(err)
}

// report nie wypisuje szczegółów BLOCKED, bo te pokazuje finish.
func (a *app) report(err error) {
	var blocked *engine.BlockedError
	switch {
	case errors.As(err, &blocked):
		fmt.Fprintln(a.err, "flow:", blocked)
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(a.err, "flow: przerwane")
	default:
		fmt.Fprintln(a.err, "flow:", err)
	}
}

// handleSignals anuluje context zamiast od razu kończyć proces, żeby silnik
// zdążył zatrzymać pracę w kontenerze i zapisać stan. Dotyczy to też zamknięcia
// okna terminala (SIGHUP).
func (a *app) handleSignals(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-ch:
				// Ctrl+C w edytorze lub pagerze dostaje cała grupa procesów,
				// ale to one decydują, co z nim zrobić.
				if s == os.Interrupt && a.child.Load() {
					continue
				}
				if ctx.Err() == nil && a.working.Load() {
					fmt.Fprintln(a.err, "\nPrzerywam. Zatrzymanie pracy w kontenerze może chwilę potrwać.")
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

const usageTemplate = `Użycie:
  {{.UseLine}}{{if .HasAvailableSubCommands}}

Komendy:{{range .Commands}}{{if .IsAvailableCommand}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableFlags}}

Opcje:
{{.Flags.FlagUsages | trimTrailingWhitespaces}}{{end}}
`

func (a *app) root() *cobra.Command {
	root := &cobra.Command{
		Use:   "flow <komenda>",
		Short: "Prowadzi Claude Code od planu do merge. Decyzje podejmuje człowiek.",
		// Własne Args dają polski komunikat o nieznanej komendzie.
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("nieznana komenda %q, listę pokaże: flow --help", args[0])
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
	root.PersistentFlags().BoolP("help", "h", false, "pokazuje pomoc")
	root.PersistentFlags().String("repo", "", "działa na repozytorium z podanego katalogu zamiast z bieżącego")
	a.repo = root.PersistentFlags().Lookup("repo")
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return fmt.Errorf("złe opcje (%w), pomoc: %s --help", err, c.CommandPath())
	})
	root.SetHelpCommand(&cobra.Command{
		Use: "help [komenda]", Hidden: true, DisableFlagsInUseLine: true,
		RunE: func(c *cobra.Command, args []string) error {
			target, rest, err := root.Find(args)
			if err != nil || len(rest) > 0 {
				return &engine.UsageError{Message: fmt.Sprintf("nieznana komenda %q", strings.Join(args, " "))}
			}
			return target.Help()
		},
	})
	cobra.EnableCommandSorting = false
	a.addCommands(root)
	return root
}

// engine buduje silnik dla repozytorium z --repo albo z bieżącego katalogu.
func (a *app) engine(ctx context.Context) (*engine.Engine, error) {
	dir := a.repo.Value.String()
	if a.repo.Changed && dir == "" {
		return nil, &engine.UsageError{Message: "--repo wymaga ścieżki"}
	}
	return a.Engine(ctx, dir)
}

// command buduje komendę z najwyżej max argumentami i co najmniej min.
func command(use, short string, min, max int, run func(ctx context.Context, args []string) error) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: short, DisableFlagsInUseLine: true,
		Args: func(_ *cobra.Command, args []string) error {
			switch {
			case len(args) < min:
				return fmt.Errorf("za mało argumentów, użycie: flow %s", use)
			case len(args) > max && max > 0:
				return fmt.Errorf("za dużo argumentów, tekst ze spacjami ujmij w cudzysłów: flow %s", use)
			case len(args) > max:
				return fmt.Errorf("ta komenda nie przyjmuje argumentów, użycie: flow %s", use)
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error { return run(c.Context(), args) },
	}
}
