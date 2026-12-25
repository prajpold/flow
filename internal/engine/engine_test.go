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
	// Kryterium 4: approve sam przechodzi do pętli.
	must(t, e.Approve(ctx))
	w.wantCalls("plan", "implement", "tests", "review")
	st := w.wantPhase(e, state.HumanReview)
	if st.LoopCount != 1 || st.LastVerdict != state.Pass || st.Main().VerifiedTree != "impl-2" || st.Step != "" {
		t.Fatalf("stan: %+v", st)
	}
	if !strings.HasSuffix(w.read(e, state.ReviewFile), "VERDICT: PASS\n") {
		t.Fatal("review.md nie kończy się werdyktem")
	}
	if w.head["main"] != "c0" {
		t.Fatal("główny branch zmienił się bez zgody człowieka")
	}

	// Kryterium 18: merge dopiero po done.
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
		t.Fatalf("merge: %s, stan %+v", mc, st)
	}
	_, err = e.Merge(ctx, info)
	wantCode(t, err, 2)
}

func TestPlanRefusals(t *testing.T) {
	cases := map[string]func(w *world){
		"brak test_cmd":        func(w *world) { w.repoConfig = `{}` },
		"brak configu":         func(w *world) { w.repoConfig = `` },
		"editor_cmd w configu": func(w *world) { w.repoConfig = `{"test_cmd":"x","editor_cmd":["sh"]}` },
		"główny branch":        func(w *world) { w.branch = "main" },
		"odłączony HEAD":       func(w *world) { w.branch = "" },
		"brudny katalog":       func(w *world) { w.work = "zmiana" },
		"brak zatwierdzenia":   func(w *world) { w.trustErr = ErrUntrusted },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			w, _ := newWorld(t)
			setup(w)
			e := w.engine()
			wantCode(t, e.Plan(t.Context(), "zadanie"), 2)
			w.wantCalls()
			w.wantPhase(e, state.Idle)
			if w.up {
				t.Fatal("kontener został uruchomiony")
			}
		})
	}
}

// Kryterium 5.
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
				t.Fatalf("stan: %+v", st)
			}
			wantCode(t, e.Resume(t.Context()), 2)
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
		t.Fatalf("stan: %+v", st)
	}
	w.calls = nil
	must(t, e.Resume(t.Context()))
	w.wantCalls("fix", "tests", "review")
	w.wantPhase(e, state.HumanReview)
}

func TestVerdictNeedsTestsAndNoBlockingFindings(t *testing.T) {
	line := 3
	cases := map[string]func(w *world){
		"testy nie przeszły": func(w *world) { w.testCode = []int{1} },
		"uwaga blocking mimo PASS": func(w *world) {
			w.onReview = func(context.Context) (Review, error) {
				return Review{Verdict: state.Pass, Findings: []Finding{{Severity: Blocking, File: "a.go", Line: &line, Message: "źle"}}}, nil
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
				t.Fatal("review.md ma zły werdykt")
			}
		})
	}
	t.Run("uwaga minor nie blokuje", func(t *testing.T) {
		w, e := newWorld(t)
		w.onReview = func(context.Context) (Review, error) {
			return Review{Verdict: state.Pass, Findings: []Finding{{Severity: Minor, Message: "nazwa"}}}, nil
		}
		w.reviewed(e)
	})
}

func TestTestsFailThenFixed(t *testing.T) {
	w, e := newWorld(t)
	w.testCode = []int{1, 0}
	w.reviewed(e)
	w.wantCalls("plan", "implement", "tests", "review", "fix", "tests", "review")
	if fix := w.fixes[0]; !strings.Contains(fix.TestsTail, "wynik testów") ||
		!strings.Contains(fix.Review, "nieudane (kod 1)") || fix.Plan != "# Plan" || fix.HumanNotes != "" {
		t.Fatalf("wejście fix: %+v", fix)
	}
}

func TestBadTestCommandBlocks(t *testing.T) {
	for _, code := range []int{126, 127} {
		w, e := newWorld(t)
		w.testCode = []int{code}
		w.planned(e)
		st := w.wantBlocked(e, e.Approve(t.Context()), state.TestCmdError)
		if st.LoopCount != 0 || slices.Contains(w.calls, "review") {
			t.Fatalf("stan %+v, wywołania %v", st, w.calls)
		}
	}
}

// Kryterium 8.
func TestTaskUsesConfigCopy(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	w.repoConfig = `{"test_cmd": "true"}`
	must(t, e.Approve(t.Context()))
	if !slices.Equal(w.testCmds, []string{"make test"}) {
		t.Fatalf("komendy testów: %v", w.testCmds)
	}
}

// Kryterium 12.
func TestUsageLimitKeepsIteration(t *testing.T) {
	w, e := newWorld(t)
	w.onReview = func(context.Context) (Review, error) {
		return Review{}, &ClaudeFailure{Reason: state.UsageLimit, Message: "limit", RetryAfter: retryAt}
	}
	w.planned(e)
	st := w.wantBlocked(e, e.Approve(t.Context()), state.UsageLimit)
	if st.LoopCount != 0 || st.Step != state.StepReview || !st.Blocked.RetryAfter.Equal(retryAt) {
		t.Fatalf("stan: %+v %+v", st, st.Blocked)
	}
	w.onReview, w.calls = nil, nil
	must(t, e.Resume(t.Context()))
	w.wantCalls("review") // testy tego samego kodu się nie powtarzają
	w.wantPhase(e, state.HumanReview)
}

func TestResumeReviewRepeatsTestsAfterEdit(t *testing.T) {
	w, e := newWorld(t)
	w.onReview = func(context.Context) (Review, error) { return Review{}, errors.New("awaria") }
	w.planned(e)
	w.wantBlocked(e, e.Approve(t.Context()), state.ClaudeError)
	w.humanCommit("ręcznie")
	w.onReview, w.calls = nil, nil
	must(t, e.Resume(t.Context()))
	w.wantCalls("tests", "review")
}

func TestUnreadableReviewRetriedOnce(t *testing.T) {
	bad := map[string]func() (Review, error){
		"brak wyniku": func() (Review, error) { return Review{}, ErrNoOutput },
		"zły werdykt": func() (Review, error) { return Review{Verdict: "OK"}, nil },
		"zła waga":    func() (Review, error) { return Review{Verdict: state.Pass, Findings: []Finding{{Severity: "x"}}}, nil },
	}
	for name, answer := range bad {
		t.Run(name, func(t *testing.T) {
			w, e := newWorld(t)
			w.onReview = func(context.Context) (Review, error) { return answer() }
			w.planned(e)
			st := w.wantBlocked(e, e.Approve(t.Context()), state.ReviewUnreadable)
			if st.LoopCount != 0 || len(w.reviews) != 2 {
				t.Fatalf("loop_count %d, prób %d", st.LoopCount, len(w.reviews))
			}
		})
	}
	t.Run("druga próba udana", func(t *testing.T) {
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
	t.Run("podczas planowania", func(t *testing.T) {
		w, e := newWorld(t)
		w.onPlan = func(context.Context) (string, error) { w.work = "bałagan"; return "plan", nil }
		w.wantBlocked(e, e.Plan(t.Context(), "x"), state.WorkspaceModified)
	})
	t.Run("przez testy", func(t *testing.T) {
		w, e := newWorld(t)
		w.onTests = func(context.Context) (int, error) { w.work = "raport"; return 0, nil }
		w.planned(e)
		w.wantBlocked(e, e.Approve(t.Context()), state.WorkspaceModified)
	})
	t.Run("podczas review", func(t *testing.T) {
		w, e := newWorld(t)
		w.onReview = func(context.Context) (Review, error) {
			w.humanCommit("edycja")
			return Review{Verdict: state.Pass}, nil
		}
		w.planned(e)
		st := w.wantBlocked(e, e.Approve(t.Context()), state.WorkspaceModified)
		if st.LoopCount != 0 || st.Main().VerifiedTree != "" {
			t.Fatalf("stan: %+v", st)
		}
		w.onReview, w.calls = nil, nil
		must(t, e.Resume(t.Context()))
		w.wantCalls("tests", "review")
	})
}

func TestPlanMissingAndNoChanges(t *testing.T) {
	w, e := newWorld(t)
	w.onPlan = func(context.Context) (string, error) { return "", ErrNoOutput }
	w.wantBlocked(e, e.Plan(t.Context(), "x"), state.PlanMissing)
	w.onPlan = nil
	must(t, e.Resume(t.Context()))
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
	wantCode(t, e.Resume(t.Context()), 2)
	w.trustErr = nil
	must(t, e.Resume(t.Context()))
	w.wantPhase(e, state.HumanReview)
}

func TestAuthErrorRunsNoClaude(t *testing.T) {
	w, e := newWorld(t)
	w.authErr = errors.New("apiKeyHelper w ustawieniach")
	w.wantBlocked(e, e.Plan(t.Context(), "x"), state.AuthError)
	w.wantCalls()
}

func TestBranchChangedDuringWork(t *testing.T) {
	w, e := newWorld(t)
	w.head["inny"] = "c0"
	w.onTests = func(context.Context) (int, error) { w.branch = "inny"; return 0, nil }
	w.planned(e)
	err := e.Approve(t.Context())
	w.branch = branch
	w.wantBlocked(e, err, state.GitChanged)
}

func TestLeftoversAreCommitted(t *testing.T) {
	w, e := newWorld(t)
	w.onImplement = func(context.Context) error { w.agentCommits("a"); w.work = "b"; return nil }
	w.reviewed(e)
	if !slices.Equal(w.leftoverMsg, []string{"flow: pozostałe zmiany po implement"}) || w.trees[w.head[branch]] != "b" {
		t.Fatalf("commity: %v", w.leftoverMsg)
	}
}

// Kryterium 17.
func TestDivergedHistoryKeepsBranch(t *testing.T) {
	w, e := newWorld(t)
	var human string
	w.onImplement = func(context.Context) error {
		w.commit(branch, "człowiek")
		human = w.head[branch]
		w.agentCommits("agent")
		return nil
	}
	w.planned(e)
	st := w.wantBlocked(e, e.Approve(t.Context()), state.GitImportFailed)
	if w.head[branch] != human || !st.ImportPending() {
		t.Fatalf("branch %s, stan %+v", w.head[branch], st)
	}
	// Ponowna próba nie uruchamia agenta, dopóki commity nie przejdą.
	w.calls = nil
	w.wantBlocked(e, e.Resume(t.Context()), state.GitImportFailed)
	w.wantCalls()
}

func TestReworkRound(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.reviewed(e)
	wantCode(t, e.Rework(ctx, "  "), 2)
	must(t, e.SaveHumanReview(ctx, "uwaga z tuicr"))
	w.calls = nil
	w.verdicts = []state.Verdict{state.Fail, state.Pass}
	must(t, e.Rework(ctx, "uwaga z argumentu"))
	w.wantCalls("fix", "tests", "review", "fix", "tests", "review")
	st := w.wantPhase(e, state.HumanReview)
	if st.Round != 2 || st.LoopCount != 2 || st.HumanNotes {
		t.Fatalf("stan: %+v", st)
	}
	for _, f := range w.fixes {
		if !strings.Contains(f.HumanNotes, "uwaga z tuicr") || !strings.Contains(f.HumanNotes, "uwaga z argumentu") {
			t.Fatalf("uwagi: %q", f.HumanNotes)
		}
	}
	// Uwzględnione uwagi są w archiwum, więc nie trafią do agenta drugi raz.
	wantCode(t, e.Rework(ctx, ""), 2)
}

func TestVerifyRequiresCommitAndMovesBase(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.reviewed(e)
	w.work = "brudno"
	wantCode(t, e.Verify(ctx), 2)

	// Człowiek włącza nowszy main do brancha zadania.
	main := w.commit("main", "main-2")
	w.humanCommit("połączone")
	w.parents[w.head[branch]] = append(w.parents[w.head[branch]], main)
	must(t, e.Verify(ctx))
	st := w.wantPhase(e, state.HumanReview)
	if st.Main().BaseCommit != main || st.Round != 2 || st.Main().VerifiedTree != "połączone" {
		t.Fatalf("stan: %+v", st)
	}
}

// Kryterium 14.
func TestDoneChecksCode(t *testing.T) {
	w, e := newWorld(t)
	ctx := t.Context()
	w.reviewed(e)
	w.work = "brudno"
	wantCode(t, e.Done(ctx, false), 2)
	wantCode(t, e.Done(ctx, true), 2)
	w.humanCommit("niesprawdzone")
	wantCode(t, e.Done(ctx, false), 2)
	must(t, e.Done(ctx, true))
}

// Kryterium 18.
func TestMergeRefusals(t *testing.T) {
	setup := func(t *testing.T) (*world, *Engine, MergeInfo) {
		w, e := newWorld(t)
		w.reviewed(e)
		must(t, e.Done(t.Context(), false))
		info, err := e.MergePreview(t.Context())
		must(t, err)
		return w, e, info
	}
	t.Run("nowy commit po done", func(t *testing.T) {
		w, e, info := setup(t)
		w.humanCommit("później")
		_, err := e.Merge(t.Context(), info)
		wantCode(t, err, 1)
		must(t, e.Verify(t.Context()))
		if st := w.wantPhase(e, state.HumanReview); st.Main().ApprovedCommit != "" {
			t.Fatal("stara zgoda nadal obowiązuje")
		}
	})
	t.Run("main zmienił się po potwierdzeniu", func(t *testing.T) {
		w, e, info := setup(t)
		w.commit("main", "nowe")
		_, err := e.Merge(t.Context(), info)
		wantCode(t, err, 2)
		info, err = e.MergePreview(t.Context())
		must(t, err)
		if !info.Repos[0].BaseMoved {
			t.Fatal("brak ostrzeżenia o zmianie main")
		}
	})
	t.Run("konflikt", func(t *testing.T) {
		w, e, info := setup(t)
		w.conflict = true
		_, err := e.Merge(t.Context(), info)
		wantCode(t, err, 1)
		if st := w.wantPhase(e, state.Done); st.Main().MergeCommit != "" || w.head["main"] != "c0" {
			t.Fatal("konflikt coś zmienił")
		}
	})
	t.Run("awaria po merge", func(t *testing.T) {
		w, e, info := setup(t)
		mc, err := fakeRepo{w.gitWorld}.Merge(t.Context(), "main", "c0", info.Repos[0].Commit, "")
		must(t, err)
		info, err = e.MergePreview(t.Context())
		must(t, err)
		got, err := e.Merge(t.Context(), info)
		must(t, err)
		if got[0].Commit != mc || w.head["main"] != mc {
			t.Fatal("powstał drugi merge")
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
			t.Errorf("druga komenda: %v", err)
		}
		st, running, err := e.Status(context.Background())
		if err != nil || !running || st.Phase != state.Plan || !st.Run.Active || st.Run.RunID == "" {
			t.Errorf("status w trakcie: %+v %v %v", st, running, err)
		}
		if err := e.Cancel(); err != nil {
			t.Error(err)
		}
		return "", hang(ctx)
	}
	err := e.Plan(t.Context(), "zadanie")
	wantCode(t, err, 130)
	w.wantBlocked(e, err, state.Interrupted)
	// Stara prośba nie przerywa następnej pracy.
	w.onPlan = nil
	must(t, e.Store.Task(slug).Write(cancelFile, nil))
	must(t, e.Resume(t.Context()))
}

func TestInterrupt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, e := newWorld(t)
		w.planned(e)
		ctx, cancel := context.WithCancel(t.Context())
		w.onImplement = func(ctx context.Context) error {
			w.agentCommits("część")
			w.alive = true
			cancel()
			return hang(ctx)
		}
		err := e.Approve(ctx)
		wantCode(t, err, 130)
		st := w.wantBlocked(e, err, state.Interrupted)
		if !slices.Equal(w.signals, []syscall.Signal{syscall.SIGINT}) || w.stops != 0 {
			t.Fatalf("sygnały %v, zatrzymania %d", w.signals, w.stops)
		}
		// Gotowe commity są na hoście mimo przerwania.
		if w.trees[w.head[branch]] != "część" || st.ImportPending() {
			t.Fatalf("commity nieprzeniesione: %+v", st)
		}
		w.onImplement = nil
		must(t, e.Resume(t.Context()))
		w.wantPhase(e, state.HumanReview)
		if w.impls[0].Partial || !w.impls[1].Partial {
			t.Fatal("resume nie uprzedza agenta o częściowej pracy")
		}
	})
}

func TestTimeoutEscalatesToContainerStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, e := newWorld(t)
		w.planned(e)
		w.diesOn = 0
		w.onImplement = func(ctx context.Context) error {
			w.agentCommits("część")
			w.alive = true
			return hang(ctx)
		}
		begin := time.Now()
		st := w.wantBlocked(e, e.Approve(t.Context()), state.Timeout)
		if !slices.Equal(w.signals, []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGKILL}) || w.stops != 1 {
			t.Fatalf("sygnały %v, zatrzymania %d", w.signals, w.stops)
		}
		if d := time.Since(begin); d < 80*time.Minute-20*time.Minute || d > 61*time.Minute {
			t.Fatalf("trwało %s", d)
		}
		// Kontener nie działa, więc commity przeniesie dopiero resume.
		if !st.ImportPending() || w.head[branch] != "c0" {
			t.Fatalf("stan: %+v", st)
		}
		// Nowe zadanie w tym worktree skasowałoby te commity.
		w.branch, w.head["inny"] = "inny", "c0"
		w.work = "start"
		wantCode(t, e.Plan(t.Context(), "inne"), 2)
		w.branch, w.work = branch, "część"

		w.onImplement = nil
		must(t, e.Resume(t.Context()))
		w.wantPhase(e, state.HumanReview)
		if n, _ := (fakeRepo{w.gitWorld}).CountCommits(t.Context(), "c0", w.head[branch]); n != 3 {
			t.Fatalf("commitów na hoście: %d", n)
		}
	})
}

func TestTestsTimeoutCountsAsFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, e := newWorld(t)
		w.onTests = func(ctx context.Context) (int, error) {
			w.onTests = nil
			hang(ctx)
			return 130, nil // testy ubite sygnałem
		}
		w.reviewed(e)
		w.wantCalls("plan", "implement", "tests", "review", "fix", "tests", "review")
		if !w.reviews[0].Tests[0].TestsTimedOut || !strings.Contains(w.fixes[0].Review, "limit czasu") {
			t.Fatal("brak informacji o limicie czasu")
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
		t.Fatalf("stan: %+v", st)
	}
}

// Gdy procesu nie da się zatrzymać, następna komenda musi próbować dalej,
// zamiast pracować obok niego.
func TestOrphanProcessBlocksNextCommand(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	w.onImplement = func(context.Context) error {
		w.aliveErr, w.stopErr = errors.New("docker nie odpowiada"), errors.New("docker nie odpowiada")
		return ErrContainer
	}
	if err := e.Approve(t.Context()); ExitCode(err) != 1 {
		t.Fatal(err)
	}
	if st := w.state(e); st.Phase != state.Blocked || !st.Run.Active || st.Blocked.Reason != state.ContainerError {
		t.Fatalf("stan: %+v", st)
	}
	if err := e.Resume(t.Context()); ExitCode(err) != 1 {
		t.Fatal(err)
	}
	w.wantCalls("plan", "implement")
	w.aliveErr, w.stopErr, w.onImplement = nil, nil, nil
	must(t, e.Resume(t.Context()))
	w.wantPhase(e, state.HumanReview)
}

// Kryterium 11: prawdziwy proces zabity przez kill -9 w trakcie review.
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
		t.Fatalf("proces nie został zabity: %v", err)
	}
	// Świat po awarii: commity agenta są na hoście, proces w kontenerze żyje.
	w.commit(branch, "impl-1")
	w.commit(branch, "impl-2")
	w.work, w.up, w.alive = "impl-2", true, true

	if st, running, err := e.Status(t.Context()); err != nil || running || st.Phase != state.AutoReview || !st.Run.Active {
		t.Fatalf("status: %+v %v %v", st, running, err)
	}
	wantCode(t, e.Done(t.Context(), false), 2)
	st := w.wantPhase(e, state.Blocked)
	if st.Blocked.Reason != state.Interrupted || st.LoopCount != 0 || w.alive {
		t.Fatalf("stan: %+v %+v", st, st.Blocked)
	}
	must(t, e.Resume(t.Context()))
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
		t.Fatal("reset zmienił kod")
	}
	entries, err := os.ReadDir(e.Store.Task(slug).Path("archive"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("archiwum: %v %v", entries, err)
	}
}

func TestResetSavesPendingCommits(t *testing.T) {
	setup := func(t *testing.T) (*world, *Engine) {
		w, e := newWorld(t)
		w.planned(e)
		w.importErr = errors.New("odrzucone")
		w.wantBlocked(e, e.Approve(t.Context()), state.GitImportFailed)
		return w, e
	}
	t.Run("przenosi", func(t *testing.T) {
		w, e := setup(t)
		w.importErr = nil
		must(t, e.Reset(t.Context(), false))
		w.wantPhase(e, state.Idle)
		if w.trees[w.head[branch]] != "impl-2" {
			t.Fatal("commity agenta zginęły")
		}
	})
	t.Run("odmawia bez zgody", func(t *testing.T) {
		w, e := setup(t)
		wantCode(t, e.Reset(t.Context(), false), 2)
		if st := w.wantPhase(e, state.Blocked); !st.ImportPending() {
			t.Fatal("zniknęła informacja o commitach")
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
		t.Fatalf("wejście review: %+v", r)
	}
}
