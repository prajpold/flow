package tui

import (
	"image/color"
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/prajpold/flow/internal/state"
)

type row struct {
	lines []line
	pick  bool
	bg    color.Color
	line  int
	quote string
	old   bool
	notes []int
}

type rows struct {
	list []row
	pager
}

func (r *rows) set(list []row) {
	r.list = list
	r.cur = max(0, min(r.cur, len(list)-1))
	if len(list) > 0 && !list[r.cur].pick {
		if !r.move(1) {
			r.move(-1)
		}
	}
}

func (r *rows) move(by int) bool {
	step := 1
	if by < 0 {
		step = -1
	}
	moved := false
	for i := r.cur + step; i >= 0 && i < len(r.list) && by != 0; i += step {
		if r.list[i].pick {
			r.cur, moved, by = i, true, by-step
		}
	}
	return moved
}

func (r *rows) end(last bool) {
	if last {
		r.cur = len(r.list)
		r.move(-1)
		return
	}
	r.cur, r.top = -1, 0
	r.move(1)
	r.cur = max(r.cur, 0)
}

func (r *rows) current() *row {
	if r.cur < 0 || r.cur >= len(r.list) || !r.list[r.cur].pick {
		return nil
	}
	return &r.list[r.cur]
}

func (r *rows) view(height, width int, cursor color.Color) []string {
	if height <= 0 || len(r.list) == 0 {
		return nil
	}
	r.fit(len(r.list), height, func(i int) int { return len(r.list[i].lines) })
	first := true
	for i := range r.cur {
		first = first && !r.list[i].pick
	}
	if first {
		used := 0
		for i := 0; i <= r.cur; i++ {
			used += len(r.list[i].lines)
		}
		if used <= height {
			r.top = 0
		}
	}
	var out []string
	for i := r.top; i < len(r.list) && len(out) < height; i++ {
		bg := r.list[i].bg
		if i == r.cur && r.list[i].pick {
			bg = cursor
		}
		for _, l := range r.list[i].lines {
			if len(out) < height {
				out = append(out, l.render(width, bg))
			}
		}
	}
	return out
}

var (
	heading = regexp.MustCompile(`^\s{0,3}#{1,6}\s+(.*?)\s*#*\s*$`)
	bullet  = regexp.MustCompile(`^(\s*)([-*+]|\d+[.)])(\s+)`)
	fence   = regexp.MustCompile("^\\s*(```|~~~)")
)

func planRows(text string, notes []state.Note, width int, p palette) []row {
	var out []row
	code := false
	lines := cleanLines(text)
	at := attach(notes, len(lines), func(n state.Note) (int, bool) {
		i := n.Line - 1
		return i, i >= 0 && i < len(lines) && lines[i] == n.Quote
	}, func(n state.Note) bool { return n.File == "" })
	for i, s := range lines {
		r := row{line: i + 1, quote: s, pick: strings.TrimSpace(s) != "", notes: at[i]}
		marker := bullet.FindStringSubmatch(s)
		title := heading.FindStringSubmatch(s)
		switch {
		case fence.MatchString(s):
			code = !code
			r.lines = wrap(line{{text: s, fg: p.grey}}, width, 0)
		case !code && title != nil:
			r.pick = len(r.notes) > 0
			r.lines = wrap(line{{text: title[1], fg: p.purple, bold: true}}, width, 0)
		case !code && marker != nil:
			r.lines = wrap(line{{text: marker[1]}, {text: marker[2], fg: p.yellow}, {text: marker[3]},
				{text: s[len(marker[0]):], fg: p.text}}, width, line{{text: marker[0]}}.width())
		default:
			r.lines = wrap(line{{text: s, fg: p.text}}, width, len(s)-len(strings.TrimLeft(s, " ")))
		}
		out = append(out, r)
		out = append(out, noteRows(notes, at[i], func(n state.Note) bool { return n.Quote != s || n.Line != i+1 }, width, p)...)
	}
	return out
}

func attach(notes []state.Note, count int, find func(state.Note) (int, bool), mine func(state.Note) bool) map[int][]int {
	at := map[int][]int{}
	for i, n := range notes {
		if count == 0 || !mine(n) {
			continue
		}
		where, _ := find(n)
		where = max(0, min(where, count-1))
		at[where] = append(at[where], i)
	}
	return at
}

func noteRows(notes []state.Note, at []int, outdated func(state.Note) bool, width int, p palette) []row {
	var out []row
	for _, i := range at {
		n := notes[i]
		var r row
		if outdated(n) {
			where := "outdated: "
			if n.File != "" {
				where = "outdated, " + clean(n.File) + ": "
			}
			r.lines = append(r.lines, wrap(line{{text: where + clean(n.Quote), fg: p.grey}}, width-4, 0)...)
		}
		for _, s := range cleanLines(n.Text) {
			r.lines = append(r.lines, wrap(line{{text: s, fg: p.text}}, width-4, 0)...)
		}
		for j := range r.lines {
			r.lines[j] = append(line{{text: "  │ ", fg: p.peach}}, r.lines[j]...)
		}
		out = append(out, r)
	}
	return out
}

func fill(text string, width int, bg color.Color) string {
	return lipgloss.NewStyle().Background(bg).Width(width).Render(text)
}
