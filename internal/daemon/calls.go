package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
)

const (
	logLines = 400
	logBytes = 128 << 10
	logPoll  = 300 * time.Millisecond
	logWait  = 10 * time.Second
)

type call func(ctx context.Context, raw json.RawMessage) (any, error)

func typed[T any](fn func(ctx context.Context, args T) (any, error)) call {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var args T
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, api.Usage("the request is not readable: " + err.Error())
		}
		return fn(ctx, args)
	}
}

func (s *Server) calls() map[string]call {
	onTask := func(fn func(ctx context.Context, e *engine.Engine) (any, error)) call {
		return typed(func(ctx context.Context, a api.Target) (any, error) {
			e, err := s.task(ctx, a.Task, nil)
			if err != nil {
				return nil, err
			}
			return fn(ctx, e)
		})
	}
	file := func(name string) call {
		return onTask(func(_ context.Context, e *engine.Engine) (any, error) { return e.Store.Task(e.Slug).Read(name) })
	}
	return map[string]call{
		api.CallTask: typed(func(ctx context.Context, a api.Target) (any, error) {
			e, err := s.Engine(ctx, host.Target{Task: a.Task, Action: a.Action})
			if err != nil {
				return nil, err
			}
			t := api.Task{Allowed: []api.Action{}}
			if t.State, t.Running, err = e.Status(ctx); err == nil && !t.Running {
				t.Allowed = append(t.Allowed, t.State.Allowed()...)
			}
			return t, err
		}),
		api.CallTasks: typed(func(context.Context, struct{}) (any, error) {
			return repos.Tasks(s.Host.Store(), time.Now())
		}),
		api.CallPlan: onTask(func(ctx context.Context, e *engine.Engine) (any, error) {
			v, found, err := e.PlanView(ctx)
			if err != nil || found {
				return api.PlanData{View: v}, err
			}
			text, err := e.Store.Task(e.Slug).Read(state.LegacyPlanFile)
			return api.PlanData{Old: text}, err
		}),
		api.CallPlanFile:   file(state.PlanFile),
		api.CallReviewText: file(state.ReviewFile),
		api.CallCode:       onTask(func(ctx context.Context, e *engine.Engine) (any, error) { return e.Code(ctx) }),
		api.CallNotes:      onTask(func(_ context.Context, e *engine.Engine) (any, error) { return e.Notes() }),
		api.CallSaveNote: typed(func(ctx context.Context, a api.SaveNote) (any, error) {
			e, err := s.task(ctx, a.Task, nil)
			if err != nil {
				return nil, err
			}
			defer s.kick()
			return e.SaveNote(ctx, a.Note)
		}),
		api.CallDraft: typed(func(ctx context.Context, a api.SaveDraft) (any, error) {
			e, err := s.task(ctx, a.Task, nil)
			if err != nil {
				return nil, err
			}
			defer s.kick()
			return e.Draft(ctx, a.Comment)
		}),
		api.CallSentNotes: onTask(func(_ context.Context, e *engine.Engine) (any, error) { return e.Store.Task(e.Slug).SentNotes(), nil }),
		api.CallReviews:   onTask(func(_ context.Context, e *engine.Engine) (any, error) { return e.Store.Task(e.Slug).Reviews(), nil }),
		api.CallSaveReview: typed(func(ctx context.Context, a api.SaveReview) (any, error) {
			e, err := s.task(ctx, a.Task, nil)
			if err != nil {
				return nil, err
			}
			if a.Change.Pages != nil || a.Change.Seen != nil || a.Change.NotSeen != "" {
				defer s.kick()
			}
			return e.SaveReview(ctx, a.Change)
		}),
		api.CallLog:    typed(s.tail),
		api.CallCancel: typed(s.cancel),
		api.CallRepos:  typed(s.repositories),
		api.CallRepo: typed(func(ctx context.Context, a api.Named) (any, error) {
			return s.Host.Repo(ctx, a.Name)
		}),
		api.CallRemovable: typed(func(ctx context.Context, a api.Named) (any, error) {
			return s.Host.RemovableRepo(ctx, a.Name)
		}),
		api.CallFiles: typed(func(_ context.Context, a api.File) (any, error) {
			if err := s.knownRepo(a.RepoID); err != nil {
				return nil, err
			}
			return s.Host.Files(a.RepoID)
		}),
		api.CallSetFile: typed(func(_ context.Context, a api.File) (any, error) {
			if err := s.knownRepo(a.RepoID); err != nil {
				return nil, err
			}
			return nil, s.Host.SetFile(a.RepoID, a.Name, bytes.NewReader(a.Content))
		}),
		api.CallRemoveFile: typed(func(_ context.Context, a api.File) (any, error) {
			if err := s.knownRepo(a.RepoID); err != nil {
				return nil, err
			}
			return nil, s.Host.RemoveFile(a.RepoID, a.Name)
		}),
		api.CallSandbox: typed(func(ctx context.Context, _ struct{}) (any, error) { return s.Host.SandboxStatus(ctx) }),
		api.CallDoctor:  typed(func(ctx context.Context, _ struct{}) (any, error) { return s.doctor(ctx) }),
		api.CallCheckConfig: typed(func(context.Context, struct{}) (any, error) {
			_, err := s.Host.Config()
			return nil, err
		}),
	}
}

func (s *Server) knownRepo(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return api.Usage("the request names no repository")
	}
	return nil
}

func (s *Server) doctor(ctx context.Context) ([]api.Check, error) {
	out := []api.Check{}
	for _, name := range []string{cmp.Or(s.Host.Sbx.Program, "sbx"), "gh", "git"} {
		c := api.Check{Name: filepath.Base(name) + " program"}
		path, err := exec.LookPath(name)
		if c.Detail = path; err != nil {
			c.Problem = "the flow daemon does not find it: " + err.Error()
		}
		out = append(out, c)
	}
	for _, r := range s.Host.Doctor(ctx) {
		c := api.Check{Name: r.Name}
		if r.Err != nil {
			c.Problem, c.Sandbox = r.Err.Error(), errors.Is(r.Err, engine.ErrSandbox)
		}
		out = append(out, c)
	}
	return out, ctx.Err()
}

func (s *Server) tail(ctx context.Context, a api.LogRequest) (any, error) {
	if a.Name != api.AgentLog && a.Name != api.TestsLog {
		return nil, api.Usage("there is no such log")
	}
	e, err := s.task(ctx, a.Task, nil)
	if err != nil {
		return nil, err
	}
	task := e.Store.Task(e.Slug)
	until := time.Now().Add(logWait)
	for {
		stamp := "none"
		if info, err := os.Stat(task.Path(a.Name)); err == nil {
			stamp = fmt.Sprint(info.Size(), info.ModTime().UnixNano())
		}
		if stamp != a.Seen || time.Now().After(until) {
			text, err := task.Tail(a.Name, logLines, logBytes)
			return api.LogText{Text: text, Stamp: stamp}, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(logPoll):
		}
	}
}

func (s *Server) cancel(ctx context.Context, a api.Target) (any, error) {
	if a.Task == "" {
		e, err := s.Engine(ctx, host.Target{})
		creating := s.creating()
		if err != nil && len(creating) != 1 {
			return nil, err
		}
		if err == nil {
			_, running, statusErr := e.Status(ctx)
			if statusErr != nil {
				return nil, statusErr
			}
			if running || len(creating) != 1 {
				creating = []string{e.Slug}
			}
		}
		a.Task = creating[0]
	}
	mine, err := s.interrupt(a.Task, nil)
	if err != nil || len(mine) > 0 {
		return nil, err
	}
	e, err := s.task(ctx, a.Task, nil)
	if err != nil {
		return nil, err
	}
	return nil, e.Cancel()
}

func (s *Server) creating() (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.ops {
		if w, active := o.work(); active && o.kind == api.KindCreate && w.Task == "" {
			out = append(out, w.ID)
		}
	}
	return out
}

func (s *Server) repositories(ctx context.Context, a api.RepoQuery) (any, error) {
	c := s.Host.Catalog()
	known, err := c.Load()
	if err != nil {
		return nil, err
	}
	out := api.RepoAnswer{}
	if !a.Local && (a.Fresh || known.Stale(c.Now())) {
		fresh, err := c.Refresh(ctx)
		switch {
		case err == nil:
			known = fresh
		case ctx.Err() != nil:
			return nil, ctx.Err()
		default:
			out.Problem = err.Error()
		}
		defer s.kick()
	}
	out.List, out.Listed, out.Visible = known.Entries(), known.FetchedAt, len(known.GitHub)
	return out, nil
}
