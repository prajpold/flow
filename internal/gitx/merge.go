package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

func (r Repo) Merge(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	if r.Remote.URL != "" {
		return r.MergeAndPush(ctx, base, baseHead, commit, message)
	}
	other, open, err := r.baseWorktree(ctx, base)
	if err != nil {
		return "", err
	}
	if !open {
		return r.mergeTree(ctx, base, baseHead, commit, message)
	}
	return other.mergeHere(ctx, base, baseHead, commit, message)
}

func (r Repo) CheckMerge(ctx context.Context, base, baseHead, commit string) error {
	if r.Remote.URL != "" {
		if err := needVersion(ctx, 2, 38); err != nil {
			return err
		}
		_, err := r.mergedTree(ctx, baseHead, commit)
		return err
	}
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
		return Repo{}, false, fmt.Errorf("directory %s no longer belongs to this repository", path)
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

func (r Repo) mergeCommit(ctx context.Context, baseHead, commit, message string) (string, error) {
	tree, err := r.mergedTree(ctx, baseHead, commit)
	if err != nil {
		return "", err
	}
	return r.line(ctx, "commit-tree", tree, "-p", baseHead, "-p", commit, "-m", message)
}

func (r Repo) mergeTree(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	merged, err := r.mergeCommit(ctx, baseHead, commit, message)
	if err != nil {
		return "", err
	}
	_, err = r.run(ctx, "update-ref", "-m", "flow: "+message, "refs/heads/"+base, merged, baseHead)
	return merged, err
}

func (r Repo) readyForMerge(ctx context.Context, base, baseHead string) error {
	clean, err := r.Clean(ctx)
	if err != nil {
		return err
	}
	if !clean {
		return fmt.Errorf("branch %s is checked out in %s and has uncommitted changes there", base, r.Root)
	}
	if head, err := r.Head(ctx); err != nil {
		return err
	} else if head != baseHead {
		return fmt.Errorf("branch %s changed after confirmation, run flow merge again", base)
	}
	return nil
}

func (r Repo) mergeHere(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	err := r.readyForMerge(ctx, base, baseHead)
	if err != nil {
		return "", err
	}
	ctx = context.WithoutCancel(ctx)
	_, err = r.run(ctx, "-c", "merge.autoStash=false", "-c", "rerere.enabled=false",
		"merge", "--quiet", "--no-ff", "--commit", "--no-squash", "--no-edit", "--no-gpg-sign", "-m", message, commit)
	if err == nil {
		return r.Head(ctx)
	}
	unmerged, lsErr := r.run(ctx, "ls-files", "--unmerged")
	if inMerge, refErr := r.line(ctx, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); refErr == nil && inMerge != "" {
		if _, abortErr := r.run(ctx, "merge", "--abort"); abortErr != nil {
			return "", errors.Join(err, fmt.Errorf("could not undo the merge in %s: %w", r.Root, abortErr))
		}
	}
	if lsErr == nil && unmerged != "" {
		return "", engine.ErrMergeConflict
	}
	return "", err
}

func (r Repo) RemoveWorktree(ctx context.Context) error {
	if !r.Linked() {
		return fmt.Errorf("%s is the main directory of the repository, not a worktree", r.Root)
	}
	if _, err := os.Stat(r.GitDir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_, err := r.bare().run(ctx, "worktree", "remove", "--", r.Root)
	return err
}

func (r Repo) openIn(ctx context.Context, branch string) (string, error) {
	list, err := r.worktrees(ctx)
	for _, w := range list {
		if w.branch == branch && !w.gone {
			return w.path, err
		}
	}
	return "", err
}

func needVersion(ctx context.Context, major, minor int) error {
	out, err := output(ctx, Command(ctx, "version"))
	if err != nil {
		return err
	}
	var a, b int
	if _, err := fmt.Sscanf(out, "git version %d.%d", &a, &b); err != nil {
		return fmt.Errorf("unknown Git version: %q", strings.TrimSpace(out))
	}
	if a < major || a == major && b < minor {
		return fmt.Errorf("git %d.%d or newer is needed, found %d.%d", major, minor, a, b)
	}
	return nil
}
