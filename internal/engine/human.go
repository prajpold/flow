package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/prajpold/flow/internal/state"
)

// Check mówi, czy akcja jest teraz dozwolona. Służy do odmowy, zanim człowiek
// zobaczy pytanie o potwierdzenie; sama akcja sprawdza to jeszcze raz.
func (e *Engine) Check(ctx context.Context, a state.Action) error {
	return e.withTask(ctx, a, func(*session) error { return nil })
}

// PlanPath zwraca ścieżkę plan.md do edycji. Blokady na czas edycji nie
// trzyma, więc edytor nie wygląda jak pracujący agent.
func (e *Engine) PlanPath(ctx context.Context) (path string, err error) {
	err = e.withTask(ctx, state.ActEditPlan, func(s *session) error {
		path = s.task.Path(state.PlanFile)
		return nil
	})
	return path, err
}

// ReviewInfo to dane dla flow review.
type ReviewInfo struct {
	Base          string // base_commit
	Head          string
	CriticalFiles []string
}

// ReviewPreview zbiera dane do review człowieka i niczego nie zmienia.
func (e *Engine) ReviewPreview(ctx context.Context) (info ReviewInfo, err error) {
	err = e.withTask(ctx, state.ActReview, func(s *session) error {
		info.Base = s.st.BaseCommit
		if info.Head, err = s.Repo.Head(ctx); err != nil {
			return err
		}
		tree, err := s.Repo.WorkTree(ctx)
		if err != nil {
			return err
		}
		diff, err := s.Repo.Diff(ctx, info.Base, tree)
		if err != nil {
			return err
		}
		info.CriticalFiles = s.cfg.CriticalFiles(diff.Files)
		return nil
	})
	return info, err
}

// Up podnosi kontener i sprawdza wymagania, ale nie zaczyna pracy.
func (e *Engine) Up(ctx context.Context) error {
	return e.locked(func() error {
		if err := (&session{Engine: e}).checkTrust(ctx); err != nil {
			return err
		}
		limit := time.Duration(e.Timeouts.Up)
		upCtx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		_, err := e.Container.Up(upCtx)
		if err != nil && ctx.Err() == nil && upCtx.Err() != nil {
			return fmt.Errorf("kontener nie wstał w czasie %s", limit)
		}
		return err
	})
}

// Down zatrzymuje kontener. Gdy trwa praca, odmawia.
func (e *Engine) Down(ctx context.Context) error {
	return e.locked(func() error {
		ctx, cancel := context.WithTimeout(ctx, shortTimeout)
		defer cancel()
		return e.Container.Stop(ctx)
	})
}

// ApproveTrust zapisuje zatwierdzenie, gdy nic nie pracuje.
func (e *Engine) ApproveTrust(save func() error) error { return e.locked(save) }

// locked wykonuje fn z blokadą worktree, ale bez wczytywania zadania.
func (e *Engine) locked(fn func() error) error {
	lock, err := e.Store.Lock(state.WorkspaceID(e.Workspace))
	if err != nil {
		return err
	}
	defer lock.Release()
	return fn()
}
