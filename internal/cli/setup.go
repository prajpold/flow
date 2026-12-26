package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/repos"
)

const sbxSetup = `
Docker Sandboxes need a one-time setup by you:
  brew trust docker/tap && brew install docker/tap/sbx
  sbx login
  sbx policy init balanced
  sbx settings set ssh.agentForwardingEnabled false
  sbx daemon restart
Optional, turns usage statistics off:
  sbx settings set telemetry.disabled true
`

func (a *app) login(ctx context.Context, _ []string) error {
	in, out, errOut, err := a.files("login")
	if err != nil {
		return err
	}
	a.child.Store(true)
	defer a.child.Store(false)
	if err := a.Host.Login(ctx, in, out, errOut); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Claude Code is logged in. flow does not store the login, Docker Sandboxes keep it.")
	return nil
}

func (a *app) loginGitHub(ctx context.Context, _ []string) error {
	if err := a.needTerminal("login github"); err != nil {
		return err
	}
	ready, err := github.Client{}.CanPushWorkflows(ctx)
	if err != nil && !errors.Is(err, github.ErrNotLoggedIn) {
		return err
	}
	if ready {
		fmt.Fprintln(a.out, "gh is already logged in to GitHub.")
		return a.countRepos(ctx)
	}
	if err == nil {
		fmt.Fprintln(a.out, "gh is logged in, but GitHub would refuse changes in .github/workflows. Log in again to allow them.")
	}
	cmd := exec.CommandContext(ctx, "gh", "auth", "login", "--hostname", "github.com", "--git-protocol", "https", "--web", "--scopes", "workflow")
	cmd.Env = github.Env(os.Environ())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.Stdin, a.Stdout, a.Stderr
	if err := a.runCmd(ctx, cmd); err != nil {
		return err
	}
	return a.countRepos(ctx)
}

func (a *app) countRepos(ctx context.Context) error {
	known, err := a.Host.Catalog().Refresh(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "flow sees %d repositories. The list: flow repo list\n", len(known.GitHub))
	return nil
}

func (a *app) doctor(ctx context.Context, _ []string) error {
	bad, sandboxes := 0, false
	for _, r := range a.Host.Doctor(ctx) {
		if r.Err == nil {
			fmt.Fprintln(a.out, "ok     ", r.Name)
			continue
		}
		bad++
		sandboxes = sandboxes || errors.Is(r.Err, engine.ErrSandbox)
		fmt.Fprintf(a.out, "PROBLEM %s: %v\n", r.Name, r.Err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if sandboxes {
		fmt.Fprint(a.out, sbxSetup)
	}
	if bad > 0 {
		return fmt.Errorf("problems found: %d", bad)
	}
	fmt.Fprintln(a.out, "\nEverything is ready. If you have not logged in to Claude yet, run: flow login")
	return nil
}

func group(use, short string, list ...*cobra.Command) *cobra.Command {
	c := command(use, short, 0, 0, nil)
	c.Args = func(_ *cobra.Command, args []string) error {
		if len(args) > 0 {
			return fmt.Errorf("unknown command %q, for a list run: flow %s --help", args[0], use)
		}
		return nil
	}
	c.RunE = func(c *cobra.Command, _ []string) error { return c.Help() }
	c.AddCommand(list...)
	return c
}

func (a *app) repoCommand() *cobra.Command {
	var local, asJSON bool
	list := command("list [--local] [--json]", "lists repositories from GitHub and the local ones", 0, 0,
		func(ctx context.Context, _ []string) error { return a.repoList(ctx, local, asJSON) })
	list.Flags().BoolVar(&local, "local", false, "shows only local repositories and does not ask GitHub")
	list.Flags().BoolVar(&asJSON, "json", false, "prints the list as JSON")
	return group("repo", "lists, adds and removes repositories",
		list,
		command("add <owner/name>", "clones a repository from GitHub", 1, 1, func(ctx context.Context, args []string) error {
			e, err := a.Host.AddRepo(ctx, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "%s is ready.\n", e.Repository.FullName())
			return nil
		}),
		command("remove <name>", "removes the local copy and the saved files of a repository", 1, 1, func(ctx context.Context, args []string) error {
			if err := a.needTerminal("repo remove"); err != nil {
				return err
			}
			e, err := a.Host.RemovableRepo(ctx, args[0])
			if err != nil {
				return err
			}
			name := e.Repository.FullName()
			if err := a.confirm(ctx, fmt.Sprintf("Remove the local copy of %s with its task branches and saved files? GitHub does not change.", name)); err != nil {
				return err
			}
			if err := a.Host.RemoveRepo(ctx, name); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "Removed %s.\n", name)
			return nil
		}),
	)
}

type repoList struct {
	Repos     []repos.Entry `json:"repos"`
	FetchedAt string        `json:"fetched_at,omitempty"`
	Error     string        `json:"error,omitempty"`
}

func (a *app) repoList(ctx context.Context, local, asJSON bool) error {
	c := a.Host.Catalog()
	known, err := c.Load()
	if err != nil {
		return err
	}
	list := repoList{Repos: []repos.Entry{}}
	if !local && known.Stale(c.Now()) {
		fresh, err := c.Refresh(ctx)
		switch {
		case err == nil:
			known = fresh
		case ctx.Err() != nil:
			return ctx.Err()
		default:
			list.Error = err.Error()
		}
	}
	for _, e := range known.Entries() {
		if !local || e.Access != repos.GitHubOnly {
			list.Repos = append(list.Repos, e)
		}
	}
	if !known.FetchedAt.IsZero() {
		list.FetchedAt = localTime(known.FetchedAt)
	}
	if asJSON {
		return a.writeJSON(list)
	}
	for _, e := range list.Repos {
		fmt.Fprintf(a.out, "%-12s  %s", e.Access, e.Repository.FullName())
		if e.Refusal != "" {
			fmt.Fprintf(a.out, "  (%s)", e.Refusal)
		}
		fmt.Fprintln(a.out)
	}
	if len(list.Repos) == 0 {
		fmt.Fprintln(a.out, "There are no repositories to show.")
	}
	if list.Error != "" {
		when := "there is no older list"
		if list.FetchedAt != "" {
			when = "this is the list from " + list.FetchedAt
		}
		fmt.Fprintf(a.err, "Note: GitHub did not return the list, %s: %s\n", when, list.Error)
	}
	return nil
}

func (a *app) filesCommand() *cobra.Command {
	var name string
	repo := func(ctx context.Context) (repos.Entry, error) {
		if name == "" {
			return repos.Entry{}, &engine.UsageError{Message: "choose a repository with --repo <name>"}
		}
		return a.Host.Repo(ctx, name)
	}
	set := command("set --repo <name> <path>", "saves standard input as a file for copy_files", 1, 1,
		func(ctx context.Context, args []string) error {
			e, err := repo(ctx)
			if err != nil {
				return err
			}
			if a.Interactive {
				fmt.Fprintln(a.err, "Type or paste the content, finish with Ctrl+D in a new line.")
			}
			_, err = await(ctx, func() (struct{}, error) { return struct{}{}, a.Host.SetFile(e.ID, args[0], a.Stdin) })
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "Saved %s for %s.\n", filepath.Clean(args[0]), e.Repository.FullName())
			return nil
		})
	list := command("list --repo <name>", "lists saved files, without their content", 0, 0,
		func(ctx context.Context, _ []string) error {
			e, err := repo(ctx)
			if err != nil {
				return err
			}
			names, err := a.Host.Files(e.ID)
			for _, n := range names {
				fmt.Fprintln(a.out, n)
			}
			return err
		})
	remove := command("remove --repo <name> <path>", "removes a saved file", 1, 1,
		func(ctx context.Context, args []string) error {
			e, err := repo(ctx)
			if err != nil {
				return err
			}
			return a.Host.RemoveFile(e.ID, args[0])
		})
	for _, c := range []*cobra.Command{set, list, remove} {
		c.Flags().StringVar(&name, "repo", "", "chooses the repository, name or owner/name")
	}
	return group("files", "keeps private files that flow copies to the sandbox", set, list, remove)
}
