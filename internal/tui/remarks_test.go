package tui

import (
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
)

func withRemarks(t *testing.T, w, h int, list ...api.Remark) *ui {
	u := bigReview(t, w, h)
	u.keys("q")
	u.b.code[0].Remarks = list
	u.open("mail")
	return u
}

func remark(file string, line int, quote, severity, text string) api.Remark {
	return api.Remark{Repo: "aml-service", File: file, Line: line, Quote: quote, Severity: severity, Text: text}
}

func TestRemarksUnderTheirLines(t *testing.T) {
	const file = "internal/mail/send.go"
	for _, w := range []int{60, 80, 111, 112, 160} {
		u := withRemarks(t, w, 60,
			remark(file, 6, "    body := \"crème 日本\"", api.Minor, "small one"),
			remark(file, 6, "    body := \"crème 日本\"", api.Blocking, "log \x1b[31mthe error\nand stop"),
			remark(file, 400, "far()", api.Minor, "far away"),
			remark("migrations/002.sql", 0, "", api.Minor, "no index"),
			remark("other.go", 3, "x", api.Minor, "elsewhere"),
			api.Remark{Severity: api.Blocking, Text: "no tests"})
		u.shows("│ no index")
		u.keys("l")
		u.shows("│ log the error", "│ and stop", "review, blocking", "│ small one", "line 400: far()", "│ far away")
		line := u.row(`+     body := "crème`)
		if u.row("│ log the error") != line+1 || u.row("│ small one") != line+3 {
			t.Fatalf("%d:\n%s", w, u.text())
		}
		u.keys("j", "i")
		u.typed("mine")
		if _, cursor := u.m.draw(); cursor == nil || cursor.Y != line+1 || u.row("│ mine") != line+1 {
			t.Fatalf("%d: %v\n%s", w, cursor, u.text())
		}
		u.keys("enter")
		if u.row("│ mine") != line+1 || u.row("│ log the error") != line+2 {
			t.Fatalf("%d:\n%s", w, u.text())
		}
		u.keys("d", "d")
		if len(u.notes()) != 0 {
			t.Fatal(u.notes())
		}
		u.shows("│ log the error")
		u.keys("G")
		u.shows("6 remarks of the automatic review", "Automatic review", "The whole change", "│ no tests", "send.go:6", "send.go:400  far()", "other.go:3  x  not in the changes", "│ elsewhere", "no comments")
		for u.text(); !u.m.onPlace(); u.text() {
			u.keys("j")
		}
		u.shows("enter  go to")
		u.keys("i")
		if u.m.field != nil {
			t.Fatal("a comment on a remark")
		}
		u.keys("enter")
		if at, _ := pointed[spot](&u.m.review); at.line != 6 || at.old || at.file != file || u.m.review.at != 1 {
			t.Fatalf("%d: %+v", w, at)
		}
	}
}

func TestRemarkOnChangedCode(t *testing.T) {
	const file = "internal/mail/send.go"
	c := newCode([]api.RepoCode{{Name: "aml-service", Diff: diffText}})
	for name, one := range map[string]struct {
		remark api.Remark
		line   int
		before string
	}{
		"exact":         {remark(file, 7, "    return post(to, body)", api.Minor, ""), 7, ""},
		"without quote": {remark(file, 7, "", api.Minor, ""), 7, ""},
		"moved":         {remark(file, 5, "    return post(to, body)", api.Minor, ""), 7, ""},
		"gone":          {remark(file, 7, "    gone()", api.Minor, ""), 7, "outdated: gone()"},
		"outside":       {remark(file, 900, "}", api.Minor, ""), 8, "line 900: }"},
		"file":          {remark(file, 0, "", api.Minor, ""), 0, ""},
	} {
		at, before, ok := c.remarkSpot(one.remark)
		if !ok || at.old || at.line != one.line || before != one.before {
			t.Errorf("%s: %+v %q %t", name, at, before, ok)
		}
	}
	if _, _, ok := c.remarkSpot(remark("send.go", 1, "", api.Minor, "")); ok {
		t.Error("another file")
	}
}

func TestNewRemarkOnASeenPage(t *testing.T) {
	u := bigReview(t, 120, 50)
	u.keys("m", "m", "q")
	u.b.code[0].Head, u.b.code[0].Remarks = "s2", []api.Remark{remark("internal/mail/send.go", 7, "    return post(to, body)", api.Minor, "new remark")}
	u.open("mail")
	u.keys("G")
	u.shows("2 pages you saw did not change", "1 remark of the automatic review", "│ new remark")
	if !strings.Contains(u.text(), "seen 2/5") {
		t.Fatal(u.text())
	}
}
