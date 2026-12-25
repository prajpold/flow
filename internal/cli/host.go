package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/devcontainer"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/trust"
)

// errMissing znika, gdy powstanie moduł Claude'a.
var errMissing = errors.New("ta komenda czeka na moduł Claude'a, którego flow jeszcze nie ma; stan zadania się nie zmienił")

// Main uruchamia flow na prawdziwym hoście.
func Main() int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "flow:", err)
		return 1
	}
	configDir := configRoot(home)
	loadConfig := func() (config.User, error) { return config.LoadUser(filepath.Join(configDir, "config.json")) }
	tokens := auth.HostStore(configDir)
	return Run(context.Background(), Env{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Interactive: term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())),
		ReadToken:   readToken,
		Tokens:      tokens,
		Config:      loadConfig,
		Missing:     errMissing,
		Engine: func(ctx context.Context) (*engine.Engine, error) {
			return hostEngine(ctx, home, loadConfig, tokens)
		},
	}, os.Args[1:])
}

// stateRoot i configRoot są takie same na macOS i Linuksie.
func stateRoot(home string) string  { return filepath.Join(home, ".local", "state", "flow") }
func configRoot(home string) string { return filepath.Join(home, ".config", "flow") }

func hostEngine(ctx context.Context, home string, loadConfig func() (config.User, error), tokens auth.SecretStore) (*engine.Engine, error) {
	user, err := loadConfig()
	if err != nil {
		return nil, err
	}
	provider, err := auth.New(user.AuthMode, tokens)
	if err != nil {
		return nil, err
	}
	dir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	repo, err := gitx.Find(ctx, dir)
	if errors.Is(err, gitx.ErrNotRepo) {
		return nil, &engine.UsageError{Message: err.Error()}
	}
	if err != nil {
		return nil, err
	}
	stateDir := filepath.Join(stateRoot(home), repo.ID())
	approved := trust.Store{Dir: filepath.Join(stateDir, "trust", state.WorkspaceID(repo.Root)), Workspace: repo.Root}
	box := &devcontainer.Container{
		Repo: repo, Trust: approved, StateDir: stateDir, Home: home,
		Private: []string{stateRoot(home), configRoot(home)}, AllowUnsafe: user.AllowUnsafeContainer,
	}
	return &engine.Engine{
		Store:     state.Store{Root: stateDir},
		Workspace: repo.Root, GitDir: repo.GitDir, Timeouts: user.Timeouts,
		Container: box, AgentRepo: devcontainer.AgentRepo{Box: box}, Repo: repo,
		Claude: missing{}, Trust: approved, Auth: provider,
	}, nil
}

// gitDiff zastępuje narzędzie do review. W terminalu git sam włącza pager.
func (a *app) gitDiff(ctx context.Context, e *engine.Engine, base string) error {
	repo := gitx.Repo{Root: e.Workspace, GitDir: e.GitDir}
	cmd := repo.Command(ctx, gitx.ShowArgs(base)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Stdin, a.Stdout, a.Stderr
	if !a.Interactive {
		cmd.Stdout = a.logs
	}
	return a.runCmd(ctx, cmd)
}

// missing zastępuje moduł Claude'a. Komendy, które go potrzebują, odmawiają
// wcześniej (app.ready).
type missing struct{}

func (missing) Plan(context.Context, engine.PlanRequest) (string, error) { return "", errMissing }
func (missing) Implement(context.Context, engine.ImplementRequest) error { return errMissing }
func (missing) Fix(context.Context, engine.FixRequest) error             { return errMissing }
func (missing) Review(context.Context, engine.ReviewRequest) (engine.Review, error) {
	return engine.Review{}, errMissing
}
