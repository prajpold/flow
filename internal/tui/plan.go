package tui

import (
	"fmt"
	"image/color"
	"path"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/plan"
)

type PlanData struct {
	View plan.View `json:"view"`
	Old  string    `json:"old,omitempty"`
}

type planLine struct {
	line
	from int
	bg   color.Color
	raw  string
}

func (l planLine) render(width int) string {
	if l.raw != "" {
		return strings.Repeat(" ", l.from) + l.raw
	}
	return strings.Repeat(" ", min(l.from, width)) + l.line.render(max(0, width-l.from), l.bg)
}

type block struct {
	id    string
	pick  bool
	opens bool
	head  []line
	body  []planLine
	draft []planLine
	quote string
}

func (b block) size() int { return len(b.head) + len(b.body) + len(b.draft) }

type blocks struct {
	list     []block
	cur, top int
	height   int
}

func (b *blocks) set(list []block) {
	b.list = list
	b.cur = max(0, min(b.cur, len(list)-1))
	if len(list) > 0 && !list[b.cur].pick {
		if !b.step(1) {
			b.step(-1)
		}
	}
}

func (b *blocks) step(by int) bool {
	for i := b.cur + by; i >= 0 && i < len(b.list); i += by {
		if b.list[i].pick {
			b.cur = i
			return true
		}
	}
	return false
}

func (b *blocks) current() *block {
	if b.cur < 0 || b.cur >= len(b.list) || !b.list[b.cur].pick {
		return nil
	}
	return &b.list[b.cur]
}

func (b *blocks) find(id string) {
	if i := slices.IndexFunc(b.list, func(x block) bool { return x.pick && x.id == id }); i >= 0 {
		b.cur = i
	}
}

func (b *blocks) position() (at, all int) {
	for i, x := range b.list {
		if x.pick {
			all++
			if i <= b.cur {
				at++
			}
		}
	}
	return at, all
}

func (b *blocks) span() (above, start, end, total int) {
	for i, x := range b.list {
		if i == b.cur {
			start, end = total, total+x.size()
		}
		total += x.size()
	}
	above = start
	for i := b.cur - 1; i >= 0 && !b.list[i].pick; i-- {
		above -= b.list[i].size()
	}
	if last := b.cur; !slices.ContainsFunc(b.list[min(last+1, len(b.list)):], func(x block) bool { return x.pick }) {
		end = total
	}
	return above, start, end, total
}

func (b *blocks) move(by int) {
	step := 1
	if by < 0 {
		step = -1
	}
	for range by * step {
		_, start, end, _ := b.span()
		switch {
		case step > 0 && end-start > b.height && b.top < end-b.height, step < 0 && end-start > b.height && b.top > start:
			b.top += step
		default:
			if !b.step(step) {
				return
			}
			b.fit(false)
		}
	}
}

func (b *blocks) fit(editing bool) {
	above, start, end, total := b.span()
	switch {
	case end-start > b.height && editing:
		b.top = end - b.height
	case end-start > b.height:
		b.top = max(above, min(b.top, end-b.height))
	default:
		if end > b.top+b.height {
			b.top = end - b.height
		}
		if start < b.top || above < b.top && end-above <= b.height {
			b.top = above
			if end-above > b.height {
				b.top = start
			}
		}
	}
	b.top = max(0, min(b.top, total-b.height))
}

func (b *blocks) view(height, width int, cursor color.Color, editing bool) (out []string) {
	if height <= 0 || len(b.list) == 0 {
		return nil
	}
	b.height = height
	b.fit(editing)
	at := 0
	add := func(render func() string) {
		if at >= b.top && len(out) < height {
			out = append(out, render())
		}
		at++
	}
	for i, x := range b.list {
		var bg color.Color
		if x.pick && i == b.cur {
			bg = cursor
		}
		for _, l := range x.head {
			add(func() string { return l.render(width, bg) })
		}
		for _, l := range x.body {
			add(func() string { return l.render(width) })
		}
		for _, l := range x.draft {
			add(func() string { return l.render(width) })
		}
	}
	return out
}

const refWidth = 34

type planPage struct {
	v     plan.View
	width int
	wide  bool
	open  map[string]bool
	p     palette
	list  []block
	first bool
}

func planBlocks(d PlanData, width int, wide bool, open map[string]bool, p palette) []block {
	x := &planPage{v: d.View, width: width, wide: wide, open: open, p: p}
	if len(d.View.Plan.Steps) == 0 {
		return oldPlan(d.Old, width, p)
	}
	x.build()
	return x.list
}

func oldPlan(text string, width int, p palette) []block {
	out := []block{{head: append(wrap(line{{text: "An older flow made this task. You can only look at it, then close it with flow reset and flow clean.", fg: p.peach}}, width, 0), nil)}}
	for _, s := range cleanLines(text) {
		out = append(out, block{pick: strings.TrimSpace(s) != "", head: wrap(line{{text: s, fg: p.text}}, width, len(s)-len(strings.TrimLeft(s, " ")))})
	}
	return out
}

func (x *planPage) title(text string) {
	head := []line{{{text: text, fg: x.p.purple, bold: true}}}
	if len(x.list) > 0 {
		head = append([]line{nil}, head...)
	}
	x.list = append(x.list, block{head: head})
}

func (x *planPage) repo(name string, last *string) {
	many := slices.ContainsFunc(x.v.Plan.Steps, func(s plan.Step) bool { return s.Repo != x.v.Plan.Steps[0].Repo })
	if many && name != *last {
		x.list = append(x.list, block{head: []line{{{text: clean(name), fg: x.p.turquoise}}}})
	}
	*last = name
}

type element struct {
	id     string
	mark   span
	indent int
	text   string
	more   string
	ref    line
	opens  bool
	body   []planLine
}

func (x *planPage) add(e element) {
	b := block{id: e.id, pick: true, opens: e.opens, quote: clean(e.text)}
	room := x.width - e.indent - 2
	if x.wide && len(e.ref) > 0 {
		room = x.width - e.indent - refWidth
	}
	lines := wrap(line{{text: clean(e.text), fg: x.p.text}}, room, 0)
	if e.more != "" {
		lines = append(lines, wrap(line{{text: clean(e.more), fg: x.p.grey}}, room, 0)...)
	}
	for i, l := range lines {
		before := line{{text: strings.Repeat(" ", e.indent)}}
		if i == 0 && e.indent > 0 {
			before = pad(line{e.mark}, e.indent)
		}
		l = append(before, l...)
		if i == 0 && x.wide && len(e.ref) > 0 {
			l = both(l, e.ref.cut(refWidth-2), x.width)
		}
		b.head = append(b.head, l)
	}
	if !x.wide && len(e.ref) > 0 {
		b.head = append(b.head, append(line{{text: strings.Repeat(" ", e.indent)}}, e.ref...))
	}
	b.body = e.body
	for _, c := range x.v.SentOf(e.id) {
		b.body = append(b.body, comment(c.Text, "sent", x.p.grey, x.width, x.p)...)
	}
	for _, c := range x.v.Comments.Drafts {
		if c.ID == e.id {
			b.draft = comment(c.Text, "draft", x.p.peach, x.width, x.p)
		}
	}
	if e.opens && x.open[e.id] {
		b.draft = append(b.draft, planLine{})
	}
	x.list = append(x.list, b)
}

func comment(text, tag string, fg color.Color, width int, p palette) (out []planLine) {
	for _, s := range cleanLines(text) {
		for _, l := range wrap(line{{text: s, fg: fg}}, width-14, 0) {
			l = append(line{{text: "│ ", fg: fg}}, l...)
			if len(out) == 0 {
				l = both(l, line{{text: tag, fg: p.grey}}, width-3)
			}
			out = append(out, planLine{line: l, from: 3})
		}
	}
	return out
}

func (x *planPage) build() {
	p := x.v.Plan
	x.title("Goal")
	x.add(element{id: plan.GoalID, text: p.Goal})
	dash := span{text: "-", fg: x.p.yellow}
	items := func(list []plan.Item) {
		for _, i := range list {
			x.add(element{id: i.ID, mark: dash, indent: 3, text: i.Text})
		}
	}
	if len(p.Questions)+len(p.Decisions) > 0 {
		x.title("Questions and decisions")
	}
	for _, q := range p.Questions {
		x.add(element{id: q.ID, mark: span{text: "?", fg: x.p.peach, bold: true}, indent: 3, text: q.Text, more: "Assumed: " + q.Assumption})
	}
	items(p.Decisions)
	x.title("Steps")
	last, indent := "", 3
	if len(p.Steps) > 9 {
		indent = 4
	}
	for i, s := range p.Steps {
		x.repo(s.Repo, &last)
		x.add(element{
			id: s.ID, mark: span{text: fmt.Sprintf("%d.", i+1), fg: x.p.yellow}, indent: indent, text: s.Text,
			ref: x.stepRef(s), opens: len(s.Evidence) > 0, body: x.evidence(s),
		})
	}
	x.behavior()
	if len(p.APIDB) > 0 {
		x.title("Database and API")
		items(p.APIDB)
	}
	if len(p.Tests) > 0 {
		x.title("Tests")
	}
	for _, t := range p.Tests {
		x.add(element{id: t.ID, mark: dash, indent: 3, text: t.Text})
	}
	if len(p.OutOfScope) > 0 {
		x.title("Out of scope")
		items(p.OutOfScope)
	}
	x.general()
}

func (x *planPage) arrow(id string) string {
	if x.open[id] {
		return "▾ "
	}
	return "▸ "
}

func (x *planPage) stepRef(s plan.Step) line {
	if len(s.Evidence) == 0 {
		if len(s.NewFiles) == 0 {
			return nil
		}
		return line{{text: "+ " + clean(path.Base(s.NewFiles[0])) + more(len(s.NewFiles)), fg: x.p.grey}}
	}
	e := s.Evidence[0]
	out := line{{text: fmt.Sprintf("%s%s:%d%s", x.arrow(s.ID), clean(path.Base(e.File)), e.FocusStart, more(len(s.Evidence))), fg: x.p.turquoise}}
	if slices.ContainsFunc(s.Evidence, func(e plan.Evidence) bool { return !e.Confirmed || x.v.HasMoved(s.Repo, e.File) }) {
		out = append(out, span{text: " !", fg: x.p.peach, bold: true})
	}
	return out
}

func more(n int) string {
	if n < 2 {
		return ""
	}
	return fmt.Sprintf(" +%d", n-1)
}

func (x *planPage) evidence(s plan.Step) (out []planLine) {
	if !x.open[s.ID] {
		return nil
	}
	const from = 3
	width := x.width - from
	text := func(l line) {
		for _, one := range wrap(l, width, 0) {
			out = append(out, planLine{line: one, from: from})
		}
	}
	for i, e := range s.Evidence {
		if i > 0 {
			out = append(out, planLine{})
		}
		name := clean(e.File)
		if !x.wide {
			name = path.Base(name)
		}
		lines := fmt.Sprintf(":%d–%d", e.Start, e.End)
		if e.Start == e.End {
			lines = fmt.Sprintf(":%d", e.Start)
		}
		text(line{{text: name, fg: x.p.turquoise}, {text: lines, fg: x.p.grey}})
		if !e.Confirmed {
			text(line{{text: "Not confirmed: this text is not in the file.", fg: x.p.peach}})
			text(line{{text: clean(e.FocusText), fg: x.p.grey}})
		}
		if x.v.HasMoved(s.Repo, e.File) {
			text(line{{text: "This file changed on the base branch since the plan.", fg: x.p.peach}})
		}
		text(line{{text: clean(e.Reason), fg: x.p.text}})
		out = append(out, x.code(e, from)...)
	}
	if len(s.NewFiles) > 0 {
		out = append(out, planLine{})
	}
	for _, f := range s.NewFiles {
		text(line{{text: "+ " + clean(f), fg: x.p.grey}})
	}
	return out
}

func (x *planPage) code(e plan.Evidence, from int) (out []planLine) {
	f := diffFile{name: e.File}
	for i, s := range e.Code {
		f.lines = append(f.lines, diffLine{kind: ' ', new: e.Start + i, text: s})
	}
	paint := highlight(f, x.p)
	for i, l := range f.lines {
		number, bg := span{text: fmt.Sprintf("%4d  ", l.new), fg: x.p.grey}, x.p.code
		if l.new >= e.FocusStart && l.new <= e.FocusEnd {
			number.fg, bg = x.p.yellow, x.p.focus
		}
		out = append(out, planLine{line: append(line{number}, paint[i]...), from: from, bg: bg})
	}
	return out
}

func (x *planPage) behavior() {
	x.title("Behavior")
	if len(x.v.Plan.Behavior) == 0 {
		x.add(element{id: plan.NoBehavior, text: plan.NoBehaviorText})
		return
	}
	last := ""
	for _, r := range x.v.Plan.Behavior {
		x.repo(r.Repo, &last)
		x.add(element{id: r.ID, mark: x.operation(r), indent: 3, text: r.Name})
	}
}

func (x *planPage) operation(r plan.Requirement) span {
	c := x.p.yellow
	switch r.Operation {
	case plan.Added:
		c = x.p.green
	case plan.Removed:
		c = x.p.red
	}
	return span{text: r.Mark(), fg: c, bold: true}
}

func (x *planPage) general() {
	sent, drafts := x.v.Lost(), x.v.LostDrafts()
	if len(sent)+len(drafts) == 0 {
		return
	}
	x.title("General comments")
	add := func(list []plan.Comment, tag string, fg color.Color) {
		for _, c := range list {
			b := block{}
			if c.Quote != "" {
				for _, l := range wrap(line{{text: clean(c.Quote), fg: x.p.grey}}, x.width-3, 0) {
					b.head = append(b.head, append(line{{text: "   "}}, l...))
				}
			}
			b.body = comment(c.Text, tag, fg, x.width, x.p)
			x.list = append(x.list, b)
		}
	}
	add(sent, "sent", x.p.grey)
	add(drafts, "draft", x.p.peach)
}

func draftBlocks(v plan.View, width int, p palette) (out []block) {
	at := func(id string) int {
		for i, x := range v.Plan.Order() {
			if x == id {
				return i
			}
		}
		return len(v.Comments.Drafts) + 1000
	}
	list := slices.Clone(v.Comments.Drafts)
	slices.SortStableFunc(list, func(a, b plan.Comment) int { return at(a.ID) - at(b.ID) })
	if !slices.ContainsFunc(list, func(c plan.Comment) bool { return c.ID == plan.General }) {
		list = append(list, plan.Comment{ID: plan.General})
	}
	for _, c := range list {
		b := block{id: c.ID, pick: true}
		title := v.Plan.Label(c.ID)
		if quote, known := v.Plan.Quote(c.ID); known {
			title += "  " + clean(quote)
		}
		b.head = []line{line{{text: title, fg: p.grey}}.cut(width)}
		if c.Text != "" {
			b.draft = comment(c.Text, "", p.peach, width, p)
		}
		b.draft = append(b.draft, planLine{})
		out = append(out, b)
	}
	return out
}
