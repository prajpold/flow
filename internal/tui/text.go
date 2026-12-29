package tui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/prajpold/flow/internal/termtext"
)

type palette struct {
	text, grey, off, blue, peach, red, green, purple, yellow, turquoise color.Color

	added, removed, addedMore, removedMore, cursor, field, code, focus color.Color
}

func newPalette(dark bool) palette {
	c := func(light, night string) color.Color {
		if dark {
			return lipgloss.Color(night)
		}
		return lipgloss.Color(light)
	}
	return palette{
		text: c("#241f2b", "#e9e5ee"), grey: c("#685f73", "#a89fb3"), off: c("#a097aa", "#6a6175"),
		blue: c("#1f5fbf", "#8fbcff"), peach: c("#a34a12", "#ffb68a"), red: c("#b3223c", "#ff8d97"),
		green: c("#1c7340", "#8fd6a4"), purple: c("#7440c4", "#c6a5ff"), yellow: c("#8a6100", "#f0d27a"),
		turquoise: c("#0b6f80", "#7fd9e0"),
		added:     c("#e2f3e7", "#20302a"), removed: c("#fbe4e7", "#3a232c"),
		addedMore: c("#bfe5ca", "#2f5a42"), removedMore: c("#f5bcc4", "#6b2f3e"),
		cursor: c("#dcd5e6", "#3b3446"), field: c("#ece8f1", "#2d2835"),
		code: c("#f1eef5", "#26222d"), focus: c("#f8e9bd", "#4a4028"),
	}
}

type span struct {
	text string
	fg   color.Color
	bold bool
	bg   color.Color
}

type line []span

func clean(s string) string {
	s = strings.ReplaceAll(termtext.Strip(s), "\t", "    ")
	return strings.ReplaceAll(s, "\n", " ")
}

func cleanLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(termtext.Strip(s), "\t", "    "), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func plain(lines []string, i int) string {
	if i >= len(lines) {
		return ""
	}
	return ansi.Strip(lines[i])
}

func (l line) width() int {
	n := 0
	for _, s := range l {
		n += ansi.StringWidth(s.text)
	}
	return n
}

func (l line) cut(width int) line {
	if l.width() <= width {
		return l
	}
	if width <= 0 {
		return nil
	}
	var out line
	left := width - 1
	for _, s := range l {
		w := ansi.StringWidth(s.text)
		if w > left {
			s.text = ansi.Truncate(s.text, left, "") + "…"
			return append(out, s)
		}
		out, left = append(out, s), left-w
	}
	return out
}

func (l line) render(width int, bg color.Color) string {
	l = l.cut(width)
	var b strings.Builder
	for _, s := range l {
		if s.text == "" {
			continue
		}
		style := lipgloss.NewStyle().Bold(s.bold)
		if s.fg != nil {
			style = style.Foreground(s.fg)
		}
		if back := s.bg; back != nil {
			style = style.Background(back)
		} else if bg != nil {
			style = style.Background(bg)
		}
		b.WriteString(style.Render(s.text))
	}
	if gap := width - l.width(); gap > 0 {
		style := lipgloss.NewStyle()
		if bg != nil {
			style = style.Background(bg)
		}
		b.WriteString(style.Render(strings.Repeat(" ", gap)))
	}
	return b.String()
}

func both(left, right line, width int) line {
	gap := width - left.width() - right.width()
	if gap < 2 {
		left = left.cut(max(0, width-right.width()-2))
		gap = width - left.width() - right.width()
	}
	if gap < 0 {
		return right.cut(width)
	}
	return append(append(append(line{}, left...), span{text: strings.Repeat(" ", gap)}), right...)
}

func wrap(l line, width, indent int) []line {
	width = max(width, 4)
	if indent >= width/2 {
		indent = 0
	}
	var out []line
	for {
		if l.width() <= width {
			return append(out, l)
		}
		head, rest := split(l, width, indent > 0 && len(out) > 0, indent)
		out = append(out, head)
		l = append(line{{text: strings.Repeat(" ", indent)}}, rest...)
	}
}

func split(l line, width int, indented bool, indent int) (head, rest line) {
	var plain strings.Builder
	for _, s := range l {
		plain.WriteString(s.text)
	}
	text := plain.String()
	first := ansi.Truncate(text, width, "")
	at := len(first)
	if at < len(text) && text[at] != ' ' {
		from := 0
		if indented {
			from = indent
		} else {
			from = len(text) - len(strings.TrimLeft(text, " "))
		}
		if i := strings.LastIndex(first, " "); i > from {
			at = i
		}
	}
	if at == 0 {
		g, _ := ansi.FirstGraphemeCluster(text, ansi.GraphemeWidth)
		at = len(g)
	}
	head, rest = divide(l, at)
	for len(rest) > 0 {
		rest[0].text = strings.TrimLeft(rest[0].text, " ")
		if rest[0].text != "" {
			break
		}
		rest = rest[1:]
	}
	return head, rest
}

func divide(l line, at int) (head, rest line) {
	pos := 0
	for _, s := range l {
		end := pos + len(s.text)
		switch {
		case end <= at:
			head = append(head, s)
		case pos >= at:
			rest = append(rest, s)
		default:
			a, b := s, s
			a.text, b.text = s.text[:at-pos], s.text[at-pos:]
			head, rest = append(head, a), append(rest, b)
		}
		pos = end
	}
	return head, rest
}

func breakCode(l line, first, more int) (out []line) {
	for width := first; ; width = more {
		if l.width() <= width {
			return append(out, l)
		}
		var plain strings.Builder
		for _, s := range l {
			plain.WriteString(s.text)
		}
		text := plain.String()
		at := len(ansi.Truncate(text, width, ""))
		if i := strings.LastIndexAny(text[:min(at+1, len(text))], " .,("); i > at/2 {
			at = i
		}
		if at == 0 {
			g, _ := ansi.FirstGraphemeCluster(text, ansi.GraphemeWidth)
			at = len(g)
		}
		var head line
		head, l = divide(l, at)
		out = append(out, head)
	}
}

type pager struct{ cur, top int }

func (p *pager) fit(count, height int, size func(int) int) {
	p.cur = max(0, min(p.cur, count-1))
	p.top = max(0, min(p.top, p.cur))
	used := 0
	for i := p.cur; i >= p.top; i-- {
		used += size(i)
		if used > height && i < p.cur {
			p.top = i + 1
			return
		}
	}
	for p.top > 0 {
		rest := 0
		for i := p.top - 1; i < count && rest <= height; i++ {
			rest += size(i)
		}
		if rest > height {
			return
		}
		p.top--
	}
}
