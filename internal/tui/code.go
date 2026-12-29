package tui

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/plan"
)

const codeColumn = 30

type codePages struct {
	r       *review
	c       *codeView
	plan    plan.Plan
	problem string
	checks  line
	notes   []api.Note
	loose   []api.Unfinished
	f       frame
	cols    int
	p       palette
	editing any
	at      map[spot][]int
	stale   map[int]bool
	remarks []shownRemark
	sent    []shownSent
	waiting bool
}

type codeGroup struct {
	id, title string
	step      int
	about     string
	files     []int
	shown     []shownFile
	gone      []string
}

func (x *codePages) build() (out []page) {
	x.f = newFrame(x.cols, codeColumn)
	x.at, x.stale = map[spot][]int{}, map[int]bool{}
	x.remarks = x.c.remarks()
	for i, n := range x.notes {
		at, exact := x.c.anchor(n)
		x.at[at] = append(x.at[at], i)
		x.stale[i] = !exact
	}
	groups, idle := x.groups()
	for _, g := range groups {
		parts := map[string]string{}
		for _, i := range g.files {
			parts[x.c.fileID(i)] = x.c.files[i].digest
		}
		g.shown, g.gone = x.shown(g, parts)
		one := page{id: g.id, title: g.title, code: true, parts: parts, left: x.left(g), side: func(string) []part { return x.diff(g) }}
		if g.step >= 0 && len(x.c.repos) > 1 {
			one.sub = clean(x.plan.Steps[g.step].Repo)
		}
		if g.step >= 0 {
			one.about = clean(x.plan.Steps[g.step].Text)
		}
		for _, i := range g.files {
			one.holds = append(one.holds, x.c.fileID(i))
		}
		out = append(out, one)
	}
	return append(out, page{id: summaryID, title: summaryTitle, solo: soloWidth, live: func(left []unseenPage, hidden int) []part { return x.summary(idle, left, hidden) }})
}

func (c *codeView) fileID(i int) string { return c.repo(c.files[i]) + "\x00" + c.files[i].name }

func divided(p plan.Plan) bool {
	return slices.ContainsFunc(p.Steps, func(s plan.Step) bool { return s.Track != "" || len(s.Files) > 0 })
}

func (x *codePages) groups() (out []codeGroup, idle []int) {
	var all, tests, specs, outside []int
	steps := make([][]int, len(x.plan.Steps))
	for i, f := range x.c.files {
		all = append(all, i)
		at := slices.IndexFunc(x.plan.Steps, func(s plan.Step) bool {
			return s.Repo == x.c.repos[f.repo].Name && slices.ContainsFunc(slices.Concat(s.Files, s.NewFiles, s.MissingFiles), func(name string) bool { return name == f.name || name == f.from })
		})
		switch {
		case strings.HasPrefix(f.name, openspec.Root+"/"):
			specs = append(specs, i)
		case f.test:
			tests = append(tests, i)
		case at >= 0:
			steps[at] = append(steps[at], i)
		default:
			outside = append(outside, i)
		}
	}
	add := func(g codeGroup) {
		if len(g.files) == 0 {
			return
		}
		slices.SortStableFunc(g.files, func(a, b int) int {
			first := func(i int) int { return map[bool]int{true: 0, false: 1}[x.c.files[i].critical] }
			return first(a) - first(b)
		})
		out = append(out, g)
	}
	if !divided(x.plan) {
		add(codeGroup{id: "changes", title: "Changes", step: -1, files: all})
		return out, nil
	}
	for i, files := range steps {
		if len(files) == 0 {
			idle = append(idle, i)
		}
		add(codeGroup{id: x.plan.Steps[i].ID, title: "Step " + strconv.Itoa(i+1), step: i, files: files})
	}
	add(codeGroup{id: "tests", title: "Tests", step: -1, files: tests})
	add(codeGroup{id: "requirements", title: "Requirements", step: -1, about: "The OpenSpec files of this task.", files: specs})
	add(codeGroup{id: "outside", title: "Outside the plan", step: -1, about: "The plan does not name these files.", files: outside})
	return out, idle
}

func (x *codePages) count(f *diffFile) line {
	var out line
	if f.added > 0 {
		out = append(out, span{text: "+" + strconv.Itoa(f.added), fg: x.p.green})
	}
	if f.cut > 0 {
		if len(out) > 0 {
			out = append(out, span{text: " "})
		}
		out = append(out, span{text: "−" + strconv.Itoa(f.cut), fg: x.p.red})
	}
	return out
}

func (x *codePages) comments(to *part, at spot, width int) {
	to.ref = at
	to.notes = append(to.notes, x.sentStrips(at, to.inset, width)...)
	for i, n := range x.at[at] {
		text := x.notes[n].Text
		if x.stale[n] {
			text = "outdated: " + strings.TrimSpace(x.notes[n].Quote) + "\n" + text
		}
		strips := noteStrips(text, "", x.p.peach, x.p.grey, to.inset, width)
		if i == 0 {
			to.draft = strips
		} else {
			to.notes = append(to.notes, strips...)
		}
	}
	to.notes = append(to.notes, x.unfinished(at, to.inset, width)...)
	to.below = x.remarkStrips(at, to.inset, width)
}

func (x *codePages) unfinished(at spot, from, width int) (out []strip) {
	for _, u := range x.loose {
		if one, _ := x.c.anchorOf(u); u.Note != nil && one == at && x.editing != any(at) {
			out = append(out, noteStrips(u.Text(), unfinishedTag, x.p.peach, x.p.grey, from, width)...)
		}
	}
	return out
}

func (x *codePages) left(g codeGroup) (out []part) {
	p, w := x.p, x.f.left
	add := func(gap int, lines ...line) {
		out = append(out, part{gap: min(gap, len(out)), rows: strips(lines)})
	}
	named := func(sign span, text string) {
		lines := wrap(line{{text: clean(text), fg: p.text}}, w-3, 0)
		for i := range lines {
			before := span{}
			if i == 0 {
				before = sign
			}
			lines[i] = append(pad(line{before}, 3), lines[i]...)
		}
		add(0, lines...)
	}
	if g.step >= 0 {
		add(0, wrap(line{{text: clean(x.plan.Steps[g.step].Text), fg: p.text, bold: true}}, w, 0)...)
	} else if g.about != "" {
		c := p.grey
		if g.id == "outside" {
			c = p.peach
		}
		add(0, wrap(line{{text: g.about, fg: c}}, w, 0)...)
	}
	if !x.f.wide {
		return out
	}
	add(1, line{{text: "Files", fg: p.purple}})
	names := map[string]int{}
	repos := map[int]bool{}
	for _, one := range g.shown {
		i := one.i
		names[path.Base(x.c.files[i].name)]++
		repos[x.c.files[i].repo] = true
	}
	for _, shown := range g.shown {
		i := shown.i
		f, base := x.c.files[i], path.Base(x.c.files[i].name)
		name := line{{text: clean(base), fg: p.turquoise}}
		if f.critical {
			name = append(line{{text: "! ", fg: p.peach, bold: true}}, name...)
		}
		right := x.count(shown.file)
		n := 0
		for at, list := range x.at {
			if at.line > 0 && at.file == f.name && at.repo == x.c.repo(f) {
				n += len(list)
			}
		}
		for _, u := range x.loose {
			if at, _ := x.c.anchorOf(u); at.line > 0 && at.file == f.name && at.repo == x.c.repo(f) {
				n++
			}
		}
		if n > 0 {
			right = append(line{{text: fmt.Sprintf("│%d  ", n), fg: p.peach}}, right...)
		}
		if n := x.remarksIn(f); n > 0 {
			right = append(line{{text: fmt.Sprintf("│%d  ", n), fg: p.blue}}, right...)
		}
		lines := []line{both(name, right, w)}
		where := ""
		if len(repos) > 1 {
			where = x.c.repos[f.repo].Name
		}
		if names[base] > 1 {
			where = path.Join(where, path.Dir(f.name))
		}
		if where != "" && where != "." {
			lines = append(lines, line{{text: clean(where), fg: p.grey}}.cut(w))
		}
		one := part{id: x.c.fileID(i), pick: true, rows: strips(lines)}
		x.comments(&one, x.c.whole(i), w)
		out = append(out, one)
	}
	label := func(text string) { add(1, line{{text: text, fg: p.purple}}) }
	if g.step >= 0 {
		first := true
		for _, r := range x.plan.Behavior {
			if r.Step == g.id {
				if first {
					label("Behavior")
				}
				first = false
				named((&planPages{p: p}).sign(r), r.Name)
			}
		}
	}
	if g.step >= 0 || g.id == "tests" {
		first := true
		for _, t := range x.plan.Tests {
			if t.Step == g.id || g.id == "tests" {
				if first {
					label("Tests")
				}
				first = false
				named(span{text: "·", fg: p.grey}, t.Text)
			}
		}
	}
	return out
}

func (x *codePages) heading(shown shownFile, width int) line {
	f, p := x.c.files[shown.i], x.p
	name := path.Join(x.c.repo(f), f.name)
	right := x.count(shown.file)
	out := line{{text: strings.TrimSuffix(clean(name), clean(path.Base(name))), fg: p.grey}, {text: clean(path.Base(name)), fg: p.turquoise}}
	if out.width()+right.width()+4 > width {
		out = out[1:]
	}
	if f.critical {
		out = append(line{{text: "! ", fg: p.peach, bold: true}}, out...)
	}
	if f.tag != "" && !shown.since {
		out = append(out, span{text: "  " + clean(f.tag), fg: p.green})
	}
	if shown.moved {
		out = append(out, span{text: "  whole diff, base moved", fg: p.grey})
	}
	return both(out, right, width)
}

func (x *codePages) diff(g codeGroup) (out []part) {
	p, w := x.p, x.f.right
	digits := 3
	for _, one := range g.shown {
		for _, l := range one.file.lines {
			digits = max(digits, len(strconv.Itoa(l.number())))
		}
	}
	lead := digits + 3
	for k, shown := range g.shown {
		i := shown.i
		f, id := shown.file, x.c.fileID(i)
		head := part{id: id, of: id, rows: strips([]line{x.heading(shown, w)})}
		if k > 0 {
			head.gap = 2
		}
		empty := !slices.ContainsFunc(f.lines, diffLine.code)
		if !x.f.wide || empty {
			head.pick, head.inset = true, 2
			x.comments(&head, x.c.whole(i), w)
		}
		out = append(out, head)
		colors := f.colors(p)
		first, start := true, false
		for j, l := range f.lines {
			switch {
			case l.kind == '@':
				if !first {
					text := "⋯"
					if parts := strings.SplitN(l.text, "@@", 3); len(parts) == 3 {
						text += clean(parts[2])
					}
					out = append(out, part{of: id, rows: []strip{{line: line{{text: text, fg: p.grey}}.cut(w - lead), from: lead}}})
				}
				first = false
				continue
			case !l.code():
				var rows []strip
				for _, one := range wrap(line{{text: clean(l.text), fg: p.grey}}, w-lead, 0) {
					rows = append(rows, strip{line: one, from: lead})
				}
				if empty {
					last := &out[len(out)-1]
					last.rows = append(last.rows, rows...)
				} else {
					out = append(out, part{of: id, rows: rows})
				}
				continue
			}
			sign, fg, bg := " ", p.grey, p.code
			switch l.kind {
			case '+':
				sign, fg, bg = "+", p.green, p.added
			case '-':
				sign, fg, bg = "−", p.red, p.removed
			}
			rows := codeStrips(colors[j], fmt.Sprintf("%*d %s", digits, l.number(), sign), lead, w)
			for n := range rows {
				rows[n].number.fg, rows[n].bg = fg, bg
			}
			start = start || l.start
			one := part{id: id + "\x00" + string(l.kind) + strconv.Itoa(l.number()), of: id, inset: lead, rows: rows}
			if !shown.since || l.kind != '-' {
				one.pick, one.start, start = true, start, false
				x.comments(&one, x.c.spot(i, l), w)
			}
			out = append(out, one)
		}
		if n := x.outside(shown); n > 0 {
			out = append(out, part{of: id, gap: 1, rows: []strip{{line: line{{text: plural(n, "comment") + " outside these changes, f shows all", fg: p.grey}}.cut(w - lead), from: lead}}})
		}
	}
	for _, name := range g.gone {
		out = append(out, part{gap: 1, rows: strips([]line{line{{text: clean(name), fg: p.turquoise}, {text: "  is not changed any more", fg: p.grey}}.cut(w)})})
	}
	return out
}

func (x *codePages) order(n api.Note) int {
	at, _ := x.c.anchor(n)
	groups, _ := x.groups()
	pos := 0
	for _, g := range groups {
		for _, i := range g.files {
			if x.c.whole(i) == (spot{repo: at.repo, file: at.file}) {
				return pos
			}
			pos++
		}
	}
	return pos
}

func (x *codePages) summary(idle []int, left []unseenPage, hidden int) (out []part) {
	f, p := newSolo(x.cols, soloWidth), x.p
	center := func(gap int, l line) {
		out = append(out, part{gap: gap, rows: []strip{{line: l.cut(f.left), center: true}}})
	}
	files := line{{text: "No changes", fg: p.grey}}
	if n := len(x.c.files); n > 0 {
		files = line{{text: plural(n, "file") + "  ", fg: p.text}, {text: fmt.Sprintf("+%d ", x.c.added), fg: p.green}, {text: fmt.Sprintf("−%d", x.c.cut), fg: p.red}}
	}
	center(0, files)
	if len(x.checks) > 0 {
		center(0, x.checks)
	}
	critical := 0
	for _, f := range x.c.files {
		if f.critical {
			critical++
		}
	}
	if critical > 0 {
		center(0, line{{text: plural(critical, "critical file"), fg: p.peach}})
	}
	if len(x.sent) > 0 && !x.waiting {
		center(0, x.answers())
	}
	if n := len(x.remarks); n > 0 {
		center(0, line{{text: plural(n, "remark") + " of the automatic review", fg: p.blue}})
	}
	if x.problem != "" {
		center(1, line{{text: "The plan cannot be read, so the files are on one page.", fg: p.peach}})
	}
	if hidden > 0 {
		center(0, line{{text: plural(hidden, "page") + " you saw did not change", fg: p.grey}})
	}
	out = append(out, unseenParts(left, f.left, p)...)
	for i, at := range idle {
		if i == 0 {
			out = append(out, part{gap: 2, rows: strips([]line{{{text: "Steps without a page of their own", fg: p.purple}}})})
		}
		lines := wrap(line{{text: clean(x.plan.Steps[at].Text), fg: p.text}}, f.left-4, 0)
		for j := range lines {
			number := line{}
			if j == 0 {
				number = line{{text: strconv.Itoa(at + 1), fg: p.yellow, bold: true}}
			}
			lines[j] = append(pad(number, 4), lines[j]...)
		}
		out = append(out, part{rows: strips(lines)})
	}
	out = append(out, x.openSent(f.left)...)
	out = append(out, x.allRemarks(f.left)...)
	if len(x.notes)+len(x.loose) == 0 {
		center(2, line{{text: "no comments", fg: p.grey}})
	}
	type entry struct {
		note  api.Note
		order int
		line  int
	}
	var list []entry
	for _, n := range x.notes {
		list = append(list, entry{n, x.order(n), n.Line})
	}
	for _, u := range x.loose {
		if u.Note != nil && !slices.ContainsFunc(list, func(e entry) bool { return e.note.ID == u.Note.ID }) {
			n := *u.Note
			n.Text = ""
			list = append(list, entry{n, x.order(n), n.Line})
		}
	}
	slices.SortStableFunc(list, func(a, b entry) int {
		if a.order != b.order {
			return a.order - b.order
		}
		return a.line - b.line
	})
	row := func(ref spot, label line, text string) {
		one := part{id: "note\x00" + ref.note, ref: ref, pick: true, gap: 1, rows: strips(wrap(label, f.left, 0)), draft: noteStrips(text, "", p.peach, p.grey, 0, f.left)}
		for _, u := range x.loose {
			if u.Note != nil && u.Note.ID == ref.note && x.editing != any(ref) {
				one.notes = append(one.notes, noteStrips(u.Text(), unfinishedTag, p.peach, p.grey, 0, f.left)...)
			}
		}
		out = append(out, one)
	}
	general := false
	if at, ok := x.editing.(spot); ok && at.note != plan.General && !slices.ContainsFunc(list, func(e entry) bool { return e.note.ID == at.note }) {
		row(at, line{{text: clean(path.Base(at.file)), fg: p.turquoise}, {text: "  deleted in another window", fg: p.peach}}, "")
	}
	for _, e := range list {
		n := e.note
		ref, exact := x.c.anchor(n)
		ref.note = n.ID
		label := line{{text: "General comment", fg: p.turquoise}}
		if n.File != "" || n.Line > 0 || n.Quote != "" {
			where := path.Base(n.File)
			if n.Line > 0 {
				where += ":" + strconv.Itoa(n.Line)
			}
			label = line{{text: clean(where), fg: p.turquoise}}
			if n.Quote != "" {
				label = append(label, span{text: "  " + strings.TrimSpace(clean(n.Quote)), fg: p.text})
			}
			if !exact {
				label = append(label, span{text: "  no longer in the code", fg: p.peach})
			}
		}
		general = general || n.ID == plan.General
		row(ref, label, n.Text)
	}
	if !general {
		row(spot{note: plan.General}, line{{text: "General comment", fg: p.turquoise}}, "")
	}
	return out
}
