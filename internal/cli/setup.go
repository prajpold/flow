package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/github"
)

const maxFile = 2 << 20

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
	var known api.RepoAnswer
	if err := a.call(ctx, api.CallRepos, api.RepoQuery{Fresh: true}, &known); err != nil {
		return err
	}
	if known.Problem != "" {
		return errors.New(known.Problem)
	}
	fmt.Fprintf(a.out, "flow sees %d repositories. The list: flow repo list\n", known.Visible)
	return nil
}

func (a *app) doctor(ctx context.Context, _ []string) error {
	var checks []api.Check
	if err := a.call(ctx, api.CallDoctor, nil, &checks); err != nil {
		return err
	}
	bad, sandboxes := 0, false
	for _, c := range checks {
		name := c.Name
		if c.Detail != "" {
			name += ": " + c.Detail
		}
		if c.Problem == "" {
			fmt.Fprintln(a.out, "ok     ", name)
			continue
		}
		bad++
		sandboxes = sandboxes || c.Sandbox
		fmt.Fprintf(a.out, "PROBLEM %s: %s\n", name, c.Problem)
	}
	if sandboxes {
		fmt.Fprint(a.out, sbxSetup)
	}
	if bad > 0 {
		return fmt.Errorf("problems found: %d", bad)
	}
	fmt.Fprintln(a.out, "\nEverything is ready.")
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
			var e api.RepoEntry
			if err := a.result(ctx, api.KindRepoAdd, api.Named{Name: args[0]}, &e); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "%s is ready.\n", e.Repository.FullName())
			return nil
		}),
		command("remove <name>", "removes the local copy and the saved files of a repository", 1, 1, func(ctx context.Context, args []string) error {
			if err := a.needTerminal("repo remove"); err != nil {
				return err
			}
			var e api.RepoEntry
			if err := a.call(ctx, api.CallRemovable, api.Named{Name: args[0]}, &e); err != nil {
				return err
			}
			name := e.Repository.FullName()
			if err := a.confirm(ctx, fmt.Sprintf("Remove the local copy of %s with its task branches and saved files? GitHub does not change.", name)); err != nil {
				return err
			}
			if err := a.result(ctx, api.KindRepoRemove, api.Named{Name: name}, nil); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "Removed %s.\n", name)
			return nil
		}),
	)
}

type repoList struct {
	Repos     []api.RepoEntry `json:"repos"`
	FetchedAt string          `json:"fetched_at,omitempty"`
	Error     string          `json:"error,omitempty"`
}

func (a *app) repoList(ctx context.Context, local, asJSON bool) error {
	var known api.RepoAnswer
	if err := a.call(ctx, api.CallRepos, api.RepoQuery{Local: local}, &known); err != nil {
		return err
	}
	list := repoList{Repos: []api.RepoEntry{}, Error: known.Problem}
	for _, e := range known.List {
		if !local || e.Access != api.GitHubOnly {
			list.Repos = append(list.Repos, e)
		}
	}
	if !known.Listed.IsZero() {
		list.FetchedAt = localTime(known.Listed)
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
	repo := func(ctx context.Context) (e api.RepoEntry, err error) {
		if name == "" {
			return e, api.Usage("choose a repository with --repo <name>")
		}
		return e, a.call(ctx, api.CallRepo, api.Named{Name: name}, &e)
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
			content, err := await(ctx, func() ([]byte, error) { return io.ReadAll(io.LimitReader(a.Stdin, maxFile)) })
			if err != nil {
				return err
			}
			if err := a.call(ctx, api.CallSetFile, api.File{RepoID: e.ID, Name: args[0], Content: content}, nil); err != nil {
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
			var names []string
			err = a.call(ctx, api.CallFiles, api.File{RepoID: e.ID}, &names)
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
			return a.call(ctx, api.CallRemoveFile, api.File{RepoID: e.ID, Name: args[0]}, nil)
		})
	for _, c := range []*cobra.Command{set, list, remove} {
		c.Flags().StringVar(&name, "repo", "", "chooses the repository, name or owner/name")
	}
	return group("files", "keeps private files that flow copies to the sandbox", set, list, remove)
}
