package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"
)

type row struct {
	lines []line
	pick  bool
	bg    color.Color
	quote string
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

func fill(text string, width int, bg color.Color) string {
	return lipgloss.NewStyle().Background(bg).Width(width).Render(text)
}
