package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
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
	if err := s.prepareAgentRepos(ctx); err != nil {
		return err
	}
	task, err := s.task.Read(state.TaskFile)
	if err != nil {
		return err
	}
	before, err := s.trees(ctx)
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
	after, err := s.trees(ctx)
	if err != nil {
		return err
	}
	if !slices.Equal(after, before) {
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
	now, err := s.trees(ctx)
	if err != nil {
		return err
	}
	changed := false
	err = s.each(func(i int, r state.Repo, git Repo) error {
		base, err := git.CommitTree(ctx, r.BaseCommit)
		changed = changed || base != now[i]
		return err
	})
	if err != nil {
		return err
	}
	if !changed {
		return stop(state.NoChanges, "implementacja nie zmieniła kodu")
	}
	return s.update(func(st *state.State) {
		st.Phase, st.Step = state.AutoReview, state.StepTests
		st.LoopCount = 0
	})
}

// trees liczy odcisk kodu w każdym repozytorium.
func (s *session) trees(ctx context.Context) ([]string, error) {
	out := make([]string, len(s.st.Repos))
	err := s.each(func(i int, _ state.Repo, git Repo) (err error) {
		out[i], err = git.WorkTree(ctx)
		return err
	})
	return out, err
}

func (s *session) sameTrees(ctx context.Context, it state.Iteration) (bool, error) {
	now, err := s.trees(ctx)
	return slices.EqualFunc(now, it.Repos, func(tree string, r state.RepoResult) bool { return tree == r.Tree }), err
}

// tests uruchamia testy wszystkich repozytoriów, także tych bez zmian i także
// po nieudanych wcześniejszych, bo zmiana w jednym może zepsuć drugie.
func (s *session) tests(ctx context.Context) error {
	if err := s.ready(ctx, false); err != nil {
		return err
	}
	trees, err := s.trees(ctx)
	if err != nil {
		return err
	}
	dirs, err := s.Container.Dirs()
	if err != nil {
		return stop(state.ContainerError, "%v", err)
	}
	file, err := s.task.OpenLog(state.TestsLog)
	if err != nil {
		return err
	}
	defer file.Close()
	log := s.tee(file)
	fmt.Fprintf(log, "\n=== runda %d, iteracja %d/%d, %s ===\n",
		s.st.Round, s.st.LoopCount+1, s.st.MaxLoops, time.Now().Format(time.RFC3339))

	it := state.Iteration{}
	var tails strings.Builder
	for i, r := range s.st.Repos {
		from, err := file.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		if len(s.st.Repos) > 1 {
			fmt.Fprintf(log, "\n=== %s ===\n", r.Name)
		}
		res, err := s.testRepo(ctx, i, dirs[i], log)
		if err != nil {
			return s.named(i, err)
		}
		res.Tree = trees[i]
		it.Repos = append(it.Repos, res)
		tail, err := s.task.TailFrom(state.TestsLog, from, tailLines, tailBytes)
		if err != nil {
			return err
		}
		tails.WriteString(tail)
	}
	if err := s.task.Write(state.TestsTail, []byte(tails.String())); err != nil {
		return err
	}
	// Druga kontrola jest po review. Ta pierwsza oszczędza limit Claude'a.
	if err := s.unchanged(ctx, it); err != nil {
		return err
	}
	return s.update(func(st *state.State) {
		st.Iteration = &it
		st.Step = state.StepReview
	})
}

func (s *session) testRepo(ctx context.Context, i int, dir string, log io.Writer) (res state.RepoResult, err error) {
	cmd := s.cfg[i].TestCmd
	err = s.exec(ctx, s.Timeouts.Tests, func(ctx context.Context, runID string) error {
		var err error
		res.TestsExitCode, err = s.Container.RunTests(ctx, runID, dir, cmd, log)
		if err == nil && res.TestsExitCode != 0 {
			// Kod testów ubitych sygnałem to nie ich wynik.
			return ctx.Err()
		}
		return err
	})
	switch {
	case errors.Is(err, errTimeout):
		res.TestsTimedOut = true
		fmt.Fprintf(log, "\n=== przekroczony limit czasu %s ===\n", time.Duration(s.Timeouts.Tests))
	case err != nil:
		var h *halt
		if errors.As(err, &h) || errors.Is(err, context.Canceled) {
			return res, err
		}
		return res, stop(state.ContainerError, "nie udało się uruchomić testów: %v", err)
	case res.TestsExitCode == 126 || res.TestsExitCode == 127:
		return res, stop(state.TestCmdError, "nie da się uruchomić test_cmd %q (kod %d)", cmd, res.TestsExitCode)
	}
	return res, nil
}

func (s *session) unchanged(ctx context.Context, it state.Iteration) error {
	same, err := s.sameTrees(ctx, it)
	if err != nil {
		return err
	}
	if !same {
		return stop(state.WorkspaceModified, "kod zmienił się w trakcie iteracji")
	}
	return nil
}

func (s *session) review(ctx context.Context) error {
	if err := s.ready(ctx, true); err != nil {
		return err
	}
	it := *s.st.Iteration
	if err := s.unchanged(ctx, it); err != nil {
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
	if err := s.unchanged(ctx, it); err != nil {
		return err
	}
	verdict := judge(it, rev)
	if err := s.task.Write(state.ReviewFile, []byte(formatReview(req.Tests, rev, verdict))); err != nil {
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
		for i := range st.Repos {
			st.Repos[i].VerifiedTree = it.Repos[i].Tree
		}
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
	tail, err := s.task.Read(state.TestsTail)
	if err != nil {
		return ReviewRequest{}, err
	}
	req := ReviewRequest{Plan: plan, TestsTail: tail}
	for i, res := range it.Repos {
		req.Tests = append(req.Tests, TestResult{Name: s.prefix(i), RepoResult: res})
	}
	err = s.each(func(i int, r state.Repo, git Repo) error {
		diff, err := s.diff(ctx, i, it.Repos[i].Tree)
		if err != nil {
			return err
		}
		req.Diff += diff.Text
		if diff.Stat != "" && s.prefix(i) != "" {
			req.DiffStat += r.Name + ":\n"
		}
		req.DiffStat += diff.Stat
		req.Files = append(req.Files, diff.Files...)
		return nil
	})
	if err != nil {
		return ReviewRequest{}, err
	}
	if len(req.Diff) > maxDiffBytes {
		req.Diff = ""
	}
	for _, f := range req.Files {
		if isTestFile(f) {
			req.TestFiles = append(req.TestFiles, f)
		}
	}
	return req, nil
}

// prefix to nazwa repozytorium przed ścieżkami plików. Przy jednym jest pusta.
func (s *session) prefix(i int) string {
	if len(s.st.Repos) == 1 {
		return ""
	}
	return s.st.Repos[i].Name
}

// diff zwraca zmiany zadania w jednym repozytorium, ze ścieżkami jak w review.
func (s *session) diff(ctx context.Context, i int, to string) (Diff, error) {
	d, err := s.Repos[i].Git.Diff(ctx, s.st.Repos[i].BaseCommit, to, s.prefix(i))
	files := make([]string, len(d.Files))
	for j, f := range d.Files {
		files[j] = path.Join(s.prefix(i), f)
	}
	d.Files = files
	return d, err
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
func formatReview(tests []TestResult, r Review, verdict state.Verdict) string {
	var b strings.Builder
	b.WriteString("# Review\n\n")
	for _, t := range tests {
		fmt.Fprintf(&b, "Testy: %s\n", t)
	}
	b.WriteString("\n")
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
	if req.TestsTail, err = s.task.Read(state.TestsTail); err != nil {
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
