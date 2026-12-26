package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/state"
)

func TestHappyPathToMerge(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()

	w.planned(e)
	w.wantPhase(e, state.PlanReview)
	if got := w.read(e, state.PlanFile); !strings.Contains(got, `"goal": "Make it work."`) || !strings.Contains(got, `"confirmed": true`) {
		t.Fatalf("plan.json: %s", got)
	}
	if len(w.agent) != 0 || w.head[branch] != "c0" {
		t.Fatal("the plan left a commit before its approval")
	}
	must(t, approve(ctx, e))
	w.wantCalls("plan", "implement", "tests", "review")
	st := w.wantPhase(e, state.HumanReview)
	if st.LoopCount != 1 || st.LastVerdict != state.Pass || st.Main().VerifiedTree != "impl-2+archive" || st.Step != "" {
		t.Fatalf("state: %+v", st)
	}
	if !strings.HasSuffix(w.read(e, state.ReviewFile), "VERDICT: PASS\n") {
		t.Fatal("review.md does not end with the verdict")
	}
	if w.head["main"] != "c0" {
		t.Fatal("the main branch changed without human approval")
	}

	_, err := e.MergePreview(ctx)
	wantCode(t, err, 2)
	must(t, accept(ctx, e, false))
	info, err := e.MergePreview(ctx)
	must(t, err)
	if m := info.Repos[0]; m.Commits != 4 || m.Base != "main" || m.BaseMoved || m.AlreadyMerged {
		t.Fatalf("info: %+v", info)
	}
	merged, err := e.Merge(ctx, info)
	must(t, err)
	mc := merged[0].Commit
	st = w.wantPhase(e, state.Done)
	if st.Main().MergeCommit != mc || w.head["main"] != mc || !w.ancestor(st.Main().ApprovedCommit, mc) {
		t.Fatalf("merge: %s, state %+v", mc, st)
	}
	_, err = e.Merge(ctx, info)
	wantCode(t, err, 2)
	must(t, e.Clean(ctx))
	if w.removed != 1 || w.state(e).PortBase != 0 {
		t.Fatal("the sandbox was not removed")
	}
}

func TestPlanRefusals(t *testing.T) {
	w, e := newWorld(t)
	wantCode(t, e.Plan(t.Context(), " "), 2)
	if w.removed != 0 {
		t.Fatal("removed a sandbox that does not exist")
	}
	w.planned(e)
	wantCode(t, e.Plan(t.Context(), "again"), 2)
	w.wantPhase(e, state.PlanReview)
	_, other := newWorld(t)
	wantCode(t, approve(t.Context(), other), 2)
	wantCode(t, other.Reset(t.Context(), true), 2)
}

func TestFailedPreparationLeavesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		fail func(ctx context.Context, cancel func()) error
		code int
	}{
		"setup failed": {func(context.Context, func()) error { return errors.New("setup_cmd failed") }, 1},
		"bad project":  {func(context.Context, func()) error { return usage("copy_files") }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			w, e := newWorld(t)
			ctx, cancel := context.WithCancel(t.Context())
			w.onPrepare = func(inner context.Context) error {
				if st, _, err := e.Status(inner); err != nil || st.Phase != state.Plan || !st.Unprepared || st.PortBase == 0 || !st.Run.Active {
					t.Errorf("state during preparation: %+v %v", st, err)
				}
				return c.fail(inner, cancel)
			}
			wantCode(t, e.Plan(ctx, "task"), c.code)
			w.wantCalls()
			if _, err := os.Stat(e.Store.Task(slug).Dir); w.removed != 1 || !errors.Is(err, os.ErrNotExist) {
				t.Fatal("something was left behind", w.removed, err)
			}
		})
	}
	w, e := newWorld(t)
	w.prepareErr, w.removeErr = errors.New("no disk"), errors.New("sbx does not respond")
	err := e.Plan(t.Context(), "task")
	if ExitCode(err) != 1 || !strings.Contains(err.Error(), "flow clean --task "+slug) || !strings.Contains(err.Error(), "no disk") {
		t.Fatal(err)
	}
	w.prepareErr, w.removeErr = nil, nil
	must(t, e.Clean(t.Context()))
	if w.removed != 1 || w.state(e).PortBase != 0 {
		t.Fatal("the leftover sandbox stayed")
	}
}

func TestStoppedPreparationKeepsTheTask(t *testing.T) {
	for name, c := range map[string]struct {
		cause error
		want  state.Reason
	}{"stopped": {ErrStopped, state.Stopped}, "daemon ends": {nil, state.Interrupted}} {
		t.Run(name, func(t *testing.T) {
			w, e := newWorld(t)
			ctx, cancel := context.WithCancelCause(t.Context())
			w.onPrepare = func(inner context.Context) error { cancel(c.cause); return hang(inner) }
			w.wantBlocked(e, e.Plan(ctx, "a long description"), c.want)
			st := w.state(e)
			if !st.Unprepared || st.Blocked.ResumePhase != state.Plan || w.removed != 1 {
				t.Fatalf("%+v", st)
			}
			wantCode(t, e.Shell(t.Context(), nil, nil, nil, nil), 2)
			w.onPrepare = nil
			w.prepareErr = errors.New("no network")
			w.wantBlocked(e, e.Resume(t.Context(), ""), state.InternalError)
			w.prepareErr = nil
			must(t, e.Resume(t.Context(), ""))
			if st := w.wantPhase(e, state.PlanReview); st.Unprepared || st.ClaudeVersion == "" {
				t.Fatalf("%+v", st)
			}
			if text, _ := e.Store.Task(slug).Read(state.TaskFile); text != "a long description" {
				t.Fatal("the description was lost:", text)
			}
		})
	}
	w, e := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	w.onPrepare = func(inner context.Context) error { cancel(); return hang(inner) }
	wantCode(t, e.Plan(ctx, "task"), 130)
	must(t, e.Clean(t.Context()))
	if w.state(e).PortBase != 0 {
		t.Fatal("the task stayed")
	}
}

func TestPreparationTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, e := newWorld(t)
		w.onPrepare = hang
		if err := e.Plan(t.Context(), "task"); ExitCode(err) != 1 || !strings.Contains(err.Error(), "timeouts.setup") {
			t.Fatal(err)
		}
	})
}

func TestIsolationIsCheckedBeforeEveryPhase(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	must(t, approve(t.Context(), e))
	if w.checks != 5 || w.stops < 6 {
		t.Fatalf("%d checks, %d stops", w.checks, w.stops)
	}
	w.checkErr, w.calls = errors.New("ssh forwarding is on"), nil
	w.wantBlocked(e, e.Rework(t.Context(), "x", nil), state.EnvError)
	if err := e.Shell(t.Context(), nil, nil, nil, nil); err == nil || w.shells != 0 {
		t.Fatal("a shell in a sandbox that is not isolated")
	}
	w.wantCalls()
	w.checkErr = nil
	must(t, e.Shell(t.Context(), nil, nil, nil, nil))
	must(t, e.Resume(t.Context(), ""))
	w.wantPhase(e, state.HumanReview)
}

func TestSandboxThatDoesNotStop(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	w.stopErr = errors.New("sbx does not respond")
	err := approve(t.Context(), e)
	if st := w.state(e); ExitCode(err) != 1 || st.Phase != state.Blocked || st.Blocked.Reason != state.EnvError {
		t.Fatal(err, st)
	}
	w.wantCalls("plan", "implement")
	w.stopErr = nil
	must(t, e.Resume(t.Context(), ""))
	w.wantPhase(e, state.HumanReview)
}

func TestLoopLimit(t *testing.T) {
	for cfg, want := range map[string][]string{
		`{"test_cmd":"x"}`:               {"plan", "implement", "tests", "review", "fix", "tests", "review"},
		`{"test_cmd":"x","max_loops":1}`: {"plan", "implement", "tests", "review"},
		`{"test_cmd":"x","max_loops":3}`: {"plan", "implement", "tests", "review", "fix", "tests", "review", "fix", "tests", "review"},
	} {
		t.Run(cfg, func(t *testing.T) {
			w, e := newWorld(t)
			w.config = cfg
			e = w.engine()
			w.verdicts = []state.Verdict{state.Fail}
			w.planned(e)
			err := approve(t.Context(), e)
			wantCode(t, err, 1)
			st := w.wantBlocked(e, err, state.MaxLoops)
			w.wantCalls(want...)
			if st.LoopCount != st.MaxLoops || st.Step != state.StepFix {
				t.Fatalf("state: %+v", st)
			}
			wantCode(t, e.Resume(t.Context(), ""), 2)
			wantCode(t, e.Verify(t.Context()), 2)
			w.wantCalls(want...)
		})
	}
}

func TestResetLoopsThenResume(t *testing.T) {
	w, e := newWorld(t)
	w.verdicts = []state.Verdict{state.Fail, state.Fail, state.Pass}
	w.planned(e)
	w.wantBlocked(e, approve(t.Context(), e), state.MaxLoops)
	must(t, e.ResetLoops(t.Context()))
	st := w.wantPhase(e, state.Blocked)
	if st.LoopCount != 0 || st.Round != 2 {
		t.Fatalf("state: %+v", st)
	}
	w.calls = nil
	must(t, e.Resume(t.Context(), ""))
	w.wantCalls("fix", "tests", "review")
	w.wantPhase(e, state.HumanReview)
}

func TestVerdictNeedsTestsAndNoBlockingFindings(t *testing.T) {
	line := 3
	cases := map[string]func(w *world){
		"tests failed": func(w *world) { w.testCode = []int{1} },
		"blocking finding despite PASS": func(w *world) {
			w.onReview = func(context.Context) (Review, error) {
				return Review{Verdict: state.Pass, Findings: []Finding{{Severity: Blocking, File: "a.go", Line: &line, Message: "wrong"}}}, nil
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			w, e := newWorld(t)
			setup(w)
			w.planned(e)
			w.wantBlocked(e, approve(t.Context(), e), state.MaxLoops)
			if !strings.HasSuffix(w.read(e, state.ReviewFile), "VERDICT: FAIL\n") {
				t.Fatal("review.md has a wrong verdict")
			}
		})
	}
	t.Run("a minor finding does not block", func(t *testing.T) {
		w, e := newWorld(t)
		w.onReview = func(context.Context) (Review, error) {
			return Review{Verdict: state.Pass, Findings: []Finding{{Severity: Minor, Message: "name"}}}, nil
		}
		w.reviewed(e)
	})
}

func TestTestsFailThenFixed(t *testing.T) {
	w, e := newWorld(t)
	w.testCode = []int{1, 0}
	w.reviewed(e)
	w.wantCalls("plan", "implement", "tests", "review", "fix", "tests", "review")
	if fix := w.fixes[0]; !strings.Contains(fix.TestsTail, "test output") ||
		!strings.Contains(fix.Review, "failed (code 1)") || !strings.Contains(fix.Plan.Files, "- [x] 1.1 Change project - verify: it runs.") || !strings.Contains(fix.Plan.Evidence, "main.go:3-3") || fix.HumanNotes != "" {
		t.Fatalf("fix input: %+v", fix)
	}
}

func TestBadTestCommandBlocks(t *testing.T) {
	for _, code := range []int{126, 127} {
		w, e := newWorld(t)
		w.testCode = []int{code}
		w.planned(e)
		st := w.wantBlocked(e, approve(t.Context(), e), state.TestCmdError)
		if st.LoopCount != 0 || slices.Contains(w.calls, "review") {
			t.Fatalf("state %+v, calls %v", st, w.calls)
		}
	}
}

func TestTaskUsesConfigCopy(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	w.config = `{"test_cmd": "true"}`
	must(t, approve(t.Context(), w.engine()))
	if !slices.Equal(w.testCmds, []string{"make test"}) {
		t.Fatalf("test commands: %v", w.testCmds)
	}
}

func TestUsageLimitKeepsIteration(t *testing.T) {
	w, e := newWorld(t)
	w.onReview = func(context.Context) (Review, error) {
		return Review{}, &ClaudeFailure{Reason: state.UsageLimit, Message: "limit", RetryAfter: retryAt}
	}
	w.planned(e)
	st := w.wantBlocked(e, approve(t.Context(), e), state.UsageLimit)
	if st.LoopCount != 0 || st.Step != state.StepReview || !st.Blocked.RetryAfter.Equal(retryAt) {
		t.Fatalf("state: %+v %+v", st, st.Blocked)
	}
	w.onReview, w.calls = nil, nil
	must(t, e.Resume(t.Context(), ""))
	w.wantCalls("review")
	w.wantPhase(e, state.HumanReview)
}

func TestResumeReviewRepeatsTestsAfterEdit(t *testing.T) {
	w, e := newWorld(t)
	w.onReview = func(context.Context) (Review, error) { return Review{}, errors.New("crash") }
	w.planned(e)
	w.wantBlocked(e, approve(t.Context(), e), state.ClaudeError)
	w.agentCommits("by hand")
	w.onReview, w.calls = nil, nil
	must(t, e.Resume(t.Context(), ""))
	w.wantCalls("tests", "review")
}

func TestUnreadableReviewRetriedOnce(t *testing.T) {
	bad := map[string]func() (Review, error){
		"no result":    func() (Review, error) { return Review{}, ErrNoOutput },
		"bad verdict":  func() (Review, error) { return Review{Verdict: "OK"}, nil },
		"bad severity": func() (Review, error) { return Review{Verdict: state.Pass, Findings: []Finding{{Severity: "x"}}}, nil },
	}
	for name, answer := range bad {
		t.Run(name, func(t *testing.T) {
			w, e := newWorld(t)
			w.onReview = func(context.Context) (Review, error) { return answer() }
			w.planned(e)
			st := w.wantBlocked(e, approve(t.Context(), e), state.ReviewUnreadable)
			if st.LoopCount != 0 || len(w.reviews) != 2 {
				t.Fatalf("loop_count %d, attempts %d", st.LoopCount, len(w.reviews))
			}
		})
	}
	t.Run("second attempt succeeds", func(t *testing.T) {
		w, e := newWorld(t)
		w.onReview = func(context.Context) (Review, error) {
			if len(w.reviews) == 1 {
				return Review{}, ErrNoOutput
			}
			return Review{Verdict: state.Pass}, nil
		}
		w.reviewed(e)
	})
}

func TestWorkspaceModified(t *testing.T) {
	t.Run("during planning", func(t *testing.T) {
		w, e := newWorld(t)
		w.onPlan = func(context.Context) (string, error) { w.work = "mess"; return "plan", nil }
		w.wantBlocked(e, e.Plan(t.Context(), "x"), state.WorkspaceModified)
	})
	t.Run("by tests", func(t *testing.T) {
		w, e := newWorld(t)
		w.onTests = func(context.Context) (int, error) { w.work = "report"; return 0, nil }
		w.planned(e)
		w.wantBlocked(e, approve(t.Context(), e), state.WorkspaceModified)
		w.onTests = nil
		st := w.wantBlocked(e, e.Resume(t.Context(), ""), state.WorkspaceModified)
		if !strings.Contains(st.Blocked.Message, "report") || !strings.Contains(st.Blocked.Message, "flow verify") {
			t.Fatal(st.Blocked.Message)
		}
		must(t, e.Verify(t.Context()))
		if w.trees[w.head[branch]] != "report+archive" {
			t.Fatal("verify did not commit the changes")
		}
	})
	t.Run("during review", func(t *testing.T) {
		w, e := newWorld(t)
		w.onReview = func(context.Context) (Review, error) {
			w.agentCommits("edit")
			return Review{Verdict: state.Pass}, nil
		}
		w.planned(e)
		st := w.wantBlocked(e, approve(t.Context(), e), state.WorkspaceModified)
		if st.LoopCount != 0 || st.Main().VerifiedTree != "" {
			t.Fatalf("state: %+v", st)
		}
		w.onReview, w.calls = nil, nil
		must(t, e.Resume(t.Context(), ""))
		w.wantCalls("tests", "review")
	})
}

func TestPlanMissingAndNoChanges(t *testing.T) {
	w, e := newWorld(t)
	w.onPlan = func(context.Context) (string, error) { return "", ErrNoOutput }
	w.wantBlocked(e, e.Plan(t.Context(), "x"), state.PlanMissing)
	w.onPlan = nil
	must(t, e.Resume(t.Context(), ""))
	w.wantPhase(e, state.PlanReview)
	w.onImplement = func(context.Context) error { w.tick(); return nil }
	w.wantBlocked(e, approve(t.Context(), e), state.NoChanges)
}

func TestAuthErrorRunsNoClaude(t *testing.T) {
	w, e := newWorld(t)
	w.authErr = errors.New("apiKeyHelper in settings")
	w.wantBlocked(e, e.Plan(t.Context(), "x"), state.AuthError)
	w.wantCalls()
}

func TestLeftoversAreCommitted(t *testing.T) {
	w, e := newWorld(t)
	w.onImplement = func(context.Context) error { w.agentCommits("a"); w.work = "b"; return nil }
	w.reviewed(e)
	if !slices.Equal(w.leftoverMsg, []string{"flow: remaining changes after implement"}) || w.trees[w.head[branch]] != "b+archive" {
		t.Fatalf("commits: %v", w.leftoverMsg)
	}
}

func TestDivergedHistoryKeepsBranch(t *testing.T) {
	w, e := newWorld(t)
	var human string
	w.onImplement = func(context.Context) error {
		w.commit(branch, "human")
		human = w.head[branch]
		w.agentCommits("agent")
		return nil
	}
	w.planned(e)
	st := w.wantBlocked(e, approve(t.Context(), e), state.GitImportFailed)
	if w.head[branch] != human || !st.ImportPending() {
		t.Fatalf("branch %s, state %+v", w.head[branch], st)
	}
	w.calls = nil
	w.wantBlocked(e, e.Resume(t.Context(), ""), state.GitImportFailed)
	w.wantCalls()
}

func TestReworkRound(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.reviewed(e)
	wantCode(t, e.Rework(ctx, "  ", nil), 2)
	saveNotes(t, e.Store.Task(slug), []state.Note{{File: "a.go", Line: 1, Text: "note on a line"}})
	w.calls = nil
	w.verdicts = []state.Verdict{state.Fail, state.Pass}
	must(t, e.Rework(ctx, "note from the argument", nil))
	w.wantCalls("fix", "tests", "review", "fix", "tests", "review")
	st := w.wantPhase(e, state.HumanReview)
	if st.Round != 2 || st.LoopCount != 2 || st.HumanNotes {
		t.Fatalf("state: %+v", st)
	}
	for _, f := range w.fixes {
		if !strings.Contains(f.HumanNotes, "note on a line") || !strings.Contains(f.HumanNotes, "note from the argument") {
			t.Fatalf("notes: %q", f.HumanNotes)
		}
	}
	wantCode(t, e.Rework(ctx, "", nil), 2)
}

func TestVerifyCommitsAndMovesBase(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.reviewed(e)
	w.work = "by hand"
	must(t, e.Verify(ctx))
	st := w.wantPhase(e, state.HumanReview)
	if st.Main().VerifiedTree != "by hand" || !slices.Equal(w.leftoverMsg, []string{"flow: changes made by hand"}) {
		t.Fatalf("state %+v, commits %v", st, w.leftoverMsg)
	}

	main := w.commit("main", "main-2")
	joined := w.commit(branch, "joined")
	w.parents[joined], w.work = append(w.parents[joined], main), "joined"
	must(t, e.Store.Task(slug).Save(func() state.State { st.Repos[0].ImportedCommit = joined; return st }()))
	must(t, e.Verify(ctx))
	st = w.wantPhase(e, state.HumanReview)
	if st.Main().BaseCommit != main || st.Round != 3 || st.Main().VerifiedTree != "joined" {
		t.Fatalf("state: %+v", st)
	}
}

func TestDoneChecksCode(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.reviewed(e)
	w.work = "dirty"
	wantCode(t, accept(ctx, e, false), 2)
	wantCode(t, accept(ctx, e, true), 2)
	w.agentCommits("unchecked")
	wantCode(t, accept(ctx, e, true), 2)
	w.onReview = func(context.Context) (Review, error) { return Review{}, errors.New("crash") }
	w.wantBlocked(e, e.Verify(ctx), state.ClaudeError)
	wantCode(t, accept(ctx, e, true), 2)
}

func TestMergeRefusals(t *testing.T) {
	setup := func(t *testing.T) (*world, *Engine, MergeInfo) {
		w, e := newWorld(t)
		w.reviewed(e)
		must(t, accept(t.Context(), e, false))
		info, err := e.MergePreview(t.Context())
		must(t, err)
		return w, e, info
	}
	t.Run("new commit after done", func(t *testing.T) {
		w, e, info := setup(t)
		w.agentCommits("later")
		_, err := e.Merge(t.Context(), info)
		wantCode(t, err, 2)
		must(t, e.Verify(t.Context()))
		if st := w.wantPhase(e, state.HumanReview); st.Main().ApprovedCommit != "" {
			t.Fatal("the old approval still holds")
		}
	})
	t.Run("main changed after confirmation", func(t *testing.T) {
		w, e, info := setup(t)
		w.commit("main", "new")
		_, err := e.Merge(t.Context(), info)
		wantCode(t, err, 2)
		info, err = e.MergePreview(t.Context())
		must(t, err)
		if !info.Repos[0].BaseMoved {
			t.Fatal("no warning about the change of main")
		}
	})
	t.Run("conflict", func(t *testing.T) {
		w, e, info := setup(t)
		w.conflict = true
		_, err := e.Merge(t.Context(), info)
		wantCode(t, err, 1)
		if st := w.wantPhase(e, state.Done); st.Main().MergeCommit != "" || w.head["main"] != "c0" {
			t.Fatal("the conflict changed something")
		}
		if w.sentBase != 1 || !strings.Contains(err.Error(), "git merge origin/main") {
			t.Fatal("the sandbox did not get the new main branch", err)
		}
	})
	t.Run("GitHub refuses", func(t *testing.T) {
		w, e, info := setup(t)
		w.fetchErr = errors.New("no network")
		_, err := e.Merge(t.Context(), info)
		wantCode(t, err, 1)
		w.fetchErr = nil
		for refusal, want := range map[error]int{ErrBaseMoved: 2, ErrProtected: 1} {
			w.mergeErr = refusal
			done, err := e.Merge(t.Context(), info)
			wantCode(t, err, want)
			if len(done) != 0 || refusal == ErrProtected && !strings.Contains(err.Error(), "flow push") {
				t.Fatal(done, err)
			}
			if st := w.wantPhase(e, state.Done); st.Main().MergeCommit != "" {
				t.Fatal("a refused push was saved as a merge")
			}
		}
	})
	t.Run("crash after merge", func(t *testing.T) {
		w, e, info := setup(t)
		mc, err := fakeRepo{w.gitWorld}.Merge(t.Context(), "main", "c0", info.Repos[0].Commit, "")
		must(t, err)
		info, err = e.MergePreview(t.Context())
		must(t, err)
		got, err := e.Merge(t.Context(), info)
		must(t, err)
		if got[0].Commit != mc || w.head["main"] != mc {
			t.Fatal("a second merge was created")
		}
	})
}

func TestLockAndCancel(t *testing.T) {
	w, e := newWorld(t)
	wantCode(t, e.Cancel(), 2)
	w.onPlan = func(ctx context.Context) (string, error) {
		var l *state.LockedError
		err := w.engine().Reset(context.Background(), false)
		if !errors.As(err, &l) || l.PID != os.Getpid() || ExitCode(err) != 3 {
			t.Errorf("second command: %v", err)
		}
		st, running, err := e.Status(context.Background())
		if err != nil || !running || st.Phase != state.Plan || !st.Run.Active || st.Run.RunID == "" {
			t.Errorf("status while working: %+v %v %v", st, running, err)
		}
		if err := e.Cancel(); err != nil {
			t.Error(err)
		}
		return "", hang(ctx)
	}
	err := e.Plan(t.Context(), "task")
	wantCode(t, err, 130)
	w.wantBlocked(e, err, state.Stopped)
	w.onPlan = nil
	must(t, e.Store.Task(slug).Write(cancelFile, nil))
	must(t, e.Resume(t.Context(), ""))
}

func TestInterrupt(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	ctx, cancel := context.WithCancel(t.Context())
	w.onImplement = func(ctx context.Context) error {
		w.agentCommits("part")
		w.work = "half"
		cancel()
		return hang(ctx)
	}
	err := approve(ctx, e)
	wantCode(t, err, 130)
	st := w.wantBlocked(e, err, state.Interrupted)
	if w.trees[w.head[branch]] != "part" || st.ImportPending() || w.work != "half" {
		t.Fatalf("commits not imported: %+v", st)
	}
	w.onImplement = nil
	must(t, e.Resume(t.Context(), ""))
	w.wantPhase(e, state.HumanReview)
	if w.impls[0].Partial || !w.impls[1].Partial {
		t.Fatal("resume does not warn the agent about partial work")
	}
}

func TestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, e := newWorld(t)
		w.planned(e)
		w.onImplement = func(ctx context.Context) error {
			w.agentCommits("part")
			w.importErr = errors.New("no response")
			return hang(ctx)
		}
		begin := time.Now()
		st := w.wantBlocked(e, approve(t.Context(), e), state.Timeout)
		if d := time.Since(begin); d != time.Hour {
			t.Fatalf("took %s", d)
		}
		if !st.ImportPending() || w.head[branch] != "c1" {
			t.Fatalf("state: %+v", st)
		}
		w.onImplement, w.importErr = nil, nil
		must(t, e.Resume(t.Context(), ""))
		w.wantPhase(e, state.HumanReview)
		if n, _ := (fakeRepo{w.gitWorld}).CountCommits(t.Context(), "c0", w.head[branch]); n != 5 {
			t.Fatalf("commits on the host: %d", n)
		}
	})
}

func TestTestsTimeoutCountsAsFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, e := newWorld(t)
		w.onTests = func(ctx context.Context) (int, error) {
			w.onTests = nil
			hang(ctx)
			return 130, nil
		}
		w.reviewed(e)
		w.wantCalls("plan", "implement", "tests", "review", "fix", "tests", "review")
		if !w.reviews[0].Tests[0].TestsTimedOut || !strings.Contains(w.fixes[0].Review, "time limit") {
			t.Fatal("no information about the time limit")
		}
	})
}

func TestInterruptedTestsAreNotAFailure(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	ctx, cancel := context.WithCancel(t.Context())
	w.onTests = func(context.Context) (int, error) { cancel(); return 130, nil }
	st := w.wantBlocked(e, approve(ctx, e), state.Interrupted)
	if st.LoopCount != 0 || st.Step != state.StepTests || st.LastVerdict != "" {
		t.Fatalf("state: %+v", st)
	}
}

func TestRecoveryAfterKill(t *testing.T) {
	if dir := os.Getenv("FLOW_CRASH_DIR"); dir != "" {
		w, _ := newWorld(t)
		w.dir = dir
		w.onReview = func(context.Context) (Review, error) {
			syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
		e := w.engine()
		w.planned(e)
		approve(t.Context(), e)
		return
	}
	w, e := newWorld(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRecoveryAfterKill$")
	cmd.Env = append(os.Environ(), "FLOW_CRASH_DIR="+w.dir)
	if err := cmd.Run(); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("the process was not killed: %v", err)
	}
	p, _, _, err := e.Store.Task(slug).Plan()
	must(t, err)
	agent := fakeAgentRepo{w, w.gitWorld}
	must(t, agent.WriteFiles(t.Context(), openspec.ChangeDir(w.state(e).Change), openspec.Files(p, "project"), ""))
	w.agentCommits("impl-1", "impl-2")
	_, err = agent.Import(t.Context(), "c0")
	must(t, err)

	if st, running, err := e.Status(t.Context()); err != nil || running || st.Phase != state.AutoReview || !st.Run.Active {
		t.Fatalf("status: %+v %v %v", st, running, err)
	}
	wantCode(t, accept(t.Context(), e, false), 2)
	st := w.wantPhase(e, state.Blocked)
	if st.Blocked.Reason != state.Interrupted || st.LoopCount != 0 {
		t.Fatalf("state: %+v %+v", st, st.Blocked)
	}
	must(t, e.Resume(t.Context(), ""))
	w.wantCalls("review")
	w.wantPhase(e, state.HumanReview)
}

func TestResetKeepsCodeAndArchives(t *testing.T) {
	w, e := newWorld(t)
	w.reviewed(e)
	head := w.head[branch]
	must(t, e.Reset(t.Context(), false))
	w.wantPhase(e, state.Idle)
	if w.head[branch] != head || w.work != "impl-2+archive" {
		t.Fatal("reset changed the code")
	}
	w.work = "mine"
	wantCode(t, e.Clean(t.Context()), 2)
	w.agentCommits("mine")
	must(t, e.Clean(t.Context()))
	if w.trees[w.head[branch]] != "mine" || w.removed != 1 {
		t.Fatal("clean lost a commit")
	}
	entries, err := os.ReadDir(e.Store.Task(slug).Path("archive"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("archive: %v %v", entries, err)
	}
}

func TestResetSavesPendingCommits(t *testing.T) {
	setup := func(t *testing.T) (*world, *Engine) {
		w, e := newWorld(t)
		w.planned(e)
		w.onImplement = func(context.Context) error {
			w.agentCommits("impl-1", "impl-2")
			w.importErr = errors.New("rejected")
			return nil
		}
		w.wantBlocked(e, approve(t.Context(), e), state.GitImportFailed)
		return w, e
	}
	t.Run("imports", func(t *testing.T) {
		w, e := setup(t)
		w.importErr = nil
		must(t, e.Reset(t.Context(), false))
		w.wantPhase(e, state.Idle)
		if w.trees[w.head[branch]] != "impl-2" {
			t.Fatal("agent commits were lost")
		}
	})
	t.Run("refuses without approval", func(t *testing.T) {
		w, e := setup(t)
		wantCode(t, e.Reset(t.Context(), false), 2)
		if st := w.wantPhase(e, state.Blocked); !st.ImportPending() {
			t.Fatal("the information about commits is gone")
		}
		must(t, e.Reset(t.Context(), true))
		w.wantPhase(e, state.Idle)
		must(t, e.Clean(t.Context()))
	})
}

func TestReviewRequest(t *testing.T) {
	w, e := newWorld(t)
	w.diff = Diff{Text: strings.Repeat("x", maxDiffBytes+1), Stat: "stat", Files: []string{"a.go", "a_test.go", "src/test/B.java"}}
	w.reviewed(e)
	r := w.reviews[0]
	if r.Diff != "" || r.DiffStat != "stat" || !slices.Equal(r.TestFiles, []string{"a_test.go", "src/test/B.java"}) {
		t.Fatalf("review input: %+v", r)
	}
}

func TestPush(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.planned(e)
	_, err := e.PushPreview(ctx)
	wantCode(t, err, 2)
	must(t, approve(ctx, e))
	info, err := e.PushPreview(ctx)
	must(t, err)
	if p := info.Repos[0]; !p.Verified || p.Pushed || p.Commits != 4 || p.URL == "" || p.Commit != w.head[branch] {
		t.Fatalf("%+v", info)
	}
	w.work = "dirty"
	_, err = e.Push(ctx, info)
	wantCode(t, err, 2)
	w.work = "impl-2+archive"
	w.pushErr = ErrBaseMoved
	_, err = e.Push(ctx, info)
	wantCode(t, err, 2)
	w.pushErr = nil
	done, err := e.Push(ctx, info)
	must(t, err)
	if len(done) != 1 || !slices.Equal(w.pushed, []string{w.head[branch] + " " + branch}) {
		t.Fatal(done, w.pushed)
	}
	w.wantPhase(e, state.HumanReview)
	wantCode(t, e.Clean(ctx), 2)

	must(t, accept(ctx, e, false))
	info, err = e.PushPreview(ctx)
	must(t, err)
	if !info.Repos[0].Pushed {
		t.Fatal("a second push of the same commit")
	}
	_, err = e.Push(ctx, info)
	must(t, err)
	if len(w.pushed) != 1 {
		t.Fatal(w.pushed)
	}
	must(t, e.Clean(ctx))
}
