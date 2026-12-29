package plan

import (
	"fmt"
	"slices"
	"strings"
)

const (
	NewFile     = "new_file"
	MissingFile = "missing_file"
	OldText     = "old_text"
	Text        = "text"
	Purpose     = "purpose"
	Reason      = "reason"
	Migration   = "migration"
	Before      = "before"
)

type Place struct {
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Scenario string `json:"scenario,omitempty"`
	Field    string `json:"field,omitempty"`
}

func (p Place) String() string {
	switch {
	case p.Line > 0:
		return fmt.Sprintf("%s:%d", p.File, p.Line)
	case p.Field == NewFile:
		return "new file " + p.File
	case p.File != "":
		return "file " + p.File
	case p.Scenario != "" && p.Field == Before:
		return fmt.Sprintf("old scenario %q", p.Scenario)
	case p.Scenario != "":
		return fmt.Sprintf("scenario %q", p.Scenario)
	}
	return strings.ReplaceAll(p.Field, "_", " ")
}

func (s Scenario) Sentence() string { return "when " + s.When + ", then " + s.Then }

func (s Step) at(p Place) (string, bool) {
	switch {
	case p.Field == NewFile:
		return p.File, slices.Contains(s.NewFiles, p.File)
	case p.Field == MissingFile:
		return p.File, slices.Contains(s.MissingFiles, p.File)
	}
	for _, e := range s.Evidence {
		if e.File != p.File {
			continue
		}
		if i := p.Line - e.Start; i >= 0 && i < len(e.Code) {
			return e.Code[i], true
		}
		if len(e.Code) == 0 && p.Line == e.FocusStart {
			return e.FocusText, true
		}
	}
	return "", false
}

func (r Requirement) at(p Place) (string, bool) {
	old, before := r.Previous()
	if p.Scenario != "" {
		list := r.Scenarios
		if p.Field == Before {
			list = before
		}
		i := slices.IndexFunc(list, func(s Scenario) bool { return s.Name == p.Scenario })
		if i < 0 {
			return "", false
		}
		return list[i].Sentence(), true
	}
	text := map[string]string{OldText: old, Text: r.Text, Purpose: r.Purpose, Reason: r.Reason, Migration: r.Migration}[p.Field]
	return text, text != ""
}

func (p Plan) At(id string, at Place) (string, bool) {
	if at == (Place{}) {
		return p.Quote(id)
	}
	for _, s := range p.Steps {
		if s.ID == id {
			return s.at(at)
		}
	}
	for _, r := range p.Behavior {
		if r.ID == id {
			return r.at(at)
		}
	}
	return "", false
}

func (p Plan) Find(c Comment) (Place, bool) {
	if c.Place == (Place{}) {
		return c.Place, true
	}
	if quote, known := p.At(c.ID, c.Place); known && quote == c.Quote {
		return c.Place, true
	}
	if strings.TrimSpace(c.Quote) == "" {
		return Place{}, false
	}
	for _, s := range p.Steps {
		if s.ID != c.ID || c.Place.Line == 0 {
			continue
		}
		best, away := Place{}, 0
		for _, e := range s.Evidence {
			for i, text := range e.Code {
				far := max(e.Start+i-c.Place.Line, c.Place.Line-e.Start-i)
				if e.File == c.Place.File && text == c.Quote && (best.Line == 0 || far < away) {
					best, away = Place{File: e.File, Line: e.Start + i}, far
				}
			}
		}
		return best, best.Line > 0
	}
	for _, r := range p.Behavior {
		if r.ID != c.ID || c.Place.Scenario == "" || c.Place.Field != "" {
			continue
		}
		for _, s := range r.Scenarios {
			if s.Sentence() == c.Quote {
				return Place{Scenario: s.Name}, true
			}
		}
	}
	return Place{}, false
}
