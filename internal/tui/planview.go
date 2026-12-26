package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func (m *Model) wide() bool { return m.w >= 80 }

func (m *Model) page() *blocks {
	if m.screen() == screenDrafts {
		return &m.drafts
	}
	return &m.steps
}

func (m *Model) draftCount() int { return len(m.data.plan.View.Comments.Drafts) }

func (m *Model) draftOf(id string) plan.Comment {
	for _, c := range m.data.plan.View.Comments.Drafts {
		if c.ID == id {
			return c
		}
	}
	return plan.Comment{ID: id}
}

func (m *Model) planContent(height int) ([]string, *tea.Cursor) {
	page, width := m.page(), min(m.width(), planWidth)
	if m.field == nil || !m.field.inline || page.current() == nil {
		return page.view(height, width, m.p.cursor, false), nil
	}
	const from = 5
	need := 0
	for _, s := range strings.Split(m.field.area.Value(), "\n") {
		need += len(wrap(line{{text: s + " "}}, width-from, 0))
	}
	need = min(need, max(1, height-1))
	m.field.area.SetWidth(max(1, width-from))
	m.field.area.SetHeight(need)
	edited := *page
	edited.list = append([]block(nil), page.list...)
	at := &edited.list[edited.cur]
	at.draft = nil
	mark := line{{text: "│ ", fg: m.p.peach}}.render(2, nil)
	for _, s := range area(m.field.area.View(), max(1, width-from), need, m.p.field) {
		at.draft = append(at.draft, planLine{raw: mark + s, from: from - 2})
	}
	out := edited.view(height, width, m.p.cursor, true)
	page.top, page.height = edited.top, edited.height
	cursor := m.field.area.Cursor()
	if cursor != nil {
		_, start, _, _ := edited.span()
		cursor.X += from
		cursor.Y += start + len(at.head) + len(at.body) - edited.top
	}
	return out, cursor
}

func (m *Model) planMotion(k, double string) bool {
	page := m.page()
	page.height = m.contentHeight()
	half := max(1, page.height/2)
	switch k {
	case "j", "down":
		page.move(1)
	case "k", "up":
		page.move(-1)
	case "ctrl+d", "pgdown":
		page.move(half)
	case "ctrl+u", "pgup":
		page.move(-half)
	case "G", "end":
		page.cur = len(page.list)
		page.step(-1)
	case "g", "home":
		if k == "g" && double != "gg" {
			return true
		}
		m.prev = ""
		page.cur, page.top = -1, 0
		page.step(1)
	default:
		return false
	}
	return true
}

func (m *Model) editComment(id string) tea.Cmd {
	d := m.draftOf(id)
	cmd := m.comment(d.Version, d.Text, m.draftSaver(id))
	m.field.inline = true
	return cmd
}

func (m *Model) draftSaver(id string) saver {
	b, slug, revision := m.b, m.data.slug, m.data.plan.View.Plan.Revision
	return func(ctx context.Context, version, text string) (saved, error) {
		comments, err := b.Draft(ctx, slug, plan.Comment{ID: id, Version: version, Revision: revision, Text: text})
		return saved{slug: slug, comments: &comments}, err
	}
}

func (m *Model) dropDraft(id string) tea.Cmd {
	m.prev = ""
	return m.save(&field{version: m.draftOf(id).Version, save: m.draftSaver(id)}, "")
}

func (m *Model) planKey(it api.Item, k, double string) tea.Cmd {
	if m.planMotion(k, double) {
		return nil
	}
	at := m.steps.current()
	switch k {
	case "e":
		if at == nil {
			return nil
		}
		if !at.opens {
			m.say("Nothing to show here", m.p.grey)
			return nil
		}
		m.shown[at.id] = !m.shown[at.id]
		m.noteRev++
	case "E":
		all := true
		for _, b := range m.steps.list {
			all = all && (!b.opens || m.shown[b.id])
		}
		for _, b := range m.steps.list {
			if b.opens {
				m.shown[b.id] = !all
			}
		}
		m.noteRev++
	case "a":
		if !m.canAccept(it) || m.data.problem != "" {
			return nil
		}
		approve := func() tea.Cmd { return m.start(it, api.ActApprove, "") }
		if n := m.draftCount(); n > 0 {
			m.ask = &question{text: "Approve without sending " + plural(n, "comment") + "?", yes: approve}
			return nil
		}
		return approve()
	case "s":
		if !m.can(it, api.ActReplan) {
			return nil
		}
		if m.draftCount() > 0 {
			m.onDrafts, m.drafts = true, blocks{}
			return nil
		}
		return m.edit("Comments", "", func(text string) tea.Cmd {
			if text == "" {
				return nil
			}
			return m.start(it, api.ActReplan, text)
		})
	case "i", "enter":
		if at != nil && m.can(it, api.ActReplan) {
			return m.editComment(at.id)
		}
	case "d":
		if double == "dd" && at != nil && m.can(it, api.ActReplan) && m.draftOf(at.id).Text != "" {
			return m.dropDraft(at.id)
		}
	}
	return nil
}

func (m *Model) draftsKey(it api.Item, k, double string) tea.Cmd {
	if m.planMotion(k, double) {
		return nil
	}
	at := m.drafts.current()
	if at == nil || !m.can(it, api.ActReplan) {
		return nil
	}
	switch k {
	case "s":
		return m.start(it, api.ActReplan, "")
	case "i", "enter":
		return m.editComment(at.id)
	case "l", "right":
		if _, known := m.data.plan.View.Plan.Quote(at.id); known && at.id != plan.General {
			m.steps.find(at.id)
			m.onDrafts = false
		}
	case "d":
		if double == "dd" && m.draftOf(at.id).Text != "" {
			return m.dropDraft(at.id)
		}
	}
	return nil
}

func (m *Model) planHints(it api.Item) (out []hint) {
	at, n := m.page().current(), m.draftCount()
	comment := func(new string) hint {
		if at != nil && m.draftOf(at.id).Text != "" {
			return hint{"i", "change comment"}
		}
		return hint{"i", new}
	}
	back := hint{"h", "back"}
	if m.screen() == screenDrafts {
		if m.can(it, api.ActReplan) {
			out = append(out, hint{"s", "send"}, comment("comment"))
			if at != nil && m.draftOf(at.id).Text != "" {
				out = append(out, hint{"dd", "delete"})
			}
		}
		if at != nil && at.id != plan.General {
			out = append(out, hint{"l", "in the plan"})
		}
		return append(out, back)
	}
	if m.canAccept(it) {
		out = append(out, hint{"a", "approve"})
	}
	if m.can(it, api.ActReplan) {
		if n > 0 {
			out = append(out, hint{"s", plural(n, "draft")})
		} else {
			out = append(out, hint{"s", "send back"})
		}
		out = append(out, comment("comment"))
	}
	if at != nil && at.opens {
		text, what := "show ", "code"
		if strings.HasPrefix(at.id, "req-") {
			what = "details"
		}
		if m.shown[at.id] {
			text = "hide "
		}
		text += what
		out = append(out, hint{"e", text})
	}
	return append(out, back)
}
