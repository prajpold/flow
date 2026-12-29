package api

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/prajpold/flow/internal/plan"
)

type Seen struct {
	Page    string            `json:"page"`
	Parts   map[string]string `json:"parts"`
	Plan    *PlanRef          `json:"plan,omitempty"`
	Commits []Commit          `json:"commits,omitempty"`
	At      time.Time         `json:"at,omitzero"`
	Was     *Seen             `json:"was,omitempty"`
}

func (s Seen) Version() string {
	if s.Plan != nil {
		return s.Plan.SHA
	}
	return CodeVersion(s.Commits)
}

func (s Seen) Before(version string) (Seen, bool) {
	if s.Version() != version {
		return s, true
	}
	if s.Was != nil {
		return *s.Was, true
	}
	return Seen{}, false
}

func (s Seen) Shows(parts map[string]string) bool { return maps.Equal(s.Parts, parts) }

type Place struct {
	Of    string `json:"of"`
	Page  string `json:"page"`
	Left  string `json:"left,omitempty"`
	Side  string `json:"side,omitempty"`
	Right bool   `json:"right,omitempty"`
}

type Pages struct {
	Of    string            `json:"of"`
	Parts map[string]string `json:"parts"`
}

type Unfinished struct {
	Window  string        `json:"window"`
	Note    *Note         `json:"note,omitempty"`
	Comment *plan.Comment `json:"comment,omitempty"`
	At      time.Time     `json:"at,omitzero"`
}

func (u Unfinished) Text() string {
	switch {
	case u.Note != nil:
		return u.Note.Text
	case u.Comment != nil:
		return u.Comment.Text
	}
	return ""
}

func (u Unfinished) Same(o Unfinished) bool {
	switch {
	case u.Window != o.Window:
		return false
	case u.Note != nil && o.Note != nil:
		return u.Note.ID == o.Note.ID
	case u.Comment != nil && o.Comment != nil:
		return u.Comment.ID == o.Comment.ID && u.Comment.Place == o.Comment.Place
	}
	return false
}

type Review struct {
	Pages      Pages           `json:"pages"`
	Seen       map[string]Seen `json:"seen,omitempty"`
	Place      *Place          `json:"place,omitempty"`
	Unfinished []Unfinished    `json:"unfinished,omitempty"`
}

func (r Review) Count(of string) (seen, all int) {
	if of == "" || r.Pages.Of != of {
		return 0, 0
	}
	for id, sum := range r.Pages.Parts {
		if one, ok := r.Seen[id]; ok && PartsSum(one.Parts) == sum {
			seen++
		}
	}
	return seen, len(r.Pages.Parts)
}

func PartsSum(parts map[string]string) string {
	var all []string
	for _, k := range slices.Sorted(maps.Keys(parts)) {
		all = append(all, k, parts[k])
	}
	return plan.Version(all...)
}

type Reviews struct {
	Plan Review `json:"plan"`
	Code Review `json:"code"`
}

func (r *Reviews) Of(kind ReviewKind) *Review {
	if kind == PlanKind {
		return &r.Plan
	}
	return &r.Code
}

func (r Reviews) Stamp() string {
	if len(r.Plan.Seen)+len(r.Code.Seen) == 0 {
		return ""
	}
	data, _ := json.Marshal([]map[string]Seen{r.Plan.Seen, r.Code.Seen})
	return plan.Version(string(data))
}

type ReviewKind string

const (
	PlanKind ReviewKind = "plan"
	CodeKind ReviewKind = "code"
)

type ReviewChange struct {
	Kind       ReviewKind  `json:"kind"`
	Pages      *Pages      `json:"pages,omitempty"`
	Seen       *Seen       `json:"seen,omitempty"`
	NotSeen    string      `json:"not_seen,omitempty"`
	Place      *Place      `json:"place,omitempty"`
	Unfinished *Unfinished `json:"unfinished,omitempty"`
}

func (c ReviewChange) Apply(to *Reviews, now time.Time) {
	r := to.Of(c.Kind)
	if c.Pages != nil {
		r.Pages = *c.Pages
	}
	if c.Seen != nil {
		one := *c.Seen
		one.At, one.Was = now, nil
		if old, ok := r.Seen[one.Page]; ok {
			if old, ok = old.Before(one.Version()); ok {
				old.Was = nil
				one.Was = &old
			}
		}
		r.Seen = maps.Clone(r.Seen)
		if r.Seen == nil {
			r.Seen = map[string]Seen{}
		}
		r.Seen[one.Page] = one
	}
	if c.NotSeen != "" {
		r.Seen = maps.Clone(r.Seen)
		if old := r.Seen[c.NotSeen]; old.Was != nil {
			r.Seen[c.NotSeen] = *old.Was
		} else {
			delete(r.Seen, c.NotSeen)
		}
	}
	if c.Place != nil {
		r.Place = c.Place
	}
	if u := c.Unfinished; u != nil {
		r.Unfinished = slices.DeleteFunc(slices.Clone(r.Unfinished), u.Same)
		if u.Text() != "" {
			one := *u
			one.At = now
			r.Unfinished = append(r.Unfinished, one)
		}
	}
}

func CodeVersion(commits []Commit) string {
	var all []string
	for _, c := range commits {
		all = append(all, c.Repo, c.Commit)
	}
	return plan.Version(all...)
}

func (s State) CodeVersion() string {
	var all []Commit
	for _, r := range s.Repos {
		all = append(all, Commit{r.Name, r.ImportedCommit})
	}
	return CodeVersion(all)
}

type SaveReview struct {
	Task   string       `json:"task"`
	Change ReviewChange `json:"change"`
}
