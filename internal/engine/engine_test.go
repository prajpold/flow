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

	"github.com/prajpold/flow/internal/state"
)

func TestHappyPathToMerge(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()

	w.planned(e)
	w.wantPhase(e, state.PlanReview)
	if got := w.read(e, state.PlanFile); got != "# Plan" {
		t.Fatalf("plan.md: %q", got)
	}
	must(t, e.Approve(ctx))
	w.wantCalls("plan", "implement", "tests", "review")
	st := w.wantPhase(e, state.HumanReview)
	if st.LoopCount != 1 || st.LastVerdict != state.Pass || st.Main().VerifiedTree != "impl-2" || st.Step != "" {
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
	must(t, e.Done(ctx, false))
	info, err := e.MergePreview(ctx)
	must(t, err)
	if m := info.Repos[0]; m.Commits != 2 || m.Base != "main" || m.BaseMoved || m.AlreadyMerged {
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
}

func TestPlanRefusals(t *testing.T) {
	cases := map[string]func(w *world){
		"no test_cmd":          func(w *world) { w.repoConfig = `{}` },
		"no config":            func(w *world) { w.repoConfig = `` },
		"editor_cmd in config": func(w *world) { w.repoConfig = `{"test_cmd":"x","editor_cmd":["sh"]}` },
		"main branch":          func(w *world) { w.branch = "main" },
		"detached HEAD":        func(w *world) { w.branch = "" },
		"dirty directory":      func(w *world) { w.work = "change" },
		"not approved":         func(w *world) { w.trustErr = ErrUntrusted },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			w, _ := newWorld(t)
			setup(w)
			e := w.engine()
			wantCode(t, e.Plan(t.Context(), "task"), 2)
			w.wantCalls()
			w.wantPhase(e, state.Idle)
			if w.up {
				t.Fatal("the container was started")
			}
		})
	}
}

func TestLoopLimit(t *testing.T) {
	for cfg, want := range map[string][]string{
		`{"test_cmd":"x"}`:               {"plan", "implement", "tests", "review", "fix", "tests", "review"},
		`{"test_cmd":"x","max_loops":1}`: {"plan", "implement", "tests", "review"},
		`{"test_cmd":"x","max_loops":3}`: {"plan", "implement", "tests", "review", "fix", "tests", "review", "fix", "tests", "review"},
	} {
		t.Run(cfg, func(t *testing.T) {
			w, e := newWorld(t)
			w.repoConfig = cfg
			w.verdicts = []state.Verdict{state.Fail}
			w.planned(e)
			err := e.Approve(t.Context())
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
	w.wantBlocked(e, e.Approve(t.Context()), state.MaxLoops)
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
			w.wantBlocked(e, e.Approve(t.Context()), state.MaxLoops)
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
		!strings.Contains(fix.Review, "failed (code 1)") || fix.Plan != "# Plan" || fix.HumanNotes != "" {
		t.Fatalf("fix input: %+v", fix)
	}
}

func TestBadTestCommandBlocks(t *testing.T) {
	for _, code := range []int{126, 127} {
		w, e := newWorld(t)
		w.testCode = []int{code}
		w.planned(e)
		st := w.wantBlocked(e, e.Approve(t.Context()), state.TestCmdError)
		if st.LoopCount != 0 || slices.Contains(w.calls, "review") {
			t.Fatalf("state %+v, calls %v", st, w.calls)
		}
	}
}

func TestTaskUsesConfigCopy(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	w.repoConfig = `{"test_cmd": "true"}`
	must(t, e.Approve(t.Context()))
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
	st := w.wantBlocked(e, e.Approve(t.Context()), state.UsageLimit)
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
	w.wantBlocked(e, e.Approve(t.Context()), state.ClaudeError)
	w.humanCommit("by hand")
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
			st := w.wantBlocked(e, e.Approve(t.Context()), state.ReviewUnreadable)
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
		w.wantBlocked(e, e.Approve(t.Context()), state.WorkspaceModified)
	})
	t.Run("during review", func(t *testing.T) {
		w, e := newWorld(t)
		w.onReview = func(context.Context) (Review, error) {
			w.humanCommit("edit")
			return Review{Verdict: state.Pass}, nil
		}
		w.planned(e)
		st := w.wantBlocked(e, e.Approve(t.Context()), state.WorkspaceModified)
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
	w.onImplement = func(context.Context) error { return nil }
	w.wantBlocked(e, e.Approve(t.Context()), state.NoChanges)
}

func TestTrustChangedByAgent(t *testing.T) {
	w, e := newWorld(t)
	w.onImplement = func(context.Context) error {
		w.agentCommits("impl")
		w.trustErr = ErrUntrusted
		return nil
	}
	w.planned(e)
	w.wantBlocked(e, e.Approve(t.Context()), state.TrustChanged)
	w.wantCalls("plan", "implement")
	wantCode(t, e.Resume(t.Context(), ""), 2)
	w.trustErr = nil
	must(t, e.Resume(t.Context(), ""))
	w.wantPhase(e, state.HumanReview)
}

func TestAuthErrorRunsNoClaude(t *testing.T) {
	w, e := newWorld(t)
	w.authErr = errors.New("apiKeyHelper in settings")
	w.wantBlocked(e, e.Plan(t.Context(), "x"), state.AuthError)
	w.wantCalls()
}

func TestBranchChangedDuringWork(t *testing.T) {
	w, e := newWorld(t)
	w.head["other"] = "c0"
	w.onTests = func(context.Context) (int, error) { w.branch = "other"; return 0, nil }
	w.planned(e)
	err := e.Approve(t.Context())
	w.branch = branch
	w.wantBlocked(e, err, state.GitChanged)
}

func TestLeftoversAreCommitted(t *testing.T) {
	w, e := newWorld(t)
	w.onImplement = func(context.Context) error { w.agentCommits("a"); w.work = "b"; return nil }
	w.reviewed(e)
	if !slices.Equal(w.leftoverMsg, []string{"flow: remaining changes after implement"}) || w.trees[w.head[branch]] != "b" {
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
	st := w.wantBlocked(e, e.Approve(t.Context()), state.GitImportFailed)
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
	wantCode(t, e.Rework(ctx, "  "), 2)
	must(t, e.SaveHumanReview(ctx, "note from tuicr"))
	w.calls = nil
	w.verdicts = []state.Verdict{state.Fail, state.Pass}
	must(t, e.Rework(ctx, "note from the argument"))
	w.wantCalls("fix", "tests", "review", "fix", "tests", "review")
	st := w.wantPhase(e, state.HumanReview)
	if st.Round != 2 || st.LoopCount != 2 || st.HumanNotes {
		t.Fatalf("state: %+v", st)
	}
	for _, f := range w.fixes {
		if !strings.Contains(f.HumanNotes, "note from tuicr") || !strings.Contains(f.HumanNotes, "note from the argument") {
			t.Fatalf("notes: %q", f.HumanNotes)
		}
	}
	wantCode(t, e.Rework(ctx, ""), 2)
}

func TestVerifyRequiresCommitAndMovesBase(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.reviewed(e)
	w.work = "dirty"
	wantCode(t, e.Verify(ctx), 2)

	main := w.commit("main", "main-2")
	w.humanCommit("joined")
	w.parents[w.head[branch]] = append(w.parents[w.head[branch]], main)
	must(t, e.Verify(ctx))
	st := w.wantPhase(e, state.HumanReview)
	if st.Main().BaseCommit != main || st.Round != 2 || st.Main().VerifiedTree != "joined" {
		t.Fatalf("state: %+v", st)
	}
}

func TestDoneChecksCode(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.reviewed(e)
	w.work = "dirty"
	wantCode(t, e.Done(ctx, false), 2)
	wantCode(t, e.Done(ctx, true), 2)
	w.humanCommit("unchecked")
	wantCode(t, e.Done(ctx, false), 2)
	must(t, e.Done(ctx, true))
}

func TestMergeRefusals(t *testing.T) {
	setup := func(t *testing.T) (*world, *Engine, MergeInfo) {
		w, e := newWorld(t)
		w.reviewed(e)
		must(t, e.Done(t.Context(), false))
		info, err := e.MergePreview(t.Context())
		must(t, err)
		return w, e, info
	}
	t.Run("new commit after done", func(t *testing.T) {
		w, e, info := setup(t)
		w.humanCommit("later")
		_, err := e.Merge(t.Context(), info)
		wantCode(t, err, 1)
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
	w.wantBlocked(e, err, state.Interrupted)
	w.onPlan = nil
	must(t, e.Store.Task(slug).Write(cancelFile, nil))
	must(t, e.Resume(t.Context(), ""))
}

func TestInterrupt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, e := newWorld(t)
		w.planned(e)
		ctx, cancel := context.WithCancel(t.Context())
		w.onImplement = func(ctx context.Context) error {
			w.agentCommits("part")
			w.alive = true
			cancel()
			return hang(ctx)
		}
		err := e.Approve(ctx)
		wantCode(t, err, 130)
		st := w.wantBlocked(e, err, state.Interrupted)
		if !slices.Equal(w.signals, []syscall.Signal{syscall.SIGINT}) || w.stops != 0 {
			t.Fatalf("signals %v, stops %d", w.signals, w.stops)
		}
		if w.trees[w.head[branch]] != "part" || st.ImportPending() {
			t.Fatalf("commits not imported: %+v", st)
		}
		w.onImplement = nil
		must(t, e.Resume(t.Context(), ""))
		w.wantPhase(e, state.HumanReview)
		if w.impls[0].Partial || !w.impls[1].Partial {
			t.Fatal("resume does not warn the agent about partial work")
		}
	})
}

func TestTimeoutEscalatesToContainerStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, e := newWorld(t)
		w.planned(e)
		w.diesOn = 0
		w.onImplement = func(ctx context.Context) error {
			w.agentCommits("part")
			w.alive = true
			return hang(ctx)
		}
		begin := time.Now()
		st := w.wantBlocked(e, e.Approve(t.Context()), state.Timeout)
		if !slices.Equal(w.signals, []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGKILL}) || w.stops != 1 {
			t.Fatalf("signals %v, stops %d", w.signals, w.stops)
		}
		if d := time.Since(begin); d < 80*time.Minute-20*time.Minute || d > 61*time.Minute {
			t.Fatalf("took %s", d)
		}
		if !st.ImportPending() || w.head[branch] != "c0" {
			t.Fatalf("state: %+v", st)
		}
		w.branch, w.head["other"] = "other", "c0"
		w.work = "start"
		wantCode(t, e.Plan(t.Context(), "different"), 2)
		w.branch, w.work = branch, "part"

		w.onImplement = nil
		must(t, e.Resume(t.Context(), ""))
		w.wantPhase(e, state.HumanReview)
		if n, _ := (fakeRepo{w.gitWorld}).CountCommits(t.Context(), "c0", w.head[branch]); n != 3 {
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
	st := w.wantBlocked(e, e.Approve(ctx), state.Interrupted)
	if st.LoopCount != 0 || st.Step != state.StepTests || st.LastVerdict != "" {
		t.Fatalf("state: %+v", st)
	}
}

func TestOrphanProcessBlocksNextCommand(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	w.onImplement = func(context.Context) error {
		w.aliveErr, w.stopErr = errors.New("docker does not respond"), errors.New("docker does not respond")
		return ErrContainer
	}
	if err := e.Approve(t.Context()); ExitCode(err) != 1 {
		t.Fatal(err)
	}
	if st := w.state(e); st.Phase != state.Blocked || !st.Run.Active || st.Blocked.Reason != state.ContainerError {
		t.Fatalf("state: %+v", st)
	}
	if err := e.Resume(t.Context(), ""); ExitCode(err) != 1 {
		t.Fatal(err)
	}
	w.wantCalls("plan", "implement")
	w.aliveErr, w.stopErr, w.onImplement = nil, nil, nil
	must(t, e.Resume(t.Context(), ""))
	w.wantPhase(e, state.HumanReview)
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
		e.Approve(t.Context())
		return
	}
	w, e := newWorld(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRecoveryAfterKill$")
	cmd.Env = append(os.Environ(), "FLOW_CRASH_DIR="+w.dir)
	if err := cmd.Run(); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("the process was not killed: %v", err)
	}
	w.commit(branch, "impl-1")
	w.commit(branch, "impl-2")
	w.work, w.up, w.alive = "impl-2", true, true

	if st, running, err := e.Status(t.Context()); err != nil || running || st.Phase != state.AutoReview || !st.Run.Active {
		t.Fatalf("status: %+v %v %v", st, running, err)
	}
	wantCode(t, e.Done(t.Context(), false), 2)
	st := w.wantPhase(e, state.Blocked)
	if st.Blocked.Reason != state.Interrupted || st.LoopCount != 0 || w.alive {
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
	if w.head[branch] != head || w.work != "impl-2" {
		t.Fatal("reset changed the code")
	}
	entries, err := os.ReadDir(e.Store.Task(slug).Path("archive"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("archive: %v %v", entries, err)
	}
}

func TestResetSavesPendingCommits(t *testing.T) {
	setup := func(t *testing.T) (*world, *Engine) {
		w, e := newWorld(t)
		w.planned(e)
		w.importErr = errors.New("rejected")
		w.wantBlocked(e, e.Approve(t.Context()), state.GitImportFailed)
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
