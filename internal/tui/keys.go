package tui

import (
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/prajpold/flow/internal/state"
)

func (m *Model) newArea() textarea.Model {
	a := textarea.New()
	a.Prompt, a.Placeholder = "", ""
	a.ShowLineNumbers = false
	a.CharLimit, a.MaxHeight = 0, 0
	a.EndOfBufferCharacter = ' '
	a.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"))
	a.KeyMap.Paste = key.NewBinding()
	a.KeyMap.CopySelection = key.NewBinding()
	a.SetVirtualCursor(false)
	m.style(&a)
	return a
}

func (m *Model) style(a *textarea.Model) {
	base := lipgloss.NewStyle().Foreground(m.p.text).Background(m.p.field)
	one := textarea.StyleState{
		Base: base, Text: base, CursorLine: base, EndOfBuffer: base, Placeholder: base, Prompt: base,
		LineNumber: base, CursorLineNumber: base, Selection: base.Background(m.p.cursor),
	}
	s := a.Styles()
	s.Focused, s.Blurred = one, one
	s.Cursor.Color = m.p.text
	a.SetStyles(s)
}

func (m *Model) edit(label, text string, send func(string) tea.Cmd) tea.Cmd {
	m.field = &field{label: label, area: m.newArea(), send: send}
	m.field.area.SetWidth(m.width())
	m.field.area.SetHeight(2)
	m.field.area.SetValue(text)
	m.notice = ""
	return m.field.area.Focus()
}

func (m *Model) typed(msg tea.Msg) tea.Cmd {
	if m.quitting || m.ask != nil || m.help {
		return nil
	}
	var cmd tea.Cmd
	switch {
	case m.field != nil:
		m.field.area, cmd = m.field.area.Update(msg)
	case m.making && !m.onRepos:
		m.draft, cmd = m.draft.Update(msg)
	}
	return cmd
}

func (m *Model) key(msg tea.KeyPressMsg) tea.Cmd {
	k := msg.String()
	if m.quitting {
		return nil
	}
	if m.help {
		m.help = false
		return nil
	}
	if k == "ctrl+c" {
		return m.askQuit()
	}
	if m.ask != nil {
		switch k {
		case "y":
			yes := m.ask.yes
			m.ask = nil
			return yes()
		case "n", "esc", "h", "q":
			m.ask = nil
		}
		return nil
	}
	if m.field != nil {
		return m.fieldKey(k, msg)
	}
	m.notice = ""
	if m.making {
		return m.newKey(k, msg)
	}
	double := m.prev + k
	m.prev = ""
	if k == "g" || k == "d" {
		m.prev = k
	}
	if k == "?" {
		m.help = true
		return nil
	}
	m.build()
	if m.screen() == screenList {
		return m.listKey(k, double)
	}
	return m.taskKey(k, double)
}

func (m *Model) fieldKey(k string, msg tea.KeyPressMsg) tea.Cmd {
	switch k {
	case "esc":
		m.field = nil
	case "enter":
		f := m.field
		m.field = nil
		return f.send(strings.TrimSpace(f.area.Value()))
	default:
		return m.typed(msg)
	}
	return nil
}

func (m *Model) askQuit() tea.Cmd {
	n := 0
	for _, j := range m.jobs {
		if j.cancel != nil {
			n++
		}
	}
	if n == 0 {
		return m.quit()
	}
	m.help = false
	text := plural(n, "task") + " will be interrupted"
	m.ask = &question{text: "Quit?", warnings: []string{text}, yes: m.quit}
	return nil
}

func (m *Model) motion(r *rows, k, double string) bool {
	half := max(1, m.contentHeight()/2)
	switch k {
	case "j", "down":
		r.move(1)
	case "k", "up":
		r.move(-1)
	case "ctrl+d", "pgdown":
		r.move(half)
	case "ctrl+u", "pgup":
		r.move(-half)
	case "G", "end":
		r.end(true)
	case "home":
		r.end(false)
	case "g":
		if double == "gg" {
			m.prev = ""
			r.end(false)
		}
	default:
		return false
	}
	return true
}

func (m *Model) listKey(k, double string) tea.Cmd {
	if m.motion(&m.list, k, double) {
		if r := m.list.current(); r != nil {
			m.sel = r.quote
		}
		return nil
	}
	switch k {
	case "q":
		return m.askQuit()
	case "o":
		m.making, m.onRepos = true, false
		if len(m.picked) == 0 {
			m.defaultRepos()
		}
		return tea.Batch(m.draft.Focus(), m.loadRepos())
	case "l", "enter", "right":
		it, ok := m.item(m.sel)
		if !ok {
			return nil
		}
		m.back()
		m.open, m.phase = m.sel, it.State.Phase
		return tea.Batch(m.load(true), m.spinner())
	}
	return nil
}

func (m *Model) newKey(k string, msg tea.KeyPressMsg) tea.Cmd {
	switch k {
	case "esc":
		if m.filter != "" {
			m.filter = ""
			return nil
		}
		m.making = false
		m.draft.Blur()
		return nil
	case "enter":
		return m.create()
	case "tab", "shift+tab":
		m.onRepos, m.filter = !m.onRepos, ""
		if m.onRepos {
			m.draft.Blur()
			return nil
		}
		return m.draft.Focus()
	}
	if !m.onRepos {
		return m.typed(msg)
	}
	list := m.repos()
	m.pickAt = max(0, min(m.pickAt, len(list)-1))
	switch k {
	case "left", "up":
		m.pickAt = max(0, m.pickAt-1)
	case "right", "down":
		m.pickAt = max(0, min(len(list)-1, m.pickAt+1))
	case "backspace":
		if r := []rune(m.filter); len(r) > 0 {
			m.filter = string(r[:len(r)-1])
		}
	case "space":
		if len(list) == 0 {
			return nil
		}
		r := list[m.pickAt]
		if r.Refusal != "" {
			m.notice = clean(r.Repository.FullName() + ": " + r.Refusal)
			return nil
		}
		if i := slices.Index(m.picked, r.ID); i >= 0 {
			m.picked = slices.Delete(slices.Clone(m.picked), i, i+1)
		} else {
			m.picked = append(slices.Clone(m.picked), r.ID)
		}
	default:
		if text := clean(msg.Text); text != "" {
			m.filter, m.pickAt = m.filter+text, 0
		}
	}
	return nil
}

func (m *Model) taskKey(k, double string) tea.Cmd {
	it, _ := m.item(m.open)
	on := m.screen()
	switch k {
	case "h", "esc", "left", "q":
		if on == screenCode && m.peek {
			m.peek = false
			return nil
		}
		m.back()
		return nil
	}
	switch on {
	case screenProgress:
		switch k {
		case "L":
			m.log, m.logText = !m.log, ""
			return m.loadLog()
		case "x":
			return m.interrupt(it)
		}
	case screenStuck:
		switch k {
		case "r":
			return m.start(it, state.ActResume, "")
		case "i":
			if m.canHint(it) {
				return m.edit("Hint", "", func(text string) tea.Cmd {
					if text == "" {
						return nil
					}
					return m.start(it, state.ActResume, text)
				})
			}
		case "l", "enter", "right":
			if it.State.Phase == state.Idle {
				return nil
			}
			m.peek = true
			return m.load(false)
		}
	case screenPlan, screenCode:
		if !m.data.loaded || m.data.slug != m.open || m.motion(&m.body, k, double) {
			return nil
		}
		return m.reviewKey(it, k, double)
	}
	return nil
}

func (m *Model) canHint(it Item) bool {
	return m.can(it, state.ActResume) || m.can(it, state.ActResetLoops) || m.can(it, state.ActRework)
}

func (m *Model) interrupt(it Item) tea.Cmd {
	m.say("Interrupting", m.p.grey)
	if j, ok := m.jobs[m.open]; ok && j.cancel != nil {
		j.cancel()
		return nil
	}
	if err := m.b.Cancel(it.State.Slug); err != nil {
		m.fail(it.Name, err)
	}
	return nil
}

func (m *Model) sendAction() state.Action {
	if m.screen() == screenPlan {
		return state.ActReplan
	}
	return state.ActRework
}

func (m *Model) canAccept(it Item) bool {
	if m.screen() == screenPlan {
		return m.can(it, state.ActApprove)
	}
	return m.can(it, state.ActDone) || m.can(it, state.ActMerge)
}

func (m *Model) reviewKey(it Item, k, double string) tea.Cmd {
	onCode := m.screen() == screenCode
	back := m.sendAction()
	switch k {
	case "J", "K":
		if onCode && m.data.code != nil {
			step := 1
			if k == "K" {
				step = -1
			}
			next := max(0, min(m.file+step, len(m.data.code.files)-1))
			if next != m.file {
				m.fileCur[m.fileKey()] = m.body.pager
				m.file = next
				m.body = rows{pager: m.fileCur[m.fileKey()]}
			}
		}
	case "a":
		if !m.canAccept(it) || m.data.problem != "" {
			return nil
		}
		if onCode {
			return m.preview(it)
		}
		if n := m.noteCount(false); n > 0 {
			m.ask = &question{text: "approve plan?", warnings: []string{plural(n, "note") + " not sent"},
				yes: func() tea.Cmd { return m.start(it, state.ActApprove, "") }}
			return nil
		}
		return m.start(it, state.ActApprove, "")
	case "s":
		if !m.can(it, back) {
			return nil
		}
		if m.noteCount(onCode) > 0 {
			return m.start(it, back, "")
		}
		return m.edit("Notes", "", func(text string) tea.Cmd {
			if text == "" {
				return nil
			}
			return m.start(it, back, text)
		})
	case "i", "enter":
		if m.can(it, back) {
			return m.editNote()
		}
	case "d":
		if r := m.body.current(); double == "dd" && r != nil && len(r.notes) > 0 && m.can(it, back) {
			m.prev = ""
			m.saveNotes(slices.Delete(slices.Clone(m.data.notes), r.notes[0], r.notes[0]+1))
		}
	}
	return nil
}

func (m *Model) fileKey() string {
	f := m.data.code.files[m.file]
	return m.data.code.repo(f) + "\x00" + f.name
}

func (m *Model) editNote() tea.Cmd {
	r := m.body.current()
	if r == nil {
		return nil
	}
	target := *r
	note, at := state.Note{}, -1
	if len(target.notes) > 0 {
		at = target.notes[0]
		note = m.data.notes[at]
	}
	if target.line > 0 {
		note.Line, note.Quote, note.Old = target.line, target.quote, target.old
		if m.screen() == screenCode {
			f := m.data.code.files[m.file]
			note.Repo, note.File = m.data.code.repo(f), f.name
		}
	}
	return m.edit("Note", note.Text, func(text string) tea.Cmd {
		notes := slices.Clone(m.data.notes)
		note.Text = text
		switch {
		case text == "" && at >= 0:
			notes = slices.Delete(notes, at, at+1)
		case text == "":
		case at >= 0:
			notes[at] = note
		default:
			notes = append(notes, note)
		}
		m.saveNotes(notes)
		return nil
	})
}

func (m *Model) saveNotes(notes []state.Note) {
	if err := m.b.SaveNotes(m.data.slug, notes); err != nil {
		m.notice = clean(err.Error())
		return
	}
	m.data.notes = notes
	m.noteRev++
	m.dataSeq++
}
