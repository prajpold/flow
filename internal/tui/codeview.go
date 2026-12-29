package tui

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func (m *Model) buildCode() {
	c := m.data.code
	of := m.data.slug + "\x00code"
	for _, r := range c.repos {
		of += "\x00" + r.Name + "\x00" + r.Head
	}
	r, fresh := m.freshReview(of, codeColumn)
	it, _ := m.item(m.data.slug)
	x := &codePages{r: r, c: c, plan: m.data.about, problem: m.data.aboutProblem, checks: m.checks(it.State), notes: m.data.notes, loose: m.kept().Unfinished, cols: m.w, p: m.p}
	x.sent, x.waiting = c.sent(m.data.sent), it.State.Phase.Working()
	if m.field != nil {
		x.editing = m.field.ref
	}
	r.set(x.build())
	if fresh {
		m.land()
	}
	if x.editing != nil {
		r.active().aim(x.editing)
	}
}

func (m *Model) noteAt(at spot) (api.Note, bool) {
	for _, n := range m.data.notes {
		if at.note != "" {
			if n.ID == at.note {
				return n, true
			}
			continue
		}
		if one, _ := m.data.code.anchor(n); one == at {
			return n, true
		}
	}
	for _, u := range m.kept().Unfinished {
		if u.Note == nil {
			continue
		}
		if one, _ := m.data.code.anchorOf(u); at.note != "" && u.Note.ID == at.note || at.note == "" && one == at {
			n := *u.Note
			n.Text, n.Version = "", ""
			return n, false
		}
	}
	n := api.Note{ID: plan.General}
	if at.note == "" {
		n = api.Note{Repo: at.repo, File: at.file, Old: at.old, Line: at.line, Quote: at.quote}
		n.ID = plan.Version(n.Repo, n.File, strconv.FormatBool(n.Old), strconv.Itoa(n.Line), n.Quote)
	}
	return n, false
}

func (m *Model) editNote(at spot) tea.Cmd {
	note, _ := m.noteAt(at)
	if at.note == "" {
		note.Line, note.Quote, note.Old = at.line, at.quote, at.old
	}
	version, text, left := note.Version, note.Text, m.leftNote(note.ID)
	if len(left) > 0 {
		version, text, left = left[0].Note.Version, left[0].Text(), left[:1]
	}
	cmd := m.comment(version, text, m.noteSaver(note))
	f := m.field
	f.inline, f.ref, f.took, f.kept = true, at, left, f.area.Value()
	f.draft = func(text string) api.Unfinished {
		one := note
		one.Version, one.Text = f.version, text
		return api.Unfinished{Window: m.keep.window, Note: &one}
	}
	m.noteRev++
	return cmd
}

func (m *Model) noteSaver(note api.Note) saver {
	b, slug := m.b, m.data.slug
	return func(ctx context.Context, version, text string) (saved, error) {
		note.Version, note.Text = version, text
		notes, err := b.SaveNote(ctx, slug, note)
		return saved{slug: slug, notes: &notes}, err
	}
}

func (m *Model) codeKey(it api.Item, k, double string) tea.Cmd {
	r := &m.review
	r.fit(m.contentHeight())
	if k == "q" || !r.key(k, double) && k == "esc" {
		if m.peek {
			m.peek = false
			return nil
		}
		m.back()
		return nil
	}
	if double == "gg" {
		m.prev = ""
	}
	at, on := pointed[spot](r)
	last, comments := r.page().title == summaryTitle, m.can(it, api.ActRework)
	switch k {
	case "a", "s":
		if !last {
			if m.canAccept(it) || comments {
				m.say("You accept and send back in the summary", m.p.grey)
			}
			return nil
		}
	}
	switch k {
	case "a":
		if m.canAccept(it) {
			return m.preview(it)
		}
	case "s":
		if !comments {
			return nil
		}
		if len(m.data.notes) > 0 {
			return m.sendBack(it, api.ActRework)
		}
		return m.editNote(spot{note: plan.General})
	case "m":
		m.markPage()
	case "f":
		m.fold()
	case "enter":
		if !last || m.goToPage() || m.goToPlace() || !on {
			return nil
		}
		place := at
		place.note = ""
		if at.file == "" || !m.seek(at.repo+"\x00"+at.file, place) {
			if comments {
				return m.editNote(at)
			}
		}
	case "i":
		if on && comments {
			return m.editNote(at)
		}
	case "d":
		note, known := m.noteAt(at)
		if double != "dd" || !on || !comments {
			return nil
		}
		m.prev = ""
		if left := m.leftNote(note.ID); len(left) > 0 {
			m.dropLoose(left[0])
			return nil
		}
		if known {
			return m.save(&field{version: note.Version, save: m.noteSaver(note)}, "")
		}
	}
	return nil
}

func (m *Model) codeHints(it api.Item) (out []hint) {
	r := &m.review
	back := hint{"q", "list"}
	if m.peek {
		back.text = "back"
	}
	if !m.reviewReady() {
		return []hint{{"q", "back"}}
	}
	r.fit(m.contentRows)
	at, on := pointed[spot](r)
	n, comments := len(m.data.notes), m.can(it, api.ActRework)
	if r.page().title == summaryTitle {
		if comments && n > 0 {
			out = append(out, hint{"s", fmt.Sprintf("send back (%d)", n)})
		}
		if m.canAccept(it) {
			out = append(out, hint{"a", "accept"})
		}
		if comments && n == 0 {
			out = append(out, hint{"s", "send back"})
		}
		switch {
		case at.note == plan.General && comments:
			out = append(out, hint{"i", "general comment"})
		case at.file != "" || m.onPage() || m.onPlace():
			out = append(out, hint{"enter", "go to"})
		}
		if len(r.pages) > 1 {
			out = append(out, hint{"h", "back"})
		}
		return append(append(out, m.foldHint()...), back)
	}
	out = r.moves("file", "code", "files")
	if comments && on {
		out = append(out, hint{"i", "comment"})
		if note, known := m.noteAt(at); known || len(m.leftNote(note.ID)) > 0 {
			out = append(out, hint{"dd", "delete"})
		}
	}
	return append(append(append(out, m.foldHint()...), m.markHint()...), back)
}

func (m *Model) unseenWarnings() []string {
	left, changed := m.review.unseen(), 0
	for _, one := range left {
		if one.changed {
			changed++
		}
	}
	if len(left) == 0 {
		return nil
	}
	text := plural(len(left), "page") + " not seen"
	if changed > 0 {
		text += ", " + plural(changed, "page") + " changed since you looked"
	}
	return []string{text}
}

func (m *Model) freshReview(of string, column int) (*review, bool) {
	fresh := of != m.reviewOf
	if fresh {
		m.reviewOf, m.review = of, review{column: column}
	}
	r := &m.review
	r.seen, r.version, r.cols, r.rows, r.p = m.kept().Seen, m.reviewed(), m.w, m.h, m.p
	return r, fresh
}

func pointed[T any](r *review) (T, bool) {
	if x := r.active().current(); x != nil {
		t, ok := x.ref.(T)
		return t, ok
	}
	var none T
	return none, false
}

func (m *Model) commentCount() int {
	if m.screen() == screenPlan {
		return len(m.data.plan.View.Comments.Drafts)
	}
	return len(m.data.notes)
}

func (c *codeView) head(repo string) (string, bool) {
	i := slices.IndexFunc(c.repos, func(r api.RepoCode) bool { return r.Name == repo })
	if i < 0 {
		return "", false
	}
	return c.repos[i].Head, true
}
