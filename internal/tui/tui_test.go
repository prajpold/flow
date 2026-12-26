package tui

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/daemon/daemontest"
	"github.com/prajpold/flow/internal/plan"
)

var (
	update  = flag.Bool("update", false, "writes new snapshots")
	preview = flag.String("preview", "", "writes all 120x30 screens to this file")
)

var scenes = []struct {
	name string
	run  func(u *ui)
}{
	{"list", func(*ui) {}},
	{"new", func(u *ui) {
		u.keys("o")
		u.typed("Reset a forgotten password")
		u.keys("tab", "right", "space")
	}},
	{"plan", func(u *ui) {
		u.open("reset")
		u.keys("j", "j", "j", "j", "i")
		u.typed("limit it also per address")
		u.keys("enter")
	}},
	{"plan-code", func(u *ui) {
		u.open("reset")
		u.keys("j", "j", "j", "j", "e")
	}},
	{"plan-end", func(u *ui) {
		u.open("reset")
		u.keys("G")
	}},
	{"plan-drafts", func(u *ui) {
		u.open("reset")
		u.keys("G", "i")
		u.typed("why not?")
		u.keys("enter", "g", "g", "i")
		u.typed("shorter")
		u.keys("enter", "s")
	}},
	{"plan-behavior", func(u *ui) {
		u.b.plans["reset"] = behaviorPlan()
		u.open("reset")
		u.keys("G", "k", "k", "k", "k", "k", "k", "k", "e", "j", "e", "j", "e")
	}},
	{"question", func(u *ui) {
		u.b.change("export", func(it *api.Item) {
			it.State.Blocked = &api.Block{Reason: api.AgentPaused, ResumePhase: api.Implement,
				Message: "the agent left 2 of its tasks not done and says: Which separator should the file use?\n\n- a comma\n- a semicolon, as in the other reports"}
		})
		u.sync()
		u.open("export")
		u.keys("i")
		u.typed("a semicolon")
	}},
	{"plan-note", func(u *ui) {
		u.open("reset")
		u.keys("j", "i")
		u.typed("use the table we already have")
	}},
	{"progress", func(u *ui) {
		u.b.log = "ok   internal/mail\nok   internal/auth\nrunning internal/api"
		u.open("audit")
		u.keys("L")
	}},
	{"queued", func(u *ui) { u.open("limits") }},
	{"code", func(u *ui) {
		u.open("mail")
		u.keys("J", "j", "j", "i")
		u.typed("move this text to a template")
		u.keys("enter")
	}},
	{"merge", func(u *ui) {
		u.open("mail")
		u.keys("a")
	}},
	{"stuck", func(u *ui) { u.open("export") }},
	{"hint", func(u *ui) {
		u.open("export")
		u.keys("i")
		u.typed("start with the tests")
	}},
	{"shortcuts", func(u *ui) { u.keys("?") }},
	{"many", func(u *ui) {
		u.b.over.Items = append(u.b.over.Items, crowd(94)...)
		u.sync()
		u.keys("/")
		u.typed("report")
		u.keys("enter", "d")
	}},
	{"finder", func(u *ui) {
		u.open("reset")
		u.keys("space", "space")
		u.typed("log")
	}},
	{"leader", func(u *ui) {
		u.open("mail")
		u.keys("space")
	}},
	{"delete", func(u *ui) {
		u.m.sel = "audit"
		u.keys("X")
	}},
	{"limits", func(u *ui) {
		u.b.over.Limits = &api.Limits{FiveHours: &api.Limit{Percent: 92, ResetsAt: clock.Add(3 * time.Hour), ReadAt: clock}, SevenDays: &api.Limit{Percent: 31, ReadAt: clock}}
		u.sync()
	}},
	{"no-daemon", func(u *ui) {
		u.b.over.Link = api.Link{Down: true, Failed: true, Text: "the flow daemon keeps stopping and is not started again", Log: "flow: another error\nflow: cannot open the socket"}
		u.sync()
	}},
}

func crowd(n int) (out []api.Item) {
	what := []string{"Filter the report", "Export", "Audit log", "Pagination", "Login limit"}
	for i := range n {
		phase := api.Done
		if i%10 == 0 {
			phase = api.HumanReview
		}
		out = append(out, task(fmt.Sprintf("task-%02d", i), fmt.Sprintf("%s %d", what[i%5], i), phase, func(it *api.Item) {
			it.State.UpdatedAt = clock.Add(-time.Duration(i+50) * time.Hour)
			if phase == api.Done {
				it.State.Repos[0].ApprovedCommit, it.State.Repos[0].MergeCommit = "c", "m"
			}
		}))
	}
	return out
}

func TestMain(m *testing.M) {
	time.Local = time.UTC
	daemontest.Main(m)
}

func TestSnapshots(t *testing.T) {
	var all strings.Builder
	for _, s := range scenes {
		for _, w := range []int{60, 90, 120} {
			u := newUI(t, w, 30)
			s.run(u)
			got := u.text() + "\n"
			path := filepath.Join("testdata", fmt.Sprintf("%s-%d.txt", s.name, w))
			if *update {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s differs, got:\n%s", path, got)
			}
			if w == 120 {
				fmt.Fprintf(&all, "=== %s ===\n%s\n", s.name, got)
			}
		}
	}
	if *preview != "" {
		if err := os.WriteFile(*preview, []byte(all.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEveryScreenFitsAnySize(t *testing.T) {
	for _, s := range scenes {
		u := newUI(t, 100, 30)
		s.run(u)
		for w := 1; w <= 130; w += 7 {
			for h := 1; h <= 34; h += 3 {
				u.send(tea.WindowSizeMsg{Width: w, Height: h})
				u.text()
				u.keys("ctrl+d", "ctrl+u")
				u.text()
			}
		}
	}
}

func TestListMovesAndKeepsSelection(t *testing.T) {
	u := newUI(t, 120, 30)
	if u.m.sel != "reset" {
		t.Fatal(u.m.sel)
	}
	u.keys("j", "down", "k")
	if u.m.sel != "mail" {
		t.Fatal(u.m.sel)
	}
	u.b.change("mail", func(it *api.Item) { it.State.Phase, it.Running = api.AutoReview, true })
	u.sync()
	if u.m.sel != "mail" {
		t.Fatal(u.m.sel)
	}
	u.keys("G")
	if u.m.sel != "old" {
		t.Fatal(u.m.sel)
	}
	u.keys("g", "g")
	if u.m.sel != "reset" {
		t.Fatal(u.m.sel)
	}
	u.keys("ctrl+d")
	if u.m.sel == "reset" {
		t.Fatal("ctrl+d did not move")
	}
	u.keys("ctrl+u")
	if u.m.sel != "reset" {
		t.Fatal(u.m.sel)
	}
	u.keys("q")
	if !u.quit {
		t.Fatal("did not quit")
	}
}

func TestMessageWhenWorkEnds(t *testing.T) {
	u := newUI(t, 120, 30)
	u.b.change("audit", func(it *api.Item) { it.State.Phase, it.Running = api.HumanReview, false })
	u.sync()
	u.shows("● Audit log for logins: review code")
	u.m.now = func() time.Time { return clock.Add(time.Minute) }
	u.hides("● Audit log for logins: review code")
}

func TestNewTask(t *testing.T) {
	u := newUI(t, 90, 30)
	u.keys("o")
	u.shows("New task", "◆ aml-service", "○ aml-panel")
	u.send(tea.PasteMsg{Content: "Fix it \x1b[31mnow\x1b[0m\r\nsecond line"})
	u.shows("Fix it now", "second line", "New task in me/aml-service", "2 more on GitHub")
	u.keys("esc")
	u.shows("Waiting for you")
	u.keys("o")
	u.shows("Fix it now")
	u.keys("tab", "right", "space", "left", "space")
	u.shows("○ aml-service", "◆ aml-panel", "New task in me/aml-panel")
	u.keys("space")
	u.shows("● aml-service", "◆ aml-panel")
	u.b.err = errBusy
	u.keys("enter")
	u.shows("busy")
	if got := u.b.called(); got != "create me/aml-panel,me/aml-service Fix it now\nsecond line" {
		t.Fatal(got)
	}
	u.keys("o")
	u.shows("Fix it now", "second line")
	u.b.err = nil
	u.keys("enter")
	if strings.Count(u.b.called(), "create") != 2 || strings.Join(u.b.last, " ") != "panel service" {
		t.Fatal(u.b.called(), u.b.last)
	}
	u.keys("o")
	if got := u.m.draft.Value(); got != "" {
		t.Fatal(got)
	}
}

func TestRepositoriesOnGitHub(t *testing.T) {
	u := newUI(t, 90, 30)
	u.b.offline = errors.New("no network")
	u.keys("o")
	u.shows("no network (this is the list from Mar 10, 12:00)")
	u.hides("aml-reports")
	u.keys("tab")
	u.shows("Only on GitHub", "○ aml-reports", "✗ aml-archive")
	u.typed("ARC")
	u.shows("Filter ARC", "aml-archive")
	u.hides("aml-reports", "aml-docs")
	u.keys("space")
	u.shows("me/aml-archive: the repository is archived")
	u.keys("backspace", "backspace", "backspace")
	u.typed("rep")
	u.keys("space")
	u.shows("● aml-reports")
	u.keys("esc", "tab")
	u.typed("Task")
	u.shows("● aml-reports", "1 more on GitHub")
	u.keys("enter")
	if got := u.b.called(); got != "create me/aml-service,me/aml-reports Task" {
		t.Fatal(got)
	}
}

func TestManyRepositoriesScroll(t *testing.T) {
	u := newUI(t, 90, 24)
	for i := range 300 {
		e := u.b.over.Repos[3]
		e.ID, e.Label = fmt.Sprint(i), fmt.Sprintf("repository-%d", i)
		u.b.over.Repos = append(u.b.over.Repos, e)
	}
	u.sync()
	u.keys("o", "tab")
	for range 290 {
		u.keys("right")
	}
	u.shows("repository-285")
}

func TestSetupAndReset(t *testing.T) {
	u := newUI(t, 120, 30,
		task("fresh", "Fresh task", api.Idle, func(it *api.Item) { it.Running, it.State.Run.Active = true, true }),
		task("dropped", "Dropped task", api.Idle, nil))
	u.shows("Running", "setup", "Stopped", "reset")
	u.open("fresh")
	u.shows("setup", "○ code")
	u.open("dropped")
	u.shows("Only its files in the sandbox", "delete it with X")
	u.keys("l")
	u.shows("Only its files in the sandbox")
}

func TestNewTaskNeedsRepository(t *testing.T) {
	u := newUI(t, 90, 30)
	u.keys("o", "enter", "tab", "space", "tab", "x", "enter")
	u.shows("Choose a repository first")
	if got := u.b.called(); got != "" {
		t.Fatal(got)
	}
}

func (u *ui) drafts() []plan.Comment { return u.b.plans["reset"].View.Comments.Drafts }

func TestPlanComments(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("reset")
	u.shows("1/12", "?  How long does the link work?", "Assumed: One hour.", "▸ login.go:23 +1 !", "+ 002.sql", "aml-panel", "│ Do not say which addresses exist.", "sent", "Behavior", "No requirement changes")
	u.keys("i")
	u.typed("drop h j k")
	u.keys("esc")
	if len(u.drafts()) != 0 {
		t.Fatal("a cancelled comment was saved")
	}
	u.keys("j", "enter")
	u.typed("two hours")
	u.keys("enter")
	if d := u.drafts(); len(d) != 1 || d[0].ID != "question-1" || d[0].Quote != "How long does the link work?" || d[0].Revision != 2 {
		t.Fatalf("%+v", d)
	}
	u.shows("│ two hours", "draft", "1 draft", "2/12", "change comment")
	u.keys("h")
	u.b.change("reset", func(it *api.Item) { it.Drafts = 1 })
	u.sync()
	u.shows("review plan, 1 draft")
	u.keys("l")
	u.shows("│ two hours")
	u.keys("j", "i")
	u.typed("!")
	u.keys("enter")
	if got := u.drafts()[0].Text; got != "two hours!" {
		t.Fatal(got)
	}
	u.keys("a")
	u.shows("Approve without sending 1 comment? y/n")
	u.keys("n", "s")
	u.shows("Question  How long does the link work?", "│ two hours!", "General", "delete", "in the plan")
	u.keys("j", "i")
	u.typed("fewer steps")
	u.keys("enter")
	u.shows("│ fewer steps", "2 drafts")
	u.keys("g", "g", "l")
	u.shows("2/12", "approve")
	u.keys("s", "s")
	if got := u.b.called(); got != "act reset replan " {
		t.Fatal(got)
	}
}

func TestPlanWithoutDrafts(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("reset")
	u.keys("i")
	u.typed("x")
	u.keys("enter", "s", "d", "d")
	if len(u.drafts()) != 0 {
		t.Fatal(u.drafts())
	}
	u.shows("approve")
	u.b.err = errBusy
	u.keys("i")
	u.typed("x")
	u.keys("enter")
	u.shows("busy")
	u.b.err = nil
	u.keys("esc", "s")
	u.shows("Comments", "send")
	u.typed("shorter")
	u.keys("enter", "a")
	if got := u.b.called(); got != "act reset replan shorter\nact reset approve " {
		t.Fatal(got)
	}
}

func TestPlanEvidence(t *testing.T) {
	u := newUI(t, 120, 50)
	u.open("reset")
	u.keys("e")
	u.shows("Nothing to show here")
	u.keys("j", "j", "j", "j", "e")
	u.shows("▾ login.go:23 +1 !", "internal/auth/login.go:21–24", "The answer tells unknown addresses apart.", "  23          http.Error(w", "Not confirmed: this text is not in the file.", "func Routes() {", "hide code")
	u.hides("internal/auth/login.go:21–24\n\n", "This file changed on the base branch")
	u.keys("E")
	u.shows("This file changed on the base branch since the plan.", "  15    <LoginForm")
	u.keys("E")
	u.hides("The answer tells", "LoginForm")
	u.keys("G")
	u.shows("12/12", "Write a mailer.", "│ We already have a mailer.")
}

func TestBehavior(t *testing.T) {
	u := newUI(t, 120, 80)
	u.b.plans["reset"] = behaviorPlan()
	u.open("reset")
	u.shows("~  Failed login", "▸ 2 scenarios", "+  Link works once", "▸ 1 scenario", "-  Phone number for resets", "▸ reason")
	u.hides("SHALL", "No requirement changes")
	u.keys("E")
	u.shows("openspec/specs/login/spec.md", "- The system SHALL give the same answer to every failed login.", "+ The system SHALL give the same answer to every failed login and reset.",
		"Unknown address       - when a user logs in with an unknown address", "+ when a user logs in or asks", "then the answer is the same",
		"Purpose: Lets users", "openspec/specs/help-page/spec.md  the file disappears", "- The panel SHALL show the phone number.", "Reason: Users no longer call.", "Migration: The link", "- when a user opens help")
	u.hides("- when a user gives", "- then the answer")
	for range 6 {
		u.keys("j")
	}
	u.shows("hide details")
	u.keys("i")
	u.typed("why?")
	u.keys("enter")
	if d := u.drafts(); len(d) != 1 || d[0].ID != "req-1" || d[0].Quote != "Failed login" {
		t.Fatalf("%+v", d)
	}
}

func TestLongEvidenceScrolls(t *testing.T) {
	u := newUI(t, 100, 20)
	d := u.b.plans["reset"]
	var code []string
	for i := range 40 {
		code = append(code, fmt.Sprintf("line%02d", i))
	}
	d.View.Plan.Steps[1].Evidence[0].Code = code
	u.b.plans["reset"] = d
	u.open("reset")
	u.keys("j", "j", "j", "j", "e")
	seen := map[string]bool{}
	for range 60 {
		for _, l := range code {
			if strings.Contains(u.text(), l) {
				seen[l] = true
			}
		}
		if u.m.steps.current().id != "step-2" {
			break
		}
		u.keys("j")
	}
	if len(seen) != 40 || u.m.steps.current().id != "step-4" {
		t.Fatal(len(seen), u.m.steps.current().id)
	}
	u.keys("k")
	u.shows("Do not say which addresses exist.")
	for range 60 {
		u.keys("k")
	}
	u.shows("1/12", "Goal")
}

func TestPlanOfAnOlderFlow(t *testing.T) {
	u := newUI(t, 90, 30)
	u.b.plans["reset"] = api.PlanData{Old: "# Password reset\n\n1. Add a table\n"}
	u.b.change("reset", func(it *api.Item) { it.State.SchemaVersion = 4 })
	u.sync()
	u.open("reset")
	u.shows("An older flow made this task", "# Password reset", "1. Add a table")
	u.hides("approve", "send back", "comment")
	u.keys("i", "a", "s", "e", "d", "d")
	if got := u.b.called(); got != "" {
		t.Fatal(got)
	}
}

func TestOutdatedNote(t *testing.T) {
	u := newUI(t, 120, 30)
	u.b.notes["mail"] = []api.Note{{Repo: "aml-service", File: "gone.go", Line: 3, Quote: "x", Text: "keep"}}
	u.open("mail")
	u.shows("outdated, gone.go: x", "│ keep")
}

func TestCodeNotes(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("mail")
	u.shows("! 002.sql", "send.go", "form.go", "aml-panel", "+6", "−2", "✓ tests", "✗ review", "1/3", "~/tasks/mail/aml-service")
	u.keys("J", "j", "i")
	u.typed("why")
	u.keys("enter", "j", "i")
	u.typed("text")
	u.keys("enter", "J", "j", "j", "i")
	u.typed("panel")
	u.keys("enter")
	want := []api.Note{
		{Repo: "aml-service", File: "internal/mail/send.go", Old: true, Line: 6, Quote: "    return post(to)", Text: "why"},
		{Repo: "aml-service", File: "internal/mail/send.go", Line: 6, Quote: `    body := "crème 日本"`, Text: "text"},
		{Repo: "aml-panel", File: "internal/mail/form.go", Line: 6, Quote: `    body := "crème 日本"`, Text: "panel"},
	}
	got := slices.Clone(u.b.notes["mail"])
	for i := range got {
		got[i].ID, got[i].Version = "", ""
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%+v", got)
	}
	u.shows("send back (3)", "3/3")
	u.keys("J", "K", "K")
	u.shows("1/3")
	u.keys("s")
	if got := u.b.called(); got != "act mail rework " {
		t.Fatal(got)
	}
}

func TestAccept(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("mail")
	u.keys("a")
	u.shows("merge and send to GitHub: aml-service → master, aml-panel → main? y/n", "aml-service master moved", "1 critical file")
	u.keys("n", "a", "y")
	if got := u.b.called(); got != "preview mail\npreview mail\nmerge mail" {
		t.Fatal(got)
	}
	u.shows("Waiting for you", "→ master, main")

	u = newUI(t, 120, 30)
	u.open("mail")
	u.b.err = fmt.Errorf("%w: merge master into feat/mail", errConflict)
	u.keys("a")
	u.shows("merge master into feat/mail")
	u.b.err = nil
	u.b.info.Repos[1].Commit = "other"
	u.keys("a")
	u.shows("The code changed since you opened it")
	u.hides("y/n")
}

func TestVerifyWhenCodeChanged(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("mail")
	u.b.err = &api.Error{Code: api.CodeNeedsVerify, Message: "changed"}
	u.keys("a")
	u.shows("run tests and review again? y/n", "the code changed after the last check")
	u.keys("n")
	if got := u.b.called(); got != "preview mail" {
		t.Fatal(got)
	}
	u.keys("a", "y")
	if got := u.b.called(); got != "preview mail\npreview mail\nact mail verify " {
		t.Fatal(got)
	}
}

func TestStuck(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("export")
	u.shows("✗ The subscription limit is used up, it renews at 14:00.")
	u.keys("l")
	u.shows("002.sql")
	u.hides("accept", "send back")
	u.keys("h")
	u.shows("✗ The subscription")
	u.keys("i")
	u.typed("try again")
	u.keys("enter", "r")
	if got := u.b.called(); got != "act export retry try again\nact export retry " {
		t.Fatal(got)
	}
	for r, want := range map[api.Reason][]string{
		api.MaxLoops:     {"after 3 rounds"},
		api.AuthError:    {"flow login"},
		api.EnvError:     {"The command failed.", "flow doctor"},
		api.TestCmdError: {"The command failed."},
	} {
		u.b.change("export", func(it *api.Item) {
			it.State.Blocked = &api.Block{Reason: r, Message: "the \x1b[2Jcommand failed", ResumePhase: api.AutoReview}
		})
		u.sync()
		u.shows(want...)
	}
	u.b.change("export", func(it *api.Item) { it.State.Phase, it.State.Blocked, it.Running = api.Implement, nil, false })
	u.sync()
	u.shows("The flow process that did this work was killed", "retry")
}

func TestProgressOfAnotherProcess(t *testing.T) {
	u := newUI(t, 90, 30)
	u.open("audit")
	u.shows("✓ plan    2m", "✓ code    12m", "tests   3m", "○ review")
	u.hides("tests.log")
	u.b.log = "\x1b[31mred\x1b[0m"
	u.keys("L")
	u.shows("tests.log", "red")
	u.keys("x")
	if got := u.b.called(); got != "cancel audit" {
		t.Fatal(got)
	}
	u.b.change("audit", func(it *api.Item) { it.State.Step = api.StepFix })
	u.sync()
	u.shows("fixes", "agent.log", "○ tests")
	u.open("limits")
	u.shows("○ code    queued")
}

func TestWindowClosesWithoutStoppingWork(t *testing.T) {
	u := newUI(t, 120, 30)
	u.b.block = true
	u.open("reset")
	u.keys("a")
	<-u.b.started
	u.sync()
	u.shows("stop", "working 2", "idle 1")
	u.keys("ctrl+c")
	if !u.quit {
		t.Fatal("asked before closing")
	}
	if got := u.b.called(); got != "act reset approve " {
		t.Fatal(got)
	}
}

func TestStopResumeAndDeleteOnTheList(t *testing.T) {
	u := newUI(t, 120, 30)
	pick := func(slug string) { u.m.sel = slug }
	pick("limits")
	u.shows("stop")
	u.keys("x")
	pick("export")
	u.hides("resume")
	u.keys("r", "x")
	u.b.change("limits", func(it *api.Item) {
		it.Running, it.State.Run, it.State.Phase = false, api.Run{}, api.Blocked
		it.State.Blocked = &api.Block{Reason: api.Stopped, ResumePhase: api.Implement}
	})
	u.sync()
	u.shows("Stopped", "■ Rate limits", "stopped", "blocked 3", "working 1", "idle 1", "done 1")
	pick("limits")
	u.shows("resume")
	u.keys("r")
	if got := u.b.called(); got != "cancel limits\nact limits retry " {
		t.Fatal(got)
	}
	u.open("limits")
	u.shows("You stopped this task.", "resume")
	u.keys("h")
	pick("audit")
	u.b.change("audit", func(it *api.Item) { it.State.Run.RunID = "run-7" })
	u.sync()
	u.keys("X")
	u.shows(`Delete "Audit log for logins"? y/n`, "The branch stays.", "This interrupts the work.")
	u.keys("n", "X", "y")
	if got := u.b.called(); !strings.HasSuffix(got, "\ndelete audit AUTO_REVIEW run-7") || strings.Count(got, "delete") != 1 {
		t.Fatal(got)
	}
	u.b.change("mail", func(it *api.Item) {
		it.State.Phase = api.Done
		it.State.Repos[0].ApprovedCommit, it.State.Repos[0].MergeCommit = "c", "m"
		it.State.Repos[1].ApprovedCommit, it.State.Repos[1].ImportedCommit = "c", "c"
	})
	u.sync()
	u.shows("blocked 3", "partly merged")
	pick("mail")
	u.keys("X")
	u.shows("Not merged yet: aml-panel.")
}

func TestFilterAndSearch(t *testing.T) {
	u := newUI(t, 120, 40)
	u.b.over.Items = append(u.b.over.Items, crowd(94)...)
	u.sync()
	total := 0
	for _, s := range states {
		n := 0
		for _, it := range u.b.over.Items {
			if it.Group == s.group {
				n++
			}
		}
		total += n
		u.shows(fmt.Sprintf("%s %d", s.group, n))
		u.keys(s.key)
		if len(u.m.slugs) != n {
			t.Fatalf("%s: %d on the list, %d counted", s.group, len(u.m.slugs), n)
		}
		u.keys(s.key)
	}
	if total != 100 || len(u.m.slugs) != 100 {
		t.Fatal(total, len(u.m.slugs))
	}
	u.keys("/")
	u.typed("CREME brulee")
	u.shows("Déjà vu crème brûlée", "1 task")
	u.keys("enter")
	u.shows("/ CREME brulee", "delete")
	u.keys("b", "esc")
	if u.m.filter.query != "" || u.m.filter.group != api.GroupBlocked {
		t.Fatalf("%+v", u.m.filter)
	}
	u.keys("esc")
	if len(u.m.slugs) != 100 {
		t.Fatal(u.m.filter)
	}
	u.keys("/")
	u.typed("panel review")
	if !slices.Equal(u.m.slugs, []string{"mail"}) {
		t.Fatal(u.m.slugs)
	}
	u.keys("esc", "/")
	u.typed("nothing like this")
	u.shows("No tasks match")
	u.keys("enter", "a")
	if len(u.m.slugs) != 100 {
		t.Fatal(u.m.filter)
	}
}

func TestLeaderAndFinder(t *testing.T) {
	u := newUI(t, 120, 40)
	u.b.over.Items = append(u.b.over.Items, crowd(94)...)
	u.sync()
	u.keys("d")
	u.open("reset")
	u.m.filter.group = api.GroupDone
	u.keys("j", "j", "space")
	u.shows("find task", "dashboard", "cancel")
	u.keys("esc")
	u.hides("find task")
	u.keys("space", "j")
	u.shows("4/12")
	u.keys("space", "space")
	u.typed("audit log")
	u.shows("Audit log for logins", "1/20")
	u.keys("esc")
	u.shows("4/12", "Reset a forgotten password")
	u.keys("space", "space")
	u.typed("rtlmts")
	u.shows("Rate limits", "1 task")
	u.keys("enter")
	u.shows("○ code    queued")
	u.keys("space", "space", "tab", "tab")
	if u.m.find.group != api.GroupWorking {
		t.Fatal(u.m.find.group)
	}
	u.keys("x", "ctrl+n", "esc", "space", "d")
	u.shows("Done", "1/85")
	if u.m.filter.group != api.GroupDone || u.b.called() != "" {
		t.Fatal(u.m.filter, u.b.called())
	}
	u.keys("a", "o")
	u.typed("a b")
	if got := u.m.draft.Value(); got != "a b" {
		t.Fatalf("%q", got)
	}
	u.keys("esc")
	u.open("mail")
	u.keys("i")
	u.typed("x y")
	if got := u.m.field.area.Value(); got != "x y" || u.m.leader {
		t.Fatalf("%q", got)
	}
}

func TestLimits(t *testing.T) {
	u := newUI(t, 120, 30)
	set := func(five, seven *api.Limit) {
		u.b.over.Limits = &api.Limits{FiveHours: five, SevenDays: seven}
		u.sync()
	}
	u.hides("5h", "7d")
	set(&api.Limit{Percent: 62, ResetsAt: clock.Add(time.Hour), ReadAt: clock}, nil)
	u.shows("5h ━━━━━━━━━━ 62%")
	u.hides("7d", "62% 13:00")
	set(&api.Limit{Percent: 80, ResetsAt: clock.Add(time.Hour), ReadAt: clock}, &api.Limit{Percent: 100, ResetsAt: clock.Add(30 * time.Hour), ReadAt: clock})
	u.shows("80% 13:00", "100% Mar 11, 18:00")
	set(&api.Limit{Percent: 62, ReadAt: clock.Add(-time.Hour)}, &api.Limit{Percent: 5, ResetsAt: clock.Add(-time.Second), ReadAt: clock})
	u.hides("5h", "7d")
	set(&api.Limit{Percent: 62, ReadAt: clock}, nil)
	u.b.over.Link.Down = true
	u.sync()
	u.hides("5h")
}

func TestNarrowTopBar(t *testing.T) {
	u := newUI(t, 44, 30)
	u.shows("● 3", "◐ 1", "○ 1", "✓ 1")
	u.hides("blocked")
}

func TestLostConnection(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("mail")
	u.keys("j", "i")
	u.typed("keep this")
	u.b.over.Link = api.Link{Down: true, Text: "no connection to the flow daemon"}
	u.b.err = errBusy
	u.sync()
	u.shows("no connection to the flow daemon, trying again", "keep this", "reconnect")
	u.keys("enter")
	u.shows("The comment is not saved", "keep this")
	u.keys("ctrl+c")
	u.shows("Close flow? y/n", "your comment is not saved and will be lost")
	u.keys("n", "ctrl+r")
	if u.quit || u.b.called() != "reconnect" {
		t.Fatal(u.quit, u.b.called())
	}
	u.b.over.Link, u.b.err = api.Link{}, nil
	u.sync()
	u.keys("enter")
	if got := u.b.notes["mail"]; len(got) != 1 || got[0].Text != "keep this" {
		t.Fatalf("%+v", got)
	}
	u.keys("ctrl+c")
	if !u.quit {
		t.Fatal("still asks")
	}
}

func TestTaskOfAnotherWindowIsCreated(t *testing.T) {
	u := newUI(t, 120, 30)
	making := api.Item{ID: "op-1", Name: "Fresh", Label: "me/api", Group: api.GroupWorking, Making: "Cloning me/api", Running: true, State: api.State{Phase: api.Idle, UpdatedAt: clock}}
	u.b.over.Items = append(u.b.over.Items, making)
	u.sync()
	u.shows("Fresh", "Cloning me/api", "working 2")
	u.open("op-1")
	u.keys("x")
	if got := u.b.called(); got != "cancel op-1" {
		t.Fatal(got)
	}
	u.b.over.Items[len(u.b.over.Items)-1] = task("fresh", "Fresh", api.Plan, func(it *api.Item) { it.Op, it.Running = "op-1", true })
	u.sync()
	if u.m.open != "fresh" {
		t.Fatal(u.m.open)
	}
	u.shows("plan    3m")
}

func TestNewNotesOfAnotherWindow(t *testing.T) {
	u := newUI(t, 120, 30)
	u.b.failAct = &api.Error{Code: api.CodeNotesChanged, Message: "changed"}
	u.b.notes["mail"] = []api.Note{{ID: "1", Repo: "aml-service", File: "gone.go", Line: 3, Quote: "x", Text: "old"}}
	u.open("mail")
	u.b.notes["mail"] = append(u.b.notes["mail"], api.Note{ID: "2", Repo: "aml-service", File: "gone.go", Line: 3, Quote: "x", Text: "their news"})
	u.keys("s")
	u.shows("New comments came from another window", "their news", "send back (2)")
	if len(u.b.act.Notes) != 1 {
		t.Fatalf("%+v", u.b.act.Notes)
	}
}

func TestHeldNoticeAndErrors(t *testing.T) {
	u := newUI(t, 60, 30)
	u.b.failAct = errBusy
	u.open("reset")
	u.keys("a")
	u.shows("busy")
	u.b.over.Errors = []string{"corrupted file \x1b]0;x\x07state.json"}
	u.sync()
	u.shows("corrupted file state.json")
}

func TestUnusualDiffs(t *testing.T) {
	files := parseDiff("diff --git \"a/caf\\303\\251.txt\" \"b/caf\\303\\251.txt\"\nold mode 100644\nnew mode 100755\n" +
		"diff --git a/a b.txt b/c d.txt\nsimilarity index 90%\nrename from a b.txt\nrename to c d.txt\n--- a/a b.txt\t\n+++ b/c d.txt\t\n@@ -1 +1 @@\n--- x\n+++ y\n\\ No newline at end of file\n" +
		"diff --git a/old b/old\ndeleted file mode 100644\n--- a/old\n+++ /dev/null\n@@ -1 +0,0 @@\n-gone\n" +
		"diff --git a/img.png b/img.png\nBinary files a/img.png and b/img.png differ\n")
	var got []string
	for _, f := range files {
		got = append(got, f.from+">"+f.name+fmt.Sprint(len(f.lines)))
	}
	if s := strings.Join(got, "|"); s != "café.txt>café.txt2|a b.txt>c d.txt6|old>old3|img.png>img.png1" {
		t.Fatal(s)
	}
	if l := files[1].lines[3]; l.kind != '-' || l.text != "-- x" || l.old != 1 {
		t.Fatalf("%+v", l)
	}
	if files := parseDiff(""); len(files) != 0 {
		t.Fatal(files)
	}
}

func TestRunStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	r, w := io.Pipe()
	defer w.Close()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- Run(ctx, newUI(t, 80, 24).b, r, &out) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
}

func TestNoteOfTwoWindows(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("mail")
	u.keys("j", "i")
	u.typed("mine")
	u.keys("enter", "i")
	u.typed(" too")
	other := u.b.notes["mail"][0]
	other.Text = "theirs"
	if _, err := u.b.SaveNote(t.Context(), "mail", other); err != nil {
		t.Fatal(err)
	}
	u.keys("enter")
	u.shows("changed in another window to: theirs", "mine too", "Enter saves yours")
	u.keys("enter")
	u.hides("theirs")
	if got := u.b.notes["mail"]; len(got) != 1 || got[0].Text != "mine too" {
		t.Fatalf("%+v", got)
	}

	u.keys("i")
	u.typed(" later")
	u.b.err = errBusy
	u.keys("enter")
	u.shows("The comment is not saved: busy", "mine too later")
	u.b.err = nil
	u.keys("enter")
	if got := u.b.notes["mail"]; got[0].Text != "mine too later" {
		t.Fatalf("%+v", got)
	}
}

func TestPlanCommentOfTwoWindows(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("reset")
	u.keys("i")
	u.typed("mine")
	if _, err := u.b.Draft(t.Context(), "reset", plan.Comment{ID: u.m.steps.current().id, Text: "theirs"}); err != nil {
		t.Fatal(err)
	}
	u.keys("enter")
	u.shows("changed in another window to: theirs", "mine")
	u.keys("esc", "s")
	u.shows("theirs")
	u.keys("s")
	if len(u.b.act.Notes) != 1 || u.b.act.Plan.Revision != 2 {
		t.Fatalf("%+v", u.b.act)
	}
}
