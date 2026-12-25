package engine

import (
	"context"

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
