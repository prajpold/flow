package engine

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/state"
)

func TestRepliesToComments(t *testing.T) {
	w, e := newWorld(t)
	w.reviewed(e)
	task := e.Store.Task(slug)
	saveNotes(t, task, []state.Note{{File: "a.go", Line: 7, Quote: "x := 1", Text: "why?"}, {ID: "general", Text: "shorter"}})
	w.testCode = []int{1, 0}
	w.replies = [][]api.Reply{
		{{ID: "note-1", Status: api.ReplyPartial, Text: "half"}, {ID: "note-2", Status: api.ReplyDone, Text: "shorter now"}, {ID: "note-9", Status: api.ReplyDone}, {ID: "note-3", Status: "great"}},
		{{ID: "note-1", Status: api.ReplyDone, Text: "all"}},
	}
	must(t, e.Rework(t.Context(), "and rename", nil))
	if len(w.fixes) != 2 || !slices.Equal(w.fixes[0].NoteIDs, []string{"note-1", "note-2", "note-3"}) {
		t.Fatalf("%+v", w.fixes)
	}
	for _, want := range []string{"[note-1] a.go, line 7:\n> x := 1\n\nwhy?", "[note-2] shorter", "[note-3] and rename"} {
		if !strings.Contains(w.fixes[1].HumanNotes, want) {
			t.Fatalf("missing %q in %q", want, w.fixes[1].HumanNotes)
		}
	}
	got := task.SentNotes()
	first, _ := got.Reply("note-1")
	second, _ := got.Reply("note-2")
	if _, ok := got.Reply("note-3"); ok || first.Text != "all" || second.Text != "shorter now" || len(got.Replies) != 2 || got.Notes[0].Line != 7 {
		t.Fatalf("%+v", got)
	}
	w.wantPhase(e, state.HumanReview)

	w.testCode, w.replies = []int{0}, nil
	must(t, e.Rework(t.Context(), "next round", nil))
	if got := task.SentNotes(); len(got.Notes) != 1 || got.Notes[0].ID != "note-1" || len(got.Replies) != 0 {
		t.Fatalf("%+v", got)
	}
	w.wantPhase(e, state.HumanReview)
}

func TestCommentsAddedInTheSameRound(t *testing.T) {
	w, e := newWorld(t)
	w.reviewed(e)
	task := e.Store.Task(slug)
	w.onFix = func(ctx context.Context) error { return &ClaudeFailure{Reason: state.ClaudeError, Message: "broken"} }
	w.wantBlocked(e, e.Rework(t.Context(), "first", nil), state.ClaudeError)
	w.onFix = nil
	must(t, e.Resume(t.Context(), "second"))
	if last := w.fixes[len(w.fixes)-1]; !slices.Equal(last.NoteIDs, []string{"note-1", "note-2"}) || !strings.Contains(last.HumanNotes, "[note-1] first\n\n[note-2] second") {
		t.Fatalf("%+v", last)
	}

	w.onFix = func(context.Context) error { return &ClaudeFailure{Reason: state.ClaudeError, Message: "broken"} }
	w.wantBlocked(e, e.Rework(t.Context(), "old round", nil), state.ClaudeError)
	must(t, os.Remove(task.Path(state.SentNotesFile)))
	must(t, task.Write(state.HumanReviewFile, []byte("written by an older version\n")))
	w.onFix = nil
	must(t, e.Resume(t.Context(), ""))
	if last := w.fixes[len(w.fixes)-1]; len(last.NoteIDs) != 0 || last.HumanNotes != "written by an older version\n" {
		t.Fatalf("%+v", last)
	}
	if _, err := os.Stat(task.Path(state.SentNotesFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
