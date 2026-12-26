package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
)

const (
	outputLimit = 4 << 20
	keepFor     = 10 * time.Minute
	stopWithin  = time.Minute
)

type op struct {
	id    string
	kind  api.Kind
	since time.Time
	stop  context.CancelCauseFunc
	done  chan struct{}

	mu     sync.Mutex
	task   string
	text   string
	events []api.Event
	next   int
	size   int
	ended  time.Time
	wait   chan struct{}
}

func (o *op) add(e api.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if e.Task != "" {
		o.task = e.Task
	}
	if e.Progress != "" {
		o.text = e.Progress
	}
	e.N = o.next
	o.next++
	o.size += len(e.Output)
	o.events = append(o.events, e)
	for i := 0; o.size > outputLimit && i < len(o.events)-1; {
		if o.events[i].Output == "" {
			i++
			continue
		}
		o.size -= len(o.events[i].Output)
		o.events = slices.Delete(o.events, i, i+1)
	}
	if e.Done {
		o.ended = time.Now()
	}
	close(o.wait)
	o.wait = make(chan struct{})
}

func (o *op) from(n int) (events []api.Event, wait <-chan struct{}) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, e := range o.events {
		if e.N >= n {
			events = append(events, e)
		}
	}
	return events, o.wait
}

func (o *op) Write(data []byte) (int, error) {
	o.add(api.Event{Output: string(data)})
	return len(data), nil
}

func (o *op) work() (w api.Work, active bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return api.Work{ID: o.id, Kind: string(o.kind), Task: o.task, Text: o.text, Since: o.since}, o.ended.IsZero()
}

func sends(k api.Kind) bool { return k == api.KindMerge || k == api.KindAccept || k == api.KindPush }

func (s *Server) begin(start api.Start) (*op, error) {
	if start.ID == "" {
		return nil, api.Usage("the operation has no id")
	}
	run, err := s.operation(start)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.ops[start.ID]; old != nil {
		return old, nil
	}
	if s.closing || s.stopping {
		return nil, errClosing
	}
	for id, o := range s.ops {
		if _, active := o.work(); !active && time.Since(o.ended) > keepFor {
			delete(s.ops, id)
		}
	}
	ctx, cancel := context.WithCancelCause(s.workCtx)
	if sends(start.Kind) {
		ctx = context.WithoutCancel(ctx)
	}
	o := &op{id: start.ID, kind: start.Kind, since: time.Now().UTC(), stop: cancel, wait: make(chan struct{}), done: make(chan struct{})}
	s.ops[o.id] = o
	s.running.Go(func() {
		defer cancel(nil)
		defer host.KeepAwake()()
		s.log("%s started", o.kind)
		result, err := guarded(ctx, o, run)
		close(o.done)
		e := api.Event{Done: true, Error: engine.Wire(err)}
		if err == nil && result != nil {
			if e.Result, err = json.Marshal(result); err != nil {
				e.Error = engine.Wire(err)
			}
		} else if result != nil {
			e.Result, _ = json.Marshal(result)
		}
		s.refresh()
		o.add(e)
		w, _ := o.work()
		s.log("%s of %q ended after %s: %s", o.kind, w.Task, time.Since(o.since).Round(time.Second), api.CodeOf(err))
		s.kick()
	})
	s.kick()
	return o, nil
}

func guarded(ctx context.Context, o *op, run runner) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("internal error: %v", r)
		}
	}()
	return run(ctx, o)
}

type runner func(ctx context.Context, o *op) (any, error)

func with[T any](raw json.RawMessage, fn func(ctx context.Context, o *op, args T) (any, error)) (runner, error) {
	var args T
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, api.Usage("the request is not readable: " + err.Error())
	}
	return func(ctx context.Context, o *op) (any, error) { return fn(ctx, o, args) }, nil
}

func (s *Server) task(ctx context.Context, slug string, o *op) (*engine.Engine, error) {
	if slug == "" {
		return nil, api.Usage("the request names no task")
	}
	e, err := s.Engine(ctx, host.Target{Task: slug})
	if err != nil {
		return nil, err
	}
	e.Changed = s.kick
	if o != nil {
		o.add(api.Event{Task: slug})
		e.Output = o
	}
	return e, nil
}

func (s *Server) operation(start api.Start) (runner, error) {
	onTask := func(fn func(ctx context.Context, e *engine.Engine) (any, error)) (runner, error) {
		return with(start.Args, func(ctx context.Context, o *op, a api.Target) (any, error) {
			e, err := s.task(ctx, a.Task, o)
			if err != nil {
				return nil, err
			}
			return fn(ctx, e)
		})
	}
	merge := func(fn func(e *engine.Engine, ctx context.Context, info api.MergeInfo) ([]api.Merged, error)) (runner, error) {
		return with(start.Args, func(ctx context.Context, o *op, a api.MergeRequest) (any, error) {
			e, err := s.task(ctx, a.Task, o)
			if err != nil {
				return nil, err
			}
			return fn(e, ctx, a.Info)
		})
	}
	switch start.Kind {
	case api.KindCreate:
		return with(start.Args, s.create)
	case api.KindAct:
		return with(start.Args, s.act)
	case api.KindCheck:
		return with(start.Args, func(ctx context.Context, o *op, a api.Target) (any, error) {
			e, err := s.task(ctx, a.Task, o)
			if err != nil {
				return nil, err
			}
			return nil, e.Check(ctx, a.Action)
		})
	case api.KindDelete:
		return with(start.Args, s.remove)
	case api.KindAcceptPreview:
		return onTask(func(ctx context.Context, e *engine.Engine) (any, error) { return e.AcceptPreview(ctx) })
	case api.KindMergePreview:
		return onTask(func(ctx context.Context, e *engine.Engine) (any, error) { return e.MergePreview(ctx) })
	case api.KindPushPreview:
		return onTask(func(ctx context.Context, e *engine.Engine) (any, error) { return e.PushPreview(ctx) })
	case api.KindAccept:
		return merge((*engine.Engine).AcceptAndMerge)
	case api.KindMerge:
		return merge((*engine.Engine).Merge)
	case api.KindPush:
		return with(start.Args, func(ctx context.Context, o *op, a api.PushRequest) (any, error) {
			e, err := s.task(ctx, a.Task, o)
			if err != nil {
				return nil, err
			}
			return e.Push(ctx, a.Info)
		})
	case api.KindSandboxStop:
		return func(ctx context.Context, _ *op) (any, error) { return nil, s.Host.StopSandbox(ctx) }, nil
	case api.KindSandboxReset:
		return with(start.Args, func(ctx context.Context, o *op, a api.Forced) (any, error) {
			return nil, s.Host.ResetSandbox(ctx, a.Force, o)
		})
	case api.KindRepoAdd:
		return with(start.Args, func(ctx context.Context, o *op, a api.Named) (any, error) {
			o.add(api.Event{Progress: a.Name})
			return s.Host.AddRepo(ctx, a.Name)
		})
	case api.KindRepoRemove:
		return with(start.Args, func(ctx context.Context, o *op, a api.Named) (any, error) {
			o.add(api.Event{Progress: a.Name})
			return nil, s.Host.RemoveRepo(ctx, a.Name)
		})
	}
	return nil, &api.Error{Code: api.CodeUnknownRequest, Message: fmt.Sprintf("the flow daemon does not know the operation %q", start.Kind)}
}

func (s *Server) create(ctx context.Context, o *op, a api.NewTask) (any, error) {
	c, err := s.New(ctx, host.NewTask{
		Repos: a.Repos, Branch: a.Branch, Description: a.Description,
		Progress: func(text string) { o.add(api.Event{Progress: text}); s.kick() },
	})
	if err != nil {
		return nil, err
	}
	c.Changed, c.Output = s.kick, o
	o.add(api.Event{Task: c.Slug, Warnings: c.Warnings})
	return nil, errors.Join(c.Plan(ctx, a.Description), c.Discard(ctx))
}

func (s *Server) act(ctx context.Context, o *op, a api.Act) (any, error) {
	e, err := s.task(ctx, a.Task, o)
	if err != nil {
		return nil, err
	}
	switch a.Action {
	case api.ActApprove:
		return nil, e.Approve(ctx, a.Plan)
	case api.ActReplan:
		return nil, e.Replan(ctx, a.Text, a.Notes)
	case api.ActRework:
		return nil, e.Rework(ctx, a.Text, a.Notes)
	case api.ActVerify:
		return nil, e.Verify(ctx)
	case api.ActResume:
		return nil, e.Resume(ctx, a.Text)
	case api.ActRetry:
		return nil, e.Retry(ctx, a.Text, a.Notes)
	case api.ActResetLoops:
		return nil, e.ResetLoops(ctx)
	case api.ActReset:
		return nil, e.Reset(ctx, a.Force)
	case api.ActClean:
		return nil, e.Clean(ctx)
	case api.ActDone:
		return nil, e.Done(ctx, a.Force, a.Commits)
	}
	return nil, &api.Error{Code: api.CodeUnknownRequest, Message: fmt.Sprintf("the flow daemon does not know the action %q", a.Action)}
}

func (s *Server) remove(ctx context.Context, o *op, a api.Target) (any, error) {
	e, err := s.task(ctx, a.Task, nil)
	if err != nil {
		return nil, err
	}
	until := time.Now().Add(stopWithin)
	for {
		others, err := s.interrupt(a.Task, o)
		if err != nil {
			return nil, err
		}
		for _, other := range others {
			select {
			case <-other.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		_, held, err := e.Store.LockOwner(a.Task)
		if err != nil {
			return nil, err
		}
		if held {
			if err := e.Cancel(); err != nil && engine.Wire(err).Code != api.CodeUsage {
				return nil, err
			}
		}
		if !held {
			o.add(api.Event{Task: a.Task})
			e.Output = o
			err = e.Delete(ctx)
			if engine.Wire(err) == nil || engine.Wire(err).Code != api.CodeLocked {
				return nil, err
			}
		}
		if time.Now().After(until) {
			return nil, &api.Error{Code: api.CodeLocked, Message: "nothing was deleted, because the work of the task did not stop"}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(logPoll):
		}
	}
}

func (s *Server) interrupt(task string, except *op) (mine []*op, err error) {
	s.mu.Lock()
	for _, o := range s.ops {
		if w, active := o.work(); active && o != except && (w.Task == task || w.ID == task) {
			mine = append(mine, o)
		}
	}
	s.mu.Unlock()
	for _, o := range mine {
		if sends(o.kind) {
			return nil, api.Usage("flow is sending the code to GitHub right now, wait until it ends")
		}
	}
	for _, o := range mine {
		o.stop(engine.ErrStopped)
	}
	return mine, nil
}
