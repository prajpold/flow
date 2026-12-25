package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/state"
)

func TestReplanKeepsNotesAcrossInterruption(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.planned(e)
	task := e.Store.Task(slug)
	wantCode(t, e.Replan(ctx, " "), 2)
	must(t, task.SaveNotes([]state.Note{{Line: 3, Quote: "2. Step", Text: "use the old API"}}))
	w.onPlan = func(context.Context) (string, error) {
		return "", &ClaudeFailure{Reason: state.UsageLimit, Message: "limit"}
	}
	w.wantBlocked(e, e.Replan(ctx, "shorter"), state.UsageLimit)
	if notes, err := task.Notes(); len(notes) != 0 || err != nil {
		t.Fatal(notes, err)
	}
	w.onPlan = func(context.Context) (string, error) { return "# Better", nil }
	must(t, e.Resume(ctx, "mind the tests"))
	w.wantPhase(e, state.PlanReview)
	last := w.plans[len(w.plans)-1]
	for _, want := range []string{"Line 3", "> 2. Step", "use the old API", "shorter"} {
		if !strings.Contains(last.Notes, want) {
			t.Fatalf("missing %q in %q", want, last.Notes)
		}
	}
	if last.Previous != "# Plan" || last.Task != "task" || !strings.Contains(last.Hint, "mind the tests") {
		t.Fatalf("%+v", last)
	}
	must(t, e.Plan(ctx, "other"))
	if last := w.plans[len(w.plans)-1]; last.Notes+last.Previous+last.Hint != "" {
		t.Fatalf("old notes in a new plan: %+v", last)
	}
}

func TestHints(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.planned(e)
	w.onImplement = func(context.Context) error { return &ClaudeFailure{Reason: state.ClaudeError, Message: "x"} }
	w.wantBlocked(e, e.Approve(ctx), state.ClaudeError)
	w.onImplement = nil
	w.verdicts = []state.Verdict{state.Fail, state.Fail, state.Pass, state.Pass}
	w.wantBlocked(e, e.Resume(ctx, "look at main"), state.MaxLoops)
	if got := w.impls[1].Hint; got != "look at main\n" {
		t.Fatal(got)
	}
	st := w.state(e)
	if st.LastTests != state.Pass || st.LastVerdict != state.Fail || st.StageTimes == nil {
		t.Fatalf("%+v", st)
	}
	must(t, e.Retry(ctx, "rename it"))
	if got := w.fixes[len(w.fixes)-1].HumanNotes; !strings.Contains(got, "rename it") {
		t.Fatal(got)
	}
	w.wantPhase(e, state.HumanReview)
}

func TestRetryAfterLoopLimit(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	w.verdicts = []state.Verdict{state.Fail, state.Fail, state.Pass}
	w.wantBlocked(e, e.Approve(t.Context()), state.MaxLoops)
	wantCode(t, e.Resume(t.Context(), ""), 2)
	must(t, e.Retry(t.Context(), ""))
	if st := w.wantPhase(e, state.HumanReview); st.Round != 2 || st.LoopCount != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestCodeNotesReachTheAgent(t *testing.T) {
	w, e := newWorld(t)
	w.reviewed(e)
	task := e.Store.Task(slug)
	must(t, task.SaveNotes([]state.Note{
		{Repo: "api", File: "a.go", Line: 7, Quote: "x := 1", Text: "why?"}, {File: "b.go", Old: true, Line: 2, Quote: "y", Text: "keep"},
	}))
	must(t, e.Rework(t.Context(), ""))
	got := w.fixes[0].HumanNotes
	for _, want := range []string{"api/a.go, line 7:\n> x := 1\n\nwhy?", "b.go, line 2 before the change:\n> y\n\nkeep"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if notes, _ := task.Notes(); len(notes) != 0 {
		t.Fatal(notes)
	}
}

func TestAcceptAndMerge(t *testing.T) {
	ctx := t.Context()
	w, panel, e := twoRepos(t)
	w.reviewed(e)
	w.conflict = true
	if _, err := e.AcceptPreview(ctx); !errors.Is(err, ErrMergeConflict) {
		t.Fatal(err)
	}
	w.conflict = false
	info, err := e.AcceptPreview(ctx)
	must(t, err)
	if len(info.Repos) != 2 {
		t.Fatalf("%+v", info)
	}
	if st := w.wantPhase(e, state.HumanReview); st.Main().ApprovedCommit != "" {
		t.Fatal("the preview saved an approval")
	}

	w.mergeErr = ErrMergeConflict
	if _, err := e.AcceptAndMerge(ctx, info); !errors.Is(err, ErrMergeConflict) {
		t.Fatal(err)
	}
	if st := w.wantPhase(e, state.HumanReview); st.Main().ApprovedCommit != "" {
		t.Fatal("the approval stayed after a conflict")
	}
	w.mergeErr = nil

	panel.commit("main", "someone else")
	_, err = e.AcceptAndMerge(ctx, info)
	wantCode(t, err, 2)
	w.wantPhase(e, state.HumanReview)
	info, err = e.AcceptPreview(ctx)
	must(t, err)

	panel.mergeErr = errors.New("busy")
	if done, err := e.AcceptAndMerge(ctx, info); err == nil || len(done) != 1 {
		t.Fatal(done, err)
	}
	w.wantPhase(e, state.Done)
	panel.mergeErr = nil
	info, err = e.AcceptPreview(ctx)
	must(t, err)
	if done, err := e.AcceptAndMerge(ctx, info); err != nil || len(done) != 1 || done[0].Name != "panel" {
		t.Fatal(done, err)
	}
	if !w.state(e).Merged() {
		t.Fatal("not merged")
	}
	code, err := e.Code(ctx)
	if err != nil || len(code) != 3 || code[1].Name != "panel" {
		t.Fatal(code, err)
	}
}

func TestAcceptNeedsVerifiedCode(t *testing.T) {
	w, e := newWorld(t)
	w.reviewed(e)
	w.humanCommit("later")
	_, err := e.AcceptPreview(t.Context())
	wantCode(t, err, 2)
}
