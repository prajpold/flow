package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
)

type statusJSON struct {
	State   state.State    `json:"state"`
	Running bool           `json:"running"`
	Allowed []state.Action `json:"allowed"`
}

func (a *app) status(ctx context.Context, asJSON bool) error {
	e, err := a.engine(ctx, "")
	if err != nil {
		return err
	}
	if !asJSON {
		return a.showState(ctx, e)
	}
	st, running, err := e.Status(ctx)
	if err != nil {
		return err
	}
	out := statusJSON{State: st, Running: running, Allowed: []state.Action{}}
	if !running {
		out.Allowed = append(out.Allowed, st.Allowed()...)
	}
	return a.writeJSON(out)
}

func (a *app) writeJSON(v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := a.Stdout.Write(escapeControls(b.Bytes()))
	return err
}

func (a *app) statusAll(asJSON bool) error {
	if len(a.dirs) > 0 || a.task != "" {
		return &engine.UsageError{Message: "--all excludes --repo and --task"}
	}
	all, err := a.Repos.Collect(time.Now())
	if err != nil {
		return err
	}
	if asJSON {
		return a.writeJSON(all)
	}
	fmt.Fprint(a.out, describeAll(all))
	return nil
}

func describeAll(all repos.Overview) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if len(all.Repos) == 0 {
		line("flow does not know any repository yet. Add one with: flow trust")
	}
	if !all.LimitUntil.IsZero() {
		line("The subscription limit is used up, shared by all tasks. Try again after: %s\n", localTime(all.LimitUntil))
	}
	for i, r := range all.Repos {
		if i > 0 {
			line("")
		}
		line("%s (%s)", r.Label, r.Path)
		if !r.Available {
			line("  Unavailable: the repository directory is gone. The task state is kept.")
		}
		if len(r.Tasks) == 0 {
			line("  No tasks.")
		}
		for _, t := range r.Tasks {
			line("  %s %s", t.State.Label(), t.State.Branch)
			line("    Task: %s", t.State.Slug)
			if folder := t.State.Main().Worktree; folder != r.Path {
				line("    Directory: %s", folder)
			}
			if len(t.State.Repos) > 1 {
				line("    Repositories: %s", repoNames(t.State))
			}
			switch {
			case !r.Available:
			case t.WorkspaceMissing:
				line("    The task directory is gone.")
			case t.Running && t.State.Run.Queued:
				line("    Waiting for a free place, other tasks are working.")
			case t.Running:
				line("    Work in progress.")
			case t.State.Phase.Working():
				line("    The previous flow process was killed. Next: flow resume")
			default:
				if n := next(t.State); n != "" {
					line("    Next: %s", n)
				}
			}
		}
	}
	for _, err := range all.Errors {
		line("\nError: %s", err)
	}
	return b.String()
}

func repoNames(st state.State) string {
	var out []string
	for _, r := range st.Repos {
		out = append(out, r.Name)
	}
	return strings.Join(out, ", ")
}

func localTime(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

func escapeControls(data []byte) []byte {
	var b bytes.Buffer
	for _, r := range string(data) {
		if r != '\n' && r <= 0xffff && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.Bytes()
}

func (a *app) showState(ctx context.Context, e *engine.Engine) error {
	st, running, err := e.Status(ctx)
	if err != nil {
		return err
	}
	fmt.Fprint(a.out, describe(st, running))
	return nil
}

func describe(st state.State, running bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if st.Branch == "" {
		line("%s", st.Label())
		line("HEAD does not point to a branch, switch to the task branch.")
		return b.String()
	}
	line("%s %s", st.Label(), st.Branch)
	if st.Phase == state.AutoReview && st.Step != "" {
		line("Step: %s, round %d", st.Step, st.Round)
	}
	if st.Phase == state.Blocked {
		line("Reason: %s", st.Blocked.Message)
		if t := st.Blocked.RetryAfter; !t.IsZero() {
			line("Try again after: %s", localTime(t))
		}
	}
	for _, r := range st.Repos {
		switch {
		case len(st.Repos) == 1 && r.MergeCommit != "":
			line("Merged: %s", short(r.MergeCommit))
		case len(st.Repos) == 1:
		case r.MergeCommit != "":
			line("%s: %s, merged %s", r.Name, r.Worktree, short(r.MergeCommit))
		default:
			line("%s: %s", r.Name, r.Worktree)
		}
	}
	switch {
	case running && st.Run.Queued:
		line("Waiting for a free place, other tasks are working. Interrupt it with: flow cancel")
	case running:
		line("Work in progress. Interrupt it with: flow cancel")
	case st.Phase.Working():
		line("The previous flow process was killed. Next: flow resume")
	default:
		if n := next(st); n != "" {
			line("Next: %s", n)
		}
	}
	return b.String()
}

func next(st state.State) string {
	allowed := st.Allowed()
	if len(allowed) == 0 {
		return ""
	}
	a := allowed[0]
	if slices.Contains(allowed, state.ActResume) {
		a = state.ActResume
	}
	cmd := "flow " + string(a)
	if a == state.ActPlan {
		cmd += ` "<description>"`
	}
	if st.Blocked != nil && a == state.ActResume {
		switch st.Blocked.Reason {
		case state.AuthError:
			return "flow login, then " + cmd
		case state.TrustChanged:
			return "flow trust, then " + cmd
		}
	}
	return cmd
}
