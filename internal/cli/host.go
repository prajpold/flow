package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"github.com/prajpold/flow/internal/client"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/daemon"
	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/tui"
)

func Main() int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "flow:", err)
		return 1
	}
	h := host.Host{
		Home: home, GitHub: github.Client{}, Helper: host.GitHubHelper,
		Config: func() (config.User, error) {
			return config.LoadUser(filepath.Join(host.ConfigDir(home), "config.json"))
		},
	}
	build, err := client.Build()
	if err != nil {
		fmt.Fprintln(os.Stderr, "flow:", err)
		return 1
	}
	program, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "flow:", err)
		return 1
	}
	c := &client.Client{Home: home, Build: build, Program: program}
	d := &daemon.Server{Host: h, Engine: h.Engine, New: h.NewTask, Build: build}
	return Run(context.Background(), Env{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Interactive: term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())),
		Host:        h,
		Engine:      h.Engine,
		Client:      c,
		Daemon:      d.Run,
		TUI:         func(ctx context.Context) error { return tui.Run(ctx, client.NewWindow(c), os.Stdin, os.Stdout) },
	}, os.Args[1:])
}
