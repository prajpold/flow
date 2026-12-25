package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

// Merge tworzy merge commit w base. Bez otwartego base nie dotyka żadnych
// plików, a gdy base jest otwarty w innym worktree, robi merge tam.
func (r Repo) Merge(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	other, open, err := r.baseWorktree(ctx, base)
	if err != nil {
		return "", err
	}
	if !open {
		return r.mergeTree(ctx, base, baseHead, commit, message)
	}
	return other.mergeHere(ctx, base, baseHead, commit, message)
}

// CheckMerge sprawdza warunki Merge i konflikty, ale niczego nie zmienia.
func (r Repo) CheckMerge(ctx context.Context, base, baseHead, commit string) error {
	other, open, err := r.baseWorktree(ctx, base)
	if err != nil {
		return err
	}
	if open {
		if err := other.readyForMerge(ctx, base, baseHead); err != nil {
			return err
		}
	}
	_, err = r.mergedTree(ctx, baseHead, commit)
	return err
}

// baseWorktree znajduje katalog, w którym base jest otwarty.
func (r Repo) baseWorktree(ctx context.Context, base string) (other Repo, open bool, err error) {
	if err := needVersion(ctx, 2, 38); err != nil {
		return Repo{}, false, err
	}
	path, err := r.openIn(ctx, base)
	if err != nil || path == "" {
		return Repo{}, false, err
	}
	if other, err = Find(ctx, path); err != nil {
		return Repo{}, false, err
	}
	if other.Common != r.Common {
		return Repo{}, false, fmt.Errorf("katalog %s nie należy już do tego repozytorium", path)
	}
	return other, true, nil
}

func (r Repo) mergedTree(ctx context.Context, baseHead, commit string) (string, error) {
	tree, err := r.line(ctx, "merge-tree", "--write-tree", "--no-messages", baseHead, commit)
	if exitCode(err) == 1 {
		return "", engine.ErrMergeConflict
	}
	return tree, err
}

func (r Repo) mergeTree(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	tree, err := r.mergedTree(ctx, baseHead, commit)
	if err != nil {
		return "", err
	}
	merged, err := r.line(ctx, "commit-tree", tree, "-p", baseHead, "-p", commit, "-m", message)
	if err != nil {
		return "", err
	}
	// Stara wartość pilnuje, że base nie zmienił się od zgody człowieka.
	_, err = r.run(ctx, "update-ref", "-m", "flow: "+message, "refs/heads/"+base, merged, baseHead)
	return merged, err
}

// readyForMerge sprawdza katalog, w którym base jest otwarty.
func (r Repo) readyForMerge(ctx context.Context, base, baseHead string) error {
	clean, err := r.Clean(ctx)
	if err != nil {
		return err
	}
	if !clean {
		return fmt.Errorf("branch %s jest otwarty w %s i ma tam niezacommitowane zmiany", base, r.Root)
	}
	if head, err := r.Head(ctx); err != nil {
		return err
	} else if head != baseHead {
		return fmt.Errorf("branch %s zmienił się po potwierdzeniu, uruchom flow merge ponownie", base)
	}
	return nil
}

// mergeHere robi merge w katalogu, w którym base jest otwarty.
func (r Repo) mergeHere(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	err := r.readyForMerge(ctx, base, baseHead)
	if err != nil {
		return "", err
	}
	// Zaczętego merge nie przerywamy w połowie.
	ctx = context.WithoutCancel(ctx)
	_, err = r.run(ctx, "-c", "merge.autoStash=false", "-c", "rerere.enabled=false",
		"merge", "--quiet", "--no-ff", "--commit", "--no-squash", "--no-edit", "--no-gpg-sign", "-m", message, commit)
	if err == nil {
		return r.Head(ctx)
	}
	unmerged, lsErr := r.run(ctx, "ls-files", "--unmerged")
	if inMerge, refErr := r.line(ctx, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); refErr == nil && inMerge != "" {
		if _, abortErr := r.run(ctx, "merge", "--abort"); abortErr != nil {
			return "", errors.Join(err, fmt.Errorf("nie udało się cofnąć merge w %s: %w", r.Root, abortErr))
		}
	}
	if lsErr == nil && unmerged != "" {
		return "", engine.ErrMergeConflict
	}
	return "", err
}

// RemoveWorktree usuwa ten worktree razem z plikami ignorowanymi. Git odmawia,
// gdy są w nim inne zmiany. Branch zostaje.
func (r Repo) RemoveWorktree(ctx context.Context) error {
	if !r.Linked() {
		return fmt.Errorf("%s to główny katalog repozytorium, a nie worktree", r.Root)
	}
	if _, err := os.Stat(r.GitDir); errors.Is(err, os.ErrNotExist) {
		return nil // Git już go nie zna
	}
	common := Repo{Root: r.Common, GitDir: r.Common, Common: r.Common}
	_, err := common.run(ctx, "worktree", "remove", "--", r.Root)
	return err
}

// openIn zwraca katalog, w którym branch jest otwarty, albo pusty tekst.
func (r Repo) openIn(ctx context.Context, branch string) (string, error) {
	out, err := r.run(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", err
	}
	for _, entry := range strings.Split(out, "\x00\x00") {
		var path string
		var match, gone bool
		for _, line := range strings.Split(entry, "\x00") {
			switch key, value, _ := strings.Cut(line, " "); key {
			case "worktree":
				path = value
			case "branch":
				match = value == "refs/heads/"+branch
			case "prunable":
				gone = true // katalogu już nie ma
			}
		}
		if match && !gone {
			return path, nil
		}
	}
	return "", nil
}

func needVersion(ctx context.Context, major, minor int) error {
	out, err := output(ctx, Command(ctx, "version"))
	if err != nil {
		return err
	}
	var a, b int
	if _, err := fmt.Sscanf(out, "git version %d.%d", &a, &b); err != nil {
		return fmt.Errorf("nieznana wersja Gita: %q", strings.TrimSpace(out))
	}
	if a < major || a == major && b < minor {
		return fmt.Errorf("potrzebny git %d.%d lub nowszy, a jest %d.%d", major, minor, a, b)
	}
	return nil
}
