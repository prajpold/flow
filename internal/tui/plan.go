package tui

import (
	"cmp"
	"fmt"
	"image/color"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/plan"
)

const (
	stepsTitle   = "Steps"
	summaryTitle = "Summary"
	summaryID    = "summary"
)

type planPages struct {
	v       plan.View
	loose   []api.Unfinished
	sums    map[string]string
	f       frame
	width   int
	p       palette
	editing target
}

func pagesOf(d api.PlanData, loose []api.Unfinished, cols int, editing target, p palette) []page {
	x := &planPages{v: d.View, loose: loose, sums: d.View.Plan.Digests(), f: newFrame(cols, planColumn), p: p, editing: editing}
	x.width = x.f.left
	if len(d.View.Plan.Steps) == 0 {
		return []page{x.old(d.Old, cols)}
	}
	out := x.build(cols)
	for i := range out {
		if out[i].solo > 0 {
			continue
		}
		out[i].parts = map[string]string{}
		for _, one := range out[i].left {
			if one.pick {
				out[i].parts[one.id] = x.sums[one.id]
			}
		}
	}
	return out
}

func (x *planPages) old(text string, cols int) page {
	f := newSolo(cols, stackWidth)
	out := page{title: "Plan of an older flow", solo: stackWidth}
	why := line{{text: "An older flow made this task. You can only look at it, then close it with flow reset and flow clean.", fg: x.p.peach}}
	out.left = []part{{rows: strips(wrap(why, f.left, 0))}}
	for i, s := range cleanLines(text) {
		if strings.TrimSpace(s) == "" {
			out.left = append(out.left, part{rows: []strip{{}}})
			continue
		}
		one := part{id: strconv.Itoa(i), pick: true, rows: strips(wrap(line{{text: s, fg: x.p.text}}, f.left, len(s)-len(strings.TrimLeft(s, " "))))}
		if i == 0 {
			one.gap = 1
		}
		out.left = append(out.left, one)
	}
	return out
}

func strips(lines []line) (out []strip) {
	for _, l := range lines {
		out = append(out, strip{line: l})
	}
	return out
}

func (x *planPages) repos() (out []string) {
	for _, s := range x.v.Plan.Steps {
		if !slices.Contains(out, s.Repo) {
			out = append(out, s.Repo)
		}
	}
	return out
}

type group struct {
	title string
	parts []part
}

func (x *planPages) join(groups []group) (out []part) {
	many := 0
	for _, g := range groups {
		if len(g.parts) > 0 {
			many++
		}
	}
	for _, g := range groups {
		for i, one := range g.parts {
			if i == 0 && many > 1 {
				head := part{rows: []strip{{line: line{{text: g.title, fg: x.p.purple}}}}}
				if len(out) > 0 {
					head.gap = 1
				}
				out = append(out, head)
			} else if len(out) > 0 {
				one.gap = 1
			}
			out = append(out, one)
		}
	}
	return out
}

func (x *planPages) build(cols int) (out []page) {
	p := x.v.Plan
	dot := span{text: "·", fg: x.p.grey}
	items := func(list []plan.Item) (out []part) {
		for _, i := range list {
			out = append(out, x.point(i.ID, dot, i.Text, "", false))
		}
		return out
	}
	var open []part
	for _, q := range p.Questions {
		open = append(open, x.point(q.ID, span{text: "?", fg: x.p.peach, bold: true}, q.Text, "Assumed: "+q.Assumption, false))
	}
	title := "Goal"
	if open = append(open, items(p.Decisions)...); len(open) > 0 {
		title = "Goal and decisions"
	}
	out = append(out, page{id: "goal", title: title, left: x.join([]group{
		{"Goal", []part{x.point(plan.GoalID, span{}, p.Goal, "", false)}}, {"Questions and decisions", open},
	})})
	for _, repo := range x.repos() {
		var steps []part
		for i, s := range p.Steps {
			if s.Repo == repo {
				steps = append(steps, x.point(s.ID, x.number(i), s.Text, "", x.doubtful(s)))
			}
		}
		out = append(out, page{id: "steps/" + repo, title: stepsTitle, sub: clean(repo), left: x.join([]group{{"", steps}}), side: x.step})
	}
	var same []part
	if len(p.Behavior) == 0 {
		same = []part{x.point(plan.NoBehavior, dot, plan.NoBehaviorText, "", false)}
	} else {
		var groups []group
		for _, r := range p.Behavior {
			i := slices.IndexFunc(groups, func(g group) bool { return g.title == clean(r.Repo) })
			if i < 0 {
				i, groups = len(groups), append(groups, group{title: clean(r.Repo)})
			}
			groups[i].parts = append(groups[i].parts, x.point(r.ID, x.sign(r), r.Name, "", false))
		}
		out = append(out, page{id: "behavior", title: "Behavior", left: x.join(groups), side: x.requirement})
	}
	var tests []part
	for _, t := range p.Tests {
		tests = append(tests, x.point(t.ID, dot, t.Text, "", false))
	}
	out = append(out, page{id: "tests", title: "Tests and scope", side: x.test, left: x.join([]group{
		{"Behavior", same}, {"Database and API", items(p.APIDB)}, {"Tests", tests}, {"Out of scope", items(p.OutOfScope)},
	})})
	return append(out, page{id: summaryID, title: summaryTitle, solo: soloWidth, live: func(now glance) []part { return x.summary(cols, now) }})
}

func (x *planPages) number(i int) span {
	return span{text: strconv.Itoa(i + 1), fg: x.p.yellow, bold: true}
}

func (x *planPages) sign(r plan.Requirement) span {
	c := x.p.yellow
	switch r.Operation {
	case plan.Added:
		c = x.p.green
	case plan.Removed:
		c = x.p.red
	}
	return span{text: r.Mark(), fg: c, bold: true}
}

func (x *planPages) doubtful(s plan.Step) bool {
	return len(s.MissingFiles) > 0 || slices.ContainsFunc(s.Evidence, func(e plan.Evidence) bool { return !e.Confirmed || x.v.HasMoved(s.Repo, e.File) })
}

func (x *planPages) point(id string, sign span, text, more string, doubt bool) part {
	out := part{id: id, pick: true, sign: sign}
	l := line{{text: clean(text), fg: x.p.text}}
	if doubt {
		l = append(l, span{text: " !", fg: x.p.peach, bold: true})
	}
	drafts, all := 0, 0
	for _, c := range x.v.Comments.Drafts {
		if c.ID == id && c.Place != (plan.Place{}) {
			drafts++
		}
	}
	for _, u := range x.loose {
		if u.Comment != nil && u.Comment.ID == id && u.Comment.Place != (plan.Place{}) {
			drafts++
		}
	}
	for _, r := range x.v.Comments.Sent {
		for _, c := range r.Comments {
			if at, _ := x.v.Plan.Find(c); c.ID == id && at != (plan.Place{}) {
				all++
			}
		}
	}
	if all += drafts; all > 0 {
		mark := span{text: fmt.Sprintf(" │%d", all), fg: x.p.grey}
		if drafts > 0 {
			mark.fg = x.p.peach
		}
		l = append(l, mark)
	}
	out.rows = strips(wrap(l, x.width, 0))
	if more != "" {
		out.rows = append(out.rows, strips(wrap(line{{text: clean(more), fg: x.p.grey}}, x.width, 0))...)
	}
	x.comments(&out, target{id: id}, x.width)
	return out
}

type target struct {
	id    string
	place plan.Place
}

func (t target) key() string { return t.id + "\x00" + t.place.String() }

func (x *planPages) comments(to *part, t target, width int) {
	grey, peach := x.p.grey, x.p.peach
	to.ref = t
	for _, c := range x.v.SentAt(t.id, t.place) {
		text := c.Text
		if c.Place != (plan.Place{}) && t.place == (plan.Place{}) {
			text = "about " + shortPlace(c.Place) + ": " + strings.TrimSpace(c.Quote) + "\n" + text
		}
		to.notes = append(to.notes, noteStrips(text, "sent", grey, grey, to.inset, width)...)
	}
	for _, c := range x.v.Comments.Drafts {
		if c.ID == t.id && c.Place == t.place {
			to.draft = noteStrips(c.Text, "", peach, grey, to.inset, width)
		}
	}
	to.notes = append(to.notes, x.unfinished(t, to.inset, width)...)
}

func (x *planPages) unfinished(t target, from, width int) (out []strip) {
	for _, u := range x.loose {
		if t != x.editing && u.Comment != nil && u.Comment.ID == t.id && u.Comment.Place == t.place {
			out = append(out, noteStrips(u.Text(), unfinishedTag, x.p.peach, x.p.grey, from, width)...)
		}
	}
	return out
}

func shortPlace(p plan.Place) string {
	p.File = path.Base(p.File)
	if p.File == "." {
		p.File = ""
	}
	if p.Scenario != "" && p.Field == "" {
		return clean(p.Scenario)
	}
	return clean(p.String())
}

type sidePage struct {
	x   *planPages
	of  string
	out []part
}

func (s *sidePage) add(id string, gap int, lines ...line) {
	s.out = append(s.out, part{id: id, pick: id != "", gap: gap, rows: strips(lines)})
}

func (s *sidePage) note(place plan.Place, inset int) {
	last := &s.out[len(s.out)-1]
	last.inset = inset
	s.x.comments(last, target{s.of, place}, s.x.f.right)
}

func (s *sidePage) text(id string, gap int, l line) { s.add(id, gap, wrap(l, s.x.f.right, 0)...) }

func (s *sidePage) gap() int { return min(1, len(s.out)) }

func (s *sidePage) named(id string, sign span, text string) {
	lines := wrap(line{{text: clean(text), fg: s.x.p.text}}, s.x.f.right-3, 0)
	for i := range lines {
		before := span{}
		if i == 0 {
			before = sign
		}
		lines[i] = append(pad(line{before}, 3), lines[i]...)
	}
	s.add(id, 0, lines...)
}

func (s *sidePage) label(text string) {
	s.add("", s.gap(), line{{text: text, fg: s.x.p.purple}})
}

func (x *planPages) step(id string) []part {
	i := slices.IndexFunc(x.v.Plan.Steps, func(s plan.Step) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	step, s, p := x.v.Plan.Steps[i], &sidePage{x: x, of: id}, x.p
	for i, f := range step.NewFiles {
		s.text(fmt.Sprintf("new/%d", i), 0, line{{text: clean(f), fg: p.turquoise}, {text: "  new file", fg: p.green}})
		s.note(plan.Place{File: f, Field: plan.NewFile}, 2)
	}
	for i, f := range step.MissingFiles {
		s.text(fmt.Sprintf("missing/%d", i), 0, line{{text: clean(f), fg: p.turquoise}, {text: "  not in the repository", fg: p.peach}})
		s.note(plan.Place{File: f, Field: plan.MissingFile}, 2)
	}
	for i, e := range step.Evidence {
		name := clean(e.File)
		where := line{{text: path.Base(name), fg: p.turquoise}}
		if dir := strings.TrimSuffix(name, path.Base(name)); (line{{text: name}}).width() <= x.f.right && dir != "" {
			where = append(line{{text: dir, fg: p.grey}}, where...)
		}
		s.text("", s.gap(), where)
		moved := x.v.HasMoved(step.Repo, e.File)
		if moved {
			s.text("", 0, line{{text: "This file changed on the base branch since the plan.", fg: p.peach}})
		}
		s.text("", 0, line{{text: clean(e.Reason), fg: p.grey}})
		if !e.Confirmed {
			s.text("", 0, line{{text: "Not confirmed: this text is not in the file.", fg: p.peach}})
			s.text(fmt.Sprintf("%d/1", i), 0, line{{text: clean(e.FocusText), fg: p.text}})
			if len(e.Code) == 0 {
				s.note(plan.Place{File: e.File, Line: e.FocusStart}, 2)
			}
		}
		s.code(i, e)
	}
	var behavior, tests []func()
	for _, r := range x.v.Plan.Behavior {
		if r.Step == id {
			behavior = append(behavior, func() { s.named("", x.sign(r), r.Name) })
		}
	}
	for _, t := range x.v.Plan.Tests {
		if t.Step == id {
			tests = append(tests, func() { s.named("", span{text: "·", fg: p.grey}, t.Text) })
		}
	}
	for i, list := range [][]func(){behavior, tests} {
		if len(list) > 0 {
			s.label([]string{"Behavior", "Tests"}[i])
		}
		for _, add := range list {
			add()
		}
	}
	return s.out
}

func (s *sidePage) code(at int, e plan.Evidence) {
	f, p := diffFile{name: e.File}, s.x.p
	for i, text := range e.Code {
		f.lines = append(f.lines, diffLine{kind: ' ', new: e.Start + i, text: text})
	}
	paint := highlight(f, p)
	for i, l := range f.lines {
		rows := codeStrips(paint[i], fmt.Sprintf("%4d", l.new), codeLead, s.x.f.right)
		focus := l.new >= e.FocusStart && l.new <= e.FocusEnd
		for j := range rows {
			rows[j].number.fg, rows[j].bg = p.grey, p.code
			if focus {
				rows[j].number.fg, rows[j].bg = p.yellow, p.focus
			}
		}
		s.out = append(s.out, part{id: fmt.Sprintf("%d/%d", at, l.new), pick: true, start: l.new == e.FocusStart, rows: rows})
		s.note(plan.Place{File: e.File, Line: l.new}, codeLead)
	}
}

func (x *planPages) carried(s *sidePage, title, id string) {
	i := slices.IndexFunc(x.v.Plan.Steps, func(s plan.Step) bool { return s.ID == id })
	if i < 0 {
		return
	}
	s.label(title)
	s.named("", x.number(i), x.v.Plan.Steps[i].Text)
}

func (x *planPages) test(id string) []part {
	s := &sidePage{x: x}
	for _, t := range x.v.Plan.Tests {
		if t.ID == id {
			x.carried(s, "Checks step", t.Step)
		}
	}
	return s.out
}

func (x *planPages) requirement(id string) []part {
	i := slices.IndexFunc(x.v.Plan.Behavior, func(r plan.Requirement) bool { return r.ID == id })
	if i < 0 {
		return nil
	}
	r, s, p := x.v.Plan.Behavior[i], &sidePage{x: x, of: id}, x.p
	where := line{{text: clean(openspec.SpecPath(r.Capability)), fg: p.turquoise}}
	if where.width() > x.f.right {
		where[0].text = clean(r.Capability)
	}
	if r.Retires {
		where = append(where, span{text: "  the file disappears", fg: p.red})
	}
	s.text("", 0, where)
	say := func(id, name, text string, fg color.Color) {
		if text != "" {
			s.text(id, s.gap(), line{{text: name + clean(text), fg: fg}})
			s.note(plan.Place{Field: id}, 2)
		}
	}
	grey, plainText := p.grey, p.text
	say(plan.Purpose, "Purpose: ", r.Purpose, grey)
	text, before := r.Previous()
	if text != r.Text {
		say(plan.OldText, "Today: ", text, grey)
	}
	say(plan.Text, "", r.Text, plainText)
	find := func(list []plan.Scenario, name string) (plan.Scenario, bool) {
		i := slices.IndexFunc(list, func(s plan.Scenario) bool { return s.Name == name })
		if i < 0 {
			return plan.Scenario{}, false
		}
		return list[i], true
	}
	scenario := func(id, field string, one plan.Scenario, tag line, today string) {
		lines := wrap(append(line{{text: clean(one.Name), fg: p.text, bold: true}}, tag...), x.f.right, 0)
		inside := func(text string, fg color.Color) {
			for _, l := range wrap(line{{text: clean(text), fg: fg}}, x.f.right-2, 0) {
				lines = append(lines, append(line{{text: "  "}}, l...))
			}
		}
		if today != "" {
			inside("Today: "+today, grey)
		}
		inside(one.Sentence(), plainText)
		s.add(id, s.gap(), lines...)
		s.note(plan.Place{Scenario: one.Name, Field: field}, 2)
	}
	for i, one := range r.Scenarios {
		tag, today := line(nil), ""
		if r.Operation == plan.Modified {
			old, known := find(before, one.Name)
			switch {
			case !known:
				tag = line{{text: "  new", fg: p.green}}
			case old != one:
				today = old.Sentence()
			}
		}
		scenario(fmt.Sprintf("scenario/%d", i), "", one, tag, today)
	}
	for i, one := range before {
		if _, kept := find(r.Scenarios, one.Name); !kept {
			scenario(fmt.Sprintf("gone/%d", i), plan.Before, one, line{{text: "  removed", fg: p.red}}, "")
		}
	}
	say(plan.Reason, "Reason: ", r.Reason, plainText)
	say(plan.Migration, "Migration: ", r.Migration, plainText)
	x.carried(s, "Carries out step", r.Step)
	return s.out
}

func (x *planPages) summary(cols int, now glance) (out []part) {
	f, p := newSolo(cols, soloWidth), x.p
	center := func(gap int, l line) {
		out = append(out, part{gap: gap, rows: []strip{{line: l.cut(f.left), center: true}}})
	}
	counts := ""
	for _, one := range []struct {
		n    int
		word string
	}{{len(x.repos()), "repositor"}, {len(x.v.Plan.Steps), "step"}, {len(x.v.Plan.Behavior), "behavior change"}, {len(x.v.Plan.Tests), "test"}} {
		text := plural(one.n, one.word)
		if one.word == "repositor" {
			text = strings.TrimSuffix(text, "s") + map[bool]string{true: "y", false: "ies"}[one.n == 1]
		}
		if one.n == 0 || len(counts)+2+len(text) > f.left {
			continue
		}
		if counts != "" {
			counts += "  "
		}
		counts += text
	}
	center(0, line{{text: counts, fg: p.text}})
	if now.hidden > 0 {
		center(0, line{{text: plural(now.hidden, "page") + " you saw did not change", fg: p.grey}})
	}
	unseen := unseenParts(now.left, f.left, p)
	if len(unseen) > 0 {
		out, unseen = append(out, unseen[0]), unseen[1:]
	}
	tracks := x.tracks(cols, f.left, now.track)
	tracks[0].gap = 1
	out = append(append(out, tracks...), unseen...)
	order := x.v.Plan.Order()
	at := func(id string) int {
		if i := slices.Index(order, id); i >= 0 {
			return i
		}
		return len(order)
	}
	list := slices.Clone(x.v.Comments.Drafts)
	slices.SortStableFunc(list, func(a, b plan.Comment) int {
		if a.ID != b.ID {
			return at(a.ID) - at(b.ID)
		}
		return cmp.Or(strings.Compare(a.Place.File, b.Place.File), a.Place.Line-b.Place.Line)
	})
	missing := func(t target) bool {
		return !slices.ContainsFunc(list, func(c plan.Comment) bool { return c.ID == t.id && c.Place == t.place })
	}
	for _, u := range x.loose {
		if u.Comment != nil && missing(target{u.Comment.ID, u.Comment.Place}) {
			one := *u.Comment
			one.Text = ""
			list = append(list, one)
		}
	}
	if x.editing.id != "" && missing(x.editing) {
		list = append(list, plan.Comment{ID: x.editing.id, Place: x.editing.place})
	}
	if len(x.v.Comments.Drafts)+len(x.loose) == 0 {
		center(2, line{{text: "no comments", fg: p.grey}})
	}
	if missing(target{id: plan.General}) {
		list = append(list, plan.Comment{ID: plan.General})
	}
	about := func(c plan.Comment) []strip {
		quote, known := x.v.Plan.At(c.ID, c.Place)
		label := x.v.Plan.Label(c.ID) + "  "
		if c.Place != (plan.Place{}) {
			label += shortPlace(c.Place) + "  "
		}
		switch {
		case c.ID == plan.General:
			return strips([]line{{{text: "General comment", fg: p.turquoise}}})
		case !known:
			quote, label = c.Quote, ""
		}
		l := line{{text: label, fg: p.turquoise}, {text: strings.TrimSpace(clean(quote)), fg: p.text}}
		if !known {
			l = append(l, span{text: "  no longer in the plan", fg: p.peach})
		}
		return strips(wrap(l, f.left, 0))
	}
	grey, peach := p.grey, p.peach
	for i, c := range list {
		t := target{c.ID, c.Place}
		one := part{id: t.key(), ref: t, pick: true, gap: 1, rows: about(c), notes: x.unfinished(t, 0, f.left), draft: noteStrips(c.Text, "", peach, grey, 0, f.left)}
		if i == 0 {
			one.gap = 2
		}
		out = append(out, one)
	}
	for i, c := range x.v.Lost() {
		if i == 0 {
			out = append(out, part{gap: 2, rows: []strip{{line: line{{text: "Sent earlier", fg: p.purple}}}}})
		}
		out = append(out, part{rows: about(c), notes: noteStrips(c.Text, "sent", grey, grey, 0, f.left)})
	}
	return out
}
