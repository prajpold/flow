package tui

import (
	"context"
	"fmt"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func newReview() review { return review{column: planColumn, seen: map[string]bool{}} }

func (m *Model) buildPlan() {
	d := m.data.plan
	of := fmt.Sprint(m.data.slug, "\x00", d.View.Plan.Revision, "\x00", d.View.SHA)
	if of != m.reviewOf {
		m.reviewOf, m.review = of, newReview()
	}
	r := &m.review
	if m.seen[of] == nil {
		m.seen[of] = map[string]bool{}
	}
	r.seen, r.cols, r.rows, r.p = m.seen[of], m.w, m.h, m.p
	editing := target{}
	if m.field != nil {
		editing = m.field.target
	}
	r.set(pagesOf(d, m.w, editing, m.p))
	if editing.id != "" {
		r.active().aim(editing)
	}
}

func (m *Model) draftCount() int { return len(m.data.plan.View.Comments.Drafts) }

func (m *Model) draftOf(t target) plan.Comment {
	one := plan.Comment{ID: t.id, Place: t.place}
	for _, c := range m.data.plan.View.Comments.Drafts {
		if c.Same(one) {
			return c
		}
	}
	return one
}

func (m *Model) reviewReady() bool {
	return m.screen() == screenPlan && m.data.loaded && m.data.slug == m.open && m.data.problem == "" && len(m.review.pages) > 0
}

func (m *Model) planContent(height int) ([]string, *tea.Cursor) {
	it, _ := m.item(m.open)
	var area *textarea.Model
	if m.field != nil && m.field.inline {
		area = &m.field.area
	}
	return m.review.view(height, it.Name, area)
}

func (m *Model) editComment(t target) tea.Cmd {
	if _, known := m.data.plan.View.Plan.At(t.id, t.place); !known && t.id != plan.General {
		m.say("This part is no longer in the plan", m.p.grey)
		return nil
	}
	d := m.draftOf(t)
	cmd := m.comment(d.Version, d.Text, m.draftSaver(t))
	m.field.inline, m.field.target = true, t
	m.noteRev++
	return cmd
}

func (m *Model) draftSaver(t target) saver {
	b, slug, revision := m.b, m.data.slug, m.data.plan.View.Plan.Revision
	return func(ctx context.Context, version, text string) (saved, error) {
		comments, err := b.Draft(ctx, slug, plan.Comment{ID: t.id, Place: t.place, Version: version, Revision: revision, Text: text})
		return saved{slug: slug, comments: &comments}, err
	}
}

func (m *Model) dropDraft(t target) tea.Cmd {
	m.prev = ""
	return m.save(&field{version: m.draftOf(t).Version, save: m.draftSaver(t)}, "")
}

func (m *Model) planKey(it api.Item, k, double string) tea.Cmd {
	r := &m.review
	r.fit(m.contentHeight())
	if k == "q" || !r.key(k, double) && k == "esc" {
		m.back()
		return nil
	}
	if double == "gg" {
		m.prev = ""
	}
	at, last := m.pointed(), r.page().title == summaryTitle
	comments := m.can(it, api.ActReplan)
	switch k {
	case "a", "s":
		if !last {
			if m.can(it, api.ActApprove) || comments {
				m.say("You approve and send back in the summary", m.p.grey)
			}
			return nil
		}
	}
	switch k {
	case "a":
		if !m.can(it, api.ActApprove) {
			return nil
		}
		var warnings []string
		if n := r.unseen(); n > 0 {
			warnings = append(warnings, plural(n, "page")+" not seen")
		}
		if n := m.draftCount(); n > 0 {
			warnings = append(warnings, plural(n, "comment")+" not sent")
		}
		m.ask = &question{text: "Approve the plan?", warnings: warnings, yes: func() tea.Cmd { return m.start(it, api.ActApprove, "") }}
	case "s":
		if !comments {
			return nil
		}
		if m.draftCount() > 0 {
			return m.start(it, api.ActReplan, "")
		}
		return m.editComment(target{id: plan.General})
	case "enter":
		if last && at.id != "" && !r.jump(at.id, at) && comments {
			return m.editComment(at)
		}
	case "i":
		if at.id != "" && comments {
			return m.editComment(at)
		}
	case "d":
		if double == "dd" && at.id != "" && comments && m.draftOf(at).Text != "" {
			return m.dropDraft(at)
		}
	}
	return nil
}

func (m *Model) pointed() target {
	if x := m.review.active().current(); x != nil {
		if t, ok := x.ref.(target); ok {
			return t
		}
	}
	return target{}
}

func (m *Model) planHints(it api.Item) (out []hint) {
	r := &m.review
	if !m.reviewReady() {
		return []hint{{"q", "back"}}
	}
	r.fit(m.contentRows)
	back := hint{"q", "list"}
	at, n, comments := m.pointed(), m.draftCount(), m.can(it, api.ActReplan)
	if r.page().title == summaryTitle {
		if comments && n > 0 {
			out = append(out, hint{"s", "send back"})
		}
		if m.can(it, api.ActApprove) {
			out = append(out, hint{"a", "approve"})
		}
		if comments && n == 0 {
			out = append(out, hint{"s", "send back"})
		}
		switch {
		case at.id == plan.General && comments:
			out = append(out, hint{"i", "general comment"})
		case n > 0:
			out = append(out, hint{"enter", "go to"})
		}
		return append(out, hint{"h", "back"}, back)
	}
	side := "details"
	if r.page().title == stepsTitle {
		side = "code"
	}
	out = r.moves("point", side, "plan")
	if comments && at.id != "" {
		out = append(out, hint{"i", "comment"})
		if m.draftOf(at).Text != "" {
			out = append(out, hint{"dd", "delete"})
		}
	}
	return append(out, back)
}
