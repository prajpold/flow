package tui

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
)

type Item struct {
	Name    string
	Label   string
	State   state.State
	Running bool
	Gone    bool
}

type Overview struct {
	Items  []Item
	Repos  []repos.Status
	Errors []string
}

type Backend interface {
	Overview() (Overview, error)
	PlannedDir(r repos.Repo, description string) (string, error)
	Create(ctx context.Context, dirs []string, description string) (slug string, warnings []string, plan func() error, err error)
	Act(ctx context.Context, slug string, action state.Action, text string) error
	Cancel(slug string) error
	Plan(slug string) (string, error)
	Notes(slug string) ([]state.Note, error)
	SaveNotes(slug string, notes []state.Note) error
	Code(ctx context.Context, slug string) ([]engine.RepoCode, error)
	Preview(ctx context.Context, slug string) (engine.MergeInfo, error)
	Merge(ctx context.Context, slug string, info engine.MergeInfo) ([]engine.Merged, error)
	Log(slug, name string) (string, error)
	LastRepos() []string
	SaveLastRepos(ids []string) error
}

type Real struct {
	Host  host.Host
	Index repos.Index
}

const (
	settingsFile = "tui.json"
	logLines     = 400
	logBytes     = 128 << 10
	nameBytes    = 200
)

func (r Real) task(slug string) state.Task { return r.Host.Store().Task(slug) }

func (r Real) Overview() (Overview, error) {
	all, err := r.Index.Collect(time.Now())
	if err != nil {
		return Overview{}, err
	}
	out := Overview{Repos: all.Repos, Errors: all.Errors}
	for _, repo := range all.Repos {
		for _, t := range repo.Tasks {
			if t.State.Phase.Working() && !t.Running {
				if t, err = r.again(t); err != nil {
					return Overview{}, err
				}
			}
			text, err := r.task(t.State.Slug).Read(state.TaskFile)
			if err != nil {
				return Overview{}, err
			}
			name, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
			if len(name) > nameBytes {
				name = strings.ToValidUTF8(name[:nameBytes], "")
			}
			if name == "" {
				name = t.State.Branch
			}
			out.Items = append(out.Items, Item{Name: name, Label: repo.Label, State: t.State, Running: t.Running, Gone: t.WorkspaceMissing})
		}
	}
	return out, nil
}

func (r Real) again(t repos.Task) (repos.Task, error) {
	var err error
	if t.State, err = r.task(t.State.Slug).Load(); err != nil {
		return t, err
	}
	_, t.Running, err = r.Host.Store().LockOwner(t.State.Slug)
	return t, err
}

func (r Real) PlannedDir(repo repos.Repo, description string) (string, error) {
	return r.Host.PlannedDir(repo, description)
}

func (r Real) Create(ctx context.Context, dirs []string, description string) (string, []string, func() error, error) {
	c, err := r.Host.NewTask(ctx, host.NewTask{Dirs: dirs, Description: description})
	if err != nil {
		return "", nil, nil, err
	}
	return c.Slug, c.Warnings, func() error { return errors.Join(c.Plan(ctx, description), c.Discard(ctx)) }, nil
}

func (r Real) Act(ctx context.Context, slug string, action state.Action, text string) error {
	e, err := r.Host.Task(slug)
	if err != nil {
		return err
	}
	switch action {
	case state.ActApprove:
		return e.Approve(ctx)
	case state.ActReplan:
		return e.Replan(ctx, text)
	case state.ActRework:
		return e.Rework(ctx, text)
	case state.ActResume:
		return e.Retry(ctx, text)
	}
	return errors.New("unknown action " + string(action))
}

func (r Real) Cancel(slug string) error {
	e, err := r.Host.Task(slug)
	if err != nil {
		return err
	}
	return e.Cancel()
}

func (r Real) Plan(slug string) (string, error) { return r.task(slug).Read(state.PlanFile) }

func (r Real) Notes(slug string) ([]state.Note, error) { return r.task(slug).Notes() }

func (r Real) SaveNotes(slug string, notes []state.Note) error { return r.task(slug).SaveNotes(notes) }

func (r Real) Code(ctx context.Context, slug string) ([]engine.RepoCode, error) {
	e, err := r.Host.Task(slug)
	if err != nil {
		return nil, err
	}
	return e.Code(ctx)
}

func (r Real) Preview(ctx context.Context, slug string) (engine.MergeInfo, error) {
	e, err := r.Host.Task(slug)
	if err != nil {
		return engine.MergeInfo{}, err
	}
	return e.AcceptPreview(ctx)
}

func (r Real) Merge(ctx context.Context, slug string, info engine.MergeInfo) ([]engine.Merged, error) {
	e, err := r.Host.Task(slug)
	if err != nil {
		return nil, err
	}
	return e.AcceptAndMerge(ctx, info)
}

func (r Real) Log(slug, name string) (string, error) {
	return r.task(slug).Tail(name, logLines, logBytes)
}

type settings struct {
	Repos []string `json:"repos"`
}

func (r Real) LastRepos() []string {
	text, err := state.Task{Dir: r.Index.Root}.Read(settingsFile)
	if err != nil {
		return nil
	}
	var s settings
	if json.Unmarshal([]byte(text), &s) != nil {
		return nil
	}
	return s.Repos
}

func (r Real) SaveLastRepos(ids []string) error {
	data, err := json.Marshal(settings{Repos: ids})
	if err != nil {
		return err
	}
	return state.Task{Dir: r.Index.Root}.Write(settingsFile, append(data, '\n'))
}
