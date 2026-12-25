package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/repos"
)

// Main uruchamia flow na prawdziwym hoście.
func Main() int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "flow:", err)
		return 1
	}
	configDir := host.ConfigDir(home)
	loadConfig := func() (config.User, error) { return config.LoadUser(filepath.Join(configDir, "config.json")) }
	tokens := auth.HostStore(configDir)
	h := host.Host{Home: home, Config: loadConfig, Tokens: tokens}
	return Run(context.Background(), Env{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Interactive: term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())),
		ReadToken:   readToken,
		Tokens:      tokens,
		Config:      loadConfig,
		Repos:       repos.Index{Root: host.StateDir(home)},
		Engine:      h.Here,
		Trust:       h.Trust,
	}, os.Args[1:])
}

// gitDiff zastępuje narzędzie do review. W terminalu git sam włącza pager.
func (a *app) gitDiff(ctx context.Context, repo gitx.Repo, base string) error {
	cmd := repo.Command(ctx, gitx.ShowArgs(base)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Stdin, a.Stdout, a.Stderr
	if !a.Interactive {
		cmd.Stdout = a.logs
	}
	return a.runCmd(ctx, cmd)
}
