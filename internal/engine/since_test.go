package engine

import (
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
)

func TestSinceSeenCommits(t *testing.T) {
	id := func(s string) string { return strings.Repeat(s, 40) }
	seen := func(commits ...string) api.Seen {
		var out api.Seen
		for _, c := range commits {
			out.Commits = append(out.Commits, api.Commit{Repo: "project", Commit: c})
		}
		return out
	}
	w, e := newWorld(t)
	w.reviewed(e)
	st := w.wantPhase(e, "HUMAN_REVIEW")
	r := st.Main()
	w.parents[id("a")] = []string{r.BaseCommit}
	w.parents[id("b")] = nil
	was := seen(id("a"))
	one := seen(r.ImportedCommit)
	one.Was = &was
	w.diff = Diff{Text: "D"}
	git := e.Host.Tools(st).Repos[0].Git
	got, err := sinceSeen(t.Context(), git, r, r.ImportedCommit, map[string]api.Seen{"1": one, "2": seen(id("b"), "--output=x", id("a")), "3": {Commits: []api.Commit{{Repo: "other", Commit: id("c")}}}})
	if err != nil || len(got) != 2 || got[0] != (api.Since{Commit: id("a"), Diff: "D"}) || got[1] != (api.Since{Commit: id("b"), Full: true}) {
		t.Fatalf("%+v %v", got, err)
	}
}
