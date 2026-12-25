package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/prajpold/flow/internal/state"
)

// Check mówi, czy akcja jest teraz dozwolona. Służy do odmowy, zanim człowiek
// zobaczy pytanie o potwierdzenie; sama akcja sprawdza to jeszcze raz.
func (e *Engine) Check(ctx context.Context, a state.Action) error {
	return e.withTask(ctx, a, func(context.Context, *session) error { return nil })
}

// PlanPath zwraca ścieżkę plan.md do edycji. Blokady na czas edycji nie
// trzyma, więc edytor nie wygląda jak pracujący agent.
func (e *Engine) PlanPath(ctx context.Context) (path string, err error) {
	err = e.withTask(ctx, state.ActEditPlan, func(ctx context.Context, s *session) error {
		path = s.task.Path(state.PlanFile)
		return nil
	})
	return path, err
}

// ReviewInfo to dane dla flow review o jednym repozytorium.
type ReviewInfo struct {
	Name          string
	Worktree      string
	GitDir        string
	Base          string // base_commit
	Head          string
	Changed       bool
	CriticalFiles []string
}

// ReviewPreview zbiera dane do review człowieka i niczego nie zmienia.
func (e *Engine) ReviewPreview(ctx context.Context) (out []ReviewInfo, err error) {
	err = e.withTask(ctx, state.ActReview, func(ctx context.Context, s *session) error {
		return s.each(func(i int, r state.Repo, git Repo) error {
			info := ReviewInfo{Name: r.Name, Worktree: r.Worktree, GitDir: r.GitDir, Base: r.BaseCommit}
			if info.Head, err = git.Head(ctx); err != nil {
				return err
			}
			tree, err := git.WorkTree(ctx)
			if err != nil {
				return err
			}
			base, err := git.CommitTree(ctx, info.Base)
			if err != nil {
				return err
			}
			info.Changed = tree != base
			if info.CriticalFiles, err = s.criticalFiles(ctx, i, tree); err != nil {
				return err
			}
			out = append(out, info)
			return nil
		})
	})
	return out, err
}

// Up podnosi kontener i sprawdza wymagania, ale nie zaczyna pracy. Działa także
// bez zadania, z konfiguracją zatwierdzoną dla plików z katalogu.
func (e *Engine) Up(ctx context.Context) error {
	return e.locked(ctx, func(ctx context.Context, s *session) error {
		if s.st.Phase == state.Idle {
			for i := range s.st.Repos {
				hash, err := s.Repos[i].Trust.Current(ctx)
				if err != nil {
					return s.named(i, usage("%v", err))
				}
				s.st.Repos[i].TrustHash = hash
			}
			s.Tools = e.Host.Tools(s.st, e.Output)
		} else if err := s.checkTrust(ctx); err != nil {
			return err
		}
		limit := time.Duration(e.Timeouts.Up)
		upCtx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		_, err := s.Container.Up(upCtx)
		if err != nil && ctx.Err() == nil && upCtx.Err() != nil {
			return fmt.Errorf("kontener nie wstał w czasie %s", limit)
		}
		return err
	})
}

// Down zatrzymuje kontener. Gdy trwa praca, odmawia.
func (e *Engine) Down(ctx context.Context) error {
	return e.locked(ctx, func(ctx context.Context, s *session) error {
		ctx, cancel := context.WithTimeout(ctx, shortTimeout)
		defer cancel()
		return s.Container.Stop(ctx)
	})
}

// ApproveTrust zapisuje zatwierdzenie konfiguracji z podanego worktree, gdy nic
// nie pracuje. Zadanie używa od tej chwili nowego odcisku.
func (e *Engine) ApproveTrust(ctx context.Context, worktree string, save func() (hash string, err error)) error {
	return e.locked(ctx, func(_ context.Context, s *session) error {
		hash, err := save()
		if err != nil || s.st.Phase == state.Idle {
			return err
		}
		i := slices.IndexFunc(s.st.Repos, func(r state.Repo) bool { return r.Worktree == worktree })
		if i < 0 {
			return nil
		}
		// Kopia konfiguracji zadania się nie zmienia, obowiązuje ta z planu.
		return s.update(func(st *state.State) { st.Repos[i].TrustHash = hash })
	})
}

// locked wykonuje fn z blokadami zadania, bez względu na jego fazę.
func (e *Engine) locked(ctx context.Context, fn func(context.Context, *session) error) error {
	ctx, s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	return fn(ctx, s)
}
