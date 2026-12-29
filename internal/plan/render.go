package plan

import (
	"fmt"
	"slices"
	"strings"
)

type View struct {
	Plan     Plan            `json:"plan"`
	SHA      string          `json:"sha256"`
	Comments Comments        `json:"comments"`
	Moved    map[string]bool `json:"moved"`
	Done     int             `json:"done"`
	All      int             `json:"all"`
}

func (v View) HasMoved(repo, file string) bool { return v.Moved[repo+"/"+file] }

func (v View) SentAt(id string, at Place) (out []Comment) {
	for _, r := range v.Comments.Sent {
		for _, c := range r.Comments {
			if place, _ := v.Plan.Find(c); c.ID == id && place == at {
				out = append(out, c)
			}
		}
	}
	return out
}

func (v View) Lost() (out []Comment) {
	for _, r := range v.Comments.Sent {
		for _, c := range r.Comments {
			if _, known := v.Plan.Quote(c.ID); !known {
				out = append(out, c)
			}
		}
	}
	return out
}

func (v View) LostDrafts() (out []Comment) {
	for _, c := range v.Comments.Drafts {
		if _, known := v.Plan.Quote(c.ID); !known {
			out = append(out, c)
		}
	}
	return out
}

type page struct {
	View
	b strings.Builder
}

func (p *page) line(indent int, format string, args ...any) {
	p.b.WriteString(strings.TrimRight(strings.Repeat("  ", indent)+fmt.Sprintf(format, args...), " ") + "\n")
}

func (p *page) comments(indent int, id string) {
	show := func(kind string, c Comment) {
		if c.ID != id {
			return
		}
		about := ""
		if c.Place != (Place{}) {
			about = " " + c.Place.String() + ":"
		}
		p.line(indent, "[%s]%s %s", kind, about, c.Text)
	}
	for _, r := range p.View.Comments.Sent {
		for _, c := range r.Comments {
			show("sent", c)
		}
	}
	for _, c := range p.View.Comments.Drafts {
		show("draft", c)
	}
}

func (p *page) section(title string, n int) {
	if n > 0 {
		p.line(0, "\n%s", title)
	}
}

func (p *page) items(title string, list []Item) {
	p.section(title, len(list))
	for _, i := range list {
		p.line(1, "- %s", i.Text)
		p.comments(2, i.ID)
	}
}

func (v View) Text() string {
	p := &page{View: v}
	many := false
	for _, s := range v.Plan.Steps {
		many = many || s.Repo != v.Plan.Steps[0].Repo
	}
	last := ""
	repo := func(name string) {
		if many && name != last {
			p.line(1, "%s:", name)
		}
		last = name
	}
	p.line(0, "Goal\n  %s", v.Plan.Goal)
	p.comments(2, GoalID)
	p.section("Questions and decisions", len(v.Plan.Questions)+len(v.Plan.Decisions))
	for _, q := range v.Plan.Questions {
		p.line(1, "? %s\n    Assumption: %s", q.Text, q.Assumption)
		p.comments(2, q.ID)
	}
	for _, d := range v.Plan.Decisions {
		p.line(1, "- %s", d.Text)
		p.comments(2, d.ID)
	}
	p.section("Steps", len(v.Plan.Steps))
	for i, s := range v.Plan.Steps {
		repo(s.Repo)
		p.line(1, "%d. %s", i+1, s.Text)
		for _, f := range s.NewFiles {
			p.line(2, "+ %s", f)
		}
		for _, e := range s.Evidence {
			note := ""
			if !e.Confirmed {
				note = " (not confirmed)"
			} else if v.HasMoved(s.Repo, e.File) {
				note = " (changed on main)"
			}
			p.line(2, "> %s:%d-%d%s: %s", e.File, e.Start, e.End, note, e.Reason)
			for j, l := range e.Code {
				mark := " "
				if n := e.Start + j; n >= e.FocusStart && n <= e.FocusEnd {
					mark = "*"
				}
				p.line(3, "%s%4d  %s", mark, e.Start+j, l)
			}
		}
		p.comments(2, s.ID)
	}
	p.section("Behavior", 1)
	if len(v.Plan.Behavior) == 0 {
		p.line(1, "%s", NoBehaviorText)
		p.comments(2, NoBehavior)
	}
	last = ""
	for _, r := range v.Plan.Behavior {
		repo(r.Repo)
		p.line(1, "%s %s: %s", r.Mark(), r.Capability, r.Name)
		if r.Operation == Removed {
			p.line(2, "Reason: %s\n    Migration: %s", r.Reason, r.Migration)
			if r.Retires {
				p.line(2, "This is the last requirement, so its file disappears.")
			}
		} else {
			p.line(2, "%s", r.Text)
		}
		for _, s := range r.Scenarios {
			p.line(2, "%s: when %s, then %s", s.Name, s.When, s.Then)
		}
		p.comments(2, r.ID)
	}
	p.items("Database and API", v.Plan.APIDB)
	p.section("Tests", len(v.Plan.Tests))
	last = ""
	for _, t := range v.Plan.Tests {
		repo(t.Repo)
		where := ""
		if n := slices.IndexFunc(v.Plan.Steps, func(s Step) bool { return s.ID == t.Step }) + 1; n > 0 {
			where = fmt.Sprintf(" (step %d)", n)
		}
		p.line(1, "- %s%s", t.Text, where)
		p.comments(2, t.ID)
	}
	p.items("Out of scope", v.Plan.OutOfScope)
	p.tracks()
	lost, drafts := v.Lost(), v.LostDrafts()
	p.section("General comments", len(lost)+len(drafts))
	for _, list := range []struct {
		name string
		all  []Comment
	}{{"sent", lost}, {"draft", drafts}} {
		for _, c := range list.all {
			p.line(1, "[%s] %s", list.name, c.Text)
			if c.Quote != "" {
				p.line(2, "about: %s", c.Quote)
			}
		}
	}
	if v.All > 0 {
		p.line(0, "\nTasks done: %d/%d", v.Done, v.All)
	}
	return p.b.String()
}

func (r Requirement) Mark() string {
	switch r.Operation {
	case Added:
		return "+"
	case Removed:
		return "-"
	}
	return "~"
}
