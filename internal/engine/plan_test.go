package engine

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/state"
)

func (w *gitWorld) file(name string) string { return w.spec[w.trees[w.head[branch]]][name] }

func (w *gitWorld) edit(tree string, change func(files map[string]string)) {
	w.agentCommits(tree)
	change(w.spec[tree])
}

func TestPlanTravelsThroughTheRepository(t *testing.T) {
	w, e := newWorld(t)
	w.lazy, w.message = true, "Which port should it use?"
	w.planned(e)
	if w.guided != 1 || w.plans[0].Guides[0].Guides[0].Instruction != "Write "+w.state(e).Change {
		t.Fatalf("the plan did not get the OpenSpec instructions: %+v", w.plans[0].Guides)
	}
	st := w.wantBlocked(e, approve(t.Context(), e), state.AgentPaused)
	if !strings.Contains(st.Blocked.Message, "Which port should it use?") || st.LoopCount != 0 || st.Blocked.ResumePhase != state.Implement {
		t.Fatalf("%+v", st.Blocked)
	}
	dir := openspec.ChangeDir(st.Change)
	first := w.spec[w.trees["c1"]]
	if names := slices.Sorted(maps.Keys(first)); !slices.Equal(names, []string{dir + "/.openspec.yaml", dir + "/proposal.md", dir + "/tasks.md"}) || w.trees["c1"] != "start+plan" {
		t.Fatalf("the first commit holds %q", names)
	}
	w.lazy = false
	must(t, e.Resume(t.Context(), "8080"))
	if got := w.impls[1]; got.Hint != "8080\n" || got.Plan.Change != st.Change || !slices.Equal(got.Plan.Repos, []string{"project"}) {
		t.Fatalf("%+v", got)
	}
	st = w.wantPhase(e, state.HumanReview)
	name := openspec.ArchiveDir + "/" + st.Main().ChangeArchived + "/" + openspec.TasksFile
	if text := w.file(name); !strings.Contains(text, "- [x] 1.1") || w.file(dir+"/proposal.md") != "" {
		t.Fatalf("%q", text)
	}
	if got := w.read(e, state.ProgressFile); got != "1/1\n" {
		t.Fatal(got)
	}
	w.wantCalls("plan", "implement", "implement", "tests", "review")

	w.calls = nil
	must(t, e.Rework(t.Context(), "rename it", nil))
	w.wantCalls("fix", "tests", "review")
	if !w.fixes[0].Plan.Archived || !w.reviews[1].Plan.Archived || !strings.Contains(w.fixes[0].Plan.Files, "archive/") {
		t.Fatalf("%+v", w.fixes[0].Plan)
	}
	if st = w.wantPhase(e, state.HumanReview); st.Main().VerifiedTree != "fix-1" {
		t.Fatal(st.Main().VerifiedTree)
	}
	must(t, accept(t.Context(), e, false))
}

func TestPlanIsCorrectedOnce(t *testing.T) {
	w, e := newWorld(t)
	w.problems = [][]string{{"openspec archive: not found"}}
	w.planned(e)
	w.wantCalls("plan", "plan")
	if got := w.plans[1]; got.Rejected != w.answer() || !slices.Equal(got.Problems, []string{"openspec archive: not found"}) {
		t.Fatalf("%+v", got)
	}

	w, e = newWorld(t)
	w.problems = [][]string{{"first"}, {"second"}}
	err := e.Plan(t.Context(), "task")
	if st := w.wantBlocked(e, err, state.PlanInvalid); !strings.Contains(st.Blocked.Message, "second") || w.read(e, state.TaskFile) != "task" {
		t.Fatal(st.Blocked)
	}
	if len(w.agent) != 0 || w.head[branch] != "c0" {
		t.Fatal("a rejected plan left a commit")
	}
	must(t, e.Resume(t.Context(), "use another name"))
	if w.plans[2].Hint != "use another name\n" || w.plans[2].Rejected != "" {
		t.Fatalf("%+v", w.plans[2])
	}

	w, e = newWorld(t)
	w.onPlan = func(context.Context) (string, error) { return w.answer("func main() {}", "func made_up() {}"), nil }
	w.planned(e)
	w.wantCalls("plan", "plan")
	if p, _, _, err := e.Store.Task(slug).Plan(); err != nil || p.Steps[0].Evidence[0].Confirmed || !strings.Contains(w.plans[1].Problems[0], "made_up") {
		t.Fatal(p, err)
	}
	w, e = newWorld(t)
	asked := 0
	w.onPlan = func(context.Context) (string, error) {
		if asked++; asked == 1 {
			return w.answer(`"step":1`, `"step":null`), nil
		}
		return "", &ClaudeFailure{Reason: state.ClaudeError, Message: "x"}
	}
	w.planned(e)
}

func TestMissingFileIsCorrectedOnce(t *testing.T) {
	w, e := newWorld(t)
	w.onPlan = func(context.Context) (string, error) {
		return w.answer(`"files":["main.go"]`, `"files":["gone.go"]`), nil
	}
	w.planned(e)
	w.wantCalls("plan", "plan")
	if p, _, _, err := e.Store.Task(slug).Plan(); err != nil || !slices.Equal(p.Steps[0].MissingFiles, []string{"gone.go"}) || !strings.Contains(w.plans[1].Problems[0], "gone.go") {
		t.Fatal(p, err)
	}
}

func TestStepChangesAFileOfAnotherStep(t *testing.T) {
	w, e := newWorld(t)
	w.onPlan = func(context.Context) (string, error) {
		return w.answer(`"files":["main.go"],"new_files":[]`, `"files":["main.go","new.go"],"new_files":["new.go"]`), nil
	}
	w.planned(e)
	w.wantCalls("plan")
	if p, _, _, err := e.Store.Task(slug).Plan(); err != nil || len(p.Steps[0].MissingFiles) != 0 {
		t.Fatal(p, err)
	}
}

func TestReplanOfAPlanBeforeTracks(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	task := e.Store.Task(slug)
	text, err := task.Read(state.PlanFile)
	must(t, err)
	var saved map[string]any
	must(t, json.Unmarshal([]byte(text), &saved))
	step := saved["steps"].([]any)[0].(map[string]any)
	for _, name := range []string{"track", "files", "missing_files", "needs"} {
		if _, known := step[name]; !known {
			t.Fatal("the plan has no", name)
		}
		delete(step, name)
	}
	data, err := json.Marshal(saved)
	must(t, err)
	must(t, task.Write(state.PlanFile, data))
	must(t, e.Replan(t.Context(), "shorter", nil, 0))
	w.wantPhase(e, state.PlanReview)
	if p, _, _, err := task.Plan(); err != nil || p.Revision != 2 || p.Steps[0].Track != "work" {
		t.Fatal(p, err)
	}
	if last := w.plans[len(w.plans)-1].Previous; !strings.Contains(last, `"track": ""`) || !strings.Contains(last, `"files": []`) {
		t.Fatal(last)
	}
}

func TestApprovedPlanIsProtected(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	dir := openspec.ChangeDir(w.state(e).Change)
	w.onImplement = func(context.Context) error {
		w.edit("impl", func(files map[string]string) {
			files[dir+"/proposal.md"] = "hacked"
			files[dir+"/extra.md"] = "mine"
			files[dir+"/tasks.md"] = "- [x] 1.1 Change project - verify: it runs.\n- [x] 1.2 More\n"
		})
		return nil
	}
	w.onReview = func(context.Context) (Review, error) {
		if got := w.file(dir + "/proposal.md"); !strings.Contains(got, "Make it work.") || w.file(dir+"/extra.md") != "" {
			t.Errorf("the plan was not restored: %q", got)
		}
		if got := w.file(dir + "/tasks.md"); !strings.HasPrefix(got, "# Tasks") || !strings.Contains(got, "- [x] 1.1") || strings.Contains(got, "1.2") {
			t.Errorf("tasks: %q", got)
		}
		return Review{Verdict: state.Pass}, nil
	}
	must(t, approve(t.Context(), e))

	w, e = newWorld(t)
	w.planned(e)
	w.verdicts = []state.Verdict{state.Fail, state.Pass}
	w.onFix = func(context.Context) error {
		w.edit("fixed", func(files map[string]string) {
			files[dir+"/tasks.md"] = strings.ReplaceAll(files[dir+"/tasks.md"], "[x]", "[ ]")
		})
		return nil
	}
	w.wantBlocked(e, approve(t.Context(), e), state.MaxLoops)
	if got := w.read(e, state.ReviewFile); !strings.Contains(got, "not marked as done: 1.1") || !strings.HasSuffix(got, "VERDICT: FAIL\n") {
		t.Fatal(got)
	}
	must(t, os.WriteFile(e.Store.Task(slug).Path(state.PlanFile), []byte(`{}`), 0o600))
	if err := e.Rework(t.Context(), "x", nil); ExitCode(err) != 1 {
		t.Fatal("a changed plan was accepted:", err)
	}
}

func TestArchivingFails(t *testing.T) {
	w, e := newWorld(t)
	w.refused = "the requirement is gone"
	w.planned(e)
	st := w.wantBlocked(e, approve(t.Context(), e), state.OpenSpecFailed)
	if !strings.Contains(st.Blocked.Message, "the requirement is gone") || st.LoopCount != 1 {
		t.Fatalf("%+v", st)
	}
	w.refused, w.calls = "", nil
	must(t, e.Resume(t.Context(), ""))
	w.wantCalls()
	w.wantPhase(e, state.HumanReview)

	for _, name := range []string{"src/main.go", "openspec/config.yaml", openspec.ArchiveDir + "/2026-01-01-other/tasks.md"} {
		w, e := newWorld(t)
		w.skewed = name
		w.planned(e)
		w.wantBlocked(e, approve(t.Context(), e), state.OpenSpecFailed)
	}
}

func TestUnsupportedOpenSpecProjects(t *testing.T) {
	for _, name := range []string{openspec.Config, openspec.OldConfig} {
		w, e := newWorld(t)
		w.spec["start"][name] = "store: team\n"
		wantCode(t, e.Plan(t.Context(), "task"), 2)
		w.wantCalls()
		if _, err := os.Stat(e.Store.Task(slug).Dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("something was left behind", err)
		}
	}
	w, e := newWorld(t)
	w.spec["start"][openspec.Config] = "lifecycle:\n  triggers:\n    - on: change.archive.before\n"
	w.planned(e)
	if got := w.read(e, state.AgentLog); !strings.Contains(got, "Note: project: flow does not run") {
		t.Fatal(got)
	}
}

func TestProgressDuringWork(t *testing.T) {
	was := progressEvery
	progressEvery = time.Millisecond
	defer func() { progressEvery = was }()
	w, e := newWorld(t)
	w.planned(e)
	w.onImplement = func(context.Context) error {
		for i := 0; ; i++ {
			if got, _ := e.Store.Task(slug).Read(state.ProgressFile); got == "0/1\n" {
				break
			} else if i > 5000 {
				t.Errorf("no progress: %q", got)
				break
			}
			time.Sleep(time.Millisecond)
		}
		return nil
	}
	w.wantBlocked(e, approve(t.Context(), e), state.AgentPaused)
}

func TestTaskOfAnOlderFlow(t *testing.T) {
	for _, phase := range []state.Phase{state.PlanReview, state.Implement, state.HumanReview} {
		w, e := newWorld(t)
		w.planned(e)
		file := e.Store.Task(slug).Path(state.StateFile)
		data, err := os.ReadFile(file)
		must(t, err)
		var fields map[string]any
		must(t, json.Unmarshal(data, &fields))
		for _, name := range []string{"plan_revision", "plan_sha256", "change"} {
			delete(fields, name)
		}
		fields["schema_version"], fields["phase"] = 4, phase
		if data, err = json.Marshal(fields); err != nil {
			t.Fatal(err)
		}
		must(t, os.WriteFile(file, data, 0o600))
		for name, run := range map[string]func() error{
			"approve": func() error { return approve(t.Context(), e) }, "replan": func() error { return e.Replan(t.Context(), "x", nil, 0) },
			"resume": func() error { return e.Resume(t.Context(), "x") }, "rework": func() error { return e.Rework(t.Context(), "x", nil) },
			"verify": func() error { return e.Verify(t.Context()) }, "done": func() error { return accept(t.Context(), e, true) },
		} {
			err := run()
			if after, _ := os.ReadFile(file); ExitCode(err) != 2 || !strings.Contains(err.Error(), "older flow") || string(after) != string(data) {
				t.Fatalf("%s in %s: %v\n%s", name, phase, err, after)
			}
		}
		must(t, e.Reset(t.Context(), false))
		must(t, e.Clean(t.Context()))
	}
}

func TestPlanView(t *testing.T) {
	w, panel, e := twoRepos(t)
	w.planned(e)
	panel.commit("main", "someone else")
	v, found, err := e.PlanView(t.Context())
	must(t, err)
	if text := v.Text(); !found || strings.Count(text, "(changed on main)") != 1 || !strings.Contains(text, "  panel:\n  2. Change panel.") || !strings.Contains(text, "No requirement changes") {
		t.Fatal(text)
	}
}
