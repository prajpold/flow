package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/state"
)

type Engine struct {
	Store      state.Store
	Slug       string
	New        state.State
	NewConfigs []config.Repo
	Timeouts   config.Timeouts
	Slots      int
	Tracks     int

	Host Host

	Output  io.Writer
	Changed func()
}

type session struct {
	*Engine
	*Tools
	unlock  func()
	leave   func() error
	task    state.Task
	st      state.State
	cfg     []config.Repo
	partial bool
	awake   bool
	sent    bool
	unnote  func()
	ctx     context.Context
}

func (e *Engine) open(ctx context.Context) (_ context.Context, _ *session, err error) {
	task := e.Store.Task(e.Slug)
	lock, err := e.Store.Lock(e.Slug)
	if err != nil {
		return ctx, nil, err
	}
	unlock := lock.Release
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	st, err := e.current()
	if err != nil {
		return ctx, nil, err
	}
	ctx, stopWatching, err := watchCancel(ctx, task)
	if err != nil {
		return ctx, nil, err
	}
	unlock = func() {
		stopWatching()
		lock.Release()
	}
	s := &session{Engine: e, ctx: ctx, unlock: unlock, task: task, st: st, Tools: e.Host.Tools(st)}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.leaveSandbox())
		}
	}()
	if err := s.recover(ctx); err != nil {
		return ctx, nil, err
	}
	if s.st.Phase != state.Idle {
		if s.cfg, err = s.configs(); err != nil {
			return ctx, nil, err
		}
	}
	return ctx, s, nil
}

func (s *session) configs() (out []config.Repo, err error) {
	for _, r := range s.st.Repos {
		data, err := s.task.Read(state.ConfigPath(r.ID))
		if err != nil {
			return nil, err
		}
		cfg, err := config.ParseRepo([]byte(data))
		if err != nil {
			return nil, fmt.Errorf("copy of the task configuration (%s): %w", r.Name, err)
		}
		out = append(out, cfg)
	}
	return out, nil
}

func (e *Engine) Recover(ctx context.Context) error {
	st, err := e.current()
	if err != nil || st.Legacy() || !st.Run.Active && !st.Phase.Working() {
		return err
	}
	ctx, s, err := e.open(ctx)
	if err != nil {
		return err
	}
	return s.close(ctx)
}

func (e *Engine) current() (state.State, error) {
	st, err := e.Store.Task(e.Slug).Load()
	st.Slug = e.Slug
	return st, err
}

func (s *session) close(ctx context.Context) error {
	defer s.unlock()
	defer s.freeNotes()
	return errors.Join(s.rest(ctx), s.leaveSandbox())
}

func (s *session) lockNotes(ctx context.Context) error {
	lock, err := s.Store.LockNotes(ctx, s.Slug)
	if err == nil {
		s.unnote = lock.Release
	}
	return err
}

func (s *session) freeNotes() {
	if s.unnote != nil {
		s.unnote()
		s.unnote = nil
	}
}

func (s *session) wake(ctx context.Context) error {
	if s.leave == nil {
		leave, err := s.Host.Use(ctx)
		if err != nil {
			return envErr(ctx, err)
		}
		s.leave = leave
	}
	s.awake = true
	return nil
}

func (s *session) leaveSandbox() error {
	leave := s.leave
	if leave == nil {
		return nil
	}
	s.leave = nil
	if err := leave(); err != nil {
		return fmt.Errorf("could not stop the sandbox: %w", err)
	}
	return nil
}

func (s *session) recover(ctx context.Context) error {
	if !s.st.Run.Active && !s.st.Phase.Working() {
		return nil
	}
	if err := s.wake(ctx); err != nil {
		return err
	}
	if s.st.Unprepared {
		if err := s.Sandbox.Remove(ctx); err != nil {
			return err
		}
		s.awake = false
	}
	if err := s.rest(ctx); err != nil {
		return fmt.Errorf("work was interrupted earlier: %w", err)
	}
	if s.st.Legacy() {
		return nil
	}
	if !s.st.Phase.Working() {
		return s.update(func(*state.State) {})
	}
	err := s.block(&halt{reason: state.Interrupted, message: "the previous flow process was killed"})
	var b *BlockedError
	if errors.As(err, &b) {
		return nil
	}
	return err
}

func (s *session) update(change func(*state.State)) error {
	next := s.st.Clone()
	change(&next)
	if !next.Phase.Working() {
		next.Run = state.Run{}
	}
	if next.Phase != state.AutoReview &&
		!(next.Phase == state.Blocked && next.Blocked.ResumePhase == state.AutoReview) {
		next.Step = ""
		next.Iteration = nil
	}
	if !next.Legacy() {
		next.SchemaVersion = state.SchemaVersion
	}
	next.UpdatedAt = time.Now().UTC()
	next.Clock(s.st, next.UpdatedAt)
	if err := s.task.Save(next); err != nil {
		return fmt.Errorf("saving the state: %w", err)
	}
	s.st = next
	if s.Changed != nil {
		s.Changed()
	}
	return nil
}

func (s *session) block(h *halt) error {
	b := state.Block{
		Reason: h.reason, Message: h.message, ResumePhase: s.st.Phase, RetryAfter: h.retryAfter,
	}
	if b.Reason == state.Interrupted && s.ctx != nil && errors.Is(context.Cause(s.ctx), ErrStopped) {
		b.Reason, b.Message = state.Stopped, "stopped by the user"
	}
	if s.st.Phase == state.Blocked {
		b.ResumePhase = s.st.Blocked.ResumePhase
	}
	err := s.update(func(st *state.State) {
		st.Phase = state.Blocked
		st.Blocked = &b
	})
	if err != nil {
		return errors.Join(err, h)
	}
	return &BlockedError{Block: b}
}

func (e *Engine) Status(context.Context) (st state.State, running bool, err error) {
	if st, err = e.current(); err != nil {
		return state.State{}, false, err
	}
	_, running, err = e.Store.LockOwner(e.Slug)
	return st, running, err
}

func (e *Engine) Plan(ctx context.Context, description string) (err error) {
	if strings.TrimSpace(description) == "" {
		return usage("give a task description: flow plan \"<description>\"")
	}
	ctx, s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.close(ctx)) }()
	if s.st.Exists() {
		return usage("task %s already exists", s.st.Slug)
	}
	release, err := s.create(ctx, description)
	if err != nil {
		return err
	}
	defer release()
	return s.loop(ctx)
}

func (s *session) create(ctx context.Context, description string) (release func(), err error) {
	defer func() {
		if err == nil || s.st.Phase == state.Blocked {
			return
		}
		if ctx.Err() != nil && s.st.PortBase != 0 {
			err = s.block(asHalt(ctx.Err()))
			return
		}
		err = errors.Join(err, s.task.Delete())
	}()
	if err := s.task.Write(state.TaskFile, []byte(description)); err != nil {
		return nil, err
	}
	for i, c := range s.NewConfigs {
		data, err := marshal(c)
		if err != nil {
			return nil, err
		}
		if err := s.task.Write(state.ConfigPath(s.New.Repos[i].ID), data); err != nil {
			return nil, err
		}
	}
	s.cfg = s.NewConfigs
	err = s.Store.ReservePorts(ctx, func(base int) error {
		return s.update(func(st *state.State) {
			slug := st.Slug
			*st = s.New.Clone()
			st.Slug, st.PortBase, st.Phase, st.Round, st.MaxLoops, st.Run = slug, base, state.Plan, 1, s.cfg[0].MaxLoops, active()
			st.Unprepared = true
		})
	})
	if err != nil {
		return nil, err
	}
	s.Tools = s.Host.Tools(s.st)
	return s.equip(ctx, false)
}

func (s *session) equip(ctx context.Context, again bool) (release func(), err error) {
	free, setup := func() {}, func() {}
	defer func() {
		defer func() { setup() }()
		if err == nil {
			return
		}
		defer free()
		if !s.awake {
			return
		}
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), shortTimeout)
		defer cancel()
		rmErr := s.Sandbox.Remove(c)
		if rmErr == nil {
			s.awake = false
			return
		}
		left := fmt.Errorf("files of the task were left in the sandbox, run: flow clean --task %s: %w", s.Slug, rmErr)
		if ctx.Err() == nil {
			err = s.block(asHalt(errors.Join(err, left)))
		}
	}()
	if err := s.supported(ctx); err != nil {
		return nil, err
	}
	slot, err := s.slot(ctx)
	if err != nil {
		return nil, err
	}
	free = slot
	if err := s.wake(ctx); err != nil {
		return nil, err
	}
	own, err := s.Host.Setup(ctx)
	if err != nil {
		return nil, err
	}
	setup = own
	if again {
		if err := s.Sandbox.Remove(ctx); err != nil {
			return nil, err
		}
	}
	version, err := s.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.rest(ctx); err != nil {
		return nil, err
	}
	err = s.update(func(st *state.State) {
		st.ClaudeVersion, st.Unprepared, st.Run = version, false, active()
	})
	if err != nil {
		return nil, err
	}
	s.Tools = s.Host.Tools(s.st)
	return free, nil
}

func (s *session) resumeUnprepared(ctx context.Context) error {
	err := s.update(func(st *state.State) { st.Phase, st.Blocked, st.Run = state.Plan, nil, active() })
	if err != nil {
		return err
	}
	release, err := s.equip(ctx, true)
	if s.st.Phase == state.Blocked {
		return err
	}
	if err != nil {
		return s.block(asHalt(err))
	}
	defer release()
	return s.loop(ctx)
}

func (s *session) prepare(ctx context.Context) (version string, err error) {
	file, err := s.task.OpenLog(state.AgentLog)
	if err != nil {
		return "", err
	}
	defer file.Close()
	limit := time.Duration(s.Timeouts.Setup)
	c, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	version, err = s.Sandbox.Prepare(c, s.cfg, s.tee(file))
	switch {
	case err == nil:
		return version, nil
	case ctx.Err() != nil:
		return "", ctx.Err()
	case c.Err() != nil:
		return "", fmt.Errorf("the sandbox was not ready within %s, the limit is timeouts.setup: %w", limit, err)
	}
	return "", err
}

func (e *Engine) Approve(ctx context.Context, seen api.PlanRef) error {
	return e.withTask(ctx, state.ActApprove, func(ctx context.Context, s *session) error {
		p, sum, found, err := s.task.Plan()
		if err != nil {
			return err
		}
		if !found {
			return usage("there is no plan, ask for a new one with: flow replan \"<notes>\"")
		}
		if seen.Revision != p.Revision || seen.SHA != sum {
			return coded(api.CodeStale, "the plan changed since you saw it, look at it again before you approve")
		}
		if err := s.requireAllClean(ctx); err != nil {
			return err
		}
		return s.start(ctx, func(st *state.State) { st.Phase, st.PlanSHA = state.Implement, sum })
	})
}

func (e *Engine) Replan(ctx context.Context, notes string, seen []api.Ref, tracks int) error {
	if tracks != 0 {
		if err := config.CheckTracks("--max-tracks", tracks); err != nil {
			return usage("%v", err)
		}
	}
	return e.withTask(ctx, state.ActReplan, func(ctx context.Context, s *session) error {
		if err := s.lockNotes(ctx); err != nil {
			return err
		}
		p, _, _, err := s.task.Plan()
		if err != nil {
			return err
		}
		comments, err := s.task.Comments()
		if err != nil {
			return err
		}
		if err := sameNotes(seen, api.DraftRefs(comments.Drafts)); err != nil {
			return err
		}
		if comments.Send(p, notes); len(comments.SentFor(p.Revision)) == 0 {
			if tracks != 0 && len(p.Steps) > 0 {
				return s.divideAgain(p, tracks)
			}
			return usage("no comments; write them in flow tui or use flow replan \"<notes>\"")
		}
		if err := s.requireAllClean(ctx); err != nil {
			return err
		}
		if err := s.task.SaveComments(comments); err != nil {
			return err
		}
		return s.start(ctx, func(st *state.State) { st.Phase, st.MaxTracks = state.Plan, cmp.Or(tracks, st.MaxTracks) })
	})
}

func joinNotes(parts ...string) string {
	all := ""
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" && !strings.Contains(all, p) {
			all = strings.TrimSpace(all + "\n\n" + p)
		}
	}
	return all
}

func (e *Engine) Verify(ctx context.Context) error {
	return e.withTask(ctx, state.ActVerify, func(ctx context.Context, s *session) error {
		if err := s.beforeHumanRound(ctx); err != nil {
			return err
		}
		bases := make([]string, len(s.st.Repos))
		err := s.each(func(i int, r state.Repo, git Repo) (err error) {
			bases[i], err = movedBase(ctx, git, r, r.ImportedCommit)
			return err
		})
		if err != nil {
			return err
		}
		sameRound := s.st.Phase == state.Blocked
		return s.start(ctx, func(st *state.State) {
			if !sameRound {
				newRound(st)
				st.HumanNotes = false
			}
			for i := range st.Repos {
				r := &st.Repos[i]
				r.BaseCommit = bases[i]
				if r.MergeCommit == "" || r.ApprovedCommit != r.ImportedCommit {
					r.ApprovedCommit, r.MergeCommit = "", ""
				}
			}
			st.Phase, st.Step, st.Iteration = state.AutoReview, state.StepTests, nil
		})
	})
}

func movedBase(ctx context.Context, git Repo, r state.Repo, head string) (string, error) {
	tip, err := git.OriginHead(ctx, r.BaseBranch)
	if err != nil {
		return "", err
	}
	base, err := git.MergeBase(ctx, tip, head)
	if err != nil {
		return "", err
	}
	newer, err := git.IsAncestor(ctx, r.BaseCommit, base)
	if err != nil {
		return "", err
	}
	if !newer || base == head {
		return r.BaseCommit, nil
	}
	return base, nil
}

func sameNotes(seen, now []api.Ref) error {
	if seen == nil || api.SameRefs(seen, now) {
		return nil
	}
	return coded(api.CodeNotesChanged, "the comments changed since you saw them, look at them again before you send them")
}

func (e *Engine) Rework(ctx context.Context, notes string, seen []api.Ref) error {
	return e.withTask(ctx, state.ActRework, func(ctx context.Context, s *session) error {
		if err := s.lockNotes(ctx); err != nil {
			return err
		}
		saved, err := s.task.Read(state.HumanReviewFile)
		if err != nil {
			return err
		}
		lines, err := s.task.Notes()
		if err != nil {
			return err
		}
		if err := sameNotes(seen, api.NoteRefs(lines)); err != nil {
			return err
		}
		var sent api.SentNotes
		if s.st.HumanNotes {
			sent = s.task.SentNotes()
		}
		for _, n := range lines {
			sent.Add(n)
		}
		if text := strings.TrimSpace(notes); text != "" && !strings.Contains(saved, text) {
			sent.Add(api.Note{Text: text})
		}
		all := joinNotes(append([]string{saved}, sent.Texts()...)...)
		if all == "" {
			return usage("no notes; use flow rework \"<notes>\"")
		}
		if err := s.beforeHumanRound(ctx); err != nil {
			return err
		}
		if err := s.task.Write(state.HumanReviewFile, []byte(all+"\n")); err != nil {
			return err
		}
		if err := s.task.SaveSentNotes(sent); err != nil {
			return err
		}
		s.sent = true
		return s.start(ctx, func(st *state.State) {
			newRound(st)
			st.HumanNotes = true
			st.Phase, st.Step, st.Iteration = state.AutoReview, state.StepFix, nil
		})
	})
}

func (s *session) beforeHumanRound(ctx context.Context) error {
	if err := s.settle(ctx); err != nil {
		return err
	}
	return s.commitAndImport(ctx, "flow: changes made by hand")
}

func (e *Engine) Resume(ctx context.Context, hint string) error {
	return e.resume(ctx, state.ActResume, hint, nil)
}

func (e *Engine) Retry(ctx context.Context, hint string, seen []api.Ref) error {
	st, err := e.current()
	if err != nil {
		return err
	}
	action := state.ActResume
	if !st.Allows(action) && st.Allows(state.ActResetLoops) {
		action = state.ActResetLoops
	}
	return e.resume(ctx, action, hint, seen)
}

func (e *Engine) resume(ctx context.Context, action state.Action, hint string, seen []api.Ref) error {
	if st, err := e.current(); err != nil {
		return err
	} else if strings.TrimSpace(hint) != "" && st.Blocked != nil && st.Blocked.ResumePhase == state.AutoReview {
		return e.Rework(ctx, hint, seen)
	}
	return e.withTask(ctx, action, func(ctx context.Context, s *session) error {
		if s.st.Unprepared {
			return s.resumeUnprepared(ctx)
		}
		if s.st.Blocked.ResumePhase == state.Plan {
			if err := s.requireAllClean(ctx); err != nil {
				return err
			}
		} else if err := s.expectCommits(); err != nil {
			return err
		} else if err := s.settle(ctx); err != nil {
			return err
		}
		step := s.st.Step
		if step == state.StepReview {
			same := false
			if s.st.Iteration != nil {
				trees, err := s.trees(ctx)
				var m *modified
				if err != nil && !errors.As(err, &m) {
					return err
				}
				same = err == nil && matches(trees, *s.st.Iteration)
			}
			if !same || s.st.Blocked.Reason == state.WorkspaceModified {
				step = state.StepTests
			}
		}
		loops := s.st.LoopCount
		if step == state.StepArchive && s.st.Blocked.Reason != state.OpenSpecFailed {
			if step = state.StepTests; loops > 0 {
				loops--
			}
		}
		if strings.TrimSpace(hint) != "" {
			if err := s.task.Write(state.HintFile, []byte(strings.TrimSpace(hint)+"\n")); err != nil {
				return err
			}
		}
		s.partial = true
		return s.start(ctx, func(st *state.State) {
			if action == state.ActResetLoops {
				newRound(st)
			}
			st.Phase, st.Step, st.LoopCount = st.Blocked.ResumePhase, step, min(st.LoopCount, loops)
		})
	})
}

func (e *Engine) ResetLoops(ctx context.Context) error {
	return e.withTask(ctx, state.ActResetLoops, func(ctx context.Context, s *session) error {
		if s.st.LoopCount == 0 {
			return nil
		}
		return s.update(newRound)
	})
}

func (e *Engine) Reset(ctx context.Context, force bool) error {
	return e.withTask(ctx, state.ActReset, func(ctx context.Context, s *session) error {
		if s.st.ImportPending() && !force {
			if err := s.importCommits(ctx); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return usage("the agent left commits that could not be imported (%v); flow reset --force drops them", err)
			}
		}
		if err := s.task.Archive(time.Now()); err != nil {
			return err
		}
		return s.update(func(st *state.State) {
			old := *st
			*st = state.State{Phase: state.Idle, Title: old.Title, Branch: old.Branch, Slug: old.Slug, PortBase: old.PortBase, Abandoned: force || old.Abandoned || old.Unprepared}
			for _, r := range old.Repos {
				st.Repos = append(st.Repos, state.Repo{
					ID: r.ID, Name: r.Name, Main: r.Main, Dir: r.Dir, URL: r.URL, BaseBranch: r.BaseBranch, BaseCommit: r.BaseCommit, ImportedCommit: r.ImportedCommit,
				})
			}
		})
	})
}

func (e *Engine) Done(ctx context.Context, force bool, seen []api.Commit) error {
	return e.withTask(ctx, state.ActDone, func(ctx context.Context, s *session) error {
		if !slices.Equal(seen, s.st.Commits()) {
			return coded(api.CodeStale, "the code changed since you saw it, look at it again before you accept")
		}
		approved, err := s.approved(ctx, force)
		if err != nil {
			return err
		}
		return s.approve(approved)
	})
}

func (s *session) approved(ctx context.Context, force bool) ([]state.Repo, error) {
	if err := s.requireAllClean(ctx); err != nil {
		return nil, err
	}
	repos := slices.Clone(s.st.Repos)
	err := s.each(func(i int, r state.Repo, git Repo) error {
		tree, err := git.CommitTree(ctx, r.ImportedCommit)
		if err != nil {
			return err
		}
		if tree != r.VerifiedTree && !force {
			return needsVerify("the code changed after the last check, run: flow verify")
		}
		if r.ApprovedCommit != r.ImportedCommit {
			repos[i].ApprovedCommit, repos[i].MergeCommit = r.ImportedCommit, ""
		}
		return nil
	})
	return repos, err
}

func (s *session) approve(repos []state.Repo) error {
	return s.update(func(st *state.State) { st.Phase, st.Repos = state.Done, repos })
}

func newRound(st *state.State) {
	st.Round++
	st.LoopCount = 0
}

func (e *Engine) withTask(ctx context.Context, a state.Action, fn func(context.Context, *session) error) (err error) {
	ctx, s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := s.close(ctx); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	if !s.st.Exists() {
		return usage("there is no task %s, for a list run: flow status --all", e.Slug)
	}
	if !s.st.Allows(a) {
		return notAllowed(s.st, a)
	}
	return fn(ctx, s)
}

func (s *session) named(i int, err error) error {
	if err == nil || len(s.st.Repos) == 1 {
		return err
	}
	name := s.st.Repos[i].Name
	var u *UsageError
	if errors.As(err, &u) {
		return &UsageError{Message: name + ": " + u.Message, Code: u.Code}
	}
	return fmt.Errorf("%s: %w", name, err)
}

func (s *session) each(fn func(i int, r state.Repo, git Repo) error) error {
	for i, r := range s.st.Repos {
		if err := fn(i, r, s.Repos[i].Git); err != nil {
			return s.named(i, err)
		}
	}
	return nil
}

func (s *session) requireAllClean(ctx context.Context) error {
	_, err := s.trees(ctx)
	var m *modified
	if !errors.As(err, &m) {
		return err
	}
	text := err.Error()
	if s.st.Allows(state.ActVerify) {
		return needsVerify("%s; keep them with flow verify or remove them in flow shell", text)
	}
	return usage("%s; remove them in flow shell", text)
}
