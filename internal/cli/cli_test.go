package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/client"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/state"
)

func TestFromPlanToMerge(t *testing.T) {
	h := newHost(t)
	h.log = "\x1b[31mreading the code\x1b[0m\n"
	h.want(0, "", "plan", "task", "--repo", "project", "--repo", "me/web", "--branch", "feat/x")
	h.contains(&h.stdout, "Task "+slug, "reading the code", "Make the task work", "[PLAN_REVIEW] feat/x", "Next: flow approve")
	if strings.ContainsAny(h.stdout.String(), "\x1b\a") {
		t.Fatalf("control sequences on the screen: %q", &h.stdout)
	}
	if n := h.asked; n.Description != "task" || n.Branch != "feat/x" || !slices.Equal(n.Repos, []string{"project", "me/web"}) {
		t.Fatalf("%+v", n)
	}

	h.want(0, "", "approve")
	h.contains(&h.stdout, "tests: ok", "VERDICT: PASS", "[HUMAN_REVIEW]", "Next: flow review")

	h.diff = engine.Diff{Files: []string{"main.go", "CLAUDE.md"}, Text: "+new \x1b[31mline\n"}
	h.want(0, "", "review")
	h.contains(&h.stdout, "Changed critical files:\n  CLAUDE.md\n", "+new line", "flow rework")

	h.want(0, "", "rework", "improve the names")
	h.wantPhase(state.HumanReview)

	h.want(0, "yes\n", "done")
	h.contains(&h.stdout, "flow merge", "flow push")
	h.wantPhase(state.Done)

	h.main = "c9"
	h.want(0, "yes\n", "merge")
	h.contains(&h.stdout, "feat/x -> main", "Commits: 3", "CLAUDE.md", "send to GitHub: project: feat/x into main?", "nobody has tested", "flow clean")
	if st := h.wantPhase(state.Done); st.Main().MergeCommit != "merged" {
		t.Fatalf("state: %+v", st)
	}
	h.want(0, "", "status")
	h.contains(&h.stdout, "project: merged into main, merged", "Next: flow clean")
	h.want(0, "", "clean")
	if h.wantPhase(state.Idle); !h.removed {
		t.Fatal("the sandbox is still there")
	}
}

func TestPush(t *testing.T) {
	h := reviewed(t)
	h.want(130, "no\n", "push")
	h.env.Interactive = false
	h.want(2, "yes\n", "push")
	if h.pushed != "" {
		t.Fatal("pushed without approval")
	}
	h.env.Interactive = true
	h.want(0, "yes\n", "push")
	h.contains(&h.stdout, "Send branch feat/x to GitHub: project?", "https://github.com/me/project/compare/main...feat/x")
	if h.pushed != h.head+" feat/x" {
		t.Fatal(h.pushed)
	}
	h.want(0, "", "status")
	h.contains(&h.stdout, "project: branch sent to GitHub")
}

func TestLocked(t *testing.T) {
	h := reviewed(t)
	lock, err := h.store().Lock(slug)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	h.want(3, "", "verify")
	h.want(0, "", "status", "--json")
	var got api.Task
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Running || got.Allowed == nil || len(got.Allowed) != 0 {
		t.Fatalf("status: %s", &h.stdout)
	}
}

func TestStatusAll(t *testing.T) {
	h := newHost(t)
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "There are no tasks")
	h.want(0, "", "plan", "task")
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "[PLAN_REVIEW] "+slug, "Repositories: project", "Next: flow approve")
	h.want(2, "", "status", "--all", "--task", slug)
	st := state.State{Phase: state.Idle, PortBase: 20000}
	if got := progress(st, true); !strings.HasPrefix(got, "Preparing the sandbox") {
		t.Fatal(got)
	}
}

func TestRefusesBeforeAsking(t *testing.T) {
	h := newHost(t)
	h.want(0, "", "plan", "task")
	for _, cmd := range []string{"done", "merge", "push"} {
		h.want(2, "yes\n", cmd)
		if h.stdout.Len() != 0 {
			t.Fatalf("flow %s asked: %s", cmd, &h.stdout)
		}
	}
}

func TestMergeConflict(t *testing.T) {
	h := reviewed(t)
	h.want(0, "yes\n", "done")
	h.conflict = true
	h.want(1, "yes\n", "merge")
	if st := h.wantPhase(state.Done); st.Main().MergeCommit != "" {
		t.Fatal("a conflict was recorded as a merge")
	}
}

func reviewed(t *testing.T) *world {
	t.Helper()
	h := newHost(t)
	h.want(0, "", "plan", "task")
	h.want(0, "", "approve")
	return h
}

func TestConfirmationNeedsHuman(t *testing.T) {
	h := reviewed(t)
	for _, answer := range []string{"", "\n", "no\n", "t\n"} {
		h.want(130, answer, "done")
		h.wantPhase(state.HumanReview)
		h.want(130, answer, "reset", "--force")
		h.wantPhase(state.HumanReview)
	}
	h.env.Interactive = false
	h.want(2, "yes\n", "done")
	h.want(2, "yes\n", "done", "--force")
	h.want(2, "yes\n", "reset", "--force")
	h.wantPhase(state.HumanReview)

	h.env.Interactive = true
	h.want(0, "yes\n", "done")
	h.want(130, "no\n", "merge")
	h.env.Interactive = false
	h.want(2, "yes\n", "merge")
	if h.main != "c0" {
		t.Fatal("merge without approval")
	}
	h.want(0, "", "reset")
	h.wantPhase(state.Idle)
}

func TestDoneForce(t *testing.T) {
	h := reviewed(t)
	h.tree = " changed"
	h.want(2, "yes\n", "done")
	h.contains(&h.stderr, "flow verify")
	h.want(0, "yes\n", "done", "--force")
	h.wantPhase(state.Done)
}

func TestUsageErrors(t *testing.T) {
	h := newHost(t)
	for _, args := range [][]string{
		{"unknown"}, {"plan"}, {"plan", ""}, {"plan", "a", "b"}, {"status", "x"}, {"status", "--xml"},
		{"rework", "a", "b"}, {"approve"}, {"rework", "x"}, {"show-plan"}, {"help", "unknown"},
		{"plan", "x", "--task", "y"}, {"repo", "x"}, {"repo", "add"}, {"files", "list"}, {"shell", "--port", "x"}, {"up"}, {"trust"},
	} {
		h.want(2, "", args...)
		if !strings.HasPrefix(h.stderr.String(), "flow: ") {
			t.Errorf("%v: %s", args, &h.stderr)
		}
	}
	reviewed(t).want(2, "", "rework")
}

func TestHelp(t *testing.T) {
	h := newHost(t)
	for _, args := range [][]string{{}, {"--help"}, {"help"}} {
		h.want(0, "", args...)
		h.contains(&h.stdout, "Commands:", "approve", "reset-loops")
	}
	h.want(0, "", "done", "--help")
	h.contains(&h.stdout, "flow done [--force]", "--force")
}

func TestStatusJSON(t *testing.T) {
	h := reviewed(t)
	h.want(0, "", "status", "--json")
	var got api.Task
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Running || got.State.Phase != state.HumanReview || got.State.Branch != "feat/x" ||
		!slices.Equal(got.Allowed, got.State.Allowed()) {
		t.Fatalf("status: %s", &h.stdout)
	}
}

func TestEscapeControls(t *testing.T) {
	in := "{\n\"a\": \"é\u009b31m\u202e\"\n}"
	out := escapeControls([]byte(in))
	if bytes.ContainsAny(out, "\u009b\u202e") {
		t.Fatalf("%q", out)
	}
	var a, b any
	if json.Unmarshal([]byte(in), &a) != nil || json.Unmarshal(out, &b) != nil || a.(map[string]any)["a"] != b.(map[string]any)["a"] {
		t.Fatalf("the data changed: %q", out)
	}
}

func TestDescribeBlocked(t *testing.T) {
	retry := time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)
	st := state.State{Branch: "feat/x", Phase: state.Blocked, MaxLoops: 2, Blocked: &state.Block{
		Reason: state.UsageLimit, Message: "plan limit", ResumePhase: state.Implement, RetryAfter: retry,
	}}
	got := describe(st, false)
	for _, want := range []string{"[BLOCKED usage_limit]", "plan limit", retry.Local().Format("2006-01-02 15:04"), "Next: flow resume"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	st.Blocked.Reason, st.Blocked.ResumePhase, st.LoopCount = state.MaxLoops, state.AutoReview, 2
	if next(st) != "flow reset-loops" {
		t.Fatal(next(st))
	}
	st.LoopCount = 0
	if next(st) != "flow resume" {
		t.Fatal(next(st))
	}
	st = state.State{Branch: "feat/x", Phase: state.AutoReview, Step: state.StepTests, LoopCount: 1, MaxLoops: 2}
	if got := describe(st, true); !strings.Contains(got, "[AUTO_REVIEW 2/2]") || !strings.Contains(got, "flow cancel") {
		t.Fatal(got)
	}
	if got := describe(st, false); !strings.Contains(got, "was killed") {
		t.Fatal(got)
	}
}

func TestLoopLimitThenReset(t *testing.T) {
	h := newHost(t)
	h.verdict = state.Fail
	h.want(0, "", "plan", "task")
	h.want(1, "", "approve")
	h.contains(&h.stderr, "max_loops")
	h.contains(&h.stdout, "Next: flow reset-loops")
	h.want(2, "", "resume")
	h.want(0, "", "reset-loops")
	h.contains(&h.stdout, "Next: flow resume")
	h.verdict = state.Pass
	h.want(0, "", "resume")
	h.wantPhase(state.HumanReview)
}

func (h *world) held() (reached chan struct{}) {
	reached = make(chan struct{}, 1)
	h.onPlan = func(ctx context.Context) error {
		reached <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	return reached
}

func TestInterruptEndsOnlyTheView(t *testing.T) {
	for _, s := range []syscall.Signal{syscall.SIGINT, syscall.SIGHUP} {
		t.Run(s.String(), func(t *testing.T) {
			h := newHost(t)
			reached := h.held()
			go func() {
				<-reached
				syscall.Kill(os.Getpid(), s)
			}()
			h.want(130, "", "plan", "task")
			h.contains(&h.stdout, "Task "+slug)
			h.contains(&h.stderr, "the task goes on", "flow cancel --task "+slug)
			h.want(0, "", "status")
			h.contains(&h.stdout, "Work in progress")
			h.want(0, "", "daemon", "status")
			h.contains(&h.stdout, fmt.Sprintf("protocol %d", api.Protocol), "Windows: 0", "create  "+slug)
			h.want(0, "", "cancel")
			for i := 0; h.wantLoaded().Run.Active; i++ {
				if i == 500 {
					t.Fatal("still working")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if st := h.wantPhase(state.Blocked); st.Blocked.Reason != state.Stopped {
				t.Fatalf("%+v", st)
			}
		})
	}
}

func (h *world) wantLoaded() state.State {
	h.t.Helper()
	st, err := h.store().Task(slug).Load()
	if err != nil {
		h.t.Fatal(err)
	}
	return st
}

func TestCancelledWorkShowsTheState(t *testing.T) {
	h := newHost(t)
	reached := h.held()
	canceled := make(chan error, 1)
	go func() {
		<-reached
		canceled <- (&client.Client{Home: h.home}).Call(context.Background(), api.CallCancel, api.Target{Task: slug}, nil)
	}()
	h.want(130, "", "plan", "task")
	if err := <-canceled; err != nil {
		t.Fatal(err)
	}
	h.contains(&h.stdout, "[BLOCKED stopped]", "Next: flow resume")
}

func TestDaemonCommands(t *testing.T) {
	h := newHost(t)
	h.want(0, "", "plan", "task")
	h.want(0, "", "daemon", "status")
	h.contains(&h.stdout, "running since", "Work: none")
	h.want(130, "no\n", "daemon", "stop")
	h.env.Interactive = false
	h.want(2, "yes\n", "daemon", "stop")
	h.env.Interactive = true
	h.want(0, "yes\n", "daemon", "stop")
	h.contains(&h.stdout, "The flow daemon is stopped")
	h.want(0, "", "daemon", "status")
	h.contains(&h.stdout, "is not running")
	h.stop()
	h.want(0, "", "status")
	h.contains(&h.stdout, "PLAN_REVIEW")
}

func TestShowPlan(t *testing.T) {
	h := newHost(t)
	h.want(2, "", "show-plan")
	h.want(0, "", "plan", "task")
	h.want(0, "", "show-plan")
	h.contains(&h.stdout, "Goal\n  Make the task work", "1. Start it", "> main.go:1-1: Here", "*   1  package main", "it runs (step 1)", "No requirement changes")
	h.want(0, "", "show-plan", "--json")
	if strings.ContainsRune(h.stdout.String(), 0x1b) || !json.Valid(h.stdout.Bytes()) {
		t.Fatalf("%q", &h.stdout)
	}
	h.want(0, "", "approve")
	h.want(0, "", "show-plan")
	h.contains(&h.stdout, "Tasks done: 1/1")

	task := h.store().Task(slug)
	if err := task.Remove(state.PlanFile); err != nil {
		t.Fatal(err)
	}
	if err := task.Write(state.LegacyPlanFile, []byte("# Old plan\n")); err != nil {
		t.Fatal(err)
	}
	h.want(0, "", "show-plan")
	h.contains(&h.stdout, "# Old plan")
	h.want(2, "", "show-plan", "--json")
}

func TestTUINeedsTerminal(t *testing.T) {
	h := newHost(t)
	h.env.Interactive = false
	for _, args := range [][]string{{"tui"}, {"shell"}, {"login"}, {"login", "github"}, {"repo", "remove", "x"}} {
		h.want(2, "", args...)
		h.contains(&h.stderr, "interactive terminal")
	}
}
