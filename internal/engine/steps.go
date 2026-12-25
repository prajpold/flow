package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/state"
)

const (
	maxDiffBytes = 200 << 10
	tailLines    = 200
	tailBytes    = 64 << 10
)

func (s *session) plan(ctx context.Context) error {
	if err := s.ready(ctx, true); err != nil {
		return err
	}
	if err := s.prepareAgentRepo(ctx); err != nil {
		return err
	}
	task, err := s.task.Read(state.TaskFile)
	if err != nil {
		return err
	}
	before, err := s.Repo.WorkTree(ctx)
	if err != nil {
		return err
	}
	var plan string
	err = s.claude(ctx, s.Timeouts.Plan, func(ctx context.Context, call Call) error {
		var err error
		plan, err = s.Claude.Plan(ctx, PlanRequest{Call: call, Task: task})
		if errors.Is(err, ErrNoOutput) {
			plan, err = "", nil
		}
		return err
	})
	if err != nil {
		return err
	}
	after, err := s.Repo.WorkTree(ctx)
	if err != nil {
		return err
	}
	if after != before {
		return stop(state.WorkspaceModified, "pliki projektu zmieniły się podczas planowania")
	}
	if strings.TrimSpace(plan) == "" {
		return stop(state.PlanMissing, "Claude nie zwrócił planu")
	}
	if err := s.task.Write(state.PlanFile, []byte(plan)); err != nil {
		return err
	}
	return s.update(func(st *state.State) { st.Phase = state.PlanReview })
}

func (s *session) implement(ctx context.Context) error {
	if err := s.ready(ctx, true); err != nil {
		return err
	}
	plan, err := s.task.Read(state.PlanFile)
	if err != nil {
		return err
	}
	err = s.agentWork(ctx, "implement", s.Timeouts.Implement, func(ctx context.Context, call Call) error {
		return s.Claude.Implement(ctx, ImplementRequest{Call: call, Plan: plan})
	})
	if err != nil {
		return err
	}
	now, err := s.Repo.WorkTree(ctx)
	if err != nil {
		return err
	}
	base, err := s.Repo.CommitTree(ctx, s.st.BaseCommit)
	if err != nil {
		return err
	}
	if now == base {
		return stop(state.NoChanges, "implementacja nie zmieniła kodu")
	}
	return s.update(func(st *state.State) {
		st.Phase, st.Step = state.AutoReview, state.StepTests
		st.LoopCount = 0
	})
}

func (s *session) tests(ctx context.Context) error {
	if err := s.ready(ctx, false); err != nil {
		return err
	}
	tree, err := s.Repo.WorkTree(ctx)
	if err != nil {
		return err
	}
	file, err := s.task.OpenLog(state.TestsLog)
	if err != nil {
		return err
	}
	defer file.Close()
	log := s.tee(file)
	fmt.Fprintf(log, "\n=== runda %d, iteracja %d/%d, %s ===\n",
		s.st.Round, s.st.LoopCount+1, s.st.MaxLoops, time.Now().Format(time.RFC3339))

	it := state.Iteration{Tree: tree}
	err = s.exec(ctx, s.Timeouts.Tests, func(ctx context.Context, runID string) error {
		var err error
		it.TestsExitCode, err = s.Container.RunTests(ctx, runID, s.cfg.TestCmd, log)
		if err == nil && it.TestsExitCode != 0 {
			// Kod testów ubitych sygnałem to nie ich wynik.
			return ctx.Err()
		}
		return err
	})
	switch {
	case errors.Is(err, errTimeout):
		it.TestsTimedOut = true
		fmt.Fprintf(log, "\n=== przekroczony limit czasu %s ===\n", time.Duration(s.Timeouts.Tests))
	case err != nil:
		var h *halt
		if errors.As(err, &h) || errors.Is(err, context.Canceled) {
			return err
		}
		return stop(state.ContainerError, "nie udało się uruchomić testów: %v", err)
	case it.TestsExitCode == 126 || it.TestsExitCode == 127:
		return stop(state.TestCmdError, "nie da się uruchomić test_cmd %q (kod %d)", s.cfg.TestCmd, it.TestsExitCode)
	}
	// Druga kontrola jest po review. Ta pierwsza oszczędza limit Claude'a.
	if err := s.unchanged(ctx, tree); err != nil {
		return err
	}
	return s.update(func(st *state.State) {
		st.Iteration = &it
		st.Step = state.StepReview
	})
}

func (s *session) unchanged(ctx context.Context, tree string) error {
	now, err := s.Repo.WorkTree(ctx)
	if err != nil {
		return err
	}
	if now != tree {
		return stop(state.WorkspaceModified, "kod zmienił się w trakcie iteracji")
	}
	return nil
}

func (s *session) review(ctx context.Context) error {
	if err := s.ready(ctx, true); err != nil {
		return err
	}
	it := *s.st.Iteration
	if err := s.unchanged(ctx, it.Tree); err != nil {
		return err
	}
	req, err := s.reviewRequest(ctx, it)
	if err != nil {
		return err
	}
	rev, err := s.askReview(ctx, req)
	if err != nil {
		return err
	}
	if err := s.unchanged(ctx, it.Tree); err != nil {
		return err
	}
	verdict := judge(it, rev)
	if err := s.task.Write(state.ReviewFile, []byte(formatReview(it, rev, verdict))); err != nil {
		return err
	}

	count := s.st.LoopCount + 1
	if verdict == state.Fail && count >= s.st.MaxLoops {
		// Licznik i BLOCKED zapisują się razem, żeby awaria pomiędzy nimi nie
		// dała dodatkowej iteracji.
		b := &state.Block{
			Reason: state.MaxLoops, Message: "max review/fix loops reached", ResumePhase: state.AutoReview,
		}
		return s.update(func(st *state.State) {
			st.LoopCount, st.LastVerdict = count, verdict
			st.Phase, st.Step, st.Iteration, st.Blocked = state.Blocked, state.StepFix, nil, b
		})
	}
	notesUsed := verdict == state.Pass && s.st.HumanNotes
	err = s.update(func(st *state.State) {
		st.LoopCount, st.LastVerdict, st.Iteration = count, verdict, nil
		if verdict == state.Fail {
			st.Step = state.StepFix
			return
		}
		st.Phase = state.HumanReview
		st.VerifiedTree = it.Tree
		st.HumanNotes = false
	})
	if err != nil || !notesUsed {
		return err
	}
	return s.task.Archive(time.Now(), state.HumanReviewFile)
}

func (s *session) reviewRequest(ctx context.Context, it state.Iteration) (ReviewRequest, error) {
	plan, err := s.task.Read(state.PlanFile)
	if err != nil {
		return ReviewRequest{}, err
	}
	tail, err := s.task.Tail(state.TestsLog, tailLines, tailBytes)
	if err != nil {
		return ReviewRequest{}, err
	}
	diff, err := s.Repo.Diff(ctx, s.st.BaseCommit, it.Tree)
	if err != nil {
		return ReviewRequest{}, err
	}
	if len(diff.Text) > maxDiffBytes {
		diff.Text = ""
	}
	req := ReviewRequest{
		Plan: plan, Files: diff.Files, Diff: diff.Text, DiffStat: diff.Stat,
		TestsExitCode: it.TestsExitCode, TestsTimedOut: it.TestsTimedOut, TestsTail: tail,
	}
	for _, f := range diff.Files {
		if isTestFile(f) {
			req.TestFiles = append(req.TestFiles, f)
		}
	}
	return req, nil
}

// askReview ponawia review raz, gdy wynik jest nieczytelny. Inne błędy, na
// przykład wyczerpany limit, kończą krok od razu.
func (s *session) askReview(ctx context.Context, req ReviewRequest) (Review, error) {
	for range 2 {
		var rev Review
		readable := false
		err := s.claude(ctx, s.Timeouts.Review, func(ctx context.Context, call Call) error {
			req.Call = call
			var err error
			rev, err = s.Claude.Review(ctx, req)
			if errors.Is(err, ErrNoOutput) {
				return nil
			}
			readable = err == nil && valid(rev)
			return err
		})
		if err != nil || readable {
			return rev, err
		}
	}
	return Review{}, stop(state.ReviewUnreadable, "Claude dwa razy nie zwrócił poprawnego wyniku review")
}

func valid(r Review) bool {
	if r.Verdict != state.Pass && r.Verdict != state.Fail {
		return false
	}
	for _, f := range r.Findings {
		if f.Severity != Blocking && f.Severity != Minor {
			return false
		}
	}
	return true
}

func judge(it state.Iteration, r Review) state.Verdict {
	if !it.TestsPassed() || r.Verdict != state.Pass {
		return state.Fail
	}
	for _, f := range r.Findings {
		if f.Severity == Blocking {
			return state.Fail
		}
	}
	return state.Pass
}

// formatReview tworzy review.md dla człowieka i dla kroku fix. Ostatnia linia
// to werdykt całej iteracji, więc przy nieudanych testach jest nim FAIL.
func formatReview(it state.Iteration, r Review, verdict state.Verdict) string {
	var b strings.Builder
	b.WriteString("# Review\n\n")
	switch {
	case it.TestsTimedOut:
		b.WriteString("Testy: przekroczony limit czasu\n\n")
	case it.TestsExitCode != 0:
		fmt.Fprintf(&b, "Testy: nieudane (kod %d)\n\n", it.TestsExitCode)
	default:
		b.WriteString("Testy: przeszły\n\n")
	}
	if r.Summary != "" {
		b.WriteString(r.Summary + "\n\n")
	}
	for _, f := range r.Findings {
		where := f.File
		if f.Line != nil {
			where = fmt.Sprintf("%s:%d", f.File, *f.Line)
		}
		fmt.Fprintf(&b, "- [%s] %s: %s\n", f.Severity, where, f.Message)
	}
	if len(r.Findings) > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "VERDICT: %s\n", verdict)
	return b.String()
}

func (s *session) fix(ctx context.Context) error {
	if err := s.ready(ctx, true); err != nil {
		return err
	}
	var req FixRequest
	var err error
	if req.Plan, err = s.task.Read(state.PlanFile); err != nil {
		return err
	}
	if req.Review, err = s.task.Read(state.ReviewFile); err != nil {
		return err
	}
	if req.TestsTail, err = s.task.Tail(state.TestsLog, tailLines, tailBytes); err != nil {
		return err
	}
	if s.st.HumanNotes {
		if req.HumanNotes, err = s.task.Read(state.HumanReviewFile); err != nil {
			return err
		}
	}
	err = s.agentWork(ctx, "fix", s.Timeouts.Fix, func(ctx context.Context, call Call) error {
		req.Call = call
		return s.Claude.Fix(ctx, req)
	})
	if err != nil {
		return err
	}
	return s.update(func(st *state.State) { st.Step = state.StepTests })
}

// isTestFile zgaduje po nazwie, czy plik jest testem.
func isTestFile(file string) bool {
	dir, name := path.Split(file)
	for _, part := range strings.Split(strings.ToLower(dir), "/") {
		switch part {
		case "test", "tests", "__tests__", "spec", "specs", "testdata":
			return true
		}
	}
	stem := strings.TrimSuffix(name, path.Ext(name))
	lower := strings.ToLower(stem)
	return strings.HasPrefix(lower, "test_") ||
		strings.HasSuffix(lower, "_test") || strings.HasSuffix(lower, "_spec") ||
		strings.HasSuffix(lower, ".test") || strings.HasSuffix(lower, ".spec") ||
		strings.HasSuffix(stem, "Test") || strings.HasSuffix(stem, "Tests") || strings.HasSuffix(stem, "Spec")
}

func marshal(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	return append(data, '\n'), err
}
