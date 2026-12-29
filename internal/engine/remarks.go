package engine

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/state"
)

const maxQuotedLine = 4096

func (s *session) remarks(ctx context.Context, it state.Iteration, found []Finding) ([]api.Remark, error) {
	var out []api.Remark
	files := map[[2]string][]string{}
	for _, f := range found {
		r := api.Remark{Repo: f.Repo, File: f.File, Severity: f.Severity, Text: f.Message}
		if f.Line != nil {
			r.Line = max(0, *f.Line)
		}
		if r.File != "" {
			r.File = path.Clean(r.File)
		}
		i := s.repoOf(&r)
		if i >= 0 && r.File != "" && r.Line > 0 {
			key := [2]string{r.Repo, r.File}
			lines, known := files[key]
			if !known {
				text, _, err := s.Repos[i].Git.File(ctx, it.Repos[i].Tree, r.File)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if err == nil {
					lines = strings.Split(text, "\n")
				}
				files[key] = lines
			}
			if r.Line <= len(lines) && len(lines[r.Line-1]) <= maxQuotedLine {
				r.Quote = lines[r.Line-1]
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *session) repoOf(r *api.Remark) int {
	repos := s.st.Repos
	if len(repos) == 1 {
		r.Repo = repos[0].Name
		return 0
	}
	first, rest, _ := strings.Cut(r.File, "/")
	for i, one := range repos {
		if rest != "" && one.Name == first && (r.Repo == first || !slices.ContainsFunc(repos, func(x state.Repo) bool { return x.Name == r.Repo })) {
			r.Repo, r.File = first, rest
			return i
		}
	}
	return slices.IndexFunc(repos, func(x state.Repo) bool { return x.Name == r.Repo })
}

func placeRemarks(code []RepoCode, all []api.Remark) {
	for _, r := range all {
		i := max(0, slices.IndexFunc(code, func(c RepoCode) bool { return c.Name == r.Repo }))
		if i < len(code) {
			code[i].Remarks = append(code[i].Remarks, r)
		}
	}
}
