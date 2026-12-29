package tui

import (
	"image/color"
	"slices"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/plan"
)

type trackRef string

const (
	trackPart  = "track\x00"
	afterMerge = ""
	stageWidth = 32
	narrowest  = 48
	branchStep = 5
)

type glance struct {
	left   []unseenPage
	hidden int
	track  string
}

type cell struct {
	r    rune
	fg   color.Color
	bold bool
}

type canvas struct{ rows [][]cell }

func (c *canvas) put(x, y int, text string, fg color.Color, bold bool) int {
	for len(c.rows) <= y {
		c.rows = append(c.rows, nil)
	}
	for _, r := range text {
		for len(c.rows[y]) <= x {
			c.rows[y] = append(c.rows[y], cell{r: ' '})
		}
		c.rows[y][x] = cell{r, fg, bold}
		x++
	}
	return x
}

func (c *canvas) lines() (out []line) {
	for _, row := range c.rows {
		var l line
		for _, one := range row {
			if n := len(l) - 1; n >= 0 && l[n].fg == one.fg && l[n].bold == one.bold {
				l[n].text += string(one.r)
			} else {
				l = append(l, span{text: string(one.r), fg: one.fg, bold: one.bold})
			}
		}
		out = append(out, l)
	}
	return out
}

type graph struct {
	canvas
	p      palette
	tracks []plan.Track
	on     string
	width  int
	at     map[string]int
	full   bool
}

func newGraph(tracks []plan.Track, on string, cols, width int, p palette) *graph {
	g := &graph{p: p, tracks: tracks, on: on, width: width, at: map[string]int{}}
	if first, ok := fan(tracks); ok {
		if g.fan(first); g.even() <= cols-2*margin {
			g.full = true
			return g
		}
	}
	g.rows, g.at = nil, map[string]int{}
	g.tree()
	return g
}

func fan(tracks []plan.Track) (first int, ok bool) {
	if !slices.ContainsFunc(tracks, func(t plan.Track) bool { return len(t.Waits) > 0 }) {
		return 0, true
	}
	for i, t := range tracks {
		if i == 0 && len(t.Waits) > 0 || i > 0 && !slices.Equal(t.Waits, []string{tracks[0].Name}) {
			return 0, false
		}
	}
	return 1, true
}

func (g *graph) name(x, y int, track, text string, most int) {
	g.at[track] = y
	if g.on == track {
		g.put(x-2, y, "┃", g.p.blue, false)
	}
	g.put(x, y, line{{text: text}}.cut(most)[0].text, g.p.text, g.on == track)
}

func (g *graph) stages(x, y int, names ...string) int {
	for i, name := range names {
		if i > 0 {
			x = g.put(x+1, y, "━", g.p.off, false) + 1
		}
		x = g.put(x, y, "○ ", g.p.off, false)
		x = g.put(x, y, name, g.p.grey, false)
	}
	return x
}

func (g *graph) track(x, y int) int { return g.stages(x, y, "code", "tests", "auto review") }

func (c *canvas) even() (width int) {
	for _, row := range c.rows {
		width = max(width, len(row))
	}
	for y, row := range c.rows {
		if gap := width - len(row); gap > 0 {
			c.put(len(row), y, strings.Repeat(" ", gap), nil, false)
		}
	}
	return width
}

func (g *graph) fan(first int) {
	p := g.p
	list := g.tracks[first:]
	last := 3*len(list) - 2
	mid := (1 + last) / 2
	x := g.put(g.put(0, mid, "◐ ", p.purple, true), mid, "Plan", p.purple, true)
	split := x + 2
	if first > 0 {
		g.put(x+1, mid, "━", p.off, false)
		g.name(x+5, mid-1, g.tracks[0].Name, g.tracks[0].Name, stageWidth-2)
		x = g.track(x+3, mid)
		split = x + 1
	} else {
		g.put(x+1, mid, "━", p.off, false)
	}
	merge := split + stageWidth + 4
	for y := 1; y <= last; y++ {
		stage := y%3 == 1
		g.put(split, y, corner(y > 1, y < last, y == mid, stage), p.off, false)
		g.put(merge, y, corner(y > 1, y < last, stage, y == mid), p.off, false)
	}
	for i, t := range list {
		y := 3*i + 1
		g.name(split+5, y-1, t.Name, t.Name, stageWidth-2)
		g.put(split+1, y, "━", p.off, false)
		x = g.track(split+3, y)
		g.put(x+1, y, strings.Repeat("━", merge-x-1), p.off, false)
	}
	g.put(merge+1, mid, "━", p.off, false)
	g.name(merge+5, mid-1, afterMerge, "after merge", stageWidth)
	x = g.stages(merge+3, mid, "tests", "auto review")
	g.put(g.put(x+1, mid, "━ ", p.off, false), mid, "○ your review", p.purple, false)
}

func corner(up, down, left, right bool) string {
	i := 0
	for n, on := range []bool{up, down, left, right} {
		if on {
			i |= 1 << n
		}
	}
	return string([]rune(" ╹╻┃╸┛┓┫╺┗┏┣━┻┳╋")[i])
}

func (g *graph) tree() {
	p := g.p
	g.put(0, 0, "◐ Plan", p.purple, true)
	under := map[string][]plan.Track{}
	for _, t := range g.tracks {
		parent := ""
		for _, before := range g.tracks {
			if slices.Contains(t.Waits, before.Name) {
				parent = before.Name
			}
		}
		under[parent] = append(under[parent], t)
	}
	var draw func(parent string, x int, open []int)
	draw = func(parent string, x int, open []int) {
		walls := func(y int) {
			for _, at := range open {
				g.put(at, y, "┃", p.off, false)
			}
		}
		list := under[parent]
		for i, t := range list {
			last := i == len(list)-1
			y := len(g.rows)
			walls(y)
			g.put(x, y, "┃", p.off, false)
			y++
			walls(y)
			g.put(x, y, corner(true, !last, false, true)+"━", p.off, false)
			name := t.Name
			g.name(x+branchStep, y, t.Name, name, max(1, g.width-x-branchStep))
			if len(t.Waits) > 1 {
				also := slices.DeleteFunc(slices.Clone(t.Waits), func(s string) bool { return s == parent })
				from := len(g.rows[y])
				if l := (line{{text: "  also waits for " + strings.Join(also, ", ")}}).cut(g.width - from); len(l) > 0 {
					g.put(from, y, l[0].text, p.grey, false)
				}
			}
			inner := slices.Clone(open)
			if !last {
				inner = append(inner, x)
			}
			if g.width >= narrowest && x+branchStep+stageWidth <= g.width {
				y++
				for _, at := range inner {
					g.put(at, y, "┃", p.off, false)
				}
				g.track(x+branchStep, y)
			}
			draw(t.Name, x+branchStep, inner)
		}
	}
	draw("", 0, nil)
	y := len(g.rows) + 1
	g.name(2, y, afterMerge, "After merge", g.width-2)
	g.stages(2, y+1, "tests", "auto review")
	g.put(0, y+3, "○ your review", p.purple, false)
}

func (x *planPages) tracks(cols, width int, on string) (out []part) {
	list, p := x.v.Plan.Tracks(), x.p
	center := func(l line) {
		for _, one := range wrap(l, width, 0) {
			out = append(out, part{rows: []strip{{line: one, center: true}}})
		}
	}
	if len(list) == 0 {
		center(line{{text: "1 track", fg: p.text, bold: true}})
		center(line{{text: x.v.Plan.Why(), fg: p.grey}})
		return append(out, x.large(width)...)
	}
	center(line{{text: plural(len(list), "track"), fg: p.text, bold: true}})
	if first, ok := fan(list); ok && first == 1 {
		center(line{{text: "first " + list[0].Name + ", then the other " + strconv.Itoa(len(list)-1), fg: p.grey}})
	}
	center(line{{text: "This flow does not run tracks at the same time yet: one agent carries out the whole plan.", fg: p.peach}})
	out = append(out, x.large(width)...)
	if on != afterMerge && !slices.ContainsFunc(list, func(t plan.Track) bool { return t.Name == on }) {
		on = list[0].Name
	}
	g := newGraph(list, on, cols, width, p)
	picture := part{gap: 1}
	for _, l := range g.lines() {
		picture.rows = append(picture.rows, strip{line: l, full: g.full})
	}
	out = append(out, picture)
	for _, name := range append(names(list), afterMerge) {
		out = append(out, part{id: trackPart + name, ref: trackRef(name), pick: true, hang: g.at[name]})
	}
	return append(out, x.about(on, width)...)
}

func names(list []plan.Track) (out []string) {
	for _, t := range list {
		out = append(out, t.Name)
	}
	return out
}

func (x *planPages) about(track string, width int) (out []part) {
	p := x.p
	title := "What " + track + " does"
	if track == afterMerge {
		title = "What happens after merge"
	}
	out = []part{{gap: 1, rows: strips([]line{line{{text: title, fg: p.purple}}.cut(width)})}}
	say := func(sign span, text string, fg color.Color) {
		for i, l := range wrap(line{{text: text, fg: fg}}, max(1, width-4), 0) {
			before := span{text: "    "}
			if i == 0 {
				before = span{text: sign.text + strings.Repeat(" ", 4-len([]rune(sign.text))), fg: sign.fg, bold: sign.bold}
			}
			out = append(out, part{rows: strips([]line{append(line{before}, l...)})})
		}
	}
	if track == afterMerge {
		say(span{text: "·", fg: p.grey}, "The tests of every repository on the merged code.", p.text)
		say(span{text: "·", fg: p.grey}, "An automatic review of whether the tracks fit each other and the plan.", p.text)
		return out
	}
	for _, t := range x.v.Plan.Tracks() {
		if t.Name != track {
			continue
		}
		for i, s := range x.v.Plan.Steps {
			if slices.Contains(t.Steps, s.ID) {
				say(x.number(i), clean(s.Text), p.text)
			}
		}
	}
	for _, text := range x.v.Plan.Joins(track) {
		say(span{}, clean(text), p.grey)
	}
	return out
}

func (x *planPages) large(width int) (out []part) {
	d, p := x.v.Plan, x.p
	if !d.Large() {
		return nil
	}
	say := func(gap int, text string, fg color.Color) {
		for i, l := range wrap(line{{text: text, fg: fg}}, width, 0) {
			if i > 0 {
				gap = 0
			}
			out = append(out, part{gap: gap, rows: []strip{{line: l, center: true}}})
		}
	}
	say(1, "Large plan: "+plural(len(d.Steps), "step")+", "+plural(d.FileCount(), "file"), p.peach)
	parts := d.Divided().Parts
	if len(parts) < 2 {
		say(0, "Its steps depend on each other. Consider only the shared part first, and a new task for the rest after its merge. A comment can narrow this plan.", p.text)
		return out
	}
	say(0, "It has "+plural(len(parts), "part")+" that do not depend on each other and could be separate tasks:", p.text)
	for i, ids := range parts {
		label, count := partLabel(d, ids), plural(len(ids), "step")
		l := both(line{{text: strconv.Itoa(i+1) + "  ", fg: p.yellow, bold: true}, {text: label, fg: p.text}}, line{{text: count, fg: p.grey}}, width)
		one := part{rows: strips([]line{l})}
		if i == 0 {
			one.gap = 1
		}
		out = append(out, one)
	}
	return out
}

func partLabel(d plan.Plan, ids []string) string {
	var out []string
	for _, s := range d.Steps {
		if name := clean(s.Track); slices.Contains(ids, s.ID) && name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return "steps without a track name"
	}
	return strings.Join(out, ", ")
}
