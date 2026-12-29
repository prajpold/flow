package engine

import (
	"context"
	"os"
	"reflect"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/state"
)

func TestRemarksOfTheReview(t *testing.T) {
	line := func(n int) *int { return &n }
	w, panel, e := twoRepos(t)
	w.source = map[string]string{"main.go": "one\n\ttwo\n"}
	panel.source = map[string]string{"main.go": "panel\n"}
	found := []Finding{
		{Severity: Minor, Repo: "project", File: "project/main.go", Line: line(2), Message: "a"},
		{Severity: Minor, Repo: "panel", File: "./main.go", Line: line(1), Message: "b"},
		{Severity: Minor, File: "panel/main.go", Line: line(9), Message: "c"},
		{Severity: Minor, Repo: "nobody", File: "main.go", Line: line(1), Message: "d"},
		{Severity: Minor, Repo: "panel", File: "gone.go", Line: line(-4), Message: "e"},
		{Severity: Minor, Message: "f"},
	}
	w.onReview = func(context.Context) (Review, error) { return Review{Verdict: state.Pass, Findings: found}, nil }
	w.reviewed(e)
	want := map[string][]api.Remark{
		"project": {
			{Repo: "project", File: "main.go", Line: 2, Quote: "\ttwo", Severity: Minor, Text: "a"},
			{Repo: "nobody", File: "main.go", Line: 1, Severity: Minor, Text: "d"},
			{Severity: Minor, Text: "f"},
		},
		"panel": {
			{Repo: "panel", File: "main.go", Line: 1, Quote: "panel", Severity: Minor, Text: "b"},
			{Repo: "panel", File: "main.go", Line: 9, Severity: Minor, Text: "c"},
			{Repo: "panel", File: "gone.go", Severity: Minor, Text: "e"},
		},
		"shared": nil,
	}
	read := func() map[string][]api.Remark {
		t.Helper()
		code, err := e.Code(t.Context())
		must(t, err)
		got := map[string][]api.Remark{}
		for _, c := range code {
			got[c.Name] = c.Remarks
		}
		return got
	}
	if got := read(); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	task := e.Store.Task(slug)
	must(t, os.WriteFile(task.Path(state.RemarksFile), []byte("{"), 0o600))
	if got := read(); len(got["project"]) != 0 {
		t.Fatal(got)
	}
	must(t, os.Remove(task.Path(state.RemarksFile)))
	read()
	found = nil
	must(t, e.Rework(t.Context(), "again", nil))
	if got := read(); len(got["project"]) != 0 || w.read(e, state.RemarksFile) != "[]\n" {
		t.Fatal(got)
	}
}
