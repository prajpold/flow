package tui

import (
	"context"
	"fmt"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func (m *Model) buildPlan() {
	d := m.data.plan
	of := fmt.Sprint(m.data.slug, "\x00", d.View.Plan.Revision, "\x00", d.View.SHA)
	r, fresh := m.freshReview(of, planColumn)
	editing := target{}
	if m.field != nil {
		editing, _ = m.field.ref.(target)
	}
	pages := pagesOf(d, m.kept().Unfinished, m.w, editing, m.p)
	m.tagChanged(pages)
	r.set(pages)
	if fresh {
		m.land()
	}
	if editing.id != "" {
		r.active().aim(editing)
	}
}

func (m *Model) goToTrack(name string) {
	for _, t := range m.data.plan.View.Plan.Tracks() {
		if t.Name == name && !m.review.find(t.Steps[0]) && m.review.folds() && !m.review.full {
			m.review.full = true
			m.rebuild()
			m.review.find(t.Steps[0])
		}
	}
}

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
	on := m.screen()
	return (on == screenPlan || on == screenCode && m.data.code != nil) && m.data.loaded && m.data.slug == m.open && m.data.problem == "" && len(m.review.pages) > 0
}

func (m *Model) reviewContent(height int) ([]string, *tea.Cursor) {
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
	version, text, left := d.Version, d.Text, m.leftComment(t)
	if len(left) > 0 {
		version, text, left = left[0].Comment.Version, left[0].Text(), left[:1]
	}
	cmd := m.comment(version, text, m.draftSaver(t))
	f, now := m.field, m.data.plan.View.Plan
	f.inline, f.ref, f.took, f.kept = true, t, left, f.area.Value()
	f.draft = func(text string) api.Unfinished {
		quote, _ := now.At(t.id, t.place)
		return api.Unfinished{Window: m.keep.window, Comment: &plan.Comment{ID: t.id, Place: t.place, Version: f.version, Revision: now.Revision, Quote: quote, Text: text}}
	}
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
	at, _ := pointed[target](r)
	last := r.page().title == summaryTitle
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
		warnings := append(m.unseenWarnings(), m.unfinishedWarnings()...)
		if n := m.commentCount(); n > 0 {
			warnings = append(warnings, plural(n, "comment")+" not sent")
		}
		if n := len(m.data.plan.View.Plan.Tracks()); n > 0 {
			warnings = append(warnings, fmt.Sprintf("one agent carries out all %d tracks, they do not work at the same time yet", n))
		}
		m.ask = &question{text: "Approve the plan?", warnings: warnings, yes: func() tea.Cmd { return m.start(it, api.ActApprove, "") }}
	case "s":
		if !comments {
			return nil
		}
		if m.commentCount() > 0 {
			return m.sendBack(it, api.ActReplan)
		}
		return m.editComment(target{id: plan.General})
	case "m":
		m.markPage()
	case "f":
		m.fold()
	case "enter":
		if track, ok := pointed[trackRef](r); last && ok {
			m.goToTrack(string(track))
			return nil
		}
		if last && !m.goToPage() && at.id != "" && !r.jump(at.id, at) && comments {
			return m.editComment(at)
		}
	case "i":
		if track, ok := pointed[trackRef](r); last && ok && track != afterMerge && comments {
			return m.editComment(target{id: plan.TrackID(string(track))})
		}
		if at.id != "" && comments {
			return m.editComment(at)
		}
	case "d":
		if double == "dd" && at.id != "" && comments {
			if left := m.leftComment(at); len(left) > 0 {
				m.prev = ""
				m.dropLoose(left[0])
			} else if m.draftOf(at).Text != "" {
				return m.dropDraft(at)
			}
		}
	}
	return nil
}

func (m *Model) planHints(it api.Item) (out []hint) {
	r := &m.review
	if !m.reviewReady() {
		return []hint{{"q", "back"}}
	}
	r.fit(m.contentRows)
	back := hint{"q", "list"}
	at, _ := pointed[target](r)
	n, comments := m.commentCount(), m.can(it, api.ActReplan)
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
		track, onTrack := pointed[trackRef](r)
		switch {
		case onTrack && track != afterMerge:
			out = append(out, hint{"enter", "steps"})
			if comments {
				out = append(out, hint{"i", "comment"})
			}
		case at.id == plan.General && comments:
			out = append(out, hint{"i", "general comment"})
		case at.id != "" || m.onPage():
			out = append(out, hint{"enter", "go to"})
		}
		if n := len(m.data.plan.View.Plan.Tracks()); n > 0 {
			out = append(out, hint{"j k", "track"})
		}
		return append(append(append(out, hint{"h", "back"}), m.foldHint()...), back)
	}
	side := "details"
	if r.page().title == stepsTitle {
		side = "code"
	}
	out = r.moves("point", side, "plan")
	if comments && at.id != "" {
		out = append(out, hint{"i", "comment"})
		if m.draftOf(at).Text != "" || len(m.leftComment(at)) > 0 {
			out = append(out, hint{"dd", "delete"})
		}
	}
	return append(append(append(out, m.foldHint()...), m.markHint()...), back)
}
