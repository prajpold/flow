package tui

import (
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
)

func sentNotes() api.SentNotes {
	note := func(id, file string, line int, quote, text string) api.Note {
		return api.Note{ID: id, Repo: "aml-service", File: file, Line: line, Quote: quote, Text: text}
	}
	return api.SentNotes{
		Notes: []api.Note{
			note("note-1", "internal/mail/send.go", 7, "    return post(to, body)", "check the error"),
			note("note-2", "internal/mail/send.go", 6, "    gone()", "drop it"),
			note("note-3", "migrations/002.sql", 0, "", "add an index"),
			note("note-4", "deleted.go", 3, "x", "why this file"),
			{ID: "note-5", Text: "shorter"},
		},
		Replies: []api.Reply{
			{ID: "note-1", Status: api.ReplyDone, Text: "It returns \x1b[31mnow."},
			{ID: "note-2", Status: api.ReplyPartial, Text: "Only here."},
			{ID: "note-3", Status: api.ReplyNotDone, Text: "The table is small."},
			{ID: "note-5", Status: api.ReplyDone, Text: "Removed two files."},
		},
	}
}

func TestRepliesUnderTheComments(t *testing.T) {
	for _, w := range []int{60, 80, 112, 160} {
		u := bigReview(t, w, 70)
		u.keys("q")
		u.b.sent["mail"] = sentNotes()
		u.b.code[0].Remarks = []api.Remark{remark("internal/mail/send.go", 7, "    return post(to, body)", api.Minor, "from the review")}
		u.open("mail")
		u.shows("│ add an index", "│ not done: The table is")
		u.keys("l")
		line := u.row("7 +     return post")
		if u.row("│ check the error") != line+1 || u.row("│ done: It returns now.") != line+2 || u.row("│ from the review") != line+3 {
			t.Fatalf("%d:\n%s", w, u.text())
		}
		u.shows("│ about line 6: gone()", "│ drop it", "│ partly done: Only here.")
		u.keys("G")
		u.shows("replies: 2 done, 1 partly, 1 not done, 1 no reply", "Sent comments", "send.go:6  gone()", "│ drop it", "002.sql", "deleted.go:3  x  no longer in the changes", "│ no reply", "General comment", "│ done: Removed two files.")
		u.hides("check the error")
		for u.text(); !u.m.onPlace(); u.text() {
			u.keys("j")
		}
		u.keys("enter")
		if at, _ := pointed[spot](&u.m.review); at.file != "internal/mail/send.go" || at.line != 6 {
			t.Fatalf("%d: %+v", w, at)
		}
	}
}

func TestSentCommentsWaitForReplies(t *testing.T) {
	u := bigReview(t, 120, 50)
	s := sentNotes()
	s.Replies = nil
	x := &codePages{c: u.m.data.code, waiting: true, p: u.m.p, cols: 120}
	x.sent = x.c.sent(s)
	for _, part := range x.openSent(60) {
		for _, one := range part.notes {
			if text := one.line.render(60, nil); strings.Contains(text, "no reply") {
				t.Fatal(text)
			}
		}
	}
	u.b.sent["mail"] = s
	u.keys("q")
	u.open("mail")
	u.shows("│ add an index", "│ no reply")
}
