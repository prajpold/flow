package gitx

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

// Merge tworzy merge commit w base. Bez otwartego base nie dotyka żadnych
// plików, a gdy base jest otwarty w innym worktree, robi merge tam.
func (r Repo) Merge(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	if err := needVersion(ctx, 2, 38); err != nil {
		return "", err
	}
	path, err := r.openIn(ctx, base)
	if err != nil {
		return "", err
	}
	if path == "" {
		return r.mergeTree(ctx, base, baseHead, commit, message)
	}
	other, err := Find(ctx, path)
	if err != nil {
		return "", err
	}
	if other.Common != r.Common {
		return "", fmt.Errorf("katalog %s nie należy już do tego repozytorium", path)
	}
	return other.mergeHere(ctx, base, baseHead, commit, message)
}

func (r Repo) mergeTree(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	tree, err := r.line(ctx, "merge-tree", "--write-tree", "--no-messages", baseHead, commit)
	if exitCode(err) == 1 {
		return "", engine.ErrMergeConflict
	}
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

// mergeHere robi merge w katalogu, w którym base jest otwarty.
func (r Repo) mergeHere(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	clean, err := r.Clean(ctx)
	if err != nil {
		return "", err
	}
	if !clean {
		return "", &engine.UsageError{Message: fmt.Sprintf("branch %s jest otwarty w %s i ma tam niezacommitowane zmiany", base, r.Root)}
	}
	if head, err := r.Head(ctx); err != nil {
		return "", err
	} else if head != baseHead {
		return "", &engine.UsageError{Message: fmt.Sprintf("branch %s zmienił się po potwierdzeniu, uruchom flow merge ponownie", base)}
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
