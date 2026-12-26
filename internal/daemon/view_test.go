package daemon

import (
	"testing"

	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/state"
)

func TestNameOfATask(t *testing.T) {
	s := &Server{Host: host.Host{Home: t.TempDir()}}
	st := state.State{SchemaVersion: state.SchemaVersion, Phase: state.PlanReview, Slug: "add-search-a1b2c3", Branch: "add-search", PortBase: 20000,
		Repos: []state.Repo{{ID: "api-1", Name: "api", Dir: "api", Main: true}}}
	task := s.Host.Store().Task(st.Slug)
	check := func(want string) {
		t.Helper()
		if err := task.Save(st); err != nil {
			t.Fatal(err)
		}
		all, err := s.overview()
		if err != nil || len(all.Items) != 1 || all.Items[0].Name != want || all.Items[0].Path != "~/tasks/add-search-a1b2c3/api" {
			t.Fatalf("%+v %v, want %q", all.Items, err, want)
		}
	}
	check("add-search")
	if err := task.Write(state.TaskFile, []byte("zrob wyszukiwanie\npo nazwie")); err != nil {
		t.Fatal(err)
	}
	check("zrob wyszukiwanie")
	st.Title = "Add search by name"
	check("Add search by name")
}
