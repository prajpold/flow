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

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/state"
)

const (
	maxDiffBytes = 200 << 10
	tailLines    = 200
	tailBytes    = 64 << 10
)

func (s *session) implement(ctx context.Context) error {
	if err := s.ready(ctx, true); err != nil {
		return err
	}
	p, err := s.commitPlan(ctx)
	if err != nil {
		return err
	}
	text, err := s.planText(ctx, p)
	if err != nil {
		return err
	}
	hint, err := s.task.Read(state.HintFile)
	if err != nil {
		return err
	}
	message := ""
	err = s.agentWork(ctx, "implement", s.Timeouts.Implement, func(ctx context.Context, call Call) (err error) {
		message, err = s.Claude.Implement(ctx, ImplementRequest{Call: call, Plan: text, Hint: hint})
		return err
	})
	if err != nil {
		return err
	}
	if err := s.finishedTasks(ctx, message); err != nil {
		return err
	}
	changed := false
	err = s.each(func(_ int, r state.Repo, git Repo) error {
		files, err := git.Changed(ctx, r.BaseCommit, r.ImportedCommit)
		changed = changed || slices.ContainsFunc(files, func(f string) bool { return !inOpenSpec(f) })
		return err
	})
	if err != nil {
		return err
	}
	if !changed {
		return stop(state.NoChanges, "the implementation did not change any code")
	}
	err = s.update(func(st *state.State) {
		st.Phase, st.Step = state.AutoReview, state.StepTests
		st.LoopCount = 0
	})
	if err != nil {
		return err
	}
	return s.task.Archive(time.Now(), state.HintFile)
}

type modified struct{ message string }

func (m *modified) Error() string { return m.message }

func (s *session) trees(ctx context.Context) ([]string, error) {
	out := make([]string, len(s.st.Repos))
	err := s.each(func(i int, r state.Repo, git Repo) error {
		w, err := s.work(ctx, i, r)
		if err != nil {
			return err
		}
		if len(w.Changes) > 0 {
			return &modified{"uncommitted changes in the sandbox: " + listed(w.Changes)}
		}
		if err := s.foreign(w, r); err != nil {
			return err
		}
		out[i], err = git.CommitTree(ctx, w.Head)
		return err
	})
	return out, err
}

func (s *session) work(ctx context.Context, i int, r state.Repo) (w Work, err error) {
	agent, err := s.agent(ctx, i)
	if err != nil {
		return w, err
	}
	w, err = agent.State(ctx, r.ImportedCommit)
	return w, envErr(ctx, err)
}

func (s *session) foreign(w Work, r state.Repo) error {
	switch {
	case w.Head == "":
		return &modified{"branch " + s.st.Branch + " is gone from the sandbox"}
	case w.Head != r.ImportedCommit && len(w.Commits) == 0:
		return &modified{"branch " + s.st.Branch + " was moved back in the sandbox"}
	case w.Head != r.ImportedCommit:
		return &modified{"commits in the sandbox that flow did not import: " + listed(w.Commits)}
	case !w.OnBranch:
		return &modified{"the project in the sandbox is not on branch " + s.st.Branch}
	}
	return nil
}

func (s *session) sameBranch(ctx context.Context) error {
	err := s.each(func(i int, r state.Repo, _ Repo) error {
		if r.ImportPending {
			return nil
		}
		w, err := s.work(ctx, i, r)
		if err != nil {
			return err
		}
		return s.foreign(w, r)
	})
	var m *modified
	if errors.As(err, &m) {
		return stop(state.WorkspaceModified, "%v; look at them with flow shell, flow resume accepts new commits", err)
	}
	return err
}

func listed(files []string) string {
	const most = 10
	if len(files) > most {
		return fmt.Sprintf("%s and %d more", strings.Join(files[:most], ", "), len(files)-most)
	}
	return strings.Join(files, ", ")
}

func (s *session) unchanged(ctx context.Context, it *state.Iteration) error {
	trees, err := s.trees(ctx)
	var m *modified
	if errors.As(err, &m) {
		text := err.Error() + "; look at them with flow shell"
		if s.st.Phase == state.AutoReview {
			text += ", files made by the tests belong in .gitignore, and flow verify keeps the changes"
		}
		return stop(state.WorkspaceModified, "%s", text)
	}
	if err != nil {
		return err
	}
	if it != nil && !matches(trees, *it) {
		return stop(state.WorkspaceModified, "the code changed during the iteration")
	}
	return nil
}

func matches(trees []string, it state.Iteration) bool {
	return slices.EqualFunc(trees, it.Repos, func(tree string, r state.RepoResult) bool { return tree == r.Tree })
}

func (s *session) tests(ctx context.Context) error {
	if err := s.ready(ctx, false); err != nil {
		return err
	}
	if err := s.unchanged(ctx, nil); err != nil {
		return err
	}
	file, err := s.task.OpenLog(state.TestsLog)
	if err != nil {
		return err
	}
	defer file.Close()
	log := s.tee(file)
	fmt.Fprintf(log, "\n=== round %d, iteration %d/%d, %s ===\n",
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
		res, err := s.testRepo(ctx, i, log)
		if err != nil {
			return s.named(i, err)
		}
		if res.Tree, err = s.Repos[i].Git.CommitTree(ctx, r.ImportedCommit); err != nil {
			return s.named(i, err)
		}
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
	if err := s.unchanged(ctx, &it); err != nil {
		return err
	}
	return s.update(func(st *state.State) {
		st.Iteration = &it
		st.Step = state.StepReview
	})
}

func (s *session) testRepo(ctx context.Context, i int, log io.Writer) (res state.RepoResult, err error) {
	cmd := s.cfg[i].TestCmd
	err = s.exec(ctx, s.Timeouts.Tests, func(ctx context.Context, runID string) error {
		var err error
		res.TestsExitCode, err = s.Sandbox.RunTests(ctx, runID, i, cmd, log)
		if err == nil && res.TestsExitCode != 0 {
			return ctx.Err()
		}
		return err
	})
	switch {
	case errors.Is(err, errTimeout):
		res.TestsTimedOut = true
		fmt.Fprintf(log, "\n=== time limit of %s exceeded ===\n", time.Duration(s.Timeouts.Tests))
	case err != nil:
		var h *halt
		if errors.As(err, &h) || errors.Is(err, context.Canceled) {
			return res, err
		}
		return res, stop(state.EnvError, "could not run the tests: %v", err)
	case res.TestsExitCode == 126 || res.TestsExitCode == 127:
		return res, stop(state.TestCmdError, "cannot run test_cmd %q (code %d); if a tool is missing, add it to tools in .flow/config.json on branch %s, then run flow reset and a new flow plan",
			cmd, res.TestsExitCode, s.st.Repos[i].BaseBranch)
	}
	return res, nil
}

func (s *session) review(ctx context.Context) error {
	if err := s.ready(ctx, true); err != nil {
		return err
	}
	it := *s.st.Iteration
	if err := s.unchanged(ctx, &it); err != nil {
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
	if err := s.unchanged(ctx, &it); err != nil {
		return err
	}
	unmarked, err := s.unmarked(ctx)
	if err != nil {
		return err
	}
	rev.Findings = append(rev.Findings, unmarked...)
	verdict := judge(it, rev)
	remarks, err := s.remarks(ctx, it, rev.Findings)
	if err != nil {
		return err
	}
	if err := s.task.SaveRemarks(remarks); err != nil {
		return err
	}
	if err := s.task.Write(state.ReviewFile, []byte(formatReview(req.Tests, rev, verdict))); err != nil {
		return err
	}

	count := s.st.LoopCount + 1
	if verdict == state.Fail && count >= s.st.MaxLoops {
		b := &state.Block{
			Reason: state.MaxLoops, Message: "max review/fix loops reached", ResumePhase: state.AutoReview,
		}
		return s.update(func(st *state.State) {
			st.LoopCount, st.LastVerdict, st.LastTests, st.LastReview = count, verdict, testsVerdict(it), reviewVerdict(rev)
			st.Phase, st.Step, st.Iteration, st.Blocked = state.Blocked, state.StepFix, nil, b
		})
	}
	return s.update(func(st *state.State) {
		st.LoopCount, st.LastVerdict, st.LastTests, st.LastReview = count, verdict, testsVerdict(it), reviewVerdict(rev)
		if verdict == state.Fail {
			st.Step, st.Iteration = state.StepFix, nil
			return
		}
		st.Step = state.StepArchive
	})
}

func (s *session) reviewRequest(ctx context.Context, it state.Iteration) (ReviewRequest, error) {
	p, err := s.approvedPlan()
	if err != nil {
		return ReviewRequest{}, err
	}
	plan, err := s.planText(ctx, p)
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

func (s *session) prefix(i int) string {
	if len(s.st.Repos) == 1 {
		return ""
	}
	return s.st.Repos[i].Name
}

func (s *session) diff(ctx context.Context, i int, to string) (Diff, error) {
	d, err := s.Repos[i].Git.Diff(ctx, s.st.Repos[i].BaseCommit, to, s.prefix(i))
	files := make([]string, len(d.Files))
	for j, f := range d.Files {
		files[j] = path.Join(s.prefix(i), f)
	}
	d.Files = files
	return d, err
}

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
	return Review{}, stop(state.ReviewUnreadable, "Claude failed twice to return a valid review result")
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

func testsVerdict(it state.Iteration) state.Verdict {
	if it.TestsPassed() {
		return state.Pass
	}
	return state.Fail
}

func judge(it state.Iteration, r Review) state.Verdict {
	if !it.TestsPassed() {
		return state.Fail
	}
	return reviewVerdict(r)
}

func reviewVerdict(r Review) state.Verdict {
	if r.Verdict != state.Pass {
		return state.Fail
	}
	for _, f := range r.Findings {
		if f.Severity == Blocking {
			return state.Fail
		}
	}
	return state.Pass
}

func formatReview(tests []TestResult, r Review, verdict state.Verdict) string {
	var b strings.Builder
	b.WriteString("# Review\n\n")
	for _, t := range tests {
		fmt.Fprintf(&b, "Tests: %s\n", t)
	}
	b.WriteString("\n")
	if r.Summary != "" {
		b.WriteString(r.Summary + "\n\n")
	}
	for _, f := range r.Findings {
		where := f.File
		if len(tests) > 1 && f.Repo != "" && !strings.HasPrefix(f.File, f.Repo+"/") {
			where = f.Repo + "/" + f.File
		}
		if f.Line != nil {
			where = fmt.Sprintf("%s:%d", where, *f.Line)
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
	p, err := s.approvedPlan()
	if err != nil {
		return err
	}
	if req.Plan, err = s.planText(ctx, p); err != nil {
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
		req.NoteIDs = s.task.SentNotes().IDs()
	}
	var replies []api.Reply
	err = s.agentWork(ctx, "fix", s.Timeouts.Fix, func(ctx context.Context, call Call) error {
		req.Call = call
		replies, err = s.Claude.Fix(ctx, req)
		return err
	})
	if err != nil {
		return err
	}
	if len(req.NoteIDs) > 0 {
		sent := s.task.SentNotes()
		sent.Answer(replies)
		if err := s.task.SaveSentNotes(sent); err != nil {
			s.note("the replies to the comments were not saved: %v", err)
		}
	}
	return s.update(func(st *state.State) { st.Step = state.StepTests })
}

func inOpenSpec(file string) bool { return strings.HasPrefix(file, openspec.Root+"/") }

func isTestFile(file string) bool {
	if strings.Contains("/"+file, "/"+openspec.Root+"/") {
		return false
	}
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
