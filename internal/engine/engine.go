// Package engine prowadzi zadanie przez maszynę stanów: plan, implementację
// oraz pętlę testów, review i poprawek. Nie zna Dockera, Gita ani sposobu
// logowania, korzysta z nich przez interfejsy z ports.go.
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

// Engine obsługuje jedno zadanie.
type Engine struct {
	Store state.Store
	Slug  string
	// New opisuje zadanie, którego jeszcze nie ma: Branch i Repos, w których
	// wystarczą dane o katalogu roboczym.
	New      state.State
	Timeouts config.Timeouts

	Host Host
	Auth Auth

	// Output dostaje kopię agent.log i tests.log, żeby człowiek widział postęp.
	// Może być nil. Treść nie jest zaufana, więc czyści ją odbiorca.
	Output io.Writer
}

// session to jedna komenda trzymająca blokady zadania i jego katalogów.
type session struct {
	*Engine
	*Tools
	unlock func()
	task   state.Task
	st     state.State
	cfg    []config.Repo // kopie z katalogu zadania, w kolejności repozytoriów
	// partial: pierwszy krok agenta jest wznowieniem przerwanej pracy.
	partial bool
	// orphan: procesu w kontenerze nie udało się zatrzymać. run zostaje
	// aktywny, żeby następna komenda spróbowała ponownie.
	orphan bool
}

// open bierze blokady, sprząta po procesie, który padł, i wczytuje zadanie.
// Zwrócony context anuluje też Cancel.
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
			return ctx, nil, fmt.Errorf("kopia konfiguracji zadania (%s): %w", r.Name, err)
		}
		s.cfg = append(s.cfg, cfg)
	}
	return ctx, s, nil
}

// current zwraca zapisany stan albo, gdy zadania nie ma, stan IDLE z danymi
// nowego zadania.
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

// recover wywołuje się przy wolnych blokadach. Aktywna praca oznacza wtedy, że
// poprzedni proces padł. Sprawdza wszystkie zadania, które pracowały w tych
// samych katalogach, bo człowiek mógł w międzyczasie zmienić branch.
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
				return fmt.Errorf("po przerwanej pracy został proces w kontenerze: %w", err)
			}
		}
		if !st.Phase.Working() {
			if err := s.update(func(*state.State) {}); err != nil {
				return err
			}
			continue
		}
		err := s.block(&halt{reason: state.Interrupted, message: "poprzedni proces flow został zabity"})
		var b *BlockedError
		if !errors.As(err, &b) {
			return err
		}
	}
	return nil
}

// update zapisuje zmieniony stan. Stan w pamięci zmienia się dopiero po
// udanym zapisie. Poza fazami roboczymi czyści dane o uruchomieniu.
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
	if err := s.task.Save(next); err != nil {
		return fmt.Errorf("zapis stanu: %w", err)
	}
	s.st = next
	return nil
}

// block przechodzi do BLOCKED i zwraca *BlockedError.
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

// Status zwraca stan zadania bez brania blokady. running mówi, czy nad zadaniem
// pracuje teraz proces flow.
func (e *Engine) Status(context.Context) (st state.State, running bool, err error) {
	if st, err = e.current(); err != nil {
		return state.State{}, false, err
	}
	_, running, err = e.Store.LockOwner(e.Slug)
	return st, running, err
}

// Plan zaczyna nowe zadanie i tworzy plan.
func (e *Engine) Plan(ctx context.Context, description string) error {
	if strings.TrimSpace(description) == "" {
		return usage("podaj opis zadania: flow plan \"<opis>\"")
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
		// Kontener powstaje z kopii o odcisku z chwili planowania.
		s.Tools = s.Host.Tools(st, s.Output)
		return s.start(ctx, func(st *state.State) { st.Phase = state.Plan })
	})
}

// newTask sprawdza warunki flow plan w każdym repozytorium i zwraca stan
// początkowy oraz konfiguracje z ustalonymi głównymi branchami.
func (s *session) newTask(ctx context.Context) (state.State, []config.Repo, error) {
	st := state.State{
		Branch: s.st.Branch, Slug: s.st.Slug, Round: 1,
		Devcontainer: state.Devcontainer{WorkspaceFolder: s.st.Main().Worktree},
	}
	if st.Branch == "" || len(s.st.Repos) == 0 {
		return st, nil, usage("HEAD nie wskazuje na branch, przełącz się na branch zadania")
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
			return r, cfg, usage("nie znam głównego brancha, dodaj base_branch do .flow/config.json")
		}
	}
	r.BaseBranch = cfg.BaseBranch
	if s.st.Branch == r.BaseBranch {
		return r, cfg, usage("agent nie może pracować na głównym branchu %s, utwórz branch zadania", r.BaseBranch)
	}
	if sub, err := git.HasSubmodules(ctx); err != nil {
		return r, cfg, err
	} else if sub {
		return r, cfg, usage("repozytoria z submodułami nie są obsługiwane")
	}
	if err := s.requireClean(ctx, i); err != nil {
		return r, cfg, err
	}
	// Repozytorium agenta jest jedno na worktree i nowy plan je zastąpi.
	states, err := s.Store.States()
	if err != nil {
		return r, cfg, err
	}
	for _, other := range states {
		if slices.ContainsFunc(other.Repos, func(o state.Repo) bool { return o.ImportPending && o.Worktree == r.Worktree }) {
			return r, cfg, usage("zadanie na branchu %s ma nieprzeniesione commity agenta; przełącz się na nie i uruchom flow resume albo flow reset", other.Branch)
		}
	}
	r.BaseCommit, err = git.Head(ctx)
	r.ImportedCommit = r.BaseCommit
	return r, cfg, err
}

// Approve przyjmuje plan, uruchamia implementację, a po niej pętlę.
func (e *Engine) Approve(ctx context.Context) error {
	return e.withTask(ctx, state.ActApprove, func(ctx context.Context, s *session) error {
		if err := s.checkTrust(ctx); err != nil {
			return err
		}
		if plan, err := s.task.Read(state.PlanFile); err != nil {
			return err
		} else if strings.TrimSpace(plan) == "" {
			return usage("plan jest pusty, popraw go: flow edit-plan")
		}
		return s.start(ctx, func(st *state.State) { st.Phase = state.Implement })
	})
}

// Verify uruchamia pętlę od testów, na przykład po ręcznej poprawce.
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
				// Zgoda i merge zostają tam, gdzie kod już jest połączony.
				if r.MergeCommit == "" || r.ApprovedCommit != heads[i] {
					r.ApprovedCommit, r.MergeCommit = "", ""
				}
			}
			st.Phase, st.Step, st.Iteration = state.AutoReview, state.StepTests, nil
		})
	})
}

// movedBase zwraca nową wspólną bazę, gdy człowiek włączył nowszy główny
// branch do brancha zadania. Inaczej review obejmowałoby cudze zmiany.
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
	// base == head znaczy, że cały branch jest już w głównym. Diff byłby pusty.
	if !newer || base == head {
		return r.BaseCommit, nil
	}
	return base, nil
}

// SaveHumanReview zapisuje uwagi z flow review w miejsce poprzednich.
func (e *Engine) SaveHumanReview(ctx context.Context, text string) error {
	return e.withTask(ctx, state.ActReview, func(ctx context.Context, s *session) error {
		return s.task.Write(state.HumanReviewFile, []byte(text))
	})
}

// Rework zleca agentowi poprawki według human-review.md i podanych uwag.
func (e *Engine) Rework(ctx context.Context, notes string) error {
	return e.withTask(ctx, state.ActRework, func(ctx context.Context, s *session) error {
		saved, err := s.task.Read(state.HumanReviewFile)
		if err != nil {
			return err
		}
		all := strings.TrimSpace(strings.TrimSpace(saved) + "\n\n" + strings.TrimSpace(notes))
		if all == "" {
			return usage("brak uwag; użyj flow review albo flow rework \"<uwagi>\"")
		}
		if err := s.beforeHumanRound(ctx); err != nil {
			return err
		}
		if err := s.task.Write(state.HumanReviewFile, []byte(all+"\n")); err != nil {
			return err
		}
		return s.start(ctx, func(st *state.State) {
			newRound(st)
			st.HumanNotes = true
			st.Phase, st.Step, st.Iteration = state.AutoReview, state.StepFix, nil
		})
	})
}

// beforeHumanRound to wspólne warunki verify i rework: najpierw zaległe
// commity agenta, potem czysty katalog.
func (s *session) beforeHumanRound(ctx context.Context) error {
	if err := s.checkTrust(ctx); err != nil {
		return err
	}
	if err := s.settle(ctx); err != nil {
		return err
	}
	return s.requireAllClean(ctx)
}

// Resume wznawia przerwany krok od początku.
func (e *Engine) Resume(ctx context.Context) error {
	return e.withTask(ctx, state.ActResume, func(ctx context.Context, s *session) error {
		if err := s.checkTrust(ctx); err != nil {
			return err
		}
		if err := s.settle(ctx); err != nil {
			return err
		}
		step := s.st.Step
		// Wyniki testów są ważne tylko dla tego samego kodu.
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
		s.partial = true
		return s.start(ctx, func(st *state.State) {
			st.Phase, st.Step = st.Blocked.ResumePhase, step
		})
	})
}

// ResetLoops daje zadaniu nową rundę z pełnym limitem, ale jej nie zaczyna.
func (e *Engine) ResetLoops(ctx context.Context) error {
	return e.withTask(ctx, state.ActResetLoops, func(ctx context.Context, s *session) error {
		if s.st.LoopCount == 0 {
			return nil
		}
		return s.update(newRound)
	})
}

// Reset archiwizuje artefakty i wraca do IDLE. Kodu nie zmienia. Najpierw
// przenosi na hosta zaległe commity agenta, a gdy się nie da, odmawia.
// force pomija przeniesienie i porzuca te commity, więc wymaga wyraźnej zgody
// człowieka.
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
				return usage("agent zostawił commity, których nie udało się przenieść (%v); flow reset --force je porzuci", err)
			}
		}
		if err := s.task.Archive(time.Now()); err != nil {
			return err
		}
		// Katalogi robocze zostają, więc stan musi je dalej pamiętać.
		idle := state.State{Phase: state.Idle, Branch: s.st.Branch, Slug: s.st.Slug}
		for _, r := range s.st.Repos {
			idle.Repos = append(idle.Repos, r.Workspace())
		}
		return s.update(func(st *state.State) { *st = idle })
	})
}

// Done zapisuje zgodę człowieka. Potwierdzenie w terminalu należy do CLI i TUI.
// force pomija tylko porównanie kodu z ostatnim PASS.
func (e *Engine) Done(ctx context.Context, force bool) error {
	return e.withTask(ctx, state.ActDone, func(ctx context.Context, s *session) error {
		if err := s.requireAllClean(ctx); err != nil {
			return err
		}
		heads := make([]string, len(s.st.Repos))
		err := s.each(func(i int, r state.Repo, git Repo) (err error) {
			if heads[i], err = git.Head(ctx); err != nil {
				return err
			}
			tree, err := git.CommitTree(ctx, heads[i])
			if err != nil {
				return err
			}
			if tree != r.VerifiedTree && !force {
				return usage("kod zmienił się po ostatnim sprawdzeniu, uruchom: flow verify")
			}
			return nil
		})
		if err != nil {
			return err
		}
		return s.update(func(st *state.State) {
			st.Phase = state.Done
			for i := range st.Repos {
				if r := &st.Repos[i]; r.ApprovedCommit != heads[i] {
					r.ApprovedCommit, r.MergeCommit = heads[i], ""
				}
			}
		})
	})
}

func newRound(st *state.State) {
	st.Round++
	st.LoopCount = 0
}

// withTask otwiera sesję i sprawdza, czy akcja jest dozwolona.
func (e *Engine) withTask(ctx context.Context, a state.Action, fn func(context.Context, *session) error) error {
	ctx, s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if !s.st.Allows(a) {
		return notAllowed(s.st, a)
	}
	if s.st.Phase != state.Idle && a != state.ActReset {
		if err := s.checkBranches(ctx); err != nil {
			return err
		}
	}
	return fn(ctx, s)
}

// checkBranches: poza branchem zadania komenda dotyczyłaby innego kodu.
func (s *session) checkBranches(ctx context.Context) error {
	for i, r := range s.st.Repos {
		branch, err := s.Repos[i].Git.Branch(ctx)
		if err != nil {
			return s.named(i, err)
		}
		if branch != s.st.Branch {
			return usage("w katalogu %s jest otwarty inny branch, wróć na %s", r.Worktree, s.st.Branch)
		}
	}
	return nil
}

// named dopisuje do błędu nazwę repozytorium, gdy zadanie ma ich kilka.
// Rodzaj błędu się nie zmienia.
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

// each wykonuje fn dla każdego repozytorium aż do pierwszego błędu.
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
		return usage("w katalogu są niezacommitowane zmiany, najpierw je zacommituj")
	}
	return nil
}

func (s *session) requireAllClean(ctx context.Context) error {
	return s.each(func(i int, _ state.Repo, _ Repo) error { return s.requireClean(ctx, i) })
}

// checkTrust na początku komendy odmawia pracy, ale nie zmienia stanu.
func (s *session) checkTrust(ctx context.Context) error {
	return s.each(func(i int, r state.Repo, _ Repo) error {
		err := s.Repos[i].Trust.Check(ctx, r.TrustHash)
		if errors.Is(err, ErrUntrusted) {
			return usage("%v", err)
		}
		return err
	})
}
