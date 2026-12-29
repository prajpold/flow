package tui

import (
	"image/color"
	"slices"
	"strconv"
	"strings"
)

type strip struct {
	line   line
	number span
	from   int
	center bool
	full   bool
	bg     color.Color
	raw    string
}

type part struct {
	id    string
	ref   any
	of    string
	pick  bool
	inset int
	start bool
	gap   int
	hang  int
	sign  span
	rows  []strip
	notes []strip
	draft []strip
	below []strip
}

type column struct {
	parts  []part
	cur    int
	top    int
	height int
	width  int
	gutter int
	fill   bool
}

type drawn struct {
	strip
	part int
	head bool
	own  bool
}

func (c *column) set(parts []part) {
	id := c.id()
	c.parts = parts
	for i := 1; i < len(parts); i++ {
		if before := parts[i-1]; parts[i].gap == 0 && len(before.notes)+len(before.draft)+len(before.below) > 0 {
			parts[i].gap = 1
		}
	}
	c.cur = max(0, min(c.cur, len(parts)-1))
	if !c.find(id) && c.current() == nil && !c.step(1) {
		c.step(-1)
	}
}

func (c *column) reset() {
	c.cur, c.top = 0, 0
	if i := slices.IndexFunc(c.parts, func(x part) bool { return x.pick && x.start }); i >= 0 {
		c.cur = i
	} else if c.current() == nil {
		c.step(1)
	}
}

func (c *column) current() *part {
	if c.cur < 0 || c.cur >= len(c.parts) || !c.parts[c.cur].pick {
		return nil
	}
	return &c.parts[c.cur]
}

func (c *column) id() string {
	if x := c.current(); x != nil {
		return x.id
	}
	return ""
}

func (c *column) find(id string) bool {
	i := slices.IndexFunc(c.parts, func(x part) bool { return x.pick && x.id == id })
	if i >= 0 {
		c.cur = i
	}
	return i >= 0
}

func (c *column) aim(ref any) bool {
	i := slices.IndexFunc(c.parts, func(x part) bool { return x.pick && x.ref == ref })
	if i >= 0 {
		c.cur = i
	}
	return i >= 0
}

func (c *column) jump(by int) {
	for i := c.cur + by; i >= 0 && i < len(c.parts); i += by {
		if c.parts[i].pick && c.parts[i].start {
			c.cur = i
			c.reveal(true)
			return
		}
	}
}

func (c *column) show(of string) {
	first := slices.IndexFunc(c.parts, func(x part) bool { return x.of == of })
	if first < 0 {
		return
	}
	mine := func(starts bool) int {
		return slices.IndexFunc(c.parts, func(x part) bool { return x.of == of && x.pick && (x.start || !starts) })
	}
	if x := c.current(); x == nil || x.of != of {
		if at := mine(true); at >= 0 {
			c.cur = at
		} else if at := mine(false); at >= 0 {
			c.cur = at
		}
	}
	rows := c.all()
	c.top = c.clamp(slices.IndexFunc(rows, func(r drawn) bool { return r.part == first }), 0, len(rows), len(rows))
}

func (c *column) next(by int) int {
	for i := c.cur + by; i >= 0 && i < len(c.parts); i += by {
		if c.parts[i].pick {
			return i
		}
	}
	return -1
}

func (c *column) step(by int) bool {
	i := c.next(by)
	if i >= 0 {
		c.cur = i
	}
	return i >= 0
}

func (c *column) picks() (n int) {
	for _, x := range c.parts {
		if x.pick {
			n++
		}
	}
	return n
}

func (c *column) all() (out []drawn) {
	for i, x := range c.parts {
		for range x.gap {
			out = append(out, drawn{part: -1})
		}
		for j, s := range x.rows {
			out = append(out, drawn{strip: s, part: i, head: j == 0, own: true})
		}
		for _, s := range slices.Concat(x.notes, x.draft, x.below) {
			out = append(out, drawn{strip: s, part: i})
		}
	}
	return out
}

func (c *column) room(rows int) int {
	if rows > c.height {
		return max(1, c.height-1)
	}
	return max(1, c.height)
}

func (c *column) overflows() bool { return len(c.all()) > c.height }

func (c *column) span(rows []drawn) (first, last int) {
	if x := c.parts[c.cur]; x.pick && len(x.rows) == 0 {
		at := c.cur
		for at > 0 && len(c.parts[at].rows) == 0 {
			at--
		}
		first = slices.IndexFunc(rows, func(r drawn) bool { return r.part == at }) + x.hang
		return first, min(first+1, len(rows)-1)
	}
	first = slices.IndexFunc(rows, func(r drawn) bool { return r.part == c.cur })
	last = first
	for last+1 < len(rows) && rows[last+1].part == c.cur {
		last++
	}
	return first, last
}

func (c *column) limits(rows []drawn) (low, high int, long bool) {
	h := c.room(len(rows))
	first, last := c.span(rows)
	if c.next(-1) < 0 {
		first = 0
	}
	if c.next(1) < 0 {
		last = len(rows) - 1
	}
	size := last - first + 1
	pad := max(0, min(2, (h-size)/2))
	low, high = last+1+pad-h, first-pad
	if low > high {
		return high, low, true
	}
	return low, high, false
}

func (c *column) clamp(top, low, high, rows int) int {
	top = max(low, min(top, high))
	return max(0, min(top, rows-c.room(rows)))
}

func (c *column) reveal(arrived bool) {
	rows := c.all()
	if c.current() == nil {
		c.top = c.clamp(c.top, 0, len(rows), len(rows))
		return
	}
	low, high, _ := c.limits(rows)
	c.top = c.clamp(c.top, low, high, len(rows))
	if !arrived {
		return
	}
	first, last := c.span(rows)
	if h := c.room(len(rows)); last-first < h {
		c.top = c.clamp(c.top, last+1-h, first, len(rows))
	}
}

func (c *column) move(by int) {
	rows := c.all()
	if c.current() == nil {
		c.top = c.clamp(c.top+by, 0, len(rows), len(rows))
		return
	}
	low, high, long := c.limits(rows)
	if next := c.clamp(c.top+by, low, high, len(rows)); long && next != c.top {
		c.top = next
		return
	}
	if c.step(by) {
		c.reveal(true)
	}
}

func (c *column) scroll(by int) {
	rows := c.all()
	top := c.clamp(c.top+by, 0, len(rows), len(rows))
	if top == c.top {
		return
	}
	for c.current() != nil {
		low, high, _ := c.limits(rows)
		if c.clamp(top, low, high, len(rows)) == top || !c.step(by) {
			break
		}
	}
	c.top = top
	c.reveal(false)
}

func (c *column) half(by int) {
	rows := c.all()
	h := c.room(len(rows))
	n := by * max(1, min(max(3, h/2), h-1))
	from, cur := c.top, c.cur
	c.top = c.clamp(c.top+n, 0, len(rows), len(rows))
	if c.current() == nil {
		return
	}
	first, _ := c.span(rows)
	at := -1
	for i, r := range rows {
		if !r.head || !c.parts[r.part].pick {
			continue
		}
		if by > 0 {
			at = i
			if i >= first+n {
				break
			}
		} else if at < 0 || i <= first+n {
			at = i
		}
	}
	if at >= c.top && at < c.top+h {
		c.cur = rows[at].part
	}
	c.reveal(false)
	moved := by * (c.top - from)
	if moved > h-1 || moved <= 0 && c.cur == cur {
		c.cur, c.top = cur, from
		c.move(by)
	}
}

func (c *column) view(active bool, p palette) (out []string) {
	if c.height <= 0 {
		return nil
	}
	rows := c.all()
	h := c.room(len(rows))
	c.top = c.clamp(c.top, 0, len(rows), len(rows))
	for i := c.top; i < len(rows) && i < c.top+h; i++ {
		out = append(out, c.row(rows[i], active, p))
	}
	if left := len(rows) - c.top - h; left > 0 && len(out) < c.height {
		out = append(out, strings.Repeat(" ", c.gutter)+line{{text: "⋯ " + strconv.Itoa(left) + " more", fg: p.grey}}.render(c.width, nil))
	}
	return out
}

func (c *column) row(r drawn, active bool, p palette) string {
	on := r.own && r.part == c.cur && c.parts[r.part].pick
	if r.full {
		return "\x00" + r.line.render(r.line.width(), nil)
	}
	bar := span{text: " "}
	switch {
	case on && active:
		bar = span{text: "┃", fg: p.blue}
	case on && !c.fill:
		bar = span{text: "┃", fg: p.grey}
	}
	side := line{bar}
	if r.head {
		if sign := c.parts[r.part].sign; sign.text != "" {
			side = append(pad(side, max(1, c.gutter-2-line{sign}.width())), sign)
		}
	}
	start := side.render(c.gutter, nil)
	if r.raw != "" {
		return start + strings.Repeat(" ", r.from) + r.raw
	}
	text, bg, number := r.line, r.bg, r.number
	if on && c.fill && active {
		bg, number.fg, number.bold = p.cursor, p.blue, true
	}
	if on && !c.fill {
		text = slices.Clone(text)
		for i := range text {
			text[i].bold = true
		}
	}
	from := r.from
	if r.center {
		from = max(0, (c.width-text.width())/2)
	}
	before := line{number, {text: strings.Repeat(" ", max(0, from-line{number}.width()))}}
	return start + append(before, text...).render(c.width, bg)
}
