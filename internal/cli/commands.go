package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/state"
)

func (a *app) addCommands(root *cobra.Command) {
	var asJSON, planJSON, all, forceDone, forceReset bool
	var ports []int
	var n host.NewTask

	status := command("status [--all] [--json]", "shows the task state and the next step", 0, 0,
		func(ctx context.Context, _ []string) error {
			if all {
				return a.statusAll(asJSON)
			}
			return a.status(ctx, asJSON)
		})
	status.Flags().BoolVar(&all, "all", false, "shows all tasks")
	status.Flags().BoolVar(&asJSON, "json", false, "prints the state as JSON")

	done := command("done [--force]", "records your approval of the code, without merging", 0, 0,
		func(ctx context.Context, _ []string) error { return a.done(ctx, forceDone) })
	done.Flags().BoolVar(&forceDone, "force", false, "accepts code other than the code that passed tests and review")

	reset := command("reset [--force]", "archives the task and returns to IDLE without changing the code", 0, 0,
		func(ctx context.Context, _ []string) error { return a.reset(ctx, forceReset) })
	reset.Flags().BoolVar(&forceReset, "force", false, "drops agent work that did not leave the sandbox")

	plan := command(`plan "<description>" [--repo <name>]... [--branch <name>]`, "starts a task on its own branch: the agent prepares a plan", 1, 1,
		func(ctx context.Context, args []string) error {
			n.Description = args[0]
			return a.plan(ctx, n)
		})
	plan.Flags().StringArrayVar(&n.Repos, "repo", nil, "uses this repository, name or owner/name, repeat it for several, the first one is the main one")
	plan.Flags().StringVar(&n.Branch, "branch", "", "names the task branch, by default the name comes from the description")

	showPlan := command("show-plan [--json]", "prints the plan with its evidence and comments", 0, 0,
		func(ctx context.Context, _ []string) error { return a.showPlan(ctx, planJSON) })
	showPlan.Flags().BoolVar(&planJSON, "json", false, "prints the saved plan as JSON")

	shell := command("shell [--port <number>]...", "opens a shell in the sandbox of the task", 0, 0,
		func(ctx context.Context, _ []string) error { return a.shell(ctx, ports) })
	shell.Flags().IntSliceVar(&ports, "port", nil, "publishes this sandbox port on 127.0.0.1 while the shell is open")

	login := command("login", "logs Claude Code in with your subscription", 0, 0, a.login)
	login.AddCommand(command("github", "logs gh in to GitHub", 0, 0, a.loginGitHub))

	root.AddCommand(
		login,
		command("doctor", "checks the setup and the isolation of the sandbox", 0, 0, a.doctor),
		a.repoCommand(),
		a.filesCommand(),
		a.sandboxCommand(),
		plan,
		showPlan,
		command(`replan ["<notes>"]`, "sends the plan back with your comments", 0, 1,
			func(ctx context.Context, args []string) error {
				return a.work(ctx, state.ActReplan, func(e *engine.Engine) error { return e.Replan(ctx, strings.Join(args, ""), nil) })
			}),
		command("approve", "accepts the plan: implementation, tests, review and fixes", 0, 0,
			func(ctx context.Context, _ []string) error {
				return a.work(ctx, state.ActApprove, func(e *engine.Engine) error {
					v, _, err := e.PlanView(ctx)
					if err != nil {
						return err
					}
					return e.Approve(ctx, api.PlanData{View: v}.Ref())
				})
			}),
		command("verify", "repeats tests and review, for example after a manual fix", 0, 0,
			func(ctx context.Context, _ []string) error {
				return a.work(ctx, state.ActVerify, func(e *engine.Engine) error { return e.Verify(ctx) })
			}),
		command("review", "shows the changes for your review", 0, 0, a.review),
		shell,
		command(`rework ["<notes>"]`, "asks the agent for fixes based on your notes", 0, 1,
			func(ctx context.Context, args []string) error {
				return a.work(ctx, state.ActRework, func(e *engine.Engine) error { return e.Rework(ctx, strings.Join(args, ""), nil) })
			}),
		done,
		command("merge", "merges the approved code into the base branch on GitHub", 0, 0, a.merge),
		command("push", "sends the approved branch to GitHub for a pull request", 0, 0, a.push),
		command(`resume ["<hint>"]`, "resumes stopped work, with an optional hint for the agent", 0, 1,
			func(ctx context.Context, args []string) error {
				return a.work(ctx, state.ActResume, func(e *engine.Engine) error { return e.Resume(ctx, strings.Join(args, "")) })
			}),
		command("cancel", "interrupts running work, also from another terminal", 0, 0, a.cancel),
		command("reset-loops", "gives the task a new fix limit", 0, 0, a.resetLoops),
		reset,
		command("clean", "removes a merged, pushed or reset task from the sandbox", 0, 0, a.clean),
		status,
		command("tui", "opens the full-screen interface", 0, 0, a.tui),
	)
}

func (a *app) tui(ctx context.Context, _ []string) error {
	if err := a.needTerminal("tui"); err != nil {
		return err
	}
	if _, err := a.Host.Config(); err != nil {
		return err
	}
	return a.TUI(ctx)
}

func (a *app) plan(ctx context.Context, n host.NewTask) error {
	if a.task != "" {
		return &engine.UsageError{Message: "flow plan always starts a new task, so it excludes --task; to change a plan run: flow replan"}
	}
	n.Progress = func(text string) { fmt.Fprintln(a.err, text) }
	c, err := a.New(ctx, n)
	if err != nil {
		return err
	}
	for _, w := range c.Warnings {
		fmt.Fprintln(a.err, "Note:", w)
	}
	fmt.Fprintf(a.out, "Task %s\n", c.Slug)
	err = a.runWork(ctx, c.Engine, func(e *engine.Engine) error { return e.Plan(ctx, n.Description) })
	return errors.Join(err, c.Discard(ctx))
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
	fmt.Fprintf(a.out, "The task is removed from the sandbox. Branch %s in flow and the task archive stay.\n", st.Branch)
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
	defer host.KeepAwake()()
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
	text := ""
	switch st.Phase {
	case state.PlanReview:
		text, err = a.planText(ctx, e)
	case state.HumanReview:
		text, err = e.Store.Task(st.Slug).Read(state.ReviewFile)
	}
	if err != nil {
		return err
	}
	if text != "" {
		fmt.Fprintf(a.out, "\n%s\n", strings.TrimSpace(text))
	}
	fmt.Fprint(a.out, "\n"+describe(st, running))
	return nil
}

func (a *app) planText(ctx context.Context, e *engine.Engine) (string, error) {
	v, found, err := e.PlanView(ctx)
	if err != nil || found {
		return v.Text(), err
	}
	return e.Store.Task(e.Slug).Read(state.LegacyPlanFile)
}

func (a *app) showPlan(ctx context.Context, asJSON bool) error {
	e, err := a.engine(ctx, state.ActShowPlan)
	if err != nil {
		return err
	}
	if asJSON {
		data, err := e.Store.Task(e.Slug).Read(state.PlanFile)
		if err != nil {
			return err
		}
		if data == "" {
			return &engine.UsageError{Message: "there is no plan in the current format"}
		}
		_, err = a.Stdout.Write(escapeControls([]byte(data)))
		return err
	}
	text, err := a.planText(ctx, e)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return &engine.UsageError{Message: "there is no plan yet"}
	}
	fmt.Fprintln(a.out, strings.TrimSpace(text))
	return nil
}

func (a *app) review(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx, state.ActReview)
	if err != nil {
		return err
	}
	code, err := e.Code(ctx)
	if err != nil {
		return err
	}
	many := len(code) > 1
	code = slices.DeleteFunc(code, func(c engine.RepoCode) bool { return len(c.Files) == 0 })
	if len(code) == 0 {
		fmt.Fprintln(a.out, "There are no changes.")
		return nil
	}
	var diff strings.Builder
	for _, c := range code {
		if many {
			fmt.Fprintln(a.out, c.Name)
			fmt.Fprintf(&diff, "%s\n\n", c.Name)
		}
		a.critical(c.Critical)
		diff.WriteString(strings.TrimRight(c.Diff, "\n") + "\n\n")
	}
	if err := a.page(ctx, diff.String()); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Send notes to the agent with: flow rework \"<notes>\"\nAccept the code with: flow done")
	return nil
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
	if err := a.confirm(ctx, fmt.Sprintf("Accept the code on branch %s? Nothing goes to GitHub yet.", st.Branch)); err != nil {
		return err
	}
	if err := e.Done(ctx, force, st.Commits()); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Approval recorded. Now you can:\n  merge the code on GitHub:                    flow merge\n  or send the branch and open a pull request:  flow push")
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
	var joins []string
	for _, r := range info.Repos {
		if r.AlreadyMerged {
			fmt.Fprintf(a.out, "\n%s\nThe code is already in %s on GitHub, only recording it as merged.\n", r.Name, r.Base)
			continue
		}
		joins = append(joins, fmt.Sprintf("%s: %s into %s", r.Name, info.Branch, r.Base))
		fmt.Fprintf(a.out, "\n%s\nMerge: %s -> %s\nCommits: %d\n", r.Name, info.Branch, r.Base, r.Commits)
		a.critical(r.CriticalFiles)
		if r.BaseMoved {
			fmt.Fprintf(a.out, "Note: %s has changed since the task started and nobody has tested the merged code.\n", r.Base)
		}
	}
	question := "Merge and send to GitHub: " + strings.Join(joins, ", ") + "?"
	if len(joins) == 0 {
		question = "Record the task as merged?"
	}
	if err := a.confirm(ctx, question); err != nil {
		return err
	}
	done, err := e.Merge(ctx, info)
	for _, m := range done {
		fmt.Fprintf(a.out, "Done, %s: %s on GitHub points to %s.\n", m.Name, m.Base, short(m.Commit))
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Remove the task from the sandbox with: flow clean")
	return nil
}

func (a *app) push(ctx context.Context, _ []string) error {
	if err := a.needTerminal("push"); err != nil {
		return err
	}
	e, err := a.engine(ctx, state.ActPush)
	if err != nil {
		return err
	}
	info, err := e.PushPreview(ctx)
	if err != nil {
		return err
	}
	var names []string
	for _, r := range info.Repos {
		names = append(names, r.Name)
		fmt.Fprintf(a.out, "\n%s\nBranch: %s\nCommits: %d\n", r.Name, info.Branch, r.Commits)
		a.critical(r.CriticalFiles)
		if !r.Verified {
			fmt.Fprintln(a.out, "Note: this code did not pass tests and review.")
		}
	}
	if err := a.confirm(ctx, fmt.Sprintf("Send branch %s to GitHub: %s?", info.Branch, strings.Join(names, ", "))); err != nil {
		return err
	}
	done, err := e.Push(ctx, info)
	for _, r := range done {
		fmt.Fprintf(a.out, "Done, %s. Open a pull request: %s\n", r.Name, r.URL)
	}
	return err
}

func (a *app) shell(ctx context.Context, ports []int) error {
	in, out, errOut, err := a.files("shell")
	if err != nil {
		return err
	}
	e, err := a.engine(ctx, state.ActShell)
	if err != nil {
		return err
	}
	a.child.Store(true)
	defer a.child.Store(false)
	return e.Shell(ctx, ports, in, out, errOut)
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
		if err := a.confirm(ctx, "Drop the task together with agent commits that did not leave the sandbox?"); err != nil {
			return err
		}
	}
	if err := e.Reset(ctx, force); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Task archived. The code on the branch did not change. Remove the task from the sandbox with: flow clean")
	return nil
}

func short(commit string) string { return commit[:min(len(commit), 12)] }
