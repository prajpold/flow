package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/state"
)

func twoRepos(t *testing.T) (w *world, panel *gitWorld, e *Engine) {
	w, e = newWorld(t, "panel", "shared")
	panel = w.others[0]
	w.onImplement = func(context.Context) error {
		w.agentCommits("impl")
		panel.agentCommits("panel-impl")
		return nil
	}
	return w, panel, e
}

func TestTwoReposToMerge(t *testing.T) {
	w, panel, e := twoRepos(t)
	ctx := t.Context()
	w.diff = Diff{Text: "D1\n", Stat: "s1\n", Files: []string{"a.go"}}
	panel.diff = Diff{Text: "D2\n", Stat: "s2\n", Files: []string{"b_test.go"}}
	w.testCode, panel.testCode = []int{0}, []int{1, 0}
	w.repoConfig, panel.repoConfig = `{"test_cmd":"make a"}`, `{"test_cmd":"make b"}`
	w.onFix = func(context.Context) error { panel.agentCommits("panel-fix"); return nil }
	w.planned(e)
	must(t, e.Approve(ctx))
	w.wantCalls("plan", "implement", "tests", "tests panel", "tests shared", "review", "fix",
		"tests", "tests panel", "tests shared", "review")
	if panel.testCmds[0] != "make b" || w.testCmds[0] != "make a" {
		t.Fatal(w.testCmds, panel.testCmds)
	}
	r := w.reviews[0]
	if !strings.HasPrefix(r.Diff, "D1\nD2\n") || !slices.Equal(r.Files, []string{"project/a.go", "panel/b_test.go"}) ||
		!slices.Equal(r.TestFiles, []string{"panel/b_test.go"}) || !strings.Contains(r.DiffStat, "panel:\ns2") {
		t.Fatalf("%+v", r)
	}
	if r.Tests[1].String() != "failed (code 1) in panel" || r.Tests[0].TestsExitCode != 0 {
		t.Fatal(r.Tests)
	}
	if len(r.Repos) != 3 || r.Repos[1] != (CallRepo{"panel", "/workspaces/panel"}) {
		t.Fatal(r.Repos)
	}
	w.wantPhase(e, state.HumanReview)

	must(t, e.Done(ctx, false))
	info, err := e.MergePreview(ctx)
	must(t, err)
	if len(info.Repos) != 2 || info.Repos[0].Name != "project" || info.Repos[1].Name != "panel" {
		t.Fatalf("a repository without changes in merge: %+v", info)
	}
	merged, err := e.Merge(ctx, info)
	must(t, err)
	st := w.wantPhase(e, state.Done)
	if len(merged) != 2 || !st.Merged() || panel.head["main"] != st.Repos[1].MergeCommit || w.others[1].head["main"] != "shared-c0" {
		t.Fatalf("%+v %+v", merged, st)
	}
}

func TestNoChangesNeedsAllRepos(t *testing.T) {
	w, _, e := twoRepos(t)
	w.onImplement = func(context.Context) error { return nil }
	w.planned(e)
	err := e.Approve(t.Context())
	w.wantBlocked(e, err, state.NoChanges)

	w, panel, e := twoRepos(t)
	w.onImplement = func(context.Context) error { panel.agentCommits("x"); return nil }
	w.planned(e)
	must(t, e.Approve(t.Context()))
}

func TestImportErrorInOneRepo(t *testing.T) {
	w, panel, e := twoRepos(t)
	w.planned(e)
	panel.importErr = errors.New("bad bundle")
	err := e.Approve(t.Context())
	st := w.wantBlocked(e, err, state.GitImportFailed)
	if !strings.HasPrefix(st.Blocked.Message, "panel: ") {
		t.Fatal(st.Blocked.Message)
	}
	if st.Repos[0].ImportPending || !st.Repos[1].ImportPending || w.trees[w.head[branch]] != "impl" {
		t.Fatalf("the main repository did not get the commits: %+v", st.Repos)
	}
	panel.importErr = nil
	w.importErr = errors.New("must not be called")
	w.onImplement = func(context.Context) error { w.importErr = nil; return nil }
	must(t, e.Resume(t.Context(), ""))
	if panel.trees[panel.head[branch]] != "panel-impl" {
		t.Fatal("the panel commits were lost")
	}
}

func TestTrustChangedInSecondRepo(t *testing.T) {
	w, panel, e := twoRepos(t)
	w.planned(e)
	panel.trustHash = "old"
	err := e.Approve(t.Context())
	wantCode(t, err, 2)
	if !strings.Contains(err.Error(), "panel") {
		t.Fatal(err)
	}
	must(t, e.ApproveTrust(t.Context(), "/ws/panel", func() (string, error) { return "old", nil }))
	must(t, e.Approve(t.Context()))

	w, panel, e = twoRepos(t)
	w.planned(e)
	w.onImplement = func(context.Context) error {
		w.agentCommits("impl")
		panel.trustErr = ErrUntrusted
		return nil
	}
	err = e.Approve(t.Context())
	if st := w.wantBlocked(e, err, state.TrustChanged); !strings.Contains(st.Blocked.Message, "panel") {
		t.Fatal(st.Blocked.Message)
	}
}

func TestTestCommandMissingInSecondRepo(t *testing.T) {
	w, panel, e := twoRepos(t)
	panel.testCode = []int{127}
	w.planned(e)
	err := e.Approve(t.Context())
	if st := w.wantBlocked(e, err, state.TestCmdError); !strings.HasPrefix(st.Blocked.Message, "panel: ") || !strings.Contains(st.Blocked.Message, "container_features") {
		t.Fatal(st.Blocked.Message)
	}
}

func TestDoneAndPlanCheckEveryRepo(t *testing.T) {
	w, panel, e := twoRepos(t)
	panel.work = "dirty"
	wantCode(t, e.Plan(t.Context(), "task"), 2)
	w.wantCalls()
	panel.work = "start"
	w.reviewed(e)
	panel.humanCommit("unchecked")
	wantCode(t, e.Done(t.Context(), false), 2)
	w.wantPhase(e, state.HumanReview)
}

func TestMergeSeveralRepos(t *testing.T) {
	ctx := t.Context()
	setup := func(t *testing.T) (*world, *gitWorld, *Engine, MergeInfo) {
		w, panel, e := twoRepos(t)
		w.reviewed(e)
		must(t, e.Done(ctx, false))
		info, err := e.MergePreview(ctx)
		must(t, err)
		return w, panel, e, info
	}
	t.Run("a conflict in the second one changes nothing", func(t *testing.T) {
		w, panel, e, info := setup(t)
		panel.conflict = true
		done, err := e.Merge(ctx, info)
		wantCode(t, err, 1)
		if len(done) != 0 || !strings.HasPrefix(err.Error(), "panel: ") || w.head["main"] != "c0" {
			t.Fatal(done, err)
		}
	})
	t.Run("crash between repositories", func(t *testing.T) {
		w, panel, e, info := setup(t)
		panel.mergeErr = errors.New("disk full")
		done, err := e.Merge(ctx, info)
		wantCode(t, err, 1)
		if len(done) != 1 || !strings.Contains(err.Error(), "already merged: project") {
			t.Fatal(done, err)
		}
		st := w.wantPhase(e, state.Done)
		if st.Merged() || st.Repos[0].MergeCommit != w.head["main"] {
			t.Fatalf("%+v", st)
		}
		panel.mergeErr = nil
		info, err = e.MergePreview(ctx)
		must(t, err)
		if len(info.Repos) != 1 {
			t.Fatal(info)
		}
		before := w.head["main"]
		_, err = e.Merge(ctx, info)
		must(t, err)
		if st = w.wantPhase(e, state.Done); !st.Merged() || w.head["main"] != before {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("verify after half of the merge", func(t *testing.T) {
		w, panel, e, info := setup(t)
		panel.mergeErr = errors.New("x")
		_, err := e.Merge(ctx, info)
		wantCode(t, err, 1)
		panel.humanCommit("after the conflict")
		must(t, e.Verify(ctx))
		must(t, e.Done(ctx, false))
		panel.mergeErr = nil
		info, err = e.MergePreview(ctx)
		must(t, err)
		if len(info.Repos) != 1 || info.Repos[0].Name != "panel" {
			t.Fatal(info)
		}
		_, err = e.Merge(ctx, info)
		must(t, err)
		if !w.wantPhase(e, state.Done).Merged() {
			t.Fatal("something is still waiting for merge")
		}
	})
}

func TestMissingDirectoryIsAUsageError(t *testing.T) {
	w, e := newWorld(t)
	if err := e.Plan(t.Context(), "x"); err != nil {
		t.Fatal(err)
	}
	w.gone = true
	if err := e.Approve(t.Context()); ExitCode(err) != 2 {
		t.Fatal(err)
	}
	if err := e.Reset(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if err := e.Clean(t.Context()); err != nil || !w.removed || !w.agentGone {
		t.Fatal(err, w.removed, w.agentGone)
	}
}

func TestPlanningNeedsCleanDirectories(t *testing.T) {
	w, panel, e := twoRepos(t)
	w.planned(e)
	refused := func(run func() error, p state.Phase) {
		t.Helper()
		before, clean := w.state(e), panel.work
		panel.work = "dirty"
		wantCode(t, run(), 2)
		if after := w.wantPhase(e, p); !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatal("a refusal changed the state")
		}
		panel.work = clean
	}
	refused(func() error { return e.Approve(t.Context()) }, state.PlanReview)
	refused(func() error { return e.Plan(t.Context(), "again") }, state.PlanReview)
	w.onPlan = func(context.Context) (string, error) { return "", nil }
	w.wantBlocked(e, e.Plan(t.Context(), "again"), state.PlanMissing)
	refused(func() error { return e.Resume(t.Context(), "") }, state.Blocked)

	w.onPlan = nil
	if err := e.Resume(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	w.onImplement = func(context.Context) error { return &ClaudeFailure{Reason: state.ClaudeError, Message: "x"} }
	w.wantBlocked(e, e.Approve(t.Context()), state.ClaudeError)
	panel.work = "half done"
	w.onImplement = nil
	if err := e.Resume(t.Context(), ""); ExitCode(err) == 2 {
		t.Fatal("implementation needs a clean directory:", err)
	}
}
