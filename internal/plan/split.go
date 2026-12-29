package plan

import (
	"slices"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/split"
)

const (
	manySteps = 20
	manyFiles = 40
	trackID   = "track/"
)

type Track = split.Track

func TrackID(name string) string { return trackID + name }

func (p *Plan) Divide(limit int) {
	one := p.divided(limit)
	p.Split = &one
}

func (p Plan) divided(limit int) split.Split {
	var steps []split.Step
	for _, s := range p.Steps {
		steps = append(steps, split.Step{ID: s.ID, Repo: s.Repo, Track: s.Track, Files: slices.Concat(s.Files, s.NewFiles), Needs: s.Needs})
	}
	var reqs []split.Requirement
	for _, r := range p.Behavior {
		reqs = append(reqs, split.Requirement{Repo: r.Repo, Capability: r.Capability, Name: r.Name, Step: r.Step})
	}
	return split.Of(steps, reqs, limit)
}

func (p Plan) Divided() split.Split {
	if p.Split != nil {
		return *p.Split
	}
	one := p.divided(1)
	one.Single = split.Older
	return one
}

func (p Plan) Tracks() []split.Track {
	if p.Split == nil || p.Split.Single != "" {
		return nil
	}
	return p.Split.Tracks
}

func (p Plan) trackQuote(id string) (string, bool) {
	for _, t := range p.Tracks() {
		if TrackID(t.Name) == id {
			return "steps " + p.numbers(t.Steps), true
		}
	}
	return "", false
}

func (p Plan) numbers(ids []string) string {
	var out []string
	for i, s := range p.Steps {
		if slices.Contains(ids, s.ID) {
			out = append(out, strconv.Itoa(i+1))
		}
	}
	return strings.Join(out, ", ")
}

func (p Plan) FileCount() int {
	files := map[[2]string]bool{}
	for _, s := range p.Steps {
		for _, f := range slices.Concat(s.Files, s.NewFiles) {
			files[[2]string{s.Repo, f}] = true
		}
	}
	return len(files)
}

func (p Plan) Large() bool { return len(p.Steps) > manySteps || p.FileCount() > manyFiles }

func (p Plan) Why() string {
	s := p.Divided()
	repos := len(s.Tracks[0].Repos)
	limit := strconv.Itoa(s.Limit) + " tracks"
	switch s.Single {
	case split.Older, split.NoTracks:
		return "an older flow made this plan, so it is not divided"
	case split.Small:
		return "a plan of fewer than " + strconv.Itoa(split.MinSteps) + " steps is not divided"
	case split.LimitOne:
		return "the limit is 1 track"
	case split.ManyRepos:
		return strconv.Itoa(repos) + " repositories do not fit in " + limit
	case split.RepoCycle:
		return "the repositories need each other"
	case split.OverLimit:
		return "the plan does not fit in " + limit
	case split.OneGroup:
		return "all steps belong together"
	case split.NotParallel:
		return "no tracks could work at the same time"
	}
	return ""
}

func (p Plan) Joins(track string) (out []string) {
	s, inside := p.Divided(), map[string]bool{track: true}
	for i := len(s.Joined) - 1; i >= 0; i-- {
		j := s.Joined[i]
		if !inside[j.Into] {
			continue
		}
		inside[j.From] = true
		text := j.From + " joined " + j.Into + ": "
		switch j.Reason {
		case split.ByFile:
			text += "both change " + strings.Join(j.Shared, ", ")
		case split.ByRequirement:
			text += "both carry out the requirement " + strings.Join(j.Shared, ", ")
		case split.ByCycle:
			text += "they need each other"
		case split.ByLimit:
			text += "the limit is " + strconv.Itoa(s.Limit) + " tracks"
		}
		out = append(out, text)
	}
	slices.Reverse(out)
	return out
}

func (p *page) tracks() {
	d := p.View.Plan
	if len(d.Steps) == 0 {
		return
	}
	p.section("Tracks", 1)
	if len(d.Tracks()) == 0 {
		p.line(1, "1 track: %s", d.Why())
	}
	for _, t := range d.Tracks() {
		after := ""
		if len(t.Waits) > 0 {
			after = ", after " + strings.Join(t.Waits, ", ")
		}
		p.line(1, "%s: %s, steps %s%s", t.Name, strings.Join(t.Repos, ", "), d.numbers(t.Steps), after)
		for _, text := range d.Joins(t.Name) {
			p.line(2, "%s", text)
		}
		p.comments(2, TrackID(t.Name))
	}
	if len(d.Tracks()) > 0 {
		p.line(1, "This flow does not run tracks at the same time yet: one agent carries out the whole plan.")
	}
	if !d.Large() {
		return
	}
	p.line(1, "Large plan: %d steps, %d files.", len(d.Steps), d.FileCount())
	if parts := d.Divided().Parts; len(parts) > 1 {
		p.line(1, "These parts do not depend on each other and could be separate tasks:")
		for _, ids := range parts {
			p.line(2, "- steps %s", d.numbers(ids))
		}
	} else {
		p.line(1, "Its steps depend on each other. Consider only the shared part first, and a new task for the rest after its merge.")
	}
}
