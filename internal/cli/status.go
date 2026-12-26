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

	"github.com/prajpold/flow/internal/api"
)

func (a *app) status(ctx context.Context, asJSON bool) error {
	t, err := a.target(ctx, "")
	if err != nil {
		return err
	}
	if asJSON {
		return a.writeJSON(t)
	}
	fmt.Fprint(a.out, describe(t.State, t.Running))
	return nil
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

func (a *app) statusAll(ctx context.Context, asJSON bool) error {
	if a.task != "" {
		return api.Usage("--all excludes --task")
	}
	var all api.TaskList
	if err := a.call(ctx, api.CallTasks, nil, &all); err != nil {
		return err
	}
	if asJSON {
		return a.writeJSON(all)
	}
	fmt.Fprint(a.out, describeAll(all))
	return nil
}

func describeAll(all api.TaskList) string {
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

func (a *app) showState(ctx context.Context, slug string) error {
	var t api.Task
	if err := a.callTask(ctx, slug, "", &t); err != nil {
		return err
	}
	fmt.Fprint(a.out, describe(t.State, t.Running))
	return nil
}

func describe(st api.State, running bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("%s %s", st.Label(), st.Branch)
	if st.Title != "" {
		line("Title: %s", st.Title)
	}
	if st.Phase == api.AutoReview && st.Step != "" {
		line("Step: %s, round %d", st.Step, st.Round)
	}
	if st.Phase == api.Blocked {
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

func progress(st api.State, running bool) string {
	switch {
	case running && st.Run.Queued:
		return "Waiting for a free place, other tasks are working. Interrupt it with: flow cancel"
	case running && (st.Phase == api.Idle || st.Unprepared):
		return "Preparing the sandbox. Interrupt it with: flow cancel"
	case running:
		return "Work in progress. Interrupt it with: flow cancel"
	case st.Phase.Working() && !st.Legacy():
		return "The previous flow process was killed. Next: flow resume"
	}
	return "Next: " + next(st)
}

func next(st api.State) string {
	allowed := st.Allowed()
	if len(allowed) == 0 {
		return `flow plan "<description>"`
	}
	a := allowed[0]
	if slices.Contains(allowed, api.ActResume) {
		a = api.ActResume
	}
	cmd := "flow " + string(a)
	if st.Blocked != nil && a == api.ActResume {
		switch st.Blocked.Reason {
		case api.AuthError:
			return "flow login, then " + cmd
		case api.EnvError:
			return "flow doctor, then " + cmd
		case api.AgentPaused:
			return cmd + ` "<answer>"`
		case api.PlanInvalid:
			return cmd + ` "<hint>"`
		}
	}
	return cmd
}
