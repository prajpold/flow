package repos

import (
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/state"
)

type Overview struct {
	LimitUntil time.Time `json:"usage_limit_until,omitzero"`
	Tasks      []Task    `json:"tasks"`
	Errors     []string  `json:"errors"`
}

type Task struct {
	State   state.State    `json:"state"`
	Running bool           `json:"running"`
	Allowed []state.Action `json:"allowed"`
}

func (t Task) Names() string {
	var out []string
	for _, r := range t.State.Repos {
		out = append(out, r.Name)
	}
	return strings.Join(out, ", ")
}

func Tasks(store state.Store, now time.Time) (Overview, error) {
	slugs, err := store.Slugs()
	if err != nil {
		return Overview{}, err
	}
	all := Overview{Tasks: []Task{}, Errors: []string{}}
	for _, slug := range slugs {
		t, err := load(store, slug)
		if err != nil {
			all.Errors = append(all.Errors, err.Error())
			continue
		}
		if t.State.Phase == state.Idle && t.State.Sandbox == "" {
			continue
		}
		b := t.State.Blocked
		if b != nil && b.Reason == state.UsageLimit && b.RetryAfter.After(now) && b.RetryAfter.After(all.LimitUntil) {
			all.LimitUntil = b.RetryAfter
		}
		all.Tasks = append(all.Tasks, t)
	}
	slices.SortStableFunc(all.Tasks, func(a, b Task) int { return b.State.UpdatedAt.Compare(a.State.UpdatedAt) })
	return all, nil
}

func load(store state.Store, slug string) (t Task, err error) {
	if t.State, err = store.Task(slug).Load(); err != nil {
		return Task{}, err
	}
	t.State.Slug, t.Allowed = slug, []state.Action{}
	if _, t.Running, err = store.LockOwner(slug); err != nil {
		return Task{}, err
	}
	if !t.Running {
		t.Allowed = append(t.Allowed, t.State.Allowed()...)
	}
	return t, nil
}
