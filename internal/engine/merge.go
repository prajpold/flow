package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/state"
)

// MergeInfo to dane, które człowiek widzi przed zgodą na merge.
type MergeInfo struct {
	Branch string
	Repos  []RepoMerge // tylko te, które czekają na merge
}

type RepoMerge struct {
	Name          string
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

// Merged to repozytorium, w którym merge się udał.
type Merged struct{ Name, Base, Commit string }

// MergePreview sprawdza warunki merge we wszystkich repozytoriach i niczego
// nie zmienia.
func (e *Engine) MergePreview(ctx context.Context) (info MergeInfo, err error) {
	err = e.withTask(ctx, state.ActMerge, func(ctx context.Context, s *session) error {
		info, err = s.mergeInfo(ctx)
		return err
	})
	return info, err
}

// Merge łączy zaakceptowane commity z głównymi branchami, zaczynając od
// głównego repozytorium. Przyjmuje MergeInfo, które człowiek potwierdził: jeśli
// od tego czasu coś się zmieniło, odmawia. Po awarii w połowie zwraca też to,
// co się udało, a następny Merge dokończy resztę.
func (e *Engine) Merge(ctx context.Context, confirmed MergeInfo) (done []Merged, err error) {
	err = e.withTask(ctx, state.ActMerge, func(ctx context.Context, s *session) error {
		info, err := s.mergeInfo(ctx)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(info.Repos, confirmed.Repos, func(a, b RepoMerge) bool {
			return a.Name == b.Name && a.Commit == b.Commit && a.Base == b.Base && a.BaseHead == b.BaseHead
		}) {
			return usage("branch %s albo główny branch zmienił się po potwierdzeniu, uruchom flow merge ponownie", info.Branch)
		}
		for _, m := range info.Repos {
			i := slices.IndexFunc(s.st.Repos, func(r state.Repo) bool { return r.Name == m.Name })
			commit, err := s.mergeRepo(ctx, i, m)
			if err != nil {
				if len(done) > 0 {
					err = fmt.Errorf("%w; połączone są już: %s, resztę dokończy flow merge", err, names(done))
				}
				return s.named(i, err)
			}
			done = append(done, Merged{Name: m.Name, Base: m.Base, Commit: commit})
		}
		return nil
	})
	return done, err
}

func names(done []Merged) string {
	var out []string
	for _, m := range done {
		out = append(out, m.Name)
	}
	return strings.Join(out, ", ")
}

func (s *session) mergeRepo(ctx context.Context, i int, m RepoMerge) (commit string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	commit = m.BaseHead
	if !m.AlreadyMerged {
		lock, err := s.Store.LockRepo(ctx, s.st.Repos[i].ID)
		if err != nil {
			return "", err
		}
		defer lock.Release()
		commit, err = s.Repos[i].Git.Merge(ctx, m.Base, m.BaseHead, m.Commit, fmt.Sprintf("Merge branch '%s'", s.st.Branch))
		if err != nil {
			return "", s.conflict(m.Base, err)
		}
	}
	return commit, s.update(func(st *state.State) { st.Repos[i].MergeCommit = commit })
}

func (s *session) conflict(base string, err error) error {
	if !errors.Is(err, ErrMergeConflict) {
		return err
	}
	return fmt.Errorf("%w: włącz %s do %s, rozwiąż konflikt, a potem uruchom flow verify, flow done i flow merge",
		err, base, s.st.Branch)
}

func (s *session) mergeInfo(ctx context.Context) (MergeInfo, error) {
	info := MergeInfo{Branch: s.st.Branch}
	err := s.each(func(i int, r state.Repo, git Repo) error {
		if !r.ToMerge() {
			return nil
		}
		m, err := s.repoMerge(ctx, i, r, git)
		if err != nil {
			return s.conflict(r.BaseBranch, err)
		}
		info.Repos = append(info.Repos, m)
		return nil
	})
	return info, err
}

func (s *session) repoMerge(ctx context.Context, i int, r state.Repo, git Repo) (RepoMerge, error) {
	m := RepoMerge{Name: r.Name, Base: r.BaseBranch, Commit: r.ApprovedCommit}
	head, err := git.Head(ctx)
	if err != nil {
		return m, err
	}
	if head != m.Commit {
		return m, errors.New("branch zmienił się po flow done, uruchom: flow verify")
	}
	if clean, err := git.Clean(ctx); err != nil {
		return m, err
	} else if !clean {
		return m, errors.New("w katalogu są niezacommitowane zmiany, najpierw je zacommituj")
	}
	if m.BaseHead, err = git.Resolve(ctx, m.Base); err != nil {
		return m, err
	}
	if m.AlreadyMerged, err = git.IsAncestor(ctx, m.Commit, m.BaseHead); err != nil {
		return m, err
	}
	if !m.AlreadyMerged {
		if err := git.CheckMerge(ctx, m.Base, m.BaseHead, m.Commit); err != nil {
			return m, err
		}
	}
	if m.Commits, err = git.CountCommits(ctx, r.BaseCommit, m.Commit); err != nil {
		return m, err
	}
	if m.CriticalFiles, err = s.criticalFiles(ctx, i, m.Commit); err != nil {
		return m, err
	}
	if m.BehindOrigin, err = git.BehindOrigin(ctx, m.Base); err != nil {
		return m, err
	}
	contained, err := git.IsAncestor(ctx, m.BaseHead, m.Commit)
	m.BaseMoved = !contained
	return m, err
}

// criticalFiles zwraca zmienione pliki krytyczne, ze ścieżkami w repozytorium.
func (s *session) criticalFiles(ctx context.Context, i int, to string) ([]string, error) {
	diff, err := s.Repos[i].Git.Diff(ctx, s.st.Repos[i].BaseCommit, to, "")
	return s.cfg[i].CriticalFiles(diff.Files), err
}
