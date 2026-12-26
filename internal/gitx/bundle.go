package gitx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/prajpold/flow/internal/state"
)

func (r Repo) Bundle(ctx context.Context, out io.Writer, revs ...string) error {
	return pipe(ctx, r.Command(ctx, append([]string{"bundle", "create", "--quiet", "-"}, revs...)...), out)
}

func (r Repo) ImportBundle(ctx context.Context, branch, file string) (head string, err error) {
	ref, tmp := "refs/heads/"+branch, "refs/flow/import/"+state.BranchID(branch)
	current, err := r.Resolve(ctx, branch)
	if err != nil {
		return "", err
	}
	defer func() {
		_, delErr := r.run(context.WithoutCancel(ctx), "update-ref", "-d", tmp)
		if err == nil && delErr != nil {
			head, err = "", delErr
		}
	}()
	_, err = r.run(ctx, "-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true",
		"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		"--no-auto-maintenance", "--no-prune", "--refmap=", "--end-of-options", file, "+"+ref+":"+tmp)
	if err != nil {
		return "", fmt.Errorf("Git rejected the agent bundle: %w", err)
	}
	next, err := r.commit(ctx, tmp)
	if err != nil {
		return "", err
	}
	if done, err := r.IsAncestor(ctx, next, current); err != nil || done {
		return next, err
	}
	if ok, err := r.IsAncestor(ctx, current, next); err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("diverged history: agent commit %s does not descend from %s", next, current)
	}
	if err := r.noNewSubmodules(ctx, current, next); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	_, err = r.run(context.WithoutCancel(ctx), "update-ref", ref, next, current)
	return next, err
}

func (r Repo) noNewSubmodules(ctx context.Context, from, to string) error {
	out, err := r.run(ctx, "log", "--format=", "--raw", "-m", "--no-renames", "--no-abbrev",
		"--no-ext-diff", "--no-textconv", "--no-color", "--no-show-signature", "--ignore-submodules=none", from+".."+to, "--")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 1 && strings.HasPrefix(line, ":") && f[1] == ModeGitlink {
			return errors.New("the agent added a submodule, which flow does not support")
		}
	}
	return nil
}
