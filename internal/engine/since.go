package engine

import (
	"context"
	"maps"
	"regexp"
	"slices"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/state"
)

var commitID = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

func sinceSeen(ctx context.Context, git Repo, r state.Repo, head string, marks map[string]api.Seen) ([]api.Since, error) {
	var out []api.Since
	known := map[string]bool{head: true}
	add := func(seen api.Seen) error {
		for _, c := range seen.Commits {
			if c.Repo != r.Name || known[c.Commit] || !commitID.MatchString(c.Commit) {
				continue
			}
			known[c.Commit] = true
			one := api.Since{Commit: c.Commit, Full: true}
			if same, err := git.IsAncestor(ctx, r.BaseCommit, c.Commit); err == nil && same {
				if diff, err := git.Diff(ctx, c.Commit, head, ""); err == nil {
					one.Diff, one.Full = diff.Text, false
				}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			out = append(out, one)
		}
		return nil
	}
	for _, page := range slices.Sorted(maps.Keys(marks)) {
		seen := marks[page]
		if err := add(seen); err != nil {
			return nil, err
		}
		if seen.Was != nil {
			if err := add(*seen.Was); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
