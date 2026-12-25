package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/trust"
)

func (a *app) addCommands(root *cobra.Command) {
	var asJSON, all, forceDone, forceReset, here bool
	var branch string

	status := command("status [--all] [--json]", "shows the task state and the next step", 0, 0,
		func(ctx context.Context, _ []string) error {
			if all {
				return a.statusAll(asJSON)
			}
			return a.status(ctx, asJSON)
		})
	status.Flags().BoolVar(&all, "all", false, "shows tasks from all known repositories")
	status.Flags().BoolVar(&asJSON, "json", false, "prints the state as JSON")

	done := command("done [--force]", "records your approval of the code, without merging", 0, 0,
		func(ctx context.Context, _ []string) error { return a.done(ctx, forceDone) })
	done.Flags().BoolVar(&forceDone, "force", false, "accepts code other than the code that passed tests and review")

	reset := command("reset [--force]", "archives the task and returns to IDLE without changing the code", 0, 0,
		func(ctx context.Context, _ []string) error { return a.reset(ctx, forceReset) })
	reset.Flags().BoolVar(&forceReset, "force", false, "drops agent commits that could not be imported")

	plan := command(`plan "<description>" [--repo <path>]... [--branch <name>] [--here]`, "starts a task in its own worktree: the agent prepares a plan", 1, 1,
		func(ctx context.Context, args []string) error { return a.plan(ctx, args[0], branch, here) })
	plan.Flags().StringVar(&branch, "branch", "", "names the task branch, by default the name comes from the description")
	plan.Flags().BoolVar(&here, "here", false, "works on the current branch in this directory, without a new worktree")

	root.AddCommand(
		command("login", "saves the subscription token from claude setup-token", 0, 0, a.login),
		command("trust", "approves the project and container configuration", 0, 0, a.trust),
		command("up", "starts the container and checks the requirements", 0, 0, a.up),
		command("down", "stops the container", 0, 0, a.down),
		plan,
		command("edit-plan", "opens the plan in an editor", 0, 0, a.editPlan),
		command(`replan ["<notes>"]`, "sends the plan back with your notes", 0, 1,
			func(ctx context.Context, args []string) error {
				return a.work(ctx, state.ActReplan, func(e *engine.Engine) error { return e.Replan(ctx, strings.Join(args, "")) })
			}),
		command("approve", "accepts the plan: implementation, tests, review and fixes", 0, 0,
			func(ctx context.Context, _ []string) error {
				return a.work(ctx, state.ActApprove, func(e *engine.Engine) error { return e.Approve(ctx) })
			}),
		command("verify", "repeats tests and review, for example after a manual fix", 0, 0,
			func(ctx context.Context, _ []string) error {
				return a.work(ctx, state.ActVerify, func(e *engine.Engine) error { return e.Verify(ctx) })
			}),
		command("review", "opens the changes for your review and saves your notes", 0, 0, a.review),
		command(`rework ["<notes>"]`, "asks the agent for fixes based on your notes", 0, 1,
			func(ctx context.Context, args []string) error {
				return a.work(ctx, state.ActRework, func(e *engine.Engine) error { return e.Rework(ctx, strings.Join(args, "")) })
			}),
		done,
		command("merge", "merges the approved code into the main branch", 0, 0, a.merge),
		command(`resume ["<hint>"]`, "resumes stopped work, with an optional hint for the agent", 0, 1,
			func(ctx context.Context, args []string) error {
				return a.work(ctx, state.ActResume, func(e *engine.Engine) error { return e.Resume(ctx, strings.Join(args, "")) })
			}),
		command("cancel", "interrupts running work, also from another terminal", 0, 0, a.cancel),
		command("reset-loops", "gives the task a new fix limit", 0, 0, a.resetLoops),
		reset,
		command("clean", "removes the container and worktree of a merged or reset task", 0, 0, a.clean),
		status,
		command("tui", "opens the full-screen interface", 0, 0, a.notBuilt("tui")),
	)
}

func (a *app) notBuilt(name string) func(context.Context, []string) error {
	return func(context.Context, []string) error {
		return fmt.Errorf("flow %s does not work yet, it comes in the next stage", name)
	}
}

func (a *app) plan(ctx context.Context, description, branch string, here bool) error {
	if here && branch != "" {
		return &engine.UsageError{Message: "--here works on the current branch, so it excludes --branch"}
	}
	run := func(e *engine.Engine) error { return e.Plan(ctx, description) }
	if here || a.task != "" || branch == "" && len(a.dirs) < 2 {
		e, err := a.target(ctx, host.Target{Own: true, Action: state.ActPlan})
		if err != nil {
			return err
		}
		st, _, err := e.Status(ctx)
		if err != nil {
			return err
		}
		if here || a.task != "" || st.Phase == state.PlanReview || st.Phase == state.Idle && st.Main().Created {
			if err := a.warnFeatures(st.Repos); err != nil {
				return err
			}
			return a.runWork(ctx, e, run)
		}
	}
	if slices.Contains(a.dirs, "") {
		return &engine.UsageError{Message: "--repo needs a path"}
	}
	if a.task != "" {
		return &engine.UsageError{Message: "--task excludes --branch and several --repo options"}
	}
	c, err := a.New(ctx, host.NewTask{Dirs: a.dirs, Branch: branch, Description: description})
	if err != nil {
		return err
	}
	for _, w := range c.Warnings {
		fmt.Fprintln(a.err, "Note:", w)
	}
	fmt.Fprintf(a.out, "Task %s\n", c.Slug)
	for _, r := range c.New.Repos {
		fmt.Fprintf(a.out, "  %s\n", r.Worktree)
	}
	return errors.Join(a.runWork(ctx, c.Engine, run), c.Discard(ctx))
}

func (a *app) warnFeatures(list []state.Repo) error {
	var sources []trust.Source
	for _, r := range list {
		files, err := a.Trust(r).Files()
		if err != nil {
			return nil
		}
		sources = append(sources, trust.Source{Name: r.Name, Files: files})
	}
	_, warnings, err := trust.Features(sources)
	if err != nil {
		return &engine.UsageError{Message: err.Error()}
	}
	for _, w := range warnings {
		fmt.Fprintln(a.err, "Note:", w)
	}
	return nil
}

func (a *app) clean(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx, state.ActClean)
	if err != nil {
		return err
	}
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	if err := e.Clean(ctx); err != nil {
		return err
	}
	for _, r := range st.Repos {
		if r.Created {
			fmt.Fprintf(a.out, "Removed %s\n", r.Worktree)
		}
	}
	fmt.Fprintf(a.out, "The container is removed. Branch %s and the task archive stay.\n", st.Branch)
	return nil
}

func (a *app) work(ctx context.Context, action state.Action, fn func(*engine.Engine) error) error {
	e, err := a.engine(ctx, action)
	if err != nil {
		return err
	}
	return a.runWork(ctx, e, fn)
}

func (a *app) runWork(ctx context.Context, e *engine.Engine, fn func(*engine.Engine) error) error {
	e.Output = a.logs
	a.working.Store(true)
	err := fn(e)
	a.working.Store(false)
	var blocked *engine.BlockedError
	if err == nil || errors.As(err, &blocked) {
		err = errors.Join(err, a.finish(context.WithoutCancel(ctx), e))
	}
	return err
}

func (a *app) finish(ctx context.Context, e *engine.Engine) error {
	st, running, err := e.Status(ctx)
	if err != nil {
		return err
	}
	file := map[state.Phase]string{
		state.PlanReview: state.PlanFile, state.HumanReview: state.ReviewFile,
	}[st.Phase]
	if file != "" {
		text, err := e.Store.Task(st.Slug).Read(file)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "\n%s\n", strings.TrimSpace(text))
	}
	fmt.Fprint(a.out, "\n"+describe(st, running))
	return nil
}

func (a *app) login(ctx context.Context, _ []string) error {
	if _, err := a.Config(); err != nil {
		return err
	}
	if a.Interactive {
		fmt.Fprint(a.err, "Create a subscription token with claude setup-token. Run it wherever you have Claude Code, it can be another computer.\nPaste the token (it will not be shown): ")
	}
	text, err := a.ReadToken(ctx)
	if a.Interactive {
		fmt.Fprintln(a.err)
	}
	if err != nil {
		return err
	}
	token, err := auth.CleanToken(text)
	if err != nil {
		return &engine.UsageError{Message: err.Error()}
	}
	if err := a.Tokens.Save(ctx, token); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Token saved.")
	if name, set := auth.EnvOverride(); set {
		fmt.Fprintf(a.out, "Note: %s is set and takes precedence over the saved token.\n", name)
	}
	return nil
}

func (a *app) editPlan(ctx context.Context, _ []string) error {
	cfg, err := a.Config()
	if err != nil {
		return err
	}
	e, err := a.engine(ctx, state.ActEditPlan)
	if err != nil {
		return err
	}
	path, err := e.PlanPath(ctx)
	if err != nil {
		return err
	}
	err = a.runChild(ctx, filepath.Dir(path), append(slices.Clone(cfg.EditorCmd), path), a.Stdout)
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%q not found, change editor_cmd in ~/.config/flow/config.json", cfg.EditorCmd[0])
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return a.showState(ctx, e)
}

func (a *app) review(ctx context.Context, _ []string) error {
	cfg, err := a.Config()
	if err != nil {
		return err
	}
	e, err := a.engine(ctx, state.ActReview)
	if err != nil {
		return err
	}
	infos, err := e.ReviewPreview(ctx)
	if err != nil {
		return err
	}
	many := len(infos) > 1
	infos = slices.DeleteFunc(infos, func(i engine.ReviewInfo) bool { return many && !i.Changed })
	if len(infos) == 0 {
		fmt.Fprintln(a.out, "No repository has changes.")
		return nil
	}

	var notes strings.Builder
	for _, info := range infos {
		if many {
			fmt.Fprintf(a.out, "\n%s\n", info.Name)
		}
		a.critical(info.CriticalFiles)
		repo := gitx.Repo{Root: info.Worktree, GitDir: info.GitDir}
		if err := a.warnHooks(ctx, repo); err != nil {
			return err
		}
		var text strings.Builder
		argv := expandReview(cfg.ReviewCmd, info)
		err = a.runChild(ctx, info.Worktree, argv, &text)
		if errors.Is(err, exec.ErrNotFound) {
			fmt.Fprintf(a.out, "%q not found, showing git diff.\n", argv[0])
			if err := a.gitDiff(ctx, repo, info.Base); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("%w; the notes were not saved", err)
		}
		if many && strings.TrimSpace(text.String()) != "" {
			fmt.Fprintf(&notes, "## Repository %s\n\n", info.Name)
		}
		notes.WriteString(text.String())
		if many {
			notes.WriteString("\n")
		}
	}
	if errors.Is(err, exec.ErrNotFound) {
		fmt.Fprintln(a.out, "Pass your notes with: flow rework \"<notes>\"")
		return nil
	}
	if err := e.SaveHumanReview(ctx, notes.String()); err != nil {
		return err
	}
	if strings.TrimSpace(notes.String()) == "" {
		fmt.Fprintln(a.out, "No notes. Record your approval with: flow done")
		return nil
	}
	fmt.Fprintf(a.out, "%s\n\nNotes saved. The agent will fix the code after: flow rework\n", strings.TrimSpace(notes.String()))
	return nil
}

func expandReview(cmd []string, info engine.ReviewInfo) []string {
	var out []string
	for _, arg := range cmd {
		if arg == "{scope}" {
			if info.Head != info.Base {
				out = append(out, "-r", info.Base+"..HEAD")
			}
			out = append(out, "-w")
			continue
		}
		out = append(out, strings.ReplaceAll(arg, "{base}", info.Base))
	}
	return out
}

func (a *app) critical(files []string) {
	if len(files) == 0 {
		return
	}
	fmt.Fprintln(a.out, "Changed critical files:")
	for _, f := range files {
		fmt.Fprintln(a.out, "  "+strings.Trim(fmt.Sprintf("%q", f), `"`))
	}
}

func (a *app) done(ctx context.Context, force bool) error {
	if err := a.needTerminal("done"); err != nil {
		return err
	}
	e, err := a.engine(ctx, state.ActDone)
	if err != nil {
		return err
	}
	if err := e.Check(ctx, state.ActDone); err != nil {
		return err
	}
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	if force {
		fmt.Fprintln(a.out, "Note: --force accepts the code even if it changed after the last tests and review.")
	}
	if err := a.confirm(ctx, fmt.Sprintf("Accept the code on branch %s? This is not a merge yet.", st.Branch)); err != nil {
		return err
	}
	if err := e.Done(ctx, force); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Approval recorded. Now you can:\n  merge the code locally:   flow merge\n  or push the branch and open a pull request:\n")
	for _, r := range st.Repos {
		fmt.Fprintf(a.out, "    git%s push -u origin %s\n", in(st, r.Worktree), quote(st.Branch))
	}
	return nil
}

func (a *app) merge(ctx context.Context, _ []string) error {
	if err := a.needTerminal("merge"); err != nil {
		return err
	}
	e, err := a.engine(ctx, state.ActMerge)
	if err != nil {
		return err
	}
	info, err := e.MergePreview(ctx)
	if err != nil {
		return err
	}
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	many := len(st.Repos) > 1
	var joins, merged []string
	for _, r := range info.Repos {
		if many {
			fmt.Fprintf(a.out, "\n%s\n", r.Name)
		}
		if r.AlreadyMerged {
			fmt.Fprintf(a.out, "The code is already in %s, only recording it as merged.\n", r.Base)
			merged = append(merged, r.Base)
			continue
		}
		join := info.Branch + " into " + r.Base
		if many {
			join = r.Name + ": " + join
		}
		joins = append(joins, join)
		fmt.Fprintf(a.out, "Merge: %s -> %s\nCommits: %d\n", info.Branch, r.Base, r.Commits)
		a.critical(r.CriticalFiles)
		if r.BehindOrigin {
			fmt.Fprintf(a.out, "Note: local %s is behind origin according to the last git fetch.\n", r.Base)
		}
		if r.BaseMoved {
			fmt.Fprintf(a.out, "Note: %s has changed since the task started and nobody has tested the merged code.\n", r.Base)
		}
	}
	question := "Merge " + strings.Join(joins, ", ") + "?"
	if len(joins) == 0 {
		question = "Record the task as merged?"
	}
	if err := a.confirm(ctx, question); err != nil {
		return err
	}
	done, err := e.Merge(ctx, info)
	for _, m := range done {
		name := m.Base
		if many {
			name = m.Name + ": " + name
		}
		fmt.Fprintf(a.out, "Done, %s points to %s.\n", name, short(m.Commit))
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Nothing was pushed. To push:")
	for _, r := range st.Repos {
		if r.ToMerge() || r.MergeCommit != "" {
			fmt.Fprintf(a.out, "  git%s push origin %s\n", in(st, r.Worktree), quote(r.BaseBranch))
		}
	}
	return nil
}

func in(st state.State, dir string) string {
	if len(st.Repos) < 2 {
		return ""
	}
	return " -C " + quote(dir)
}

func (a *app) cancel(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx, "")
	if err != nil {
		return err
	}
	if err := e.Cancel(); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Interrupt requested. See the result with: flow status")
	return nil
}

func (a *app) resetLoops(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx, state.ActResetLoops)
	if err != nil {
		return err
	}
	if err := e.ResetLoops(ctx); err != nil {
		return err
	}
	return a.showState(ctx, e)
}

func (a *app) reset(ctx context.Context, force bool) error {
	if force {
		if err := a.needTerminal("reset --force"); err != nil {
			return err
		}
	}
	e, err := a.engine(ctx, state.ActReset)
	if err != nil {
		return err
	}
	if force {
		if err := e.Check(ctx, state.ActReset); err != nil {
			return err
		}
		if err := a.confirm(ctx, "Drop the task together with agent commits that did not reach the host?"); err != nil {
			return err
		}
	}
	if err := e.Reset(ctx, force); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Task archived. The code on the branch did not change.")
	return nil
}

func short(commit string) string { return commit[:min(len(commit), 12)] }

func quote(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-", r)
	}
	if strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (a *app) up(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx, "")
	if err != nil {
		return err
	}
	e.Output = a.logs
	if err := e.Up(ctx); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "\nThe container is running and meets the requirements.")
	return nil
}

func (a *app) down(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx, "")
	if err != nil {
		return err
	}
	if err := e.Down(ctx); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Container stopped.")
	return nil
}

func (a *app) trust(ctx context.Context, _ []string) error {
	if err := a.needTerminal("trust"); err != nil {
		return err
	}
	e, err := a.target(ctx, host.Target{Own: true})
	if err != nil {
		return err
	}
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	for i, r := range a.trustTargets(ctx, st) {
		if i > 0 {
			fmt.Fprintln(a.out)
		}
		if err := a.trustRepo(ctx, e, st, r); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) trustTargets(ctx context.Context, st state.State) []state.Repo {
	if a.task != "" {
		return st.Repos
	}
	dir, err := a.dir()
	if err != nil {
		return st.Repos
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return st.Repos
	}
	if repo, err := gitx.Find(ctx, dir); err == nil {
		for _, r := range st.Repos {
			if r.Worktree == repo.Root {
				return []state.Repo{r}
			}
		}
	}
	return st.Repos
}

func (a *app) trustRepo(ctx context.Context, e *engine.Engine, st state.State, r state.Repo) error {
	store := a.Trust(r)
	now, err := store.Files()
	if err != nil {
		return err
	}
	old, err := store.Approved(r.TrustHash)
	if err != nil {
		return err
	}
	if st.Phase == state.Idle {
		if old, err = store.Approved(now.Fingerprint()); err != nil {
			return err
		}
		if old == nil {
			if old, err = store.Latest(); err != nil {
				return err
			}
		}
	}
	if old != nil && old.Fingerprint() == now.Fingerprint() {
		fmt.Fprintln(a.out, "The configuration is already approved and has not changed.")
		return a.remember(ctx, r)
	}
	diff, err := trust.Diff(ctx, old, now)
	if err != nil {
		return err
	}
	access, err := now.HostAccess()
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, diff)
	if len(access) > 0 {
		fmt.Fprintln(a.out, "Settings that reach your computer:")
		for _, line := range access {
			fmt.Fprintln(a.out, "  "+line)
		}
	}
	if shared := now.SharedResources(); len(shared) > 0 {
		fmt.Fprintln(a.out, "Note: two tasks at once would collide on these container settings:")
		for _, line := range shared {
			fmt.Fprintln(a.out, "  "+line)
		}
	}
	if name, _ := now.Devcontainer(); name == "" {
		fmt.Fprintln(a.out, "Note: there is no devcontainer.json, so this repository can only be added to a task of another one.")
	}
	_, notes, err := trust.Features([]trust.Source{{Name: r.Name, Files: now}})
	if err != nil {
		return &engine.UsageError{Message: err.Error()}
	}
	for _, note := range notes {
		fmt.Fprintln(a.out, "Note:", note)
	}
	if now.HasInitializeCommand() {
		fmt.Fprintln(a.out, "Note: initializeCommand runs on your computer, outside the container, every time it starts. flow does not guard scripts outside .devcontainer that it runs, and the agent can change them. That is why flow up refuses until you set allow_unsafe_container in ~/.config/flow/config.json.")
	}
	if err := a.confirm(ctx, "Approve this configuration for "+r.Worktree+"?"); err != nil {
		return err
	}
	if err := e.ApproveTrust(ctx, r.Worktree, func() (string, error) { return store.Approve(now) }); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Approved.")
	return a.remember(ctx, r)
}

func (a *app) remember(ctx context.Context, r state.Repo) error {
	if err := a.Repos.Add(ctx, repos.Of(gitx.Repo{Common: r.CommonDir})); err != nil {
		return fmt.Errorf("the configuration is approved, but flow status --all will not show this repository: %w", err)
	}
	return nil
}

func (a *app) warnHooks(ctx context.Context, repo gitx.Repo) error {
	path, err := repo.HooksInWorkspace(ctx)
	if path != "" {
		fmt.Fprintf(a.out, "Note: core.hooksPath points to %s in the project. Check these files before you use your own git, because the agent can change them.\n", path)
	}
	return err
}
