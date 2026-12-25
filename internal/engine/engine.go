// Package engine prowadzi zadanie przez maszynę stanów: plan, implementację
// oraz pętlę testów, review i poprawek. Nie zna Dockera, Gita ani sposobu
// logowania, korzysta z nich przez interfejsy z ports.go.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/state"
)

type Engine struct {
	Store     state.Store
	Workspace string // bezwzględna ścieżka worktree
	GitDir    string // katalog Gita tego worktree na hoście
	Timeouts  config.Timeouts

	Container Container
	AgentRepo AgentRepo
	Repo      Repo
	Claude    Claude
	Trust     Trust
	Auth      Auth

	// Output dostaje kopię agent.log i tests.log, żeby człowiek widział postęp.
	// Może być nil. Treść nie jest zaufana, więc czyści ją odbiorca.
	Output io.Writer
}

// session to jedna komenda trzymająca blokadę worktree.
type session struct {
	*Engine
	lock *state.Lock
	task state.Task
	st   state.State
	cfg  config.Repo // kopia z katalogu zadania
	// partial: pierwszy krok agenta jest wznowieniem przerwanej pracy.
	partial bool
	// orphan: procesu w kontenerze nie udało się zatrzymać. run zostaje
	// aktywny, żeby następna komenda spróbowała ponownie.
	orphan bool
}

// open bierze blokadę, sprząta po procesie, który padł, i wczytuje zadanie
// bieżącego brancha.
func (e *Engine) open(ctx context.Context) (_ *session, err error) {
	lock, err := e.Store.Lock(state.WorkspaceID(e.Workspace))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			lock.Release()
		}
	}()
	if err := e.recover(ctx); err != nil {
		return nil, err
	}
	branch, err := e.Repo.Branch(ctx)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		return nil, usage("HEAD nie wskazuje na branch, przełącz się na branch zadania")
	}
	s, err := e.load(branch)
	if err != nil {
		return nil, err
	}
	if ws := s.st.Devcontainer.WorkspaceFolder; s.st.Phase != state.Idle && ws != e.Workspace {
		return nil, usage("zadanie na branchu %s należy do katalogu %s", branch, ws)
	}
	s.lock = lock
	return s, nil
}

func (e *Engine) load(branch string) (*session, error) {
	slug := state.Slug(branch)
	s := &session{Engine: e, task: e.Store.Task(slug)}
	var err error
	if s.st, err = s.task.Load(); err != nil {
		return nil, err
	}
	s.st.Branch, s.st.Slug = branch, slug
	if s.st.Phase == state.Idle {
		return s, nil
	}
	data, err := s.task.Read(state.ConfigFile)
	if err != nil {
		return nil, err
	}
	if s.cfg, err = config.ParseRepo([]byte(data)); err != nil {
		return nil, fmt.Errorf("kopia konfiguracji zadania: %w", err)
	}
	return s, nil
}

func (s *session) close() { s.lock.Release() }

// recover wywołuje się przy wolnej blokadzie. Aktywna praca oznacza wtedy, że
// poprzedni proces padł. Sprawdza wszystkie zadania tego worktree, bo człowiek
// mógł w międzyczasie zmienić branch.
func (e *Engine) recover(ctx context.Context) error {
	states, err := e.Store.States()
	if err != nil {
		return err
	}
	for _, st := range states {
		if st.Devcontainer.WorkspaceFolder != e.Workspace || !(st.Run.Active || st.Phase.Working()) {
			continue
		}
		s := &session{Engine: e, task: e.Store.Task(st.Slug), st: st}
		if st.Run.RunID != "" {
			if err := e.terminate(ctx, st.Run.RunID); err != nil {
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
	next := s.st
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

// Status zwraca stan zadania bez brania blokady. running mówi, czy w tym
// worktree działa teraz proces flow.
func (e *Engine) Status(ctx context.Context) (st state.State, running bool, err error) {
	branch, err := e.Repo.Branch(ctx)
	if err != nil {
		return state.State{}, false, err
	}
	if st, err = e.Store.Task(state.Slug(branch)).Load(); err != nil {
		return state.State{}, false, err
	}
	if branch != "" {
		st.Branch, st.Slug = branch, state.Slug(branch)
	}
	_, running, err = e.Store.LockOwner(state.WorkspaceID(e.Workspace))
	return st, running, err
}

// Cancel wysyła SIGINT do procesu, który pracuje w tym worktree. Resztą
// zajmuje się tamten proces.
func (e *Engine) Cancel() error {
	pid, held, err := e.Store.LockOwner(state.WorkspaceID(e.Workspace))
	if err != nil {
		return err
	}
	// Wolna blokada oznacza, że zapisany PID może należeć do obcego procesu.
	if !held || pid <= 0 {
		return usage("w tym katalogu nic nie działa")
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGINT)
}

// Plan zaczyna nowe zadanie i tworzy plan.
func (e *Engine) Plan(ctx context.Context, description string) error {
	if strings.TrimSpace(description) == "" {
		return usage("podaj opis zadania: flow plan \"<opis>\"")
	}
	s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if !s.st.Allows(state.ActPlan) {
		return notAllowed(s.st, state.ActPlan)
	}
	if err := s.checkTrust(ctx); err != nil {
		return err
	}
	cfg, err := s.newTaskConfig(ctx)
	if err != nil {
		return err
	}
	head, err := s.Repo.Head(ctx)
	if err != nil {
		return err
	}
	cfgJSON, err := marshal(cfg)
	if err != nil {
		return err
	}
	if err := s.task.Archive(time.Now()); err != nil {
		return err
	}
	if err := s.task.Write(state.TaskFile, []byte(description)); err != nil {
		return err
	}
	if err := s.task.Write(state.ConfigFile, cfgJSON); err != nil {
		return err
	}
	s.cfg = cfg
	s.st = state.State{
		Branch: s.st.Branch, Slug: s.st.Slug,
		Round: 1, MaxLoops: cfg.MaxLoops,
		BaseCommit: head, ImportedCommit: head, GitDir: e.GitDir,
		Devcontainer: state.Devcontainer{WorkspaceFolder: e.Workspace},
	}
	return s.start(ctx, func(st *state.State) { st.Phase = state.Plan })
}

// newTaskConfig sprawdza warunki flow plan i zwraca konfigurację zadania
// z ustalonym głównym branchem.
func (s *session) newTaskConfig(ctx context.Context) (config.Repo, error) {
	var none config.Repo
	data, err := s.Trust.RepoConfig(ctx)
	if err != nil {
		return none, err
	}
	cfg, err := config.ParseRepo(data)
	if err != nil {
		return none, usage("%v", err)
	}
	if cfg.BaseBranch == "" {
		if cfg.BaseBranch, err = s.Repo.DefaultBranch(ctx); err != nil {
			return none, err
		}
		if cfg.BaseBranch == "" {
			return none, usage("nie znam głównego brancha, dodaj base_branch do .flow/config.json")
		}
	}
	if s.st.Branch == cfg.BaseBranch {
		return none, usage("agent nie może pracować na głównym branchu %s, utwórz branch zadania", cfg.BaseBranch)
	}
	if sub, err := s.Repo.HasSubmodules(ctx); err != nil {
		return none, err
	} else if sub {
		return none, usage("repozytoria z submodułami nie są obsługiwane")
	}
	if err := s.requireClean(ctx); err != nil {
		return none, err
	}
	// Repozytorium agenta jest jedno na worktree i nowy plan je zastąpi.
	states, err := s.Store.States()
	if err != nil {
		return none, err
	}
	for _, other := range states {
		if other.ImportPending && other.Devcontainer.WorkspaceFolder == s.Workspace {
			return none, usage("zadanie na branchu %s ma nieprzeniesione commity agenta; przełącz się na nie i uruchom flow resume albo flow reset", other.Branch)
		}
	}
	return cfg, nil
}

// Approve przyjmuje plan, uruchamia implementację, a po niej pętlę.
func (e *Engine) Approve(ctx context.Context) error {
	return e.withTask(ctx, state.ActApprove, func(s *session) error {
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
	return e.withTask(ctx, state.ActVerify, func(s *session) error {
		if err := s.beforeHumanRound(ctx); err != nil {
			return err
		}
		base, err := s.movedBase(ctx)
		if err != nil {
			return err
		}
		sameRound := s.st.Phase == state.Blocked
		return s.start(ctx, func(st *state.State) {
			if !sameRound {
				newRound(st)
				st.HumanNotes = false
			}
			st.BaseCommit = base
			st.ApprovedCommit = ""
			st.Phase, st.Step, st.Iteration = state.AutoReview, state.StepTests, nil
		})
	})
}

// movedBase zwraca nową wspólną bazę, gdy człowiek włączył nowszy główny
// branch do brancha zadania. Inaczej review obejmowałoby cudze zmiany.
func (s *session) movedBase(ctx context.Context) (string, error) {
	head, err := s.Repo.Head(ctx)
	if err != nil {
		return "", err
	}
	tip, err := s.Repo.Resolve(ctx, s.cfg.BaseBranch)
	if err != nil {
		return "", err
	}
	base, err := s.Repo.MergeBase(ctx, tip, head)
	if err != nil {
		return "", err
	}
	newer, err := s.Repo.IsAncestor(ctx, s.st.BaseCommit, base)
	if err != nil {
		return "", err
	}
	// base == head znaczy, że cały branch jest już w głównym. Diff byłby pusty.
	if !newer || base == head {
		return s.st.BaseCommit, nil
	}
	return base, nil
}

// SaveHumanReview zapisuje uwagi z flow review w miejsce poprzednich.
func (e *Engine) SaveHumanReview(ctx context.Context, text string) error {
	return e.withTask(ctx, state.ActReview, func(s *session) error {
		return s.task.Write(state.HumanReviewFile, []byte(text))
	})
}

// Rework zleca agentowi poprawki według human-review.md i podanych uwag.
func (e *Engine) Rework(ctx context.Context, notes string) error {
	return e.withTask(ctx, state.ActRework, func(s *session) error {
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
	return s.requireClean(ctx)
}

// Resume wznawia przerwany krok od początku.
func (e *Engine) Resume(ctx context.Context) error {
	return e.withTask(ctx, state.ActResume, func(s *session) error {
		if err := s.checkTrust(ctx); err != nil {
			return err
		}
		if err := s.settle(ctx); err != nil {
			return err
		}
		step := s.st.Step
		// Wyniki testów są ważne tylko dla tego samego kodu.
		if step == state.StepReview {
			tree, err := s.Repo.WorkTree(ctx)
			if err != nil {
				return err
			}
			if it := s.st.Iteration; it == nil || it.Tree != tree || s.st.Blocked.Reason == state.WorkspaceModified {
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
	return e.withTask(ctx, state.ActResetLoops, func(s *session) error {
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
	return e.withTask(ctx, state.ActReset, func(s *session) error {
		if s.st.ImportPending && !force {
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
		return s.task.Archive(time.Now())
	})
}

// Done zapisuje zgodę człowieka. Potwierdzenie w terminalu należy do CLI i TUI.
// force pomija tylko porównanie kodu z ostatnim PASS.
func (e *Engine) Done(ctx context.Context, force bool) error {
	return e.withTask(ctx, state.ActDone, func(s *session) error {
		if err := s.requireClean(ctx); err != nil {
			return err
		}
		head, err := s.Repo.Head(ctx)
		if err != nil {
			return err
		}
		tree, err := s.Repo.CommitTree(ctx, head)
		if err != nil {
			return err
		}
		if tree != s.st.VerifiedTree && !force {
			return usage("kod zmienił się po ostatnim sprawdzeniu, uruchom: flow verify")
		}
		return s.update(func(st *state.State) {
			st.Phase = state.Done
			st.ApprovedCommit = head
		})
	})
}

func newRound(st *state.State) {
	st.Round++
	st.LoopCount = 0
}

// withTask otwiera sesję i sprawdza, czy akcja jest dozwolona.
func (e *Engine) withTask(ctx context.Context, a state.Action, fn func(*session) error) error {
	s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	if !s.st.Allows(a) {
		return notAllowed(s.st, a)
	}
	return fn(s)
}

func (s *session) requireClean(ctx context.Context) error {
	clean, err := s.Repo.Clean(ctx)
	if err != nil {
		return err
	}
	if !clean {
		return usage("w katalogu są niezacommitowane zmiany, najpierw je zacommituj")
	}
	return nil
}

// checkTrust na początku komendy odmawia pracy, ale nie zmienia stanu.
func (s *session) checkTrust(ctx context.Context) error {
	err := s.Trust.Check(ctx)
	if errors.Is(err, ErrUntrusted) {
		return usage("%v", err)
	}
	return err
}
