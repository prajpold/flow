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
	if a.task != "" {
		return &engine.UsageError{Message: "--all excludes --task"}
	}
	all, err := repos.Tasks(a.Host.Store(), time.Now())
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
	if len(all.Tasks) == 0 {
		line("There are no tasks. Start one with: flow plan \"<description>\" --repo <name>")
	}
	if !all.LimitUntil.IsZero() {
		line("The subscription limit is used up, shared by all tasks. Try again after: %s\n", localTime(all.LimitUntil))
	}
	for i, t := range all.Tasks {
		if i > 0 {
			line("")
		}
		line("%s %s", t.State.Label(), t.State.Slug)
		if t.State.Title != "" {
			line("  %s", t.State.Title)
		}
		line("  Repositories: %s", t.Names())
		line("  %s", progress(t.State, t.Running))
	}
	for _, err := range all.Errors {
		line("\nError: %s", err)
	}
	return b.String()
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
	line("%s %s", st.Label(), st.Branch)
	if st.Title != "" {
		line("Title: %s", st.Title)
	}
	if st.Phase == state.AutoReview && st.Step != "" {
		line("Step: %s, round %d", st.Step, st.Round)
	}
	if st.Phase == state.Blocked {
		line("Reason: %s", st.Blocked.Message)
		if t := st.Blocked.RetryAfter; !t.IsZero() {
			line("Try again after: %s", localTime(t))
		}
	}
	line("Task: %s", st.Slug)
	for _, r := range st.Repos {
		switch {
		case r.MergeCommit != "":
			line("%s: merged into %s, %s", r.Name, r.BaseBranch, short(r.MergeCommit))
		case r.PushedCommit != "":
			line("%s: branch sent to GitHub, %s", r.Name, short(r.PushedCommit))
		default:
			line("%s: starts from %s", r.Name, r.BaseBranch)
		}
	}
	line("%s", progress(st, running))
	return b.String()
}

func progress(st state.State, running bool) string {
	switch {
	case running && st.Run.Queued:
		return "Waiting for a free place, other tasks are working. Interrupt it with: flow cancel"
	case running && st.Phase == state.Idle:
		return "Preparing the sandbox. Interrupt it with: flow cancel"
	case running:
		return "Work in progress. Interrupt it with: flow cancel"
	case st.Phase.Working() && !st.Legacy():
		return "The previous flow process was killed. Next: flow resume"
	}
	return "Next: " + next(st)
}

func next(st state.State) string {
	allowed := st.Allowed()
	if len(allowed) == 0 {
		return `flow plan "<description>"`
	}
	a := allowed[0]
	if slices.Contains(allowed, state.ActResume) {
		a = state.ActResume
	}
	cmd := "flow " + string(a)
	if st.Blocked != nil && a == state.ActResume {
		switch st.Blocked.Reason {
		case state.AuthError:
			return "flow login, then " + cmd
		case state.EnvError:
			return "flow doctor, then " + cmd
		case state.AgentPaused:
			return cmd + ` "<answer>"`
		case state.PlanInvalid:
			return cmd + ` "<hint>"`
		}
	}
	return cmd
}
