package tui

import (
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/plan"
)

const scenarioWidth = 22

func (x *planPage) behavior() {
	x.title("Behavior")
	if len(x.v.Plan.Behavior) == 0 {
		x.add(element{id: plan.NoBehavior, text: plan.NoBehaviorText})
		return
	}
	last := ""
	for _, r := range x.v.Plan.Behavior {
		x.repo(r.Repo, &last)
		ref := "reason"
		if r.Operation != plan.Removed {
			ref = plural(len(r.Scenarios), "scenario")
		}
		c := x.p.yellow
		switch r.Operation {
		case plan.Added:
			c = x.p.green
		case plan.Removed:
			c = x.p.red
		}
		x.add(element{
			id: r.ID, mark: span{text: r.Mark(), fg: c, bold: true}, indent: 3, text: r.Name,
			ref: line{{text: x.arrow(r.ID) + ref, fg: x.p.turquoise}}, opens: true, body: x.requirement(r),
		})
	}
}

type changes struct {
	x   *planPage
	out []planLine
}

func (c *changes) row(indent int, name, text string, sign byte) {
	const from = 3
	p, width := c.x.p, c.x.width-from-indent
	l, room := line{{text: clean(text), fg: p.text}}, width
	bg, fg := p.added, p.green
	if sign == '-' {
		bg, fg = p.removed, p.red
	}
	if sign != ' ' {
		room -= 3
	}
	for i, one := range wrap(l, room, 0) {
		if sign != ' ' {
			mark := "  "
			if i == 0 {
				mark = string(sign) + " "
			}
			one = pad(append(line{{text: mark, fg: fg}}, one...), width)
			for j := range one {
				one[j].bg = bg
			}
		}
		before := line{{text: strings.Repeat(" ", indent)}}
		if i == 0 && name != "" {
			before = pad(line{{text: clean(name), fg: p.text, bold: true}}.cut(indent-2), indent)
		}
		c.out = append(c.out, planLine{line: append(before, one...), from: from})
	}
}

func (c *changes) pair(indent int, name, keyword, old, now string) {
	if old == now {
		c.row(indent, name, keyword+now, ' ')
		return
	}
	if old != "" {
		c.row(indent, name, keyword+old, '-')
		name = ""
	}
	if now != "" {
		c.row(indent, name, keyword+now, '+')
	}
}

func (c *changes) scenario(name string, old, now plan.Scenario) {
	indent := scenarioWidth
	long := line{{text: clean(name)}}.width() > scenarioWidth-2
	if !c.x.wide || long {
		at := len(c.out)
		c.row(0, "", name, ' ')
		for _, l := range c.out[at:] {
			l.line[1].bold = true
		}
		name = ""
	}
	if !c.x.wide {
		indent = 2
	}
	c.pair(indent, name, "when ", old.When, now.When)
	c.pair(indent, "", "then ", old.Then, now.Then)
}

func (x *planPage) requirement(r plan.Requirement) []planLine {
	if !x.open[r.ID] {
		return nil
	}
	c := &changes{x: x}
	file, gone := openspec.SpecPath(r.Capability), "  the file disappears"
	if !x.wide {
		file, gone = r.Capability, "  disappears"
	}
	head := line{{text: clean(file), fg: x.p.turquoise}}
	if r.Retires {
		head = append(head, span{text: gone, fg: x.p.red})
	}
	c.out = append(c.out, planLine{line: head, from: 3})
	if r.Purpose != "" {
		c.row(0, "", "Purpose: "+r.Purpose, ' ')
	}
	text, before := r.Previous()
	if r.Operation == plan.Removed {
		if text != "" {
			c.row(0, "", text, '-')
		}
		c.row(0, "", "Reason: "+r.Reason, ' ')
		c.row(0, "", "Migration: "+r.Migration, ' ')
		for _, s := range before {
			c.scenario(s.Name, s, plan.Scenario{})
		}
		return c.out
	}
	if r.Operation == plan.Added {
		c.row(0, "", r.Text, ' ')
		for _, s := range r.Scenarios {
			c.scenario(s.Name, s, s)
		}
		return c.out
	}
	c.pair(0, "", "", text, r.Text)
	find := func(list []plan.Scenario, name string) plan.Scenario {
		if i := slices.IndexFunc(list, func(s plan.Scenario) bool { return s.Name == name }); i >= 0 {
			return list[i]
		}
		return plan.Scenario{}
	}
	for _, s := range r.Scenarios {
		c.scenario(s.Name, find(before, s.Name), s)
	}
	for _, s := range before {
		if find(r.Scenarios, s.Name).Name == "" {
			c.scenario(s.Name, s, plan.Scenario{})
		}
	}
	return c.out
}
