package tui

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/prajpold/flow/internal/api"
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
	return m.openField(&field{label: label, send: send}, text)
}

func (m *Model) comment(version, text string, save saver) tea.Cmd {
	return m.openField(&field{label: "Comment", version: version, save: save}, text)
}

func (m *Model) openField(f *field, text string) tea.Cmd {
	f.area = m.newArea()
	m.field = f
	m.field.area.SetWidth(m.width())
	m.field.area.SetHeight(2)
	m.field.area.SetValue(text)
	m.notice = ""
	return m.field.area.Focus()
}

func (m *Model) typed(msg tea.Msg) tea.Cmd {
	paste, pasted := msg.(tea.PasteMsg)
	if pasted {
		m.leader = false
	}
	switch {
	case m.ask != nil:
		return nil
	case m.find != nil:
		if pasted {
			m.find.query += clean(paste.Content)
			m.keepFound()
		}
		return nil
	case m.help:
		return nil
	case m.filter.typing && m.screen() == screenList:
		if pasted {
			m.filter.query += clean(paste.Content)
			m.arrange()
		}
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
	if k == "ctrl+c" {
		return m.askQuit()
	}
	if k == "ctrl+r" && m.over.Link.Down {
		m.b.Reconnect()
		return nil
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
	if m.find != nil {
		return m.findKey(k, msg)
	}
	on := m.screen()
	writing := m.making || on == screenList && m.filter.typing
	if m.leader {
		m.leader = false
		switch k {
		case "space":
			m.openFinder()
			return nil
		case "d":
			m.help, m.making = false, false
			m.back()
			return nil
		case "esc":
			return nil
		}
	}
	if k == "space" && (!writing || m.help) {
		m.leader, m.prev = true, ""
		return nil
	}
	if m.help {
		m.help = false
		return nil
	}
	m.notice = ""
	if m.making {
		return m.newKey(k, msg)
	}
	if writing {
		return m.searchKey(k, msg)
	}
	double := m.prev + k
	m.prev = ""
	if k == "g" || k == "d" && on != screenList {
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
		if f.saving {
			return nil
		}
		text := strings.TrimSpace(f.area.Value())
		if f.save != nil {
			return m.save(f, text)
		}
		m.field = nil
		return f.send(text)
	default:
		return m.typed(msg)
	}
	return nil
}

func (m *Model) askQuit() tea.Cmd {
	if f := m.field; f != nil && f.save != nil && strings.TrimSpace(f.area.Value()) != "" && (f.unsaved || m.over.Link.Down) {
		m.find, m.help, m.leader = nil, false, false
		m.ask = &question{text: "Close flow?", warnings: []string{"your comment is not saved and will be lost"}, yes: func() tea.Cmd { return tea.Quit }}
		return nil
	}
	return tea.Quit
}

func (m *Model) openTask(id string) tea.Cmd {
	it, ok := m.item(id)
	if !ok {
		return nil
	}
	m.back()
	m.open, m.phase = id, it.State.Phase
	if m.screen() != screenList {
		m.sel = id
	}
	return tea.Batch(m.load(true), m.spinner())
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
		return m.openTask(m.sel)
	case "/":
		m.filter.typing = true
	case "a":
		m.filter = filter{}
		m.arrange()
	case "esc":
		if m.filter.query != "" {
			m.filter.query = ""
		} else {
			m.filter.group = ""
		}
		m.arrange()
	case "x", "r", "X":
		it, ok := m.item(m.sel)
		switch {
		case !ok:
		case k == "x":
			return m.interrupt(it)
		case k == "X":
			return m.remove(it)
		case it.State.Stopped():
			return m.start(it, api.ActRetry, "")
		}
	}
	for _, s := range states {
		if k == s.key {
			m.filter.toggle(s.group)
			m.arrange()
		}
	}
	return nil
}

func (m *Model) newKey(k string, msg tea.KeyPressMsg) tea.Cmd {
	switch k {
	case "esc":
		if m.pick != "" {
			m.pick = ""
			return nil
		}
		m.making = false
		m.draft.Blur()
		return nil
	case "enter":
		return m.create()
	case "tab", "shift+tab":
		m.onRepos, m.pick = !m.onRepos, ""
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
		if r := []rune(m.pick); len(r) > 0 {
			m.pick = string(r[:len(r)-1])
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
			m.pick, m.pickAt = m.pick+text, 0
		}
	}
	return nil
}

func (m *Model) taskKey(k, double string) tea.Cmd {
	it, _ := m.item(m.open)
	on := m.screen()
	switch k {
	case "h", "esc", "left", "q":
		if on == screenDrafts {
			m.onDrafts = false
			return nil
		}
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
			m.log = !m.log
			return m.followLog()
		case "x":
			return m.interrupt(it)
		}
	case screenStuck:
		switch k {
		case "r":
			return m.start(it, api.ActRetry, "")
		case "i":
			if m.canHint(it) {
				label := "Hint"
				if b := it.State.Blocked; b != nil && b.Reason == api.AgentPaused {
					label = "Answer"
				}
				return m.edit(label, "", func(text string) tea.Cmd {
					if text == "" {
						return nil
					}
					return m.start(it, api.ActRetry, text)
				})
			}
		case "l", "enter", "right":
			if !it.State.Allows(api.ActReview) {
				return nil
			}
			m.peek = true
			return m.load(false)
		}
	case screenPlan, screenDrafts:
		if !m.data.loaded || m.data.slug != m.open {
			return nil
		}
		if on == screenDrafts {
			return m.draftsKey(it, k, double)
		}
		return m.planKey(it, k, double)
	case screenCode:
		if !m.data.loaded || m.data.slug != m.open || m.motion(&m.body, k, double) {
			return nil
		}
		return m.reviewKey(it, k, double)
	}
	return nil
}

func (m *Model) canHint(it api.Item) bool {
	return !it.State.Unprepared && (m.canRetry(it) || m.can(it, api.ActRework))
}

func (m *Model) canAccept(it api.Item) bool {
	if m.screen() == screenPlan {
		return m.can(it, api.ActApprove)
	}
	return m.can(it, api.ActDone) || m.can(it, api.ActMerge)
}

func (m *Model) reviewKey(it api.Item, k, double string) tea.Cmd {
	const back = api.ActRework
	switch k {
	case "J", "K":
		if m.data.code != nil {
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
		return m.preview(it)
	case "s":
		if !m.can(it, back) {
			return nil
		}
		if len(m.data.notes) > 0 {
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
			note := m.data.notes[r.notes[0]]
			return m.save(&field{version: note.Version, save: m.noteSaver(note)}, "")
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
	note := api.Note{ID: rand.Text()}
	if len(target.notes) > 0 {
		note = m.data.notes[target.notes[0]]
	}
	if target.line > 0 {
		note.Line, note.Quote, note.Old = target.line, target.quote, target.old
		f := m.data.code.files[m.file]
		note.Repo, note.File = m.data.code.repo(f), f.name
	}
	return m.comment(note.Version, note.Text, m.noteSaver(note))
}

func (m *Model) noteSaver(note api.Note) saver {
	b, slug := m.b, m.data.slug
	return func(ctx context.Context, version, text string) (saved, error) {
		note.Version, note.Text = version, text
		notes, err := b.SaveNote(ctx, slug, note)
		return saved{slug: slug, notes: &notes}, err
	}
}

func (m *Model) save(f *field, text string) tea.Cmd {
	if text == "" && f.version == "" {
		m.field = nil
		return nil
	}
	f.saving, m.notice = true, ""
	version, ctx := f.version, m.ctx
	return m.background(func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveWithin)
		defer cancel()
		result, err := f.save(ctx, version, text)
		return savedMsg{field: f, saved: result, err: err}
	})
}

func (m *Model) saved(msg savedMsg) tea.Cmd {
	f, open := msg.field, m.field == msg.field
	f.saving = false
	if msg.err == nil {
		if open {
			m.field = nil
		}
		if msg.saved.slug != m.data.slug {
			return nil
		}
		if msg.saved.notes != nil {
			m.data.notes = *msg.saved.notes
		}
		if msg.saved.comments != nil {
			m.data.plan.View.Comments = *msg.saved.comments
			m.onDrafts = m.onDrafts && m.draftCount() > 0
		}
		m.noteRev++
		m.dataSeq++
		return nil
	}
	var refused *api.Error
	switch {
	case !errors.As(msg.err, &refused) || refused.Current == nil:
		f.unsaved = true
		m.notice = "The comment is not saved: " + clean(msg.err.Error())
		if open {
			m.notice += ". Press enter to try again."
		}
	case refused.Current.Gone:
		f.version = ""
		m.notice = "This comment was deleted in another window. Enter saves yours again, esc drops it."
	default:
		f.version = refused.Current.Version
		m.notice = "This comment was changed in another window to: " + clean(strings.Join(strings.Fields(refused.Current.Text), " "))
		if open {
			m.notice += ". Enter saves yours instead, esc keeps the other one."
		}
	}
	return m.load(true)
}
