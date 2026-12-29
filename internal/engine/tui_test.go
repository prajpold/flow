package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
	"github.com/prajpold/flow/internal/state"
)

func TestReplanKeepsNotesAcrossInterruption(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.planned(e)
	task := e.Store.Task(slug)
	wantCode(t, e.Replan(ctx, " ", nil, 0), 2)
	comments, err := e.Draft(ctx, plan.Comment{ID: "step-1", Revision: 1, Text: "use the old API"})
	must(t, err)
	if len(comments.Drafts) != 1 || comments.Drafts[0].Quote != "Change project." {
		t.Fatalf("%+v", comments)
	}
	w.onPlan = func(context.Context) (string, error) {
		return "", &ClaudeFailure{Reason: state.UsageLimit, Message: "limit"}
	}
	w.wantBlocked(e, e.Replan(ctx, "shorter", nil, 0), state.UsageLimit)
	_, err = e.Draft(ctx, plan.Comment{ID: "step-1", Revision: 1, Text: "too late"})
	wantCode(t, err, 2)
	if c, err := task.Comments(); len(c.Drafts) != 0 || len(c.SentFor(1)) != 2 || err != nil {
		t.Fatal(c, err)
	}
	w.onPlan = func(context.Context) (string, error) {
		return w.answer(`"goal"`, `"goal"`, `"ref":null,"repo":"project","change"`, `"ref":"step-1","repo":"project","change"`), nil
	}
	must(t, e.Resume(ctx, "mind the tests"))
	w.wantPhase(e, state.PlanReview)
	last := w.plans[len(w.plans)-1]
	for _, want := range []string{"step-1:", "> Change project.", "use the old API", "shorter"} {
		if !strings.Contains(last.Comments, want) {
			t.Fatalf("missing %q in %q", want, last.Comments)
		}
	}
	if !strings.Contains(last.Previous, `"ref": "step-1"`) || last.Task != "task" || !strings.Contains(last.Hint, "mind the tests") {
		t.Fatalf("%+v", last)
	}
	next, _, _, err := task.Plan()
	must(t, err)
	if next.Steps[0].ID != "step-1" || next.Tests[0].ID != "test-2" || next.Revision != 2 || w.state(e).PlanRevision != 2 {
		t.Fatalf("%+v", next)
	}
	if old, _ := filepath.Glob(filepath.Join(task.Dir, "archive", "*", state.PlanFile)); len(old) != 1 {
		t.Fatal("the previous plan is not in the archive:", old)
	}
}

func TestHints(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.planned(e)
	w.onImplement = func(context.Context) error { return &ClaudeFailure{Reason: state.ClaudeError, Message: "x"} }
	w.wantBlocked(e, approve(ctx, e), state.ClaudeError)
	w.onImplement = nil
	w.verdicts = []state.Verdict{state.Fail, state.Fail, state.Pass, state.Pass}
	w.wantBlocked(e, e.Resume(ctx, "look at main"), state.MaxLoops)
	if got := w.impls[1].Hint; got != "look at main\n" {
		t.Fatal(got)
	}
	st := w.state(e)
	if st.LastTests != state.Pass || st.LastReview != state.Fail || st.StageTimes == nil {
		t.Fatalf("%+v", st)
	}
	must(t, e.Retry(ctx, "rename it", nil))
	if got := w.fixes[len(w.fixes)-1].HumanNotes; !strings.Contains(got, "rename it") {
		t.Fatal(got)
	}
	w.wantPhase(e, state.HumanReview)
}

func TestRetryAfterLoopLimit(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	w.verdicts = []state.Verdict{state.Fail, state.Fail, state.Pass}
	w.wantBlocked(e, approve(t.Context(), e), state.MaxLoops)
	wantCode(t, e.Resume(t.Context(), ""), 2)
	must(t, e.Retry(t.Context(), "", nil))
	if st := w.wantPhase(e, state.HumanReview); st.Round != 2 || st.LoopCount != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestCodeNotesReachTheAgent(t *testing.T) {
	w, e := newWorld(t)
	w.reviewed(e)
	task := e.Store.Task(slug)
	saveNotes(t, task, []state.Note{
		{Repo: "api", File: "a.go", Line: 7, Quote: "x := 1", Text: "why?"}, {File: "b.go", Old: true, Line: 2, Quote: "y", Text: "keep"},
	})
	must(t, e.Rework(t.Context(), "", nil))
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
	w.agentCommits("later")
	_, err := e.AcceptPreview(t.Context())
	wantCode(t, err, 2)
	var u *UsageError
	if !errors.As(err, &u) || u.Code != api.CodeNeedsVerify {
		t.Fatalf("%#v", err)
	}
}

func wantErr(t *testing.T, err error, code api.Code) {
	t.Helper()
	if got := Wire(err); got == nil || got.Code != code {
		t.Fatalf("%+v, want %s", got, code)
	}
}

func TestSeenVersions(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.planned(e)
	v, _, err := e.PlanView(ctx)
	must(t, err)
	wantErr(t, e.Approve(ctx, api.PlanRef{Revision: 2, SHA: v.SHA}), api.CodeStale)
	wantErr(t, e.Approve(ctx, api.PlanRef{Revision: 1, SHA: "other"}), api.CodeStale)
	_, err = e.Draft(ctx, plan.Comment{ID: "step-1", Revision: 7, Text: "x"})
	wantErr(t, err, api.CodeStale)
	comments, err := e.Draft(ctx, plan.Comment{ID: "step-1", Revision: 1, Text: "x"})
	must(t, err)
	_, err = e.Draft(ctx, plan.Comment{ID: "step-1", Revision: 1, Text: "y"})
	wantErr(t, err, api.CodeNoteConflict)
	wantErr(t, e.Replan(ctx, "", []api.Ref{}, 0), api.CodeNotesChanged)
	must(t, e.Replan(ctx, "", api.DraftRefs(comments.Drafts), 0))
	must(t, approve(ctx, e))

	_, err = e.SaveNote(ctx, api.Note{ID: "a", File: "a.go", Line: 1, Text: "one"})
	must(t, err)
	seen, err := e.Notes()
	must(t, err)
	_, err = e.SaveNote(ctx, api.Note{ID: "b", File: "a.go", Line: 2, Text: "two"})
	must(t, err)
	wantErr(t, e.Rework(ctx, "", api.NoteRefs(seen)), api.CodeNotesChanged)
	w.wantPhase(e, state.HumanReview)

	commits := w.state(e).Commits()
	seen, err = e.Notes()
	must(t, err)
	must(t, e.Rework(ctx, "", api.NoteRefs(seen)))
	wantErr(t, e.Done(ctx, false, commits), api.CodeStale)
	must(t, accept(ctx, e, false))
	wantErr(t, accept(ctx, e, false), api.CodeUsage)
	_, err = e.SaveNote(ctx, api.Note{ID: "c", File: "a.go", Line: 2, Text: "late"})
	wantErr(t, err, api.CodeUsage)
}

func TestRecover(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	must(t, e.Recover(t.Context()))
	w.wantPhase(e, state.PlanReview)
	task := e.Store.Task(slug)
	st := w.state(e)
	st.Phase, st.Run = state.Implement, active()
	must(t, task.Save(st))
	must(t, e.Recover(t.Context()))
	if st := w.wantPhase(e, state.Blocked); st.Blocked.Reason != state.Interrupted || st.Run.Active {
		t.Fatalf("%+v", st)
	}
	st.SchemaVersion = 4
	must(t, task.Save(st))
	must(t, e.Recover(t.Context()))
	if got := w.state(e); got.Phase != state.Implement {
		t.Fatalf("%+v", got)
	}
}

func TestCodeNamesTheTestFiles(t *testing.T) {
	w, e := newWorld(t)
	w.diff.Files = []string{"main.go", "main_test.go", "src/login.spec.ts", "openspec/specs/login/spec.md"}
	w.reviewed(e)
	code, err := e.Code(t.Context())
	if err != nil || len(code) != 1 || strings.Join(code[0].Tests, " ") != "main_test.go src/login.spec.ts" {
		t.Fatal(code, err)
	}
}
