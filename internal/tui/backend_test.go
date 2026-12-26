package tui

import (
	"testing"

	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/state"
)

func TestNameOfATask(t *testing.T) {
	r := Real{Host: host.Host{Home: t.TempDir()}}
	st := state.State{SchemaVersion: state.SchemaVersion, Phase: state.PlanReview, Slug: "add-search-a1b2c3", Branch: "add-search", Repos: []state.Repo{{ID: "api-1", Name: "api", Main: true}}}
	check := func(want string) {
		t.Helper()
		if err := r.task(st.Slug).Save(st); err != nil {
			t.Fatal(err)
		}
		all, err := r.Overview()
		if err != nil || len(all.Items) != 1 || all.Items[0].Name != want {
			t.Fatalf("%+v %v, want %q", all.Items, err, want)
		}
	}
	check("add-search")
	if err := r.task(st.Slug).Write(state.TaskFile, []byte("zrob wyszukiwanie\npo nazwie")); err != nil {
		t.Fatal(err)
	}
	check("zrob wyszukiwanie")
	st.Title = "Add search by name"
	check("Add search by name")
}
