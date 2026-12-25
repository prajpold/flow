package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/prajpold/flow/internal/state"
)

// MergeInfo to dane, które człowiek widzi przed zgodą na merge.
type MergeInfo struct {
	Branch        string
	Base          string
	Commit        string // approved_commit
	BaseHead      string
	Commits       int
	CriticalFiles []string
	// BehindOrigin: lokalny główny branch jest za origin.
	BehindOrigin bool
	// BaseMoved: główny branch ma zmiany, z którymi nikt tego kodu nie testował.
	BaseMoved bool
	// AlreadyMerged: kod jest już w głównym branchu, na przykład po ręcznym
	// merge albo awarii tuż przed zapisem stanu.
	AlreadyMerged bool
}

// MergePreview sprawdza warunki merge i niczego nie zmienia.
func (e *Engine) MergePreview(ctx context.Context) (info MergeInfo, err error) {
	err = e.withTask(ctx, state.ActMerge, func(s *session) error {
		info, err = s.mergeInfo(ctx)
		return err
	})
	return info, err
}

// Merge łączy zaakceptowany commit z głównym branchem. Przyjmuje MergeInfo,
// które człowiek potwierdził: jeśli od tego czasu coś się zmieniło, odmawia.
func (e *Engine) Merge(ctx context.Context, confirmed MergeInfo) (mergeCommit string, err error) {
	err = e.withTask(ctx, state.ActMerge, func(s *session) error {
		info, err := s.mergeInfo(ctx)
		if err != nil {
			return err
		}
		if info.Commit != confirmed.Commit || info.Base != confirmed.Base || info.BaseHead != confirmed.BaseHead {
			return usage("branch %s albo %s zmienił się po potwierdzeniu, uruchom flow merge ponownie", info.Branch, info.Base)
		}
		mergeCommit = info.BaseHead
		if !info.AlreadyMerged {
			msg := fmt.Sprintf("Merge branch '%s'", info.Branch)
			mergeCommit, err = s.Repo.Merge(ctx, info.Base, info.BaseHead, info.Commit, msg)
			if errors.Is(err, ErrMergeConflict) {
				return fmt.Errorf("%w: włącz %s do %s, rozwiąż konflikt, a potem uruchom flow verify, flow done i flow merge",
					err, info.Base, info.Branch)
			}
			if err != nil {
				return err
			}
		}
		return s.update(func(st *state.State) { st.MergeCommit = mergeCommit })
	})
	return mergeCommit, err
}

func (s *session) mergeInfo(ctx context.Context) (MergeInfo, error) {
	info := MergeInfo{Branch: s.st.Branch, Base: s.cfg.BaseBranch, Commit: s.st.ApprovedCommit}
	head, err := s.Repo.Head(ctx)
	if err != nil {
		return info, err
	}
	if head != info.Commit {
		return info, usage("branch zmienił się po flow done, uruchom: flow verify")
	}
	if err := s.requireClean(ctx); err != nil {
		return info, err
	}
	if info.BaseHead, err = s.Repo.Resolve(ctx, info.Base); err != nil {
		return info, err
	}
	if info.AlreadyMerged, err = s.Repo.IsAncestor(ctx, info.Commit, info.BaseHead); err != nil {
		return info, err
	}
	if info.Commits, err = s.Repo.CountCommits(ctx, s.st.BaseCommit, info.Commit); err != nil {
		return info, err
	}
	diff, err := s.Repo.Diff(ctx, s.st.BaseCommit, info.Commit)
	if err != nil {
		return info, err
	}
	info.CriticalFiles = s.cfg.CriticalFiles(diff.Files)
	if info.BehindOrigin, err = s.Repo.BehindOrigin(ctx, info.Base); err != nil {
		return info, err
	}
	contained, err := s.Repo.IsAncestor(ctx, info.BaseHead, info.Commit)
	info.BaseMoved = !contained
	return info, err
}
