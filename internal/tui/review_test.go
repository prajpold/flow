package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func (u *ui) drafts() []plan.Comment { return u.b.plans["reset"].View.Comments.Drafts }

func (u *ui) row(want string) int {
	u.t.Helper()
	text := u.text()
	i := slices.IndexFunc(strings.Split(text, "\n"), func(l string) bool { return strings.Contains(l, want) })
	if i < 0 {
		u.t.Fatalf("missing %q in:\n%s", want, text)
	}
	return i
}

func (u *ui) at() string { return u.m.review.left.id() }

func longPlan() api.PlanData {
	d := behaviorPlan()
	var code []string
	for i := range 40 {
		code = append(code, fmt.Sprintf("line%02d", i))
	}
	e := &d.View.Plan.Steps[1].Evidence[0]
	e.Code, e.Start, e.End, e.FocusStart, e.FocusEnd = code, 1, 40, 12, 12
	for i := range 20 {
		d.View.Plan.Decisions = append(d.View.Plan.Decisions, plan.Item{ID: fmt.Sprintf("decision-%d", i+2), Text: fmt.Sprintf("Choice %02d.", i)})
	}
	return d
}

func TestPagesOfThePlan(t *testing.T) {
	u := newUI(t, 120, 34)
	u.b.plans["reset"] = behaviorPlan()
	u.open("reset")
	want := []string{"Goal and decisions", "Steps/aml-service", "Steps/aml-panel", "Behavior", "Tests and scope", "Summary"}
	u.text()
	var got []string
	for _, p := range u.m.review.pages {
		got = append(got, strings.Trim(p.title+"/"+p.sub, "/"))
	}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
	u.shows("●  ○  ○  ○  ○  ○", "?  How long does the link work?", "Assumed: One hour.", "██████╗", "h l  page")
	u.hides("^l", "approve")
	u.keys("h", "ctrl+l", "tab", "enter")
	if u.m.review.right || u.m.review.at != 0 {
		t.Fatal("moved to an empty side")
	}
	u.keys("l")
	u.shows("1  Add a table", "migrations/002.sql  new file", "Tests", "A link works once.")
	u.keys("j")
	u.shows("unknown addresses. !", "internal/auth/login.go", "The answer tells unknown addresses apart.", "~  Failed login", "⋯ 2 more")
	u.keys("j", "j", "j", "j")
	if u.at() != "step-2" {
		t.Fatal(u.at())
	}
	u.keys("l")
	u.shows("3  Link to the form", "This file changed on the base branch since the plan.", "15    <LoginForm")
	u.keys("l")
	u.shows("aml-service", "~  Failed login", "openspec/specs/login/spec.md", "Today: The system SHALL give the same answer to every failed", "Unknown address", "Today: when a user logs in with", "Carries out step", "2  Add POST")
	u.keys("j")
	u.shows("Purpose: Lets users", "A link used for the second time")
	u.keys("j")
	u.shows("the file disappears", "Reason: Users no longer call.", "Migration: The link", "Help  removed")
	u.keys("l", "j")
	u.shows("Checks step", "1  Add a table")
	u.keys("G")
	u.shows("2 repositories  3 steps  3 behavior changes  3 tests", "no comments", "approve")
	u.shows("not seen yet: 5 pages", "Steps  aml-panel")
	u.keys("l", "g", "g")
	u.shows("Goal and decisions")
	u.keys("G", "h")
	u.shows("Tests and scope")
}

func TestPlanWithoutRequirementChanges(t *testing.T) {
	u := newUI(t, 120, 34)
	u.open("reset")
	u.keys("G")
	u.shows("not seen yet: 4 pages", "Sent earlier", "Write a mailer.  no longer in the plan", "│ We already have a mailer.")
	u.keys("h")
	u.shows("Tests and scope", plan.NoBehaviorText, "Database and API", "Out of scope")
	u.keys("i")
	u.typed("it does")
	u.keys("enter")
	if d := u.drafts(); len(d) != 1 || d[0].ID != plan.NoBehavior {
		t.Fatalf("%+v", d)
	}
}

func TestCommentStandsRightUnderItsPoint(t *testing.T) {
	for _, w := range []int{60, 80, 111, 112, 160} {
		u := newUI(t, w, 44)
		u.open("reset")
		if goal, text := u.row("Users reset")-1, u.row("Users reset"); text != goal+1 || strings.TrimSpace(strings.Split(strings.Split(u.text(), "\n")[goal], "│")[0]) != "Goal" {
			t.Errorf("%d: the heading is on %d and its point on %d", w, goal, text)
		}
		u.keys("j", "i")
		u.typed("two hours")
		point, next := u.row("Assumed: One hour."), u.row("·  Only the hash")
		if note := u.row("│ two hours"); note != point+1 || next != note+2 {
			t.Errorf("%d: editing: point %d, note %d, next %d", w, point, note, next)
		}
		u.keys("enter")
		lines := strings.Split(u.text(), "\n")
		note := u.row("│ two hours")
		if note != u.row("Assumed: One hour.")+1 || u.row("·  Only the hash") != note+2 {
			t.Errorf("%d: note on %d in\n%s", w, note, u.text())
		}
		before, _, _ := strings.Cut(lines[note], "│")
		text, _, _ := strings.Cut(lines[note-1], "Assumed")
		if len([]rune(before)) != len([]rune(text)) {
			t.Errorf("%d: %q is not indented like %q", w, lines[note], lines[note-1])
		}
		u.keys("l", "j")
		if sent := u.row("│ Do not say"); strings.TrimSpace(strings.Split(u.text(), "\n")[sent-1]) == "" {
			t.Errorf("%d: a gap before the sent comment", w)
		}
	}
}

func TestTwoColumnsStayInPlace(t *testing.T) {
	for _, w := range []int{111, 112, 160} {
		u := newUI(t, w, 34)
		u.b.plans["reset"] = behaviorPlan()
		u.open("reset")
		u.text()
		if u.m.review.frame().wide != (w >= 112) {
			t.Fatal(w)
		}
		if w < 112 {
			continue
		}
		places := map[int]bool{}
		for range 5 {
			lines := strings.Split(u.text(), "\n")
			for _, l := range lines[8:30] {
				r := []rune(l)
				i := slices.Index(r, '│')
				if i < 0 {
					t.Fatalf("%d: the line is broken in\n%s", w, u.text())
				}
				places[i] = true
			}
			u.keys("l")
		}
		if len(places) != 1 {
			t.Fatal(w, places)
		}
	}
}

func TestBothSidesOfThePlan(t *testing.T) {
	u := newUI(t, 120, 30)
	u.b.plans["reset"] = longPlan()
	u.open("reset")
	r := &u.m.review
	u.keys("l", "j")
	bar := func() (string, string) {
		l := strings.Split(u.text(), "\n")[8]
		a, b, _ := strings.Cut(l, "│")
		return strings.TrimSpace(a)[:len("━")], strings.TrimSpace(b)[:len("━")]
	}
	if a, b := bar(); a != "━" || b != "─" {
		t.Fatal(a, b)
	}
	u.shows("⋯ ", "^l  code")
	u.keys("ctrl+l")
	if a, b := bar(); a != "─" || b != "━" || r.side.id() != "0/12" {
		t.Fatal(a, b, r.side.id())
	}
	u.shows("┃   12  line11", "^h  plan", "^j ^k  scroll", "j k  line")
	u.keys("j", "k", "k")
	if r.side.id() != "0/11" || u.at() != "step-2" {
		t.Fatal(r.side.id(), u.at())
	}
	for _, back := range []string{"ctrl+h", "tab", "esc", "backspace"} {
		u.keys("enter")
		if !r.right {
			t.Fatal(back)
		}
		u.keys(back)
		if r.right || u.m.open == "" {
			t.Fatal(back)
		}
	}
	u.keys("ctrl+l", "l")
	if r.at != 2 || r.right {
		t.Fatal("l does not change the page from the right side")
	}
	u.keys("esc")
	if u.m.open != "" {
		t.Fatal("esc on the left side does not go back")
	}
}

func TestHalfPageKeepsTheCursorInPlace(t *testing.T) {
	u := newUI(t, 120, 30)
	u.b.plans["reset"] = longPlan()
	u.open("reset")
	u.keys("l", "j", "ctrl+l", "ctrl+e", "ctrl+e")
	r := &u.m.review
	place := func() int { return u.row("┃ ") }
	at, from, top := place(), r.side.id(), r.side.top
	u.keys("ctrl+j")
	if place() != at || r.side.id() == from || r.side.top <= top {
		t.Fatal(place(), at, r.side.id(), from)
	}
	u.keys("ctrl+k")
	if place() != at || r.side.id() != from || r.side.top != top {
		t.Fatal(place(), at, r.side.id(), from)
	}
	u.keys("ctrl+d", "ctrl+u")
	if r.side.id() != from {
		t.Fatal(r.side.id())
	}
	u.keys("ctrl+y")
	if r.side.id() != from || r.side.top != top-1 {
		t.Fatal(r.side.id(), r.side.top, top)
	}
	for range 30 {
		u.keys("ctrl+j")
	}
	u.shows("Unknown addresses get")
	u.hides("more")
	for range 60 {
		u.keys("k")
	}
	u.shows("The answer tells", "line00")
}

func TestEverythingCanBeReached(t *testing.T) {
	t.Parallel()
	for _, w := range []int{60, 80, 112} {
		for _, h := range []int{18, 24, 34} {
			for _, half := range []bool{false, true} {
				u := newUI(t, w, h)
				u.b.plans["reset"] = longPlan()
				u.open("reset")
				seen := ""
				walk := func(n int) {
					for range n {
						seen += u.text()
						if half {
							u.keys("ctrl+j")
						} else {
							u.keys("j")
						}
					}
					seen += u.text()
				}
				walk(60)
				u.keys("l", "j", "ctrl+l")
				for range 60 {
					u.keys("k")
				}
				walk(90)
				for i := range 20 {
					if want := fmt.Sprintf("Choice %02d.", i); !strings.Contains(seen, want) {
						t.Fatalf("%dx%d half %v: %s is never shown", w, h, half, want)
					}
				}
				for i := range 40 {
					if want := fmt.Sprintf("line%02d", i); !strings.Contains(seen, want) {
						t.Fatalf("%dx%d half %v: %s is never shown", w, h, half, want)
					}
				}
			}
		}
	}
}

func TestLongCodeWraps(t *testing.T) {
	u := newUI(t, 112, 40)
	u.open("reset")
	u.keys("l", "j")
	all := strings.Join(strings.Fields(strings.ReplaceAll(u.text(), "│", "")), " ")
	for _, w := range []string{"very long comment", "narrow terminal", "Not confirmed", "func Routes() {"} {
		if !strings.Contains(u.text(), w) && !strings.Contains(all, w) {
			t.Errorf("missing %q in\n%s", w, u.text())
		}
	}
	u.hides("…")
}

func TestSummaryOfThePlan(t *testing.T) {
	u := newUI(t, 120, 40)
	u.open("reset")
	u.keys("a", "s")
	u.shows("You approve and send back in the summary")
	if got := u.b.called(); got != "" || u.m.ask != nil {
		t.Fatal(got)
	}
	u.keys("i")
	u.typed("drop h j k")
	u.keys("esc")
	if len(u.drafts()) != 0 {
		t.Fatal("a cancelled comment was saved")
	}
	u.keys("l", "j", "i")
	u.typed("no")
	u.keys("enter", "h", "j", "i")
	u.typed("two hours")
	u.keys("enter")
	u.hides("draft")
	u.m.msg = message{}
	u.shows("comments 2")
	u.comments()
	u.shows("Question  How long does the link work?", "│ two hours", "Step 2  Add POST", "│ no", "not seen yet: 4 pages")
	if u.row("two hours") > u.row("│ no") {
		t.Fatal("not in the order of the plan")
	}
	u.keys("a")
	u.shows("Approve the plan? y/n", "4 pages not seen", "2 comments not sent")
	u.keys("n", "j", "enter")
	if u.at() != "step-2" || u.m.review.at != 1 {
		t.Fatal(u.at())
	}
	u.shows("dd  delete")
	u.keys("i")
	u.typed("!")
	u.keys("enter")
	u.comments()
	u.keys("i")
	u.typed("?")
	u.keys("enter")
	if d := u.drafts(); d[0].Text != "no!" || d[1].Text != "two hours?" || d[1].Quote == "" {
		t.Fatalf("%+v", d)
	}
	u.keys("d", "d")
	if d := u.drafts(); len(d) != 1 || d[0].ID != "step-2" {
		t.Fatalf("%+v", d)
	}
	u.keys("s")
	if got := u.b.called(); got != "act reset replan " || len(u.b.act.Notes) != 1 {
		t.Fatal(got)
	}
}

func TestCommentsOnTheRightSide(t *testing.T) {
	for _, w := range []int{60, 80, 111, 112, 160} {
		u := newUI(t, w, 60)
		u.b.plans["reset"] = behaviorPlan()
		u.open("reset")
		u.keys("l", "j", "ctrl+l", "k", "i")
		u.typed("log it")
		line := u.row("22      if _, err")
		if note := u.row("│ log it"); note <= line || note > line+4 {
			t.Fatalf("%d: line %d, note %d", w, line, note)
		}
		if _, cursor := u.m.draw(); cursor == nil || cursor.Y != u.row("│ log it") {
			t.Fatal(w, cursor)
		}
		u.keys("enter")
		note := u.row("│ log it")
		lines := strings.Split(u.text(), "\n")
		if next := lines[note+1]; strings.Trim(next[max(0, strings.LastIndex(next, "│")):], "│ ") != "" || !strings.Contains(lines[note+2], "  23  ") {
			t.Fatalf("%d:\n%s", w, u.text())
		}
		if d := u.drafts(); len(d) != 1 || d[0].ID != "step-2" || d[0].Place != (plan.Place{File: "internal/auth/login.go", Line: 22}) || !strings.Contains(d[0].Quote, "h.users.Find") {
			t.Fatalf("%+v", d)
		}
		u.shows("│1", "dd  delete")
		u.keys("j", "i")
		u.typed("second")
		u.keys("enter", "ctrl+h", "i")
		u.typed("whole step")
		u.keys("enter", "l", "l", "ctrl+l", "G")
		u.shows("login.go:22", "login.go:23", "comments 3")
		u.comments()
		u.keys("j", "enter")
		if s := u.m.review.side.current(); !u.m.review.right || u.at() != "step-2" || s.ref != (target{"step-2", plan.Place{File: "internal/auth/login.go", Line: 22}}) {
			t.Fatal(w, u.at(), u.m.review.right, s, u.text())
		}
		u.keys("d", "d")
		if len(u.drafts()) != 2 {
			t.Fatal(u.drafts())
		}
	}
}

func TestCommentsOnRequirements(t *testing.T) {
	u := newUI(t, 120, 50)
	u.b.plans["reset"] = behaviorPlan()
	u.open("reset")
	u.keys("l", "l", "l", "ctrl+l")
	write := func(text string) {
		u.keys("i")
		u.typed(text)
		u.keys("enter", "j")
	}
	for _, s := range []string{"was", "now", "first", "second"} {
		write(s)
	}
	u.keys("ctrl+h", "j", "j", "ctrl+l")
	for _, s := range []string{"old", "why", "how"} {
		write(s)
	}
	u.keys("ctrl+h", "k", "k")
	u.shows("│4", "│3")
	var got []string
	for _, d := range u.drafts() {
		got = append(got, d.ID+" "+d.Place.String()+" "+d.Text)
	}
	want := []string{"req-1 old text was", "req-1 text now", `req-1 scenario "Unknown address" first`, `req-1 scenario "Wrong password" second`,
		"req-3 old text old", `req-3 old scenario "Help" why`, "req-3 reason how"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	u.keys("G")
	u.shows("Behavior  Unknown address  when a user", `Behavior  old scenario "Help"`, "comments 7")
	u.keys("s")
	if len(u.b.act.Notes) != 7 {
		t.Fatal(u.b.act)
	}
}

func TestSentCommentsInTheNewPlan(t *testing.T) {
	u := newUI(t, 120, 50)
	d := behaviorPlan()
	code := d.View.Plan.Steps[1].Evidence[0].Code
	place := func(line int) plan.Place { return plan.Place{File: "internal/auth/login.go", Line: line} }
	d.View.Comments.Sent = []plan.Round{{Revision: 1, Comments: []plan.Comment{
		{ID: "step-2", Place: place(90), Quote: code[1], Text: "moved"},
		{ID: "step-2", Place: place(22), Quote: "gone()", Text: "vanished"},
		{ID: "step-1", Place: plan.Place{File: "migrations/002.sql", Field: plan.NewFile}, Quote: "migrations/002.sql", Text: "rename"},
	}}}
	u.b.plans["reset"] = d
	u.open("reset")
	u.keys("l")
	if u.row("│ rename") != u.row("migrations/002.sql  new file")+1 {
		t.Fatal(u.text())
	}
	u.keys("j")
	u.shows("│ about login.go:22: gone()", "│ vanished", "│1")
	if u.row("│ moved") > u.row("  23  ") || u.row("│ moved") < u.row("  22  ") {
		t.Fatal(u.text())
	}
}

func TestGeneralCommentNextToOthers(t *testing.T) {
	u := newUI(t, 120, 40)
	u.open("reset")
	u.keys("i")
	u.typed("one")
	u.keys("enter")
	u.comments()
	u.keys("j")
	u.shows("┃  General comment", "i  general comment")
	u.keys("enter")
	u.typed("all of it")
	u.keys("enter")
	if d := u.drafts(); len(d) != 2 || d[1].ID != plan.General {
		t.Fatalf("%+v", d)
	}
	u.keys("s")
	if len(u.b.act.Notes) != 2 {
		t.Fatal(u.b.act)
	}
}

func TestGeneralComment(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("reset")
	u.keys("G", "s")
	u.shows("General", "save")
	u.keys("esc")
	u.shows("no comments")
	u.keys("s")
	u.b.err = errBusy
	u.typed("shorter")
	u.keys("enter")
	u.shows("The comment is not saved: busy", "│ shorter")
	u.b.err = nil
	u.keys("enter")
	if d := u.drafts(); len(d) != 1 || d[0].ID != plan.General || u.b.called() != "" {
		t.Fatalf("%+v %s", d, u.b.called())
	}
	u.shows("│ shorter")
	u.keys("s")
	if got := u.b.called(); got != "act reset replan " {
		t.Fatal(got)
	}
	u = newUI(t, 120, 30)
	u.open("reset")
	u.keys("G", "a", "y")
	if got := u.b.called(); got != "act reset approve " {
		t.Fatal(got)
	}
}

func TestDraftOfAPartThatIsGone(t *testing.T) {
	u := newUI(t, 120, 40)
	d := u.b.plans["reset"]
	d.View.Comments.Drafts = []plan.Comment{{ID: "step-9", Quote: "Old step.", Text: "keep it", Version: "v"}}
	u.b.plans["reset"] = d
	u.open("reset")
	u.keys("G")
	u.shows("Old step.  no longer in the plan", "│ keep it", "comments 1")
	u.comments()
	u.keys("enter")
	u.shows("This part is no longer in the plan")
	if u.m.field != nil {
		t.Fatal("opened a comment that cannot be saved")
	}
}

func TestCommentDeletedElsewhereWhileItIsEdited(t *testing.T) {
	u := newUI(t, 120, 40)
	u.open("reset")
	u.keys("i")
	u.typed("one")
	u.keys("enter", "j", "i")
	u.typed("two")
	u.keys("enter")
	u.comments()
	u.keys("i")
	u.typed("!")
	d := u.b.plans["reset"]
	d.View.Comments.Drafts = slices.Clone(d.View.Comments.Drafts[1:])
	u.b.plans["reset"] = d
	u.run(u.m.load(true))
	if at := u.row("│ one!"); at != u.row("opens the account.")+1 {
		t.Fatal(u.text())
	}
	u.keys("enter")
	u.shows("deleted in another window", "│ one!")
	u.keys("enter")
	if d := u.drafts(); len(d) != 2 || d[1].Text != "one!" || d[1].ID != plan.GoalID {
		t.Fatalf("%+v", d)
	}
}

func TestControlKeysInAComment(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("reset")
	u.keys("i")
	u.typed("abc")
	u.keys("ctrl+h", "backspace", "ctrl+j")
	u.typed("second")
	u.shows("│ a", "│ second")
	if got := u.m.field.area.Value(); got != "a\nsecond" {
		t.Fatalf("%q", got)
	}
	u.keys("enter")
	if d := u.drafts(); len(d) != 1 || d[0].Text != "a\nsecond" {
		t.Fatalf("%+v", d)
	}
}

func TestLongCommentKeepsTheCursorOnTheScreen(t *testing.T) {
	u := newUI(t, 80, 18)
	u.open("reset")
	u.keys("i")
	for i := range 30 {
		u.typed(fmt.Sprintf("row%02d", i))
		u.keys("ctrl+j")
	}
	u.typed("end")
	u.shows("│ end", "│ row29")
	for range 30 {
		u.keys("up")
	}
	u.shows("│ row00")
	if _, cursor := u.m.draw(); cursor == nil {
		t.Fatal("the cursor is gone")
	}
	u.keys("enter", "i")
	u.shows("│ row28", "│ row29", "│ end")
	u.keys("esc")
	for range 40 {
		u.keys("k")
	}
	seen := ""
	for range 40 {
		seen += u.text()
		u.keys("j")
	}
	if !strings.Contains(seen, "row00") || !strings.Contains(seen, "row15") || !strings.Contains(seen, "row29") {
		t.Fatal(seen)
	}
}

func TestReviewStartsAgainWithANewPlan(t *testing.T) {
	u := newUI(t, 120, 30)
	u.open("reset")
	u.keys("m", "m", "G", "q")
	u.open("reset")
	u.shows("✓  ✓  ○  ○  ●")
	d := u.b.plans["reset"]
	d.View.Plan.Revision++
	d.View.SHA = "new"
	d.View.Plan.Steps = slices.Clone(d.View.Plan.Steps)
	d.View.Plan.Steps[1].Text = "Add POST /reset."
	u.b.plans["reset"] = d
	u.keys("q")
	u.open("reset")
	u.shows("●  ○  ○  ○", "Steps", "changed since you saw it", "f  show all")
}

func TestReviewFitsAnyPlan(t *testing.T) {
	t.Parallel()
	for _, d := range []api.PlanData{longPlan(), {Old: strings.Repeat("a long line of an old plan ", 30)}} {
		u := newUI(t, 120, 30)
		u.b.plans["reset"] = d
		u.open("reset")
		for page := range 6 {
			for _, w := range []int{1, 7, 30, 60, 80, 111, 112, 160, 200} {
				for _, h := range []int{1, 4, 9, 14, 24, 34, 60} {
					u.send(tea.WindowSizeMsg{Width: w, Height: h})
					u.keys("j", "ctrl+l", "ctrl+j", "ctrl+e", "i")
					u.text()
					u.keys("esc", "ctrl+k", "ctrl+y", "k", "ctrl+h")
					u.text()
				}
			}
			u.keys("g", "g")
			for range page {
				u.keys("l")
			}
		}
	}
}
