package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func (u *ui) other() *ui {
	u.t.Helper()
	o := &ui{t: u.t, b: u.b, m: New(u.t.Context(), u.b)}
	o.m.now, o.m.later, o.m.w, o.m.h = u.m.now, u.m.later, u.m.w, u.m.h
	o.sync()
	return o
}

func TestMarkingPages(t *testing.T) {
	u := bigReview(t, 120, 40)
	u.shows("●  ○  ○  ○  ○  ○", "m  seen", "seen 0/5")
	u.keys("l", "h")
	u.shows("●  ○  ○  ○  ○  ○")
	u.keys("m")
	u.shows("✓  ●  ○  ○  ○  ○", "Step 2", "seen 1/5")
	u.keys("h")
	u.shows("m  not seen")
	u.keys("m")
	u.shows("●  ○  ○  ○  ○  ○", "Step 1", "seen 0/5")
	u.keys("l", "l", "l", "l", "m")
	u.shows("●  ○  ○  ○  ✓  ○", "Step 1")
	u.keys("m", "m", "m", "m")
	u.shows("✓  ✓  ✓  ✓  ✓  ●", "Summary", "seen 5/5")
	u.hides("not seen")
	u.keys("m")
	u.shows("Summary", "seen 5/5")
	seen := u.b.reviews["mail"].Code.Seen["step-1"]
	if want := []api.Commit{{Repo: "aml-service", Commit: "s1"}, {Repo: "aml-panel", Commit: "p1"}}; !slices.Equal(seen.Commits, want) || len(seen.Parts) != 1 {
		t.Fatalf("%+v", seen)
	}
	if n, all := u.b.reviews["mail"].Code.Count(u.m.reviewed()); n != 5 || all != 5 {
		t.Fatal(n, all)
	}
	u.keys("a")
	u.hides("pages not seen", "page not seen")
}

func TestSummaryGoesToAPageThatIsNotSeen(t *testing.T) {
	for _, slug := range []string{"mail", "reset"} {
		for _, w := range []int{60, 120} {
			u := newUI(t, w, 40)
			u.b.plans["mail"] = codePlan()
			u.open(slug)
			u.keys("m", "G")
			u.shows("Not seen", "enter  go to")
			u.keys("enter")
			if u.m.review.at != 1 {
				t.Fatal(slug, w, u.text())
			}
		}
	}
}

func TestReviewComesBackToTheSameLine(t *testing.T) {
	for _, w := range []int{60, 80, 111, 112, 160} {
		u := bigReview(t, w, 24)
		u.keys("l", "l", "l", "]", "c", "j", "j")
		at, _ := pointed[spot](&u.m.review)
		if !u.m.review.right || at.line == 0 {
			t.Fatal(w, u.text())
		}
		u.keys("q")
		for _, again := range []*ui{u, u.other()} {
			again.open("mail")
			text := again.text()
			if now, _ := pointed[spot](&again.m.review); now != at || !again.m.review.right || again.m.review.at != 3 {
				t.Fatalf("%d: %+v is not %+v", w, now, at)
			}
			if i := again.row("┃ "); i < 0 || !strings.Contains(text, strings.TrimSpace(clean(at.quote))) {
				t.Fatalf("%d: the line is not on the screen:\n%s", w, text)
			}
			again.keys("q")
		}
		u.b.reviews["mail"].Code.Place.Side = strings.Replace(u.b.reviews["mail"].Code.Place.Side, "+", "+99", 1)
		u.open("mail")
		if now, _ := pointed[spot](&u.m.review); now.file != at.file {
			t.Fatalf("%d: %+v", w, now)
		}
	}
	u := newUI(t, 120, 40)
	u.open("reset")
	u.keys("l", "j", "ctrl+l", "j", "q")
	u.open("reset")
	if at, _ := pointed[target](&u.m.review); at != (target{"step-2", plan.Place{File: "internal/auth/login.go", Line: 24}}) {
		t.Fatalf("%+v", at)
	}
}

func TestPlaceIsSavedWhileReading(t *testing.T) {
	u := bigReview(t, 120, 40)
	u.keys("l")
	if u.b.reviews["mail"].Code.Place != nil {
		t.Fatal("every key saves the place")
	}
	u.send(placeMsg{})
	if p := u.b.reviews["mail"].Code.Place; p == nil || p.Page != "step-2" || u.b.reviews["mail"].Plan.Place != nil {
		t.Fatalf("%+v", p)
	}
	u.keys("l", "ctrl+c")
	if p := u.b.reviews["mail"].Code.Place; !u.quit || p.Page != "tests" {
		t.Fatalf("%+v", p)
	}
}

func TestTwoWindowsMarkPages(t *testing.T) {
	a := bigReview(t, 120, 40)
	b := a.other()
	b.open("mail")
	a.keys("m")
	b.keys("l", "l", "m")
	if got := a.b.reviews["mail"].Code.Seen; len(got) != 2 || got["step-1"].Page == "" || got["tests"].Page == "" {
		t.Fatalf("%+v", got)
	}
	a.shows("seen 1/5")
	a.b.mu.Lock()
	for i := range a.b.over.Items {
		if a.b.over.Items[i].ID == "mail" {
			a.b.over.Items[i].Marks = a.b.reviews["mail"].Stamp()
		}
	}
	a.b.mu.Unlock()
	a.sync()
	a.keys("j")
	a.shows("seen 2/5", "✓  ●  ✓  ○  ○  ○")
}

func TestReviewWorksWithoutSavedProgress(t *testing.T) {
	u := newUI(t, 120, 40)
	u.b.plans["mail"], u.b.badKeep = codePlan(), errBusy
	u.open("mail")
	u.hides("not saved")
	u.keys("m", "m")
	u.shows("The review progress is not saved: busy", "✓  ✓  ●")
	u.m.msg = message{}
	u.keys("h", "m", "m", "i")
	u.hides("not saved")
	u.typed("works")
	u.send(typingMsg{})
	u.keys("ctrl+c")
	u.shows("your comment is not saved and will be lost")
	u.keys("n", "enter")
	if len(u.b.notes["mail"]) != 1 || u.quit {
		t.Fatal(u.b.notes)
	}
	u.b.reviews["mail"] = api.Reviews{}
	u.b.badKeep = nil
	u.keys("q")
	u.open("mail")
	u.shows("seen 0/3")
}

func TestUnfinishedCommentIsKept(t *testing.T) {
	for _, slug := range []string{"mail", "reset"} {
		for _, w := range []int{60, 120} {
			u := newUI(t, w, 60)
			u.b.plans["mail"] = codePlan()
			u.open(slug)
			left := func() []api.Unfinished {
				r := u.b.reviews[slug]
				return append(slices.Clone(r.Plan.Unfinished), r.Code.Unfinished...)
			}
			saved := func() int { return len(u.b.notes[slug]) + len(u.drafts()) }
			u.keys("i")
			u.typed("half a tho")
			if len(left()) != 0 {
				t.Fatal("every key saves the text")
			}
			u.send(typingMsg{})
			u.typed("ught")
			u.keys("ctrl+c")
			if got := left(); !u.quit || len(got) != 1 || got[0].Text() != "half a thought" || saved() != 0 {
				t.Fatalf("%+v", got)
			}
			u = u.other()
			u.open(slug)
			u.shows("│ half a thought", unfinishedTag)
			u.keys("G")
			u.shows("│ half a thought", unfinishedTag)
			u.keys("a")
			u.shows("1 comment is not finished")
			u.keys("n", "g", "g", "i")
			u.hides(unfinishedTag)
			u.shows("│ half a thought")
			u.typed("!")
			u.send(typingMsg{})
			u.keys("enter")
			if got := left(); len(got) != 0 || saved() != 1 {
				t.Fatalf("%s %d: %+v", slug, saved(), got)
			}
			u.shows("│ half a thought!")
			u.hides(unfinishedTag)
			u.keys("i")
			u.typed("?")
			u.send(typingMsg{})
			if len(left()) != 1 {
				t.Fatal(left())
			}
			u.keys("esc")
			if len(left()) != 0 || saved() != 1 {
				t.Fatal(left())
			}
			u.shows("│ half a thought!")
			u.hides("thought!?")
		}
	}
}

func TestUnfinishedCommentsOfTwoWindows(t *testing.T) {
	a := bigReview(t, 120, 40)
	b := a.other()
	b.open("mail")
	for i, u := range []*ui{a, b} {
		u.keys("i")
		u.typed(fmt.Sprintf("text %d", i))
		u.send(typingMsg{})
	}
	left := func() (out []string) {
		for _, x := range a.b.reviews["mail"].Code.Unfinished {
			out = append(out, x.Text())
		}
		return out
	}
	if got := left(); !slices.Equal(got, []string{"text 0", "text 1"}) {
		t.Fatal(got)
	}
	a.keys("enter")
	b.keys("enter")
	b.shows("This comment was changed in another window to: text 0", "│ text 1")
	if got := left(); !slices.Equal(got, []string{"text 1"}) || a.notes()[0] != `aml-service/migrations/002.sql:1 old=false "CREATE TABLE reset_tokens (hash text PRIMARY KEY);" text 0` {
		t.Fatal(got, a.notes())
	}
	b.keys("ctrl+c")
	a.keys("q")
	a.open("mail")
	a.shows("│ text 0", "│ text 1", unfinishedTag)
	a.keys("G", "s")
	a.shows("Send back?", "1 comment is not finished and stays here")
	a.keys("y")
	if got := a.b.called(); got != "act mail rework " || len(a.b.act.Notes) != 1 || len(left()) != 1 {
		t.Fatal(got, left())
	}
	a.keys("g", "g", "d", "d")
	if len(left()) != 0 || len(a.notes()) != 1 {
		t.Fatal(left(), a.notes())
	}
	a.shows("│ text 0")
	a.hides(unfinishedTag)
}

func TestTextIsKeptWhenTheTaskMovesOn(t *testing.T) {
	u := bigReview(t, 120, 40)
	u.keys("i")
	u.typed("late")
	u.b.change("mail", func(it *api.Item) { it.Running, it.State.Phase = true, api.AutoReview })
	u.sync()
	u.shows("your comment was not saved: late")
	if got := u.b.reviews["mail"].Code.Unfinished; len(got) != 1 || got[0].Text() != "late" {
		t.Fatalf("%+v", got)
	}
}

func TestCounterInPlaceOfDots(t *testing.T) {
	u := newUI(t, 60, 30)
	p := codePlan()
	step := p.View.Plan.Steps[0]
	p.View.Plan.Steps, u.b.code[0].Diff = nil, ""
	for i := range 40 {
		name := fmt.Sprintf("pkg/f%02d.go", i)
		step.ID, step.Files, step.NewFiles = fmt.Sprintf("step-%d", i+1), []string{name}, nil
		p.View.Plan.Steps = append(p.View.Plan.Steps, step)
		u.b.code[0].Diff += change(name, "x")
	}
	u.b.plans["mail"] = p
	u.open("mail")
	u.shows("1/42", "seen 0/41")
	u.keys("m")
	u.shows("2/42", "seen 1/41")
	u.keys("h")
	u.shows("1/42 ✓")
}

func TestListShowsTheProgress(t *testing.T) {
	for _, w := range []int{50, 80, 120} {
		items := samples()
		items[0].Seen, items[0].Pages = 0, 5
		items[1].Seen, items[1].Pages, items[1].Drafts = 2, 6, 1
		u := newUI(t, w, 40, items...)
		u.shows("review 0/5", "review 2/6, 1 comment")
	}
}
