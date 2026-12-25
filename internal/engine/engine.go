package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/state"
)

type Engine struct {
	Store    state.Store
	Slug     string
	New      state.State
	Timeouts config.Timeouts
	Slots    int

	Host Host
	Auth Auth

	Output io.Writer
}

type session struct {
	*Engine
	*Tools
	unlock  func()
	task    state.Task
	st      state.State
	cfg     []config.Repo
	partial bool
	orphan  bool
	sent    bool
}

func (e *Engine) open(ctx context.Context) (_ context.Context, _ *session, err error) {
	task := e.Store.Task(e.Slug)
	var release []func()
	unlock := func() {
		for _, fn := range slices.Backward(release) {
			fn()
		}
	}
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	lock := func(name string) error {
		l, err := e.Store.Lock(name)
		if err == nil {
			release = append(release, l.Release)
		}
		return err
	}
	if err := lock(e.Slug); err != nil {
		return ctx, nil, err
	}
	st, err := e.current()
	if err != nil {
		return ctx, nil, err
	}
	for _, r := range st.Repos {
		if err := lock(state.WorktreeLock(r.Worktree)); err != nil {
			return ctx, nil, err
		}
	}
	ctx, stopWatching, err := watchCancel(ctx, task)
	if err != nil {
		return ctx, nil, err
	}
	release = append(release, stopWatching)
	if err := e.recover(ctx, st); err != nil {
		return ctx, nil, err
	}
	if st, err = e.current(); err != nil {
		return ctx, nil, err
	}
	s := &session{Engine: e, unlock: unlock, task: task, st: st}
	s.Tools = e.Host.Tools(st, e.Output)
	if st.Phase == state.Idle {
		return ctx, s, nil
	}
	for _, r := range st.Repos {
		data, err := task.Read(state.ConfigPath(r.ID))
		if err != nil {
			return ctx, nil, err
		}
		cfg, err := config.ParseRepo([]byte(data))
		if err != nil {
			return ctx, nil, fmt.Errorf("copy of the task configuration (%s): %w", r.Name, err)
		}
		s.cfg = append(s.cfg, cfg)
	}
	return ctx, s, nil
}

func (e *Engine) current() (state.State, error) {
	st, err := e.Store.Task(e.Slug).Load()
	if err != nil {
		return st, err
	}
	if st.Phase == state.Idle && len(e.New.Repos) > 0 {
		st.Branch, st.Repos = e.New.Branch, slices.Clone(e.New.Repos)
	}
	st.Slug = e.Slug
	return st, nil
}

func (s *session) close() { s.unlock() }

func (e *Engine) recover(ctx context.Context, mine state.State) error {
	states, err := e.Store.States()
	if err != nil {
		return err
	}
	for _, st := range states {
		shares := slices.ContainsFunc(mine.Repos, func(r state.Repo) bool { return st.Uses(r.Worktree) })
		if !shares || !(st.Run.Active || st.Phase.Working()) {
			continue
		}
		s := &session{Engine: e, task: e.Store.Task(st.Slug), st: st, Tools: e.Host.Tools(st, e.Output)}
		if st.Run.RunID != "" {
			if err := s.terminate(ctx, st.Run.RunID); err != nil {
				return fmt.Errorf("a process was left in the container after interrupted work: %w", err)
			}
		}
		if !st.Phase.Working() {
			if err := s.update(func(*state.State) {}); err != nil {
				return err
			}
			continue
		}
		err := s.block(&halt{reason: state.Interrupted, message: "the previous flow process was killed"})
		var b *BlockedError
		if !errors.As(err, &b) {
			return err
		}
	}
	return nil
}

func (s *session) update(change func(*state.State)) error {
	next := s.st.Clone()
	change(&next)
	if !next.Phase.Working() && !s.orphan {
		next.Run = state.Run{}
	}
	if next.Phase != state.AutoReview &&
		!(next.Phase == state.Blocked && next.Blocked.ResumePhase == state.AutoReview) {
		next.Step = ""
		next.Iteration = nil
	}
	next.SchemaVersion = state.SchemaVersion
	next.UpdatedAt = time.Now().UTC()
	next.Clock(s.st, next.UpdatedAt)
	if err := s.task.Save(next); err != nil {
		return fmt.Errorf("saving the state: %w", err)
	}
	s.st = next
	return nil
}

func (s *session) block(h *halt) error {
	b := state.Block{
		Reason: h.reason, Message: h.message, ResumePhase: s.st.Phase, RetryAfter: h.retryAfter,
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

func (e *Engine) Plan(ctx context.Context, description string) error {
	if strings.TrimSpace(description) == "" {
		return usage("give a task description: flow plan \"<description>\"")
	}
	return e.withTask(ctx, state.ActPlan, func(ctx context.Context, s *session) error {
		st, cfg, err := s.newTask(ctx)
		if err != nil {
			return err
		}
		if err := s.task.Archive(time.Now()); err != nil {
			return err
		}
		if err := s.task.Write(state.TaskFile, []byte(description)); err != nil {
			return err
		}
		for i, c := range cfg {
			data, err := marshal(c)
			if err != nil {
				return err
			}
			if err := s.task.Write(state.ConfigPath(st.Repos[i].ID), data); err != nil {
				return err
			}
		}
		s.st, s.cfg = st, cfg
		s.Tools = s.Host.Tools(st, s.Output)
		return s.start(ctx, func(st *state.State) { st.Phase = state.Plan })
	})
}

func (s *session) newTask(ctx context.Context) (state.State, []config.Repo, error) {
	st := state.State{
		Branch: s.st.Branch, Slug: s.st.Slug, Round: 1,
		Devcontainer: state.Devcontainer{WorkspaceFolder: s.st.Main().Worktree},
	}
	if st.Branch == "" || len(s.st.Repos) == 0 {
		return st, nil, usage("HEAD does not point to a branch, switch to the task branch")
	}
	var cfgs []config.Repo
	for i := range s.st.Repos {
		r, cfg, err := s.newRepo(ctx, i)
		if err != nil {
			return st, nil, s.named(i, err)
		}
		st.Repos, cfgs = append(st.Repos, r), append(cfgs, cfg)
	}
	st.MaxLoops = cfgs[0].MaxLoops
	return st, cfgs, nil
}

func (s *session) newRepo(ctx context.Context, i int) (r state.Repo, cfg config.Repo, err error) {
	old, git, trust := s.st.Repos[i], s.Repos[i].Git, s.Repos[i].Trust
	r = old.Workspace()
	if r.TrustHash, err = trust.Current(ctx); errors.Is(err, ErrUntrusted) {
		return r, cfg, usage("%v", err)
	} else if err != nil {
		return r, cfg, err
	}
	data, err := trust.RepoConfig(ctx, r.TrustHash)
	if err != nil {
		return r, cfg, err
	}
	if cfg, err = config.ParseRepo(data); err != nil {
		return r, cfg, usage("%v", err)
	}
	if cfg.BaseBranch == "" {
		if cfg.BaseBranch, err = git.DefaultBranch(ctx); err != nil {
			return r, cfg, err
		}
		if cfg.BaseBranch == "" {
			return r, cfg, usage("the main branch is unknown, add base_branch to .flow/config.json")
		}
	}
	r.BaseBranch = cfg.BaseBranch
	if s.st.Branch == r.BaseBranch {
		return r, cfg, usage("the agent must not work on the main branch %s, create a task branch", r.BaseBranch)
	}
	if sub, err := git.HasSubmodules(ctx); err != nil {
		return r, cfg, err
	} else if sub {
		return r, cfg, usage("repositories with submodules are not supported")
	}
	if err := s.requireClean(ctx, i); err != nil {
		return r, cfg, err
	}
	states, err := s.Store.States()
	if err != nil {
		return r, cfg, err
	}
	for _, other := range states {
		if slices.ContainsFunc(other.Repos, func(o state.Repo) bool { return o.ImportPending && o.Worktree == r.Worktree }) {
			return r, cfg, usage("the task on branch %s has agent commits that were not imported; switch to it and run flow resume or flow reset", other.Branch)
		}
	}
	r.BaseCommit, err = git.Head(ctx)
	r.ImportedCommit = r.BaseCommit
	return r, cfg, err
}

func (e *Engine) Approve(ctx context.Context) error {
	return e.withTask(ctx, state.ActApprove, func(ctx context.Context, s *session) error {
		if err := s.checkTrust(ctx); err != nil {
			return err
		}
		if plan, err := s.task.Read(state.PlanFile); err != nil {
			return err
		} else if strings.TrimSpace(plan) == "" {
			return usage("the plan is empty, fix it with: flow edit-plan")
		}
		if err := s.requireAllClean(ctx); err != nil {
			return err
		}
		s.sent = true
		return s.start(ctx, func(st *state.State) { st.Phase = state.Implement })
	})
}

func (e *Engine) Replan(ctx context.Context, notes string) error {
	return e.withTask(ctx, state.ActReplan, func(ctx context.Context, s *session) error {
		saved, err := s.task.Notes()
		if err != nil {
			return err
		}
		all := joinNotes(state.NotesText(saved, false), notes)
		if all == "" {
			return usage("no notes; use flow replan \"<notes>\"")
		}
		if err := s.checkTrust(ctx); err != nil {
			return err
		}
		if err := s.requireAllClean(ctx); err != nil {
			return err
		}
		if err := s.task.Write(state.PlanNotesFile, []byte(all+"\n")); err != nil {
			return err
		}
		s.sent = true
		return s.start(ctx, func(st *state.State) { st.Phase = state.Plan })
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
		bases, heads := make([]string, len(s.st.Repos)), make([]string, len(s.st.Repos))
		err := s.each(func(i int, r state.Repo, git Repo) (err error) {
			if heads[i], err = git.Head(ctx); err != nil {
				return err
			}
			bases[i], err = movedBase(ctx, git, r, heads[i])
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
				if r.MergeCommit == "" || r.ApprovedCommit != heads[i] {
					r.ApprovedCommit, r.MergeCommit = "", ""
				}
			}
			st.Phase, st.Step, st.Iteration = state.AutoReview, state.StepTests, nil
		})
	})
}

func movedBase(ctx context.Context, git Repo, r state.Repo, head string) (string, error) {
	tip, err := git.Resolve(ctx, r.BaseBranch)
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

func (e *Engine) SaveHumanReview(ctx context.Context, text string) error {
	return e.withTask(ctx, state.ActReview, func(ctx context.Context, s *session) error {
		return s.task.Write(state.HumanReviewFile, []byte(text))
	})
}

func (e *Engine) Rework(ctx context.Context, notes string) error {
	return e.withTask(ctx, state.ActRework, func(ctx context.Context, s *session) error {
		saved, err := s.task.Read(state.HumanReviewFile)
		if err != nil {
			return err
		}
		lines, err := s.task.Notes()
		if err != nil {
			return err
		}
		all := joinNotes(saved, state.NotesText(lines, true), notes)
		if all == "" {
			return usage("no notes; use flow review or flow rework \"<notes>\"")
		}
		if err := s.beforeHumanRound(ctx); err != nil {
			return err
		}
		if err := s.task.Write(state.HumanReviewFile, []byte(all+"\n")); err != nil {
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
	if err := s.checkTrust(ctx); err != nil {
		return err
	}
	if err := s.settle(ctx); err != nil {
		return err
	}
	return s.requireAllClean(ctx)
}

func (e *Engine) Resume(ctx context.Context, hint string) error {
	return e.resume(ctx, state.ActResume, hint)
}

func (e *Engine) Retry(ctx context.Context, hint string) error {
	st, err := e.current()
	if err != nil {
		return err
	}
	action := state.ActResume
	if !st.Allows(action) && st.Allows(state.ActResetLoops) {
		action = state.ActResetLoops
	}
	return e.resume(ctx, action, hint)
}

func (e *Engine) resume(ctx context.Context, action state.Action, hint string) error {
	if st, err := e.current(); err != nil {
		return err
	} else if strings.TrimSpace(hint) != "" && st.Blocked != nil && st.Blocked.ResumePhase == state.AutoReview {
		return e.Rework(ctx, hint)
	}
	return e.withTask(ctx, action, func(ctx context.Context, s *session) error {
		if err := s.checkTrust(ctx); err != nil {
			return err
		}
		if err := s.settle(ctx); err != nil {
			return err
		}
		if s.st.Blocked.ResumePhase == state.Plan {
			if err := s.requireAllClean(ctx); err != nil {
				return err
			}
		}
		step := s.st.Step
		if step == state.StepReview {
			same := false
			if s.st.Iteration != nil {
				var err error
				if same, err = s.sameTrees(ctx, *s.st.Iteration); err != nil {
					return err
				}
			}
			if !same || s.st.Blocked.Reason == state.WorkspaceModified {
				step = state.StepTests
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
			st.Phase, st.Step = st.Blocked.ResumePhase, step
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
			err := s.up(ctx)
			if err == nil {
				err = s.importCommits(ctx)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return usage("the agent left commits that could not be imported (%v); flow reset --force drops them", err)
			}
		}
		if err := s.task.Archive(time.Now()); err != nil {
			return err
		}
		idle := state.State{Phase: state.Idle, Branch: s.st.Branch, Slug: s.st.Slug}
		for _, r := range s.st.Repos {
			idle.Repos = append(idle.Repos, r.Workspace())
		}
		return s.update(func(st *state.State) { *st = idle })
	})
}

func (e *Engine) Done(ctx context.Context, force bool) error {
	return e.withTask(ctx, state.ActDone, func(ctx context.Context, s *session) error {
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
		head, err := git.Head(ctx)
		if err != nil {
			return err
		}
		tree, err := git.CommitTree(ctx, head)
		if err != nil {
			return err
		}
		if tree != r.VerifiedTree && !force {
			return usage("the code changed after the last check, run: flow verify")
		}
		if r.ApprovedCommit != head {
			repos[i].ApprovedCommit, repos[i].MergeCommit = head, ""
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

func (e *Engine) withTask(ctx context.Context, a state.Action, fn func(context.Context, *session) error) error {
	ctx, s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if !s.st.Allows(a) {
		return notAllowed(s.st, a)
	}
	if s.st.Phase != state.Idle && a != state.ActReset && a != state.ActClean {
		if err := s.checkBranches(ctx); err != nil {
			return err
		}
	}
	return fn(ctx, s)
}

func (s *session) checkBranches(ctx context.Context) error {
	for i, r := range s.st.Repos {
		if s.Repos[i].Git.Gone() {
			return usage("directory %s is gone; bring it back or run: flow reset", r.Worktree)
		}
		branch, err := s.Repos[i].Git.Branch(ctx)
		if err != nil {
			return s.named(i, err)
		}
		if branch != s.st.Branch {
			return usage("directory %s has another branch checked out, go back to %s", r.Worktree, s.st.Branch)
		}
	}
	return nil
}

func (s *session) named(i int, err error) error {
	if err == nil || len(s.st.Repos) == 1 {
		return err
	}
	name := s.st.Repos[i].Name
	var u *UsageError
	if errors.As(err, &u) {
		return usage("%s: %s", name, u.Message)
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

func (s *session) requireClean(ctx context.Context, i int) error {
	clean, err := s.Repos[i].Git.Clean(ctx)
	if err != nil {
		return err
	}
	if !clean {
		return usage("the directory has uncommitted changes, commit them first")
	}
	return nil
}

func (s *session) requireAllClean(ctx context.Context) error {
	return s.each(func(i int, _ state.Repo, _ Repo) error { return s.requireClean(ctx, i) })
}

func (s *session) checkTrust(ctx context.Context) error {
	return s.each(func(i int, r state.Repo, _ Repo) error {
		err := s.Repos[i].Trust.Check(ctx, r.TrustHash)
		if errors.Is(err, ErrUntrusted) {
			return usage("%v", err)
		}
		return err
	})
}
