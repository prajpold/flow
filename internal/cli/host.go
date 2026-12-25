package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/state"
)

// errMissing znika, gdy powstaną moduły kontenera, Gita i agenta.
var errMissing = errors.New("ta komenda czeka na moduły kontenera, Gita i agenta, których flow jeszcze nie ma; stan zadania się nie zmienił")

// Main uruchamia flow na prawdziwym hoście.
func Main() int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "flow:", err)
		return 1
	}
	// Te same ścieżki na macOS i Linuksie, dlatego bez os.UserConfigDir.
	configDir := filepath.Join(home, ".config", "flow")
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
			return hostEngine(ctx, filepath.Join(home, ".local", "state", "flow"), loadConfig, tokens)
		},
	}, os.Args[1:])
}

func hostEngine(ctx context.Context, stateDir string, loadConfig func() (config.User, error), tokens auth.SecretStore) (*engine.Engine, error) {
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
	g, err := findGit(ctx, dir)
	if err != nil {
		return nil, err
	}
	return &engine.Engine{
		Store:     state.Store{Root: filepath.Join(stateDir, g.repoID())},
		Workspace: g.workTree, GitDir: g.gitDir, Timeouts: user.Timeouts,
		Container: missing{}, AgentRepo: missing{}, Claude: missing{}, Trust: missing{},
		Repo: branchOnly{git: g}, Auth: provider,
	}, nil
}

// git to odczyt Gita potrzebny, żeby w ogóle znaleźć stan zadania. Ścieżki są
// bezwzględne i bez dowiązań.
type git struct {
	workTree string
	gitDir   string
	common   string // wspólny dla wszystkich worktree
}

func findGit(ctx context.Context, dir string) (git, error) {
	cmd := gitCommand(ctx, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	cmd.Dir = dir
	out, err := gitOutput(ctx, cmd)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return git{}, &engine.UsageError{Message: "to nie jest katalog roboczy repozytorium Gita: " + dir}
	}
	if err != nil {
		return git{}, err
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 {
		return git{}, fmt.Errorf("nieoczekiwana odpowiedź git rev-parse w %s", dir)
	}
	for i := range lines {
		if lines[i], err = filepath.EvalSymlinks(lines[i]); err != nil {
			return git{}, err
		}
	}
	return git{workTree: lines[0], gitDir: lines[1], common: lines[2]}, nil
}

func (g git) repoID() string {
	name := filepath.Base(g.common)
	if name == ".git" {
		name = filepath.Base(filepath.Dir(g.common))
	}
	return state.RepoID(strings.TrimSuffix(name, ".git"), g.common)
}

func (g git) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := gitCommand(ctx, append([]string{"--git-dir=" + g.gitDir, "--work-tree=" + g.workTree}, args...)...)
	cmd.Dir = g.workTree
	return cmd
}

// branch zwraca pusty tekst przy odłączonym HEAD.
func (g git) branch(ctx context.Context) (string, error) {
	out, err := gitOutput(ctx, g.command(ctx, "symbolic-ref", "--quiet", "HEAD"))
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return strings.TrimPrefix(strings.TrimSuffix(out, "\n"), "refs/heads/"), err
}

// gitCommand wyłącza hooki i fsmonitor, bo mogłyby uruchomić cudzy program.
func gitCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	// GIT_DIR i podobne wskazałyby inne repozytorium niż bieżący katalog.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") || strings.HasPrefix(kv, "GIT_PAGER=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd
}

func gitOutput(ctx context.Context, cmd *exec.Cmd) (string, error) {
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("git: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// gitDiff zastępuje narzędzie do review. W terminalu git sam włącza pager.
func (a *app) gitDiff(ctx context.Context, e *engine.Engine, base string) error {
	g := git{workTree: e.Workspace, gitDir: e.GitDir}
	cmd := g.command(ctx, "diff", "--no-ext-diff", "--no-textconv", base)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Stdin, a.Stdout, a.Stderr
	if !a.Interactive {
		cmd.Stdout = a.logs
	}
	return a.runCmd(ctx, cmd)
}

// missing zastępuje moduły, których jeszcze nie ma. Komendy, które ich
// potrzebują, odmawiają wcześniej (app.ready).
type missing struct{}

func (missing) Up(context.Context) (string, error) { return "", errMissing }
func (missing) RunTests(context.Context, string, string, io.Writer) (int, error) {
	return 0, errMissing
}
func (missing) Alive(context.Context, string) (bool, error)              { return false, errMissing }
func (missing) Signal(context.Context, string, syscall.Signal) error     { return errMissing }
func (missing) Stop(context.Context) error                               { return errMissing }
func (missing) Prepare(context.Context, string, string) error            { return errMissing }
func (missing) CommitLeftovers(context.Context, string) error            { return errMissing }
func (missing) Import(context.Context, string, string) (string, error)   { return "", errMissing }
func (missing) Check(context.Context) error                              { return errMissing }
func (missing) RepoConfig(context.Context) ([]byte, error)               { return nil, errMissing }
func (missing) Plan(context.Context, engine.PlanRequest) (string, error) { return "", errMissing }
func (missing) Implement(context.Context, engine.ImplementRequest) error { return errMissing }
func (missing) Fix(context.Context, engine.FixRequest) error             { return errMissing }
func (missing) Review(context.Context, engine.ReviewRequest) (engine.Review, error) {
	return engine.Review{}, errMissing
}

// branchOnly zna tylko bieżący branch. Wystarcza to komendom status, cancel,
// edit-plan, reset-loops i reset.
type branchOnly struct{ git git }

func (r branchOnly) Branch(ctx context.Context) (string, error)       { return r.git.branch(ctx) }
func (branchOnly) Head(context.Context) (string, error)               { return "", errMissing }
func (branchOnly) DefaultBranch(context.Context) (string, error)      { return "", errMissing }
func (branchOnly) Resolve(context.Context, string) (string, error)    { return "", errMissing }
func (branchOnly) Clean(context.Context) (bool, error)                { return false, errMissing }
func (branchOnly) HasSubmodules(context.Context) (bool, error)        { return false, errMissing }
func (branchOnly) WorkTree(context.Context) (string, error)           { return "", errMissing }
func (branchOnly) CommitTree(context.Context, string) (string, error) { return "", errMissing }
func (branchOnly) IsAncestor(context.Context, string, string) (bool, error) {
	return false, errMissing
}
func (branchOnly) MergeBase(context.Context, string, string) (string, error) {
	return "", errMissing
}
func (branchOnly) Diff(context.Context, string, string) (engine.Diff, error) {
	return engine.Diff{}, errMissing
}
func (branchOnly) CountCommits(context.Context, string, string) (int, error) {
	return 0, errMissing
}
func (branchOnly) BehindOrigin(context.Context, string) (bool, error) { return false, errMissing }
func (branchOnly) Merge(context.Context, string, string, string, string) (string, error) {
	return "", errMissing
}
