package tui

import (
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
)

const sinceText = `diff --git a/internal/mail/send.go b/internal/mail/send.go
--- a/internal/mail/send.go
+++ b/internal/mail/send.go
@@ -5,4 +5,5 @@
 func Send(to string) error {
 	body := "crème 日本"
-	return post(to, body)
+	log(to)
+	return post(to, body, true)
 }
`

func reworked(t *testing.T, w, h int, since api.Since) *ui {
	t.Helper()
	u := bigReview(t, w, h)
	u.keys("m", "m", "m", "q")
	since.Commit = "s1"
	code := &u.b.code[0]
	code.Head, code.Since = "s2", []api.Since{since}
	code.Diff = strings.Replace(code.Diff, "+\treturn post(to, body)\n", "+\tlog(to)\n+\treturn post(to, body, true)\n", 1)
	code.Diff = strings.Replace(code.Diff, "@@ -5,3 +5,4 @@", "@@ -5,3 +5,5 @@", 1)
	u.b.info.Repos[0].Commit = "s2"
	u.open("mail")
	return u
}

func TestOnlyChangesAfterRework(t *testing.T) {
	for _, w := range []int{60, 80, 112, 160} {
		u := reworked(t, w, 60, api.Since{Diff: sinceText})
		u.shows("●  ○  ○  ○", "Step 2", "only the changes since you saw it", "− ", "return post(to, body)", "log(to)", "f  show all", "seen 2/5")
		u.hides("return post(to)\n", "whole diff")
		if at, _ := pointed[spot](&u.m.review); at.old || at.quote != "    log(to)" || at.line != 7 {
			t.Fatalf("%d: %+v", w, at)
		}
		u.keys("k", "k", "k", "k")
		if at, _ := pointed[spot](&u.m.review); at.old {
			t.Fatalf("%d: %+v", w, at)
		}
		u.keys("f")
		u.shows("✓  ●  ✓  ○  ○  ○", "Step 2", "changed since you saw it", "f  only changes", "− ")
		u.hides("only the changes since")
		u.keys("f", "G")
		u.shows("~  ○  ○  ●", "2 pages you saw did not change", "not seen yet: 3 pages, 1 page changed", "f  show all")
		u.keys("h", "h", "h", "m")
		u.shows("✓  ●  ○  ○", "Requirements", "seen 3/5")
		u.keys("h")
		u.shows("Step 2", "log(to)", "m  not seen")
		if seen := u.b.reviews["mail"].Code.Seen["step-2"]; seen.Was == nil || seen.Was.Commits[0].Commit != "s1" {
			t.Fatalf("%+v", seen)
		}
		u.keys("m")
		u.shows("only the changes since you saw it", "seen 2/5")
		if seen := u.b.reviews["mail"].Code.Seen["step-2"]; seen.Was != nil || seen.Commits[0].Commit != "s1" {
			t.Fatalf("%+v", seen)
		}
	}
}

func TestWholeDiffWhenTheBaseMoved(t *testing.T) {
	for _, since := range []api.Since{{Full: true}, {Diff: ""}} {
		u := reworked(t, 120, 50, since)
		u.shows("6 −     return post(to)", "log(to)")
		if got := strings.Contains(u.text(), "whole diff"); got != since.Full {
			t.Fatal(u.text())
		}
	}
}

func TestCommentsOutsideTheChanges(t *testing.T) {
	u := reworked(t, 120, 60, api.Since{Diff: sinceText})
	u.keys("i")
	u.typed("why log")
	u.keys("enter")
	if got := u.notes(); len(got) != 1 || !strings.Contains(got[0], `send.go:7 old=false "    log(to)" why log`) {
		t.Fatal(got)
	}
	u.b.notes["mail"] = append(u.b.notes["mail"], api.Note{ID: "x", Repo: "aml-service", File: "internal/mail/send.go", Line: 6, Old: true, Quote: "    return post(to)", Text: "gone line"},
		api.Note{ID: "y", Repo: "aml-service", File: "migrations/002.sql", Line: 1, Quote: "CREATE TABLE reset_tokens (hash text PRIMARY KEY);", Text: "on a page that did not change"})
	u.keys("q")
	u.open("mail")
	u.shows("│ why log", "1 comment outside these changes, f shows all")
	u.hides("gone line")
	u.comments()
	u.keys("enter")
	if at, _ := pointed[spot](&u.m.review); at.file != "migrations/002.sql" || at.line != 1 || !u.m.review.full {
		t.Fatalf("%+v\n%s", at, u.text())
	}
	u.shows("│ on a page that did not change")
	u.keys("q")
	u.open("mail")
	if at, _ := pointed[spot](&u.m.review); at.file != "migrations/002.sql" || at.line != 1 {
		t.Fatalf("%+v\n%s", at, u.text())
	}
	u.keys("f")
	u.shows("Step 2", "only the changes since you saw it")
	u.comments()
	u.keys("j", "enter")
	if at, _ := pointed[spot](&u.m.review); !at.old || at.line != 6 {
		t.Fatalf("%+v\n%s", at, u.text())
	}
	u.shows("│ gone line")
}

func TestNothingChangedAfterRework(t *testing.T) {
	u := newUI(t, 120, 40)
	u.b.plans["mail"] = codePlan()
	u.open("mail")
	u.keys("m", "m", "m", "q")
	u.b.code[0].Head = "s2"
	u.open("mail")
	u.shows("Summary", "3 pages you saw did not change", "seen 3/3")
	u.keys("h")
	u.shows("Summary")
	u.keys("f")
	u.shows("✓  ✓  ✓  ●")
}

func TestFileWithoutChangesAnyMore(t *testing.T) {
	u := newUI(t, 120, 40)
	u.open("mail")
	u.keys("m", "q")
	code := &u.b.code[0]
	code.Head, code.Diff = "s2", strings.Replace(code.Diff[:strings.Index(code.Diff, "diff --git a/migr")], "crème", "cream", 1)
	u.open("mail")
	u.shows("only the changes since you saw it", "send.go", "aml-service/migrations/002.sql  is not changed any more")
	u.hides("form.go")
}

func TestOnlyChangedPagesOfThePlan(t *testing.T) {
	u := newUI(t, 120, 50)
	u.b.plans["reset"] = behaviorPlan()
	u.open("reset")
	u.keys("m", "m", "m", "q")
	d := behaviorPlan()
	d.View.Plan.Revision++
	d.View.SHA = "new"
	d.View.Plan.Steps[1].Text = "Add POST /reset."
	u.b.plans["reset"] = d
	u.open("reset")
	u.shows("●  ○  ○  ○", "Steps", "Add POST /reset.", "changed since you saw it", "f  show all", "seen 2/5")
	if strings.Count(u.text(), "changed since you saw it") != 2 {
		t.Fatal(u.text())
	}
	u.keys("f")
	u.shows("✓  ●  ✓  ○  ○  ○", "f  only changes")
	u.keys("f", "G")
	u.shows("~  ○  ○  ●")
}

func TestPointsRemovedFromThePlan(t *testing.T) {
	u := newUI(t, 120, 50)
	u.b.plans["reset"] = behaviorPlan()
	u.open("reset")
	u.keys("m", "m", "q")
	d := behaviorPlan()
	d.View.Plan.Revision++
	d.View.SHA = "new"
	d.View.Plan.Steps = d.View.Plan.Steps[1:]
	u.b.plans["reset"] = d
	u.open("reset")
	u.shows("Steps", "1 point removed since you saw it", "Add POST /password/reset")
	u.hides("Add a table for reset tokens")
}
