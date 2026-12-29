package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
)

const (
	outputLimit  = 4 << 20
	keepFor      = 10 * time.Minute
	stopWithin   = time.Minute
	settleWithin = 2 * time.Minute
)

type op struct {
	id    string
	kind  api.Kind
	since time.Time
	stop  context.CancelCauseFunc
	done  chan struct{}

	mu      sync.Mutex
	task    string
	name    string
	label   string
	text    string
	events  []api.Event
	next    int
	size    int
	leading bool
	ended   time.Time
	wait    chan struct{}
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

func (o *op) describe(a api.NewTask) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.name = firstLine(a.Description)
	if len(a.Repos) > 0 {
		o.label = a.Repos[0]
	}
}

func (o *op) item() (it api.Item, task string, making bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return api.Item{
		ID: o.id, Name: o.name, Label: o.label, Group: api.GroupWorking, Making: cmp.Or(o.text, "Starting"),
		State: api.State{Phase: api.Idle, UpdatedAt: o.since}, Running: true,
	}, o.task, o.kind == api.KindCreate && o.ended.IsZero()
}

func (o *op) leads() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.kind == api.KindCreate || o.kind == api.KindRecover || o.kind == api.KindAct && o.leading
}

func (o *op) lead() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.leading = true
}

func (o *op) finish() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ended = time.Now()
	close(o.done)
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
	return s.launch(start, run)
}

func (s *Server) launch(start api.Start, run runner) (*op, error) {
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
		o.finish()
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
		s.log("%s of %q ended after %s: %s", o.kind, w.Task, time.Since(o.since).Round(time.Second), outcome(err))
		s.kick()
	})
	s.kick()
	return o, nil
}

func outcome(err error) string {
	e := engine.Wire(err)
	switch {
	case e == nil:
		return "ok"
	case e.Block != nil:
		return string(e.Code) + " " + string(e.Block.Reason)
	}
	return string(e.Code)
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
		if err := s.settled(ctx, slug, o); err != nil {
			return nil, err
		}
	}
	return e, nil
}

func (s *Server) settled(ctx context.Context, slug string, o *op) error {
	last := s.phaseWork(slug, o)
	if last == nil {
		return nil
	}
	st, err := s.Host.Store().Task(slug).Load()
	if err != nil || st.Run.Active || st.Removing {
		return err
	}
	select {
	case <-last.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(settleWithin):
		return &api.Error{Code: api.CodeLocked, Message: "the last work of this task is still ending, try again in a moment"}
	}
}

func (s *Server) phaseWork(slug string, except *op) *op {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.ops {
		if w, active := o.work(); active && o != except && w.Task == slug && o.leads() {
			return o
		}
	}
	return nil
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
	o.describe(a)
	s.kick()
	c, err := s.New(ctx, host.NewTask{
		Repos: a.Repos, Branch: a.Branch, Description: a.Description, MaxTracks: a.MaxTracks,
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
	case api.ActApprove, api.ActReplan, api.ActRework, api.ActVerify, api.ActResume, api.ActRetry:
		o.lead()
	}
	switch a.Action {
	case api.ActApprove:
		return nil, e.Approve(ctx, a.Plan)
	case api.ActReplan:
		return nil, e.Replan(ctx, a.Text, a.Notes, a.MaxTracks)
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

func (s *Server) remove(ctx context.Context, o *op, a api.DeleteRequest) (any, error) {
	e, err := s.task(ctx, a.Task, nil)
	if err != nil {
		return nil, err
	}
	st, err := e.Store.Task(a.Task).Load()
	switch {
	case err != nil:
		return nil, err
	case !st.Exists():
		return nil, api.Usage("the task does not exist any more")
	case st.Removing:
		return nil, api.Usage("the task is already being deleted")
	case st.Phase != a.Phase || st.Run.RunID != a.RunID:
		return nil, &api.Error{Code: api.CodeStale, Message: "the task has changed in the meantime, look at it again"}
	}
	if err := e.Store.Task(a.Task).MarkRemoving(); err != nil {
		return nil, err
	}
	return nil, s.finishRemoving(ctx, e, o)
}

func (s *Server) finishRemoving(ctx context.Context, e *engine.Engine, o *op) (err error) {
	defer func() {
		if err != nil && ctx.Err() == nil {
			err = errors.Join(err, e.Store.Task(e.Slug).KeepAfterAll())
		}
		s.kick()
	}()
	s.kick()
	until := time.Now().Add(stopWithin)
	for {
		if pid, held, err := e.Store.LockOwner(e.Slug); err != nil {
			return err
		} else if held && pid != os.Getpid() {
			return &api.Error{Code: api.CodeLocked, Message: "nothing was deleted, because flow shell or another flow process uses the task"}
		}
		others, err := s.interrupt(e.Slug, o)
		if err != nil {
			return err
		}
		for _, other := range others {
			select {
			case <-other.done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		o.add(api.Event{Task: e.Slug})
		e.Output = o
		if err = e.Delete(ctx); api.CodeOf(engine.WireError(err)) != api.CodeLocked {
			return err
		}
		if time.Now().After(until) {
			return &api.Error{Code: api.CodeLocked, Message: "nothing was deleted, because the work of the task did not stop"}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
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
		switch {
		case sends(o.kind):
			return nil, api.Usage("flow is sending the code to GitHub right now, wait until it ends")
		case o.kind == api.KindDelete:
			return nil, api.Usage("flow is deleting this task")
		}
	}
	for _, o := range mine {
		if o.kind != api.KindRecover {
			o.stop(engine.ErrStopped)
		}
	}
	return mine, nil
}
