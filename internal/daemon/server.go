package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/state"
)

const (
	pollEvery   = time.Second
	beatEvery   = 10 * time.Second
	closeWithin = 2 * time.Second
	maxBody     = 8 << 20
	loginLock   = "login"
	limitsEvery = 5 * time.Minute
	limitsLast  = 15 * time.Minute
	limitsWait  = 30 * time.Second
)

var errClosing = &api.Error{Code: api.CodeClosing, Message: "the flow daemon is closing"}

type Server struct {
	Host     host.Host
	Engine   func(ctx context.Context, t host.Target) (*engine.Engine, error)
	New      func(ctx context.Context, n host.NewTask) (*host.Created, error)
	Build    string
	Protocol int
	IdleFor  time.Duration
	StopFor  time.Duration
	Log      io.Writer
	Limits   func(ctx context.Context) (*api.Limits, error)

	mu       sync.Mutex
	ops      map[string]*op
	external []api.Work
	view     api.View
	limits   *api.Limits
	limitsAt time.Time
	seq      uint64
	changed  chan struct{}
	windows  int
	requests int
	follows  int
	busyAt   time.Time
	closing  bool
	stopping bool
	started  time.Time

	kicks    chan struct{}
	fresh    sync.Mutex
	workCtx  context.Context
	stopWork context.CancelFunc
	running  sync.WaitGroup
	shut     chan struct{}
	logs     sync.Mutex
}

func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	s.ops, s.changed, s.kicks, s.shut = map[string]*op{}, make(chan struct{}), make(chan struct{}, 1), make(chan struct{})
	s.workCtx, s.stopWork = context.WithCancel(context.WithoutCancel(ctx))
	defer s.stopWork()
	s.started = time.Now().UTC()
	s.busyAt = s.started
	if s.Protocol == 0 {
		s.Protocol = api.Protocol
	}
	s.refresh()

	conns, closeConns := context.WithCancel(context.WithoutCancel(ctx))
	defer closeConns()
	server := &http.Server{
		Handler: s.handler(), Protocols: h2c(), ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return conns },
		ErrorLog:    nil,
	}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(l) }()

	s.recoverTasks()
	s.log("started, protocol %d", s.Protocol)
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	var err error
loop:
	for {
		select {
		case err = <-failed:
			break loop
		case <-s.shut:
			break loop
		case <-ctx.Done():
			s.stop()
			break loop
		case <-s.kicks:
			s.refresh()
		case <-tick.C:
			s.readLimits()
			s.refresh()
			if s.idleTooLong() {
				break loop
			}
		}
	}
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.stopWork()
	s.log("closing")
	l.Close()
	s.letFollowersEnd()
	closeConns()
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeWithin)
	defer cancel()
	if server.Shutdown(c) != nil {
		server.Close()
	}
	return err
}

func (s *Server) letFollowersEnd() {
	for until := time.Now().Add(closeWithin); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		left := s.follows
		s.mu.Unlock()
		if left == 0 {
			return
		}
	}
}

func h2c() *http.Protocols {
	p := &http.Protocols{}
	p.SetUnencryptedHTTP2(true)
	return p
}

func (s *Server) log(format string, args ...any) {
	if s.Log == nil {
		return
	}
	s.logs.Lock()
	defer s.logs.Unlock()
	fmt.Fprintf(s.Log, "%s %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

func (s *Server) kick() {
	select {
	case s.kicks <- struct{}{}:
	default:
	}
}

func (s *Server) recoverTasks() {
	states, err := s.Host.Store().States()
	if err != nil {
		s.log("the tasks could not be checked after the start: %v", err)
		return
	}
	for _, st := range states {
		if st.Removing {
			s.resumeRemoving(st.Slug)
			continue
		}
		if st.Legacy() || !st.Run.Active && !st.Phase.Working() {
			continue
		}
		s.running.Go(func() {
			e, err := s.task(s.workCtx, st.Slug, nil)
			if err == nil {
				err = e.Recover(s.workCtx)
			}
			var held *state.LockedError
			if err != nil && !errors.As(err, &held) {
				s.log("work of task %s was interrupted earlier and could not be closed: %v", st.Slug, err)
			}
			s.kick()
		})
	}
}

func (s *Server) resumeRemoving(slug string) {
	_, err := s.launch(api.Start{ID: "delete-" + slug, Kind: api.KindDelete}, func(ctx context.Context, o *op) (any, error) {
		e, err := s.task(ctx, slug, nil)
		if err != nil {
			return nil, err
		}
		return nil, s.finishRemoving(ctx, e, o)
	})
	if err != nil {
		s.log("the deletion of task %s was not resumed: %v", slug, err)
	}
}

func (s *Server) stop() {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.stopWork()
	done := make(chan struct{})
	go func() {
		s.running.Wait()
		close(done)
	}()
	limit := s.StopFor
	if limit == 0 {
		limit = time.Minute
	}
	select {
	case <-done:
	case <-time.After(limit):
		s.log("some work did not end in time")
	}
}

func (s *Server) refresh() {
	s.fresh.Lock()
	defer s.fresh.Unlock()
	view, err := s.overview()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		view = s.view
		view.Errors = []string{err.Error()}
	}
	s.external = s.foreign(view)
	view.Work, view.Limits = s.work(), current(s.limits, time.Now())
	if len(view.Work) > 0 || s.windows > 0 || s.requests > 0 {
		s.busyAt = time.Now()
	}
	if api.Diff(s.view, view).Empty() {
		return
	}
	s.view = view
	s.seq++
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Server) readLimits() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Limits == nil || len(s.work()) == 0 || time.Since(s.limitsAt) < limitsEvery {
		return
	}
	s.limitsAt = time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(s.workCtx, limitsWait)
		defer cancel()
		known, err := s.Limits(ctx)
		if err != nil {
			s.log("the limits of Claude are not known: %v", err)
			return
		}
		s.mu.Lock()
		s.limits = known
		s.mu.Unlock()
		s.kick()
	}()
}

func current(l *api.Limits, now time.Time) *api.Limits {
	if l == nil {
		return nil
	}
	out := *l
	for _, w := range []**api.Limit{&out.FiveHours, &out.SevenDays} {
		if v := *w; v != nil && (now.Sub(v.ReadAt) > limitsLast || !v.ResetsAt.IsZero() && !now.Before(v.ResetsAt)) {
			*w = nil
		}
	}
	if out.FiveHours == nil && out.SevenDays == nil {
		return nil
	}
	return &out
}

func (s *Server) foreign(view api.View) (out []api.Work) {
	mine := map[string]bool{}
	for _, o := range s.ops {
		if w, active := o.work(); active {
			mine[w.Task] = true
		}
	}
	add := func(name, kind string) {
		since := time.Now().UTC()
		for _, w := range s.external {
			if w.ID == name {
				since = w.Since
			}
		}
		w := api.Work{ID: name, Kind: kind, Since: since}
		if kind != loginLock {
			w.Task = name
		}
		out = append(out, w)
	}
	for _, it := range view.Items {
		if it.Running && !mine[it.State.Slug] {
			add(it.State.Slug, "another flow process")
		}
	}
	if _, held, _ := s.Host.Store().LockOwner(loginLock); held {
		add(loginLock, loginLock)
	}
	return out
}

func (s *Server) work() []api.Work {
	out := slices.Clone(s.external)
	for _, o := range s.ops {
		if w, active := o.work(); active {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b api.Work) int { return a.Since.Compare(b.Since) })
	return out
}

func (s *Server) hello() api.Hello {
	h := api.Hello{Protocol: s.Protocol, Build: s.Build, PID: pid, Started: s.started, Windows: s.windows, Work: s.work()}
	return h
}

func (s *Server) idleTooLong() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.IdleFor <= 0 || len(s.work()) > 0 || s.windows > 0 || s.requests > 0 || time.Since(s.busyAt) < s.IdleFor {
		return false
	}
	s.closing = true
	return true
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /hello", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		h, closing := s.hello(), s.closing || s.stopping
		s.mu.Unlock()
		if closing {
			refuse(w, errClosing)
			return
		}
		answer(w, h)
	})
	mux.HandleFunc("POST /stop", s.stopRequest)
	mux.HandleFunc("POST "+api.Prefix+"/ops", s.counted(func(w http.ResponseWriter, r *http.Request) {
		var start api.Start
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&start); err != nil {
			refuse(w, api.Usage("the request is not readable: "+err.Error()))
			return
		}
		o, err := s.begin(start)
		if err != nil {
			refuse(w, err)
			return
		}
		answer(w, api.Named{Name: o.id})
	}))
	mux.HandleFunc("GET "+api.Prefix+"/ops/{id}", s.counted(s.follow))
	mux.HandleFunc("GET "+api.Prefix+"/changes", s.changes)
	calls := s.calls()
	mux.HandleFunc("POST "+api.Prefix+"/call/{name}", s.counted(func(w http.ResponseWriter, r *http.Request) {
		run, ok := calls[r.PathValue("name")]
		if !ok {
			refuse(w, &api.Error{Code: api.CodeUnknownRequest, Message: fmt.Sprintf("the flow daemon does not know the request %q", r.PathValue("name"))})
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			refuse(w, api.Usage("the request is not readable: "+err.Error()))
			return
		}
		result, err := run(r.Context(), body)
		if err != nil {
			refuse(w, err)
			return
		}
		answer(w, result)
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		refuse(w, &api.Error{Code: api.CodeUnknownRequest, Message: "the flow daemon does not know this request"})
	})
	return mux
}

func (s *Server) counted(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		closing := s.closing
		if !closing {
			s.requests++
			s.busyAt = time.Now()
		}
		s.mu.Unlock()
		if closing {
			refuse(w, errClosing)
			return
		}
		defer func() {
			s.mu.Lock()
			s.requests--
			s.busyAt = time.Now()
			s.mu.Unlock()
		}()
		next(w, r)
	}
}

func (s *Server) stopRequest(w http.ResponseWriter, r *http.Request) {
	var ask api.StopRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&ask); err != nil {
		refuse(w, api.Usage("the request is not readable: "+err.Error()))
		return
	}
	s.mu.Lock()
	h := s.hello()
	if ask.IfIdle && (!h.Idle() || s.requests > 0) {
		s.mu.Unlock()
		refuse(w, &api.Error{Code: api.CodeBusy, Message: "the flow daemon is working"})
		return
	}
	first := !s.stopping && !s.closing
	if ask.IfIdle {
		s.closing = true
	}
	s.stopping = true
	s.mu.Unlock()
	answer(w, h)
	if first {
		go func() {
			s.stop()
			close(s.shut)
		}()
	}
}

func (s *Server) follow(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	o := s.ops[r.PathValue("id")]
	if o != nil {
		s.follows++
	}
	s.mu.Unlock()
	if o == nil {
		refuse(w, &api.Error{Code: api.CodeNoSuchWork, Message: "the flow daemon does not know this operation"})
		return
	}
	defer func() {
		s.mu.Lock()
		s.follows--
		s.mu.Unlock()
	}()
	next, _ := strconv.Atoi(r.URL.Query().Get("from"))
	quiet := r.URL.Query().Get("quiet") != ""
	send := lines(w)
	beat := time.NewTicker(beatEvery)
	defer beat.Stop()
	for {
		events, wait := o.from(next)
		for _, e := range events {
			next = e.N + 1
			if quiet && e.Output != "" {
				continue
			}
			if send(e) != nil || e.Done {
				return
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-wait:
		case <-beat.C:
			if send(api.Event{N: next - 1}) != nil {
				return
			}
		}
	}
}

func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.closing || s.stopping {
		s.mu.Unlock()
		refuse(w, errClosing)
		return
	}
	s.windows++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.windows--
		s.busyAt = time.Now()
		s.mu.Unlock()
	}()
	send := lines(w)
	beat := time.NewTicker(beatEvery)
	defer beat.Stop()
	var sent api.View
	full := true
	for {
		s.mu.Lock()
		now, seq, changed := s.view, s.seq, s.changed
		s.mu.Unlock()
		c := api.Diff(sent, now)
		c.Seq, c.Full = seq, full
		if !c.Empty() {
			if send(c) != nil {
				return
			}
		}
		sent, full = now, false
		for waiting := true; waiting; {
			select {
			case <-r.Context().Done():
				return
			case <-changed:
				waiting = false
			case <-beat.C:
				if send(api.Change{Seq: seq}) != nil {
					return
				}
			}
		}
	}
}

func lines(w http.ResponseWriter) func(v any) error {
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc, out := json.NewEncoder(w), http.NewResponseController(w)
	return func(v any) error {
		if err := enc.Encode(v); err != nil {
			return err
		}
		return out.Flush()
	}
}

func answer(w http.ResponseWriter, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		refuse(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func refuse(w http.ResponseWriter, err error) {
	e := engine.Wire(err)
	status := http.StatusUnprocessableEntity
	switch e.Code {
	case api.CodeClosing:
		status = http.StatusServiceUnavailable
	case api.CodeUnknownRequest, api.CodeNoSuchWork:
		status = http.StatusNotFound
	case api.CodeInternal:
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(e)
}
