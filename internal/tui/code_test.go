package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func codePlan() api.PlanData {
	p := samplePlan()
	p.Steps[0].Track = "reset"
	p.Steps[1].Files = []string{"internal/mail/send.go", "migrations/002.sql"}
	p.Steps[2].Files = []string{"src/Login.tsx"}
	return api.PlanData{View: plan.View{Plan: p}}
}

func change(name, text string) string {
	return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -1,2 +1,2 @@\n one\n-old %[2]s\n+new %[2]s\n", name, text)
}

func bigReview(t *testing.T, w, h int) *ui {
	u := newUI(t, w, h)
	u.b.plans["mail"] = codePlan()
	u.b.code[0].Diff += change("internal/mail/send_test.go", "check") + change("internal/web/index.go", "extra") + change("cmd/index.go", "main") +
		change("openspec/specs/login/spec.md", "rule") +
		"diff --git a/logo.png b/logo.png\nindex 1..2 100644\nBinary files a/logo.png and b/logo.png differ\n" +
		"diff --git a/run.sh b/bin/run.sh\nsimilarity index 100%\nrename from run.sh\nrename to bin/run.sh\n"
	u.b.code[0].Tests = []string{"internal/mail/send_test.go"}
	u.b.code[0].Critical = append(u.b.code[0].Critical, "cmd/index.go")
	u.open("mail")
	u.text()
	return u
}

func (u *ui) notes() (out []string) {
	for _, n := range u.b.notes["mail"] {
		out = append(out, fmt.Sprintf("%s/%s:%d old=%t %q %s", n.Repo, n.File, n.Line, n.Old, n.Quote, n.Text))
	}
	return out
}

func TestPagesOfTheCode(t *testing.T) {
	u := bigReview(t, 120, 50)
	r := &u.m.review
	var got []string
	for _, p := range r.pages {
		got = append(got, p.title+" "+strings.ReplaceAll(strings.Join(p.holds, " "), "\x00", "/"))
	}
	want := []string{
		"Step 1 aml-service/migrations/002.sql",
		"Step 2 aml-service/internal/mail/send.go",
		"Tests aml-service/internal/mail/send_test.go",
		"Requirements aml-service/openspec/specs/login/spec.md",
		"Outside the plan aml-service/cmd/index.go aml-service/internal/web/index.go aml-service/logo.png aml-service/bin/run.sh aml-panel/internal/mail/form.go",
		"Summary ",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	if !r.right {
		t.Fatal("the code is not active")
	}
	u.shows("Step 1", "aml-service", "! 002.sql", "+2", "A link works once.", "Add a table for reset tokens.", "[c ]c")
	u.keys("l", "l")
	u.shows("Tests", "The login page has")
	u.keys("l")
	u.shows("The OpenSpec files of this")
	u.keys("l")
	u.shows("The plan does not name", "aml-service/cmd", "aml-service/internal/web", "logo.png", "Binary files", "run.sh", "renamed from run.sh", "aml-panel")
	u.keys("l", "l")
	u.shows("9 files", "Steps without a page of their own", "3   Link to the form", "2 critical files", "General comment")
	u.shows("not seen yet: 5 pages", "Step 1  Add a table", "Requirements", "seen 0/5", "enter  go to")
}

func TestCodeOfAPlanWithoutFiles(t *testing.T) {
	for _, change := range []func(u *ui){
		func(u *ui) { u.b.plans["mail"] = api.PlanData{View: sampleView()} },
		func(u *ui) { u.b.plans["mail"] = api.PlanData{Old: "# Plan"} },
	} {
		u := newUI(t, 120, 40)
		change(u)
		u.open("mail")
		u.text()
		if len(u.m.review.pages) != 2 {
			t.Fatal(len(u.m.review.pages))
		}
		u.shows("Changes", "! 002.sql", "send.go", "form.go")
		if u.row("! 002.sql") > u.row("send.go") {
			t.Fatal(u.text())
		}
	}
	u := newUI(t, 120, 40)
	u.b.code = []api.RepoCode{{Name: "aml-service", Head: "s1"}}
	u.open("mail")
	u.shows("Summary", "No changes", "accept")
}

func TestCodeWithoutAReadablePlan(t *testing.T) {
	u := newUI(t, 120, 40)
	u.b.badPlan = errBusy
	u.open("mail")
	u.shows("Changes", "send.go")
	u.keys("G")
	u.shows("The plan cannot be read", "accept")
}

func TestCodeComments(t *testing.T) {
	for _, w := range []int{60, 80, 111, 112, 160} {
		u := bigReview(t, w, 60)
		u.keys("l", "i")
		u.typed("why")
		u.keys("enter", "j", "i")
		u.typed("text")
		if _, cursor := u.m.draw(); cursor == nil || cursor.Y != u.row("│ text") {
			t.Fatal(w, cursor, u.text())
		}
		u.keys("enter")
		lines := strings.Split(u.text(), "\n")
		note := u.row("│ why")
		if !strings.Contains(lines[note-1], "return post(to)") || !strings.Contains(lines[note+2], "crème") {
			t.Fatalf("%d:\n%s", w, u.text())
		}
		blank := lines[note+1]
		if strings.Trim(blank[max(0, strings.LastIndex(blank, "│")):], "│ ") != "" {
			t.Fatalf("%d:\n%s", w, u.text())
		}
		want := []string{`aml-service/internal/mail/send.go:6 old=true "    return post(to)" why`, `aml-service/internal/mail/send.go:6 old=false "    body := \"crème 日本\"" text`}
		if got := u.notes(); !slices.Equal(got, want) {
			t.Fatalf("%q", got)
		}
		u.keys("G", "h", "]", "c", "]", "c", "i")
		u.typed("panel")
		u.keys("enter", "l")
		u.shows("send.go:6  return post(to)", "form.go:6", "comments 3", "send back (3)")
		u.comments()
		u.keys("j", "enter")
		if s, _ := pointed[spot](&u.m.review); !u.m.review.right || s.line != 6 || s.old || s.file != "internal/mail/send.go" {
			t.Fatalf("%d %+v", w, s)
		}
		u.keys("d", "d")
		if len(u.notes()) != 2 {
			t.Fatal(u.notes())
		}
		u.keys("G", "s")
		if got := u.b.called(); got != "act mail rework " || len(u.b.act.Notes) != 2 {
			t.Fatal(got)
		}
	}
}

func TestCommentOnAWholeFileAndTheTask(t *testing.T) {
	for _, w := range []int{80, 120} {
		u := bigReview(t, w, 60)
		if w == 120 {
			u.keys("ctrl+h", "i")
		} else {
			u.keys("k", "i")
		}
		u.typed("split it")
		u.keys("enter")
		if lines := strings.Split(u.text(), "\n"); !strings.Contains(lines[u.row("│ split it")-1], "002.sql") {
			t.Fatal(u.text())
		}
		u.comments()
		u.keys("enter")
		if s, _ := pointed[spot](&u.m.review); s != (spot{repo: "aml-service", file: "migrations/002.sql"}) || u.m.review.right != (w == 80) {
			t.Fatalf("%d %+v", w, s)
		}
		u.comments()
		u.keys("j")
		u.shows("┃  General comment", "general comment")
		u.keys("enter")
		u.typed("all of it")
		u.keys("enter")
		if got := u.notes(); !slices.Equal(got, []string{`aml-service/migrations/002.sql:0 old=false "" split it`, `/:0 old=false "" all of it`}) {
			t.Fatalf("%q", got)
		}
		if text := api.NotesText(u.b.notes["mail"]); text != "aml-service/migrations/002.sql:\n\nsplit it\n\nall of it" {
			t.Fatalf("%q", text)
		}
	}
	u := newUI(t, 120, 40)
	u.open("mail")
	u.keys("G", "s")
	u.typed("shorter")
	u.keys("enter", "s")
	if got := u.b.called(); got != "act mail rework " || len(u.b.act.Notes) != 1 {
		t.Fatal(got)
	}
}

func TestBothSidesOfTheCode(t *testing.T) {
	u := bigReview(t, 120, 24)
	u.keys("l", "l", "l", "l")
	r := &u.m.review
	name := func() string { return strings.ReplaceAll(r.left.id(), "\x00", "/") }
	if name() != "aml-service/cmd/index.go" {
		t.Fatal(name())
	}
	u.keys("]", "c")
	if name() != "aml-service/internal/web/index.go" || !r.right {
		t.Fatal(name(), r.right)
	}
	u.keys("[", "c")
	if s, _ := pointed[spot](r); name() != "aml-service/cmd/index.go" || s.quote != "old main" {
		t.Fatalf("%s %+v", name(), s)
	}
	u.keys("esc", "j", "j", "j", "j")
	if name() != "aml-panel/internal/mail/form.go" || r.right {
		t.Fatal(name())
	}
	u.shows("aml-panel/internal/mail/form.go")
	u.keys("tab")
	if s, _ := pointed[spot](r); s.repo != "aml-panel" || !s.old {
		t.Fatalf("%+v", s)
	}
	u.keys("esc", "esc")
	u.shows("Waiting for you")

	u = bigReview(t, 80, 34)
	u.keys("ctrl+h", "tab")
	if !u.m.review.right {
		t.Fatal("nothing is active")
	}
	u.hides("^h")
	u.keys("esc")
	u.shows("Waiting for you")
}

func TestChangedPartOfALine(t *testing.T) {
	c := newCode([]api.RepoCode{{Name: "a", Diff: "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,5 +1,5 @@\n-\tkeep(old, 日本)\n-only here\n+\tkeep(new, 日本)\n+quite new\n same\n-e\u0301a\n+e\u0300a\n-x\n+xy\n"}})
	var got []string
	for _, l := range c.files[0].lines {
		if l.to > l.from {
			got = append(got, string(l.kind)+clean(l.text)[l.from:l.to])
		}
	}
	if want := []string{"-old", "+new", "-e\u0301", "+e\u0300", "+y"}; !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	for i, l := range c.files[0].lines {
		if painted := c.files[0].colors(newPalette(true))[i]; painted.plain() != clean(l.text) {
			t.Fatalf("%q", painted.plain())
		}
	}
}

func TestOldCommentStaysNearItsLine(t *testing.T) {
	u := bigReview(t, 120, 40)
	u.b.notes["mail"] = []api.Note{{ID: "1", Repo: "aml-service", File: "internal/mail/send.go", Line: 7, Quote: "gone()", Text: "keep"}}
	u.keys("q")
	u.open("mail")
	u.keys("l")
	u.shows("│ outdated: gone()", "│ keep")
	u.keys("j", "j", "i")
	u.typed(" it")
	u.keys("enter")
	if got := u.notes(); !slices.Equal(got, []string{`aml-service/internal/mail/send.go:7 old=false "    return post(to, body)" keep it`}) {
		t.Fatalf("%q", got)
	}
	u.hides("outdated")
}

func TestCodeCommentDeletedElsewhereWhileItIsEdited(t *testing.T) {
	u := bigReview(t, 120, 40)
	u.keys("i")
	u.typed("mine")
	u.keys("enter")
	u.comments()
	u.keys("i")
	u.typed(" too")
	u.b.mu.Lock()
	u.b.notes["mail"] = nil
	u.b.mu.Unlock()
	u.keys("enter")
	u.shows("This comment was deleted in another window", "002.sql  deleted in another window", "mine too")
	u.keys("enter")
	if got := u.notes(); len(got) != 1 || !strings.HasSuffix(got[0], "mine too") {
		t.Fatalf("%q", got)
	}
}

func TestReviewStartsAgainWithNewCode(t *testing.T) {
	u := bigReview(t, 120, 40)
	u.keys("m", "m", "j", "q")
	u.open("mail")
	u.shows("✓  ✓  ●  ○  ○  ○", "Tests", "seen 2/5")
	u.keys("G")
	u.shows("not seen yet: 3 pages")
	u.keys("a")
	u.shows("3 pages not seen")
	u.keys("n", "q")
	u.b.code[0].Head, u.b.info.Repos[0].Commit = "s2", "s2"
	u.b.code[0].Diff = strings.Replace(u.b.code[0].Diff, "-- expires", "-- it expires", 1)
	u.open("mail")
	u.shows("●  ○  ○  ○  ○", "Step 1", "only the changes since you saw it", "seen 1/5")
	u.keys("G")
	u.shows("~  ○  ○  ○  ●", "not seen yet: 4 pages, 1 page changed")
	u.keys("a")
	u.shows("4 pages not seen, 1 page changed since you looked")
}

func TestReadOnlyAndHalfMergedCode(t *testing.T) {
	u := newUI(t, 120, 40, task("half", "Half", api.Done, func(it *api.Item) {
		it.State.Repos = append(it.State.Repos, api.Repo{ID: "panel", Name: "aml-panel", BaseBranch: "main", BaseCommit: "base", ImportedCommit: "p1", ApprovedCommit: "p1"})
		it.State.Repos[0].ImportedCommit, it.State.Repos[0].ApprovedCommit, it.State.Repos[0].MergeCommit = "s1", "s1", "m"
	}), task("full", "Full", api.Done, func(it *api.Item) {
		it.State.Repos[0].ImportedCommit, it.State.Repos[0].ApprovedCommit, it.State.Repos[0].MergeCommit = "s1", "s1", "m"
	}))
	u.open("half")
	u.keys("i")
	if u.m.field != nil {
		t.Fatal("a comment on accepted code")
	}
	u.keys("G", "a", "y")
	if got := u.b.called(); got != "preview half\nmerge half" {
		t.Fatal(got)
	}
	u.open("full")
	u.keys("G", "a", "s", "i", "enter")
	u.hides("accept", "send back")
	if u.m.field != nil || u.m.ask != nil {
		t.Fatal("merged code is open for changes")
	}
}

func TestEveryLineOfTheCodeCanBeReached(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{60, 16}, {80, 34}, {112, 20}, {160, 50}} {
		u := bigReview(t, size[0], size[1])
		seen := ""
		for range u.m.review.pages {
			for range 60 {
				seen += u.text()
				u.keys("j")
			}
			u.keys("l")
		}
		for _, want := range []string{"CREATE TABLE", "expires after", "post(to, body)", "new check", "new rule", "new main", "new extra", "Binary", "form.go", "General comment"} {
			if !strings.Contains(seen, want) {
				t.Errorf("%v: %q is out of reach", size, want)
			}
		}
	}
}

func TestLargeCodeStaysFast(t *testing.T) {
	var b strings.Builder
	for f := range 20 {
		fmt.Fprintf(&b, "diff --git a/f%[1]d.go b/f%[1]d.go\n--- a/f%[1]d.go\n+++ b/f%[1]d.go\n@@ -0,0 +1,500 @@\n", f)
		for i := range 500 {
			fmt.Fprintf(&b, "+	value%d := compute(%d, \"some text\") // why\n", i, i)
		}
	}
	u := newUI(t, 120, 50)
	u.b.code = []api.RepoCode{{Name: "aml-service", Head: "s1", Diff: b.String()}}
	start := time.Now()
	u.open("mail")
	opened := time.Since(start)
	u.shows("f0.go", "20", "│")
	start = time.Now()
	u.text()
	drawn := time.Since(start)
	start = time.Now()
	for range 20 {
		u.keys("j")
		u.text()
	}
	moved := time.Since(start) / 20
	start = time.Now()
	u.send(tea.WindowSizeMsg{Width: 118, Height: 50})
	u.text()
	t.Logf("10000 lines: load %s, draw %s, move %s, resize %s", opened, drawn, moved, time.Since(start))
	if moved > 500*time.Millisecond {
		t.Errorf("one key takes %s", moved)
	}
}
