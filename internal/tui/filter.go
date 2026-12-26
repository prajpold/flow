package tui

import (
	"slices"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/text/unicode/norm"

	"github.com/prajpold/flow/internal/api"
)

var states = []struct {
	key   string
	group api.Group
	sign  string
}{
	{"b", api.GroupBlocked, "●"},
	{"w", api.GroupWorking, "◐"},
	{"i", api.GroupIdle, "○"},
	{"d", api.GroupDone, "✓"},
}

type filter struct {
	group  api.Group
	query  string
	typing bool
}

type finder struct {
	filter
	sel string
	top int
}

var strokes = strings.NewReplacer("\u0142", "l", "\u0141", "l", "\u00f8", "o", "\u00d8", "o", "\u0111", "d", "\u0110", "d", "\u0131", "i", "\u00df", "s")

func fold(s string) (out []rune, from []int) {
	at := 0
	for _, r := range s {
		for _, one := range strokes.Replace(norm.NFKD.String(string(r))) {
			if !unicode.Is(unicode.Mn, one) {
				out, from = append(out, unicode.ToLower(one)), append(from, at)
			}
		}
		at++
	}
	return out, from
}

func folded(s string) string {
	out, _ := fold(s)
	return string(out)
}

func (f filter) words() []string { return strings.Fields(folded(f.query)) }

func (m *Model) matches(it api.Item, f filter) bool {
	if f.group != "" && it.Group != f.group {
		return false
	}
	words := f.words()
	if len(words) == 0 {
		return true
	}
	status, _ := m.status(it)
	parts := []string{it.Name, it.Label, it.State.Branch, status}
	for _, r := range it.State.Repos {
		parts = append(parts, r.Name)
	}
	all := folded(strings.Join(parts, "\n"))
	return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(all, w) })
}

func inOrder(letters, name []rune) bool {
	for _, r := range name {
		if len(letters) > 0 && letters[0] == r {
			letters = letters[1:]
		}
	}
	return len(letters) == 0
}

func (m *Model) filtered(f filter) (out []string) {
	for _, id := range m.order {
		if it, ok := m.item(id); ok && m.matches(it, f) {
			out = append(out, id)
		}
	}
	return out
}

func (m *Model) found() []string {
	f := m.find.filter
	out := m.filtered(f)
	if len(out) > 0 || strings.TrimSpace(f.query) == "" {
		return out
	}
	letters := []rune(strings.Join(f.words(), ""))
	for _, id := range m.filtered(filter{group: f.group}) {
		it, _ := m.item(id)
		if name, _ := fold(it.Name); inOrder(letters, name) {
			out = append(out, id)
		}
	}
	return out
}

func (m *Model) marked(name string, f filter, base span) line {
	letters := []rune(name)
	hit := make([]bool, len(letters))
	text, from := fold(name)
	for _, w := range f.words() {
		word := []rune(w)
		for i := 0; i+len(word) <= len(text); i++ {
			if slices.Equal(text[i:i+len(word)], word) {
				for _, at := range from[i : i+len(word)] {
					hit[at] = true
				}
			}
		}
	}
	var out line
	for i := 0; i < len(letters); {
		j := i + 1
		for j < len(letters) && hit[j] == hit[i] {
			j++
		}
		one := base
		if one.text = string(letters[i:j]); hit[i] {
			one.fg, one.bold = m.p.yellow, true
		}
		out, i = append(out, one), j
	}
	return out
}

func (f *filter) toggle(g api.Group) {
	if f.group == g {
		g = ""
	}
	f.group = g
}

func (f *filter) next() {
	at := slices.IndexFunc(states, func(s struct {
		key   string
		group api.Group
		sign  string
	}) bool {
		return s.group == f.group
	})
	if at++; at == len(states) {
		f.group = ""
		return
	}
	f.group = states[at].group
}

func (f *filter) erase() {
	if r := []rune(f.query); len(r) > 0 {
		f.query = string(r[:len(r)-1])
	}
}

func (m *Model) searchLine(f filter, n, width int, typing bool) line {
	query := f.query
	if typing {
		query += "▏"
	}
	left := line{{text: " / ", fg: m.p.yellow, bold: true}, {text: clean(query), fg: m.p.text}}
	l := both(left, line{{text: plural(n, "task") + " ", fg: m.p.grey}}, width)
	l = pad(l, width)
	for i := range l {
		l[i].bg = m.p.field
	}
	return l
}

func (m *Model) openFinder() {
	at := m.open
	if at == "" && !m.making {
		at = m.sel
	}
	m.find = &finder{sel: at}
	m.keepFound()
}

func (m *Model) keepFound() {
	list := m.found()
	if slices.Contains(list, m.find.sel) {
		return
	}
	m.find.sel = ""
	if len(list) > 0 {
		m.find.sel = list[0]
	}
}

func moved(list []string, sel string, by int) string {
	if len(list) == 0 {
		return ""
	}
	return list[max(0, min(len(list)-1, slices.Index(list, sel)+by))]
}

func (m *Model) findKey(k string, msg tea.KeyPressMsg) tea.Cmd {
	f, list := m.find, m.found()
	switch k {
	case "esc":
		m.find = nil
		return nil
	case "enter":
		if f.sel == "" {
			return nil
		}
		m.find, m.help, m.making = nil, false, false
		m.draft.Blur()
		return m.openTask(f.sel)
	case "tab":
		f.next()
	case "down", "ctrl+j", "ctrl+n":
		f.sel = moved(list, f.sel, 1)
	case "up", "ctrl+k", "ctrl+p":
		f.sel = moved(list, f.sel, -1)
	case "backspace":
		f.erase()
		f.sel = ""
	default:
		if msg.Text == "" {
			return nil
		}
		f.query += clean(msg.Text)
		f.sel = ""
	}
	m.keepFound()
	return nil
}

func (m *Model) searchKey(k string, msg tea.KeyPressMsg) tea.Cmd {
	f := &m.filter
	switch k {
	case "esc":
		f.query, f.typing = "", false
	case "enter":
		f.typing = false
	case "down", "ctrl+n":
		m.sel = moved(m.slugs, m.sel, 1)
	case "up", "ctrl+p":
		m.sel = moved(m.slugs, m.sel, -1)
	case "backspace":
		if f.query == "" {
			f.typing = false
		}
		f.erase()
	default:
		if msg.Text == "" {
			return nil
		}
		f.query += clean(msg.Text)
	}
	m.arrange()
	return nil
}

func (m *Model) finderView(under []string, height int) []string {
	list := m.found()
	wide := m.w >= 70
	w := m.width()
	if wide {
		w = min(w, 86)
	}
	rows := max(1, min(len(m.order), height-6))
	from := max(0, (height-rows-4)/2)
	left := (m.width() - w) / 2
	at := max(0, slices.Index(list, m.find.sel))
	if at >= m.find.top+rows {
		m.find.top = at - rows + 1
	}
	m.find.top = max(0, min(m.find.top, at, len(list)-rows))
	box := []line{nil, m.searchLine(m.find.filter, len(list), w, true), nil}
	for i := range rows {
		n := m.find.top + i
		if n >= len(list) {
			if len(list) == 0 && i == 0 {
				box = append(box, line{{text: "  No tasks", fg: m.p.grey}})
				continue
			}
			box = append(box, nil)
			continue
		}
		it, _ := m.item(list[n])
		text, c := m.status(it)
		right := line{{text: text + "  ", fg: c}}
		if wide {
			right = append(append(m.bar(it), span{text: "  "}), pad(line{{text: text, fg: c}}, 24)...)
		}
		l := append(line{{text: "  "}, m.mark(it), {text: " "}}, m.marked(it.Name, m.find.filter, span{fg: m.p.text})...)
		box = append(box, pad(append(pad(l, max(1, w-right.width()-2)), append(line{{text: "  "}}, right...)...), w))
	}
	box = append(box, nil)
	out := make([]string, 0, height)
	for i := range height {
		before := line{{text: plain(under, i), fg: m.p.off}}
		if i < from || i >= from+len(box) {
			out = append(out, before.render(m.width(), nil))
			continue
		}
		bg := m.p.field
		if n := i - from - 3 + m.find.top; i-from >= 3 && i-from < 3+rows && n < len(list) && list[n] == m.find.sel {
			bg = m.p.cursor
		}
		out = append(out, strings.Repeat(" ", left)+pad(box[i-from], w).render(w, bg))
	}
	return out
}
