package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/prajpold/flow/internal/api"
)

type viewEnded struct{ message string }

func (e *viewEnded) Error() string { return e.message }
func (e *viewEnded) Is(target error) bool {
	return target == context.Canceled
}

func (a *app) connect(ctx context.Context) error {
	if a.linked {
		return nil
	}
	note, err := a.Client.Connect(ctx)
	if err != nil {
		return err
	}
	if note != "" {
		fmt.Fprintln(a.err, "Note:", note)
	}
	a.linked = true
	return nil
}

func (a *app) call(ctx context.Context, name string, args, out any) error {
	if err := a.connect(ctx); err != nil {
		return err
	}
	return a.Client.Call(ctx, name, args, out)
}

func (a *app) target(ctx context.Context, action api.Action) (t api.Task, err error) {
	return t, a.callTask(ctx, a.task, action, &t)
}

func (a *app) callTask(ctx context.Context, slug string, action api.Action, t *api.Task) error {
	return a.call(ctx, api.CallTask, api.Target{Task: slug, Action: action}, t)
}

func (a *app) run(ctx context.Context, kind api.Kind, args any, on func(api.Event)) (json.RawMessage, error) {
	if err := a.connect(ctx); err != nil {
		return nil, err
	}
	task, accepted := "", false
	raw, err := a.Client.Run(ctx, kind, args, func(e api.Event) {
		accepted = true
		if e.Task != "" {
			task = e.Task
		}
		if e.Progress != "" {
			fmt.Fprintln(a.err, e.Progress)
		}
		for _, w := range e.Warnings {
			fmt.Fprintln(a.err, "Note:", w)
		}
		if on != nil {
			on(e)
		}
		fmt.Fprint(a.logs, e.Output)
	})
	if err == nil || ctx.Err() == nil {
		return raw, err
	}
	if !accepted {
		return raw, &viewEnded{"interrupted, see whether anything has started with: flow status --all"}
	}
	if kind == api.KindRepoAdd || kind == api.KindRepoRemove || kind == api.KindSandboxReset || kind == api.KindSandboxStop {
		return raw, &viewEnded{"this view is closed, the work goes on in the background"}
	}
	command := "flow cancel"
	if task != "" {
		command += " --task " + task
	}
	return raw, &viewEnded{"this view is closed, the task goes on. Interrupt it with: " + command}
}

func (a *app) result(ctx context.Context, kind api.Kind, args, out any) error {
	raw, err := a.run(ctx, kind, args, nil)
	if len(raw) > 0 && string(raw) != "null" {
		err = errors.Join(err, json.Unmarshal(raw, out))
	}
	return err
}

func (a *app) act(ctx context.Context, act api.Act) error {
	_, err := a.run(ctx, api.KindAct, act, nil)
	return err
}

func (a *app) work(ctx context.Context, action api.Action, text string) error {
	t, err := a.target(ctx, action)
	if err != nil {
		return err
	}
	act := api.Act{Task: t.State.Slug, Action: action, Text: text}
	if action == api.ActApprove {
		var p api.PlanData
		if err := a.call(ctx, api.CallPlan, api.Target{Task: act.Task}, &p); err != nil {
			return err
		}
		act.Plan = p.Ref()
	}
	return a.finish(ctx, act.Task, a.act(ctx, act))
}

func (a *app) replan(ctx context.Context, text string, tracks int) error {
	t, err := a.target(ctx, api.ActReplan)
	if err != nil {
		return err
	}
	return a.finish(ctx, t.State.Slug, a.act(ctx, api.Act{Task: t.State.Slug, Action: api.ActReplan, Text: text, MaxTracks: tracks}))
}

func (a *app) finish(ctx context.Context, slug string, err error) error {
	if code := api.CodeOf(err); err != nil && code != api.CodeBlocked || slug == "" {
		return err
	}
	return errors.Join(err, a.outcome(ctx, slug))
}

func (a *app) outcome(ctx context.Context, slug string) error {
	var t api.Task
	if err := a.callTask(ctx, slug, "", &t); err != nil {
		return err
	}
	text, err := "", error(nil)
	switch t.State.Phase {
	case api.PlanReview:
		text, err = a.planText(ctx, slug)
	case api.HumanReview:
		err = a.call(ctx, api.CallReviewText, api.Target{Task: slug}, &text)
	}
	if err != nil {
		return err
	}
	if text != "" {
		fmt.Fprintf(a.out, "\n%s\n", strings.TrimSpace(text))
	}
	fmt.Fprint(a.out, "\n"+describe(t.State, t.Running))
	return nil
}

func (a *app) planText(ctx context.Context, slug string) (string, error) {
	var p api.PlanData
	if err := a.call(ctx, api.CallPlan, api.Target{Task: slug}, &p); err != nil {
		return "", err
	}
	if p.Old != "" {
		return p.Old, nil
	}
	return p.View.Text(), nil
}
