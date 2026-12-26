package gitx

import (
	"context"
	"fmt"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

func (r Repo) CheckMerge(ctx context.Context, baseHead, commit string) error {
	if err := CheckVersion(ctx); err != nil {
		return err
	}
	_, err := r.mergedTree(ctx, baseHead, commit)
	return err
}

func (r Repo) Merge(ctx context.Context, base, baseHead, commit, message string) (string, error) {
	tree, err := r.mergedTree(ctx, baseHead, commit)
	if err != nil {
		return "", err
	}
	name, email, err := Identity(ctx)
	if err != nil {
		return "", err
	}
	cmd := r.Command(ctx, "commit-tree", tree, "-p", baseHead, "-p", commit, "-m", message)
	cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	out, err := output(ctx, cmd)
	if err != nil {
		return "", err
	}
	merged := strings.TrimSpace(out)
	return merged, r.Push(ctx, merged, base)
}

func (r Repo) mergedTree(ctx context.Context, baseHead, commit string) (string, error) {
	tree, err := r.line(ctx, "merge-tree", "--write-tree", "--no-messages", baseHead, commit)
	if exitCode(err) == 1 {
		return "", engine.ErrMergeConflict
	}
	return tree, err
}

func CheckVersion(ctx context.Context) error {
	const major, minor = 2, 38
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
