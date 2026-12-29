package api

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/plan"
)

type Note struct {
	ID      string `json:"id,omitempty"`
	Version string `json:"version,omitempty"`
	Repo    string `json:"repo,omitempty"`
	File    string `json:"file,omitempty"`
	Old     bool   `json:"old,omitempty"`
	Line    int    `json:"line"`
	Quote   string `json:"quote"`
	Text    string `json:"text"`
}

type Ref struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

func (n Note) Hash() string {
	return plan.Version(n.Repo, n.File, strconv.FormatBool(n.Old), strconv.Itoa(n.Line), n.Quote, n.Text)
}

func (n Note) Same(o Note) bool {
	return n.Repo == o.Repo && n.File == o.File && n.Old == o.Old && n.Line == o.Line && n.Quote == o.Quote
}

func NoteRefs(notes []Note) []Ref {
	out := []Ref{}
	for _, n := range notes {
		out = append(out, Ref{n.ID, n.Version})
	}
	return out
}

func DraftRefs(drafts []plan.Comment) []Ref {
	out := []Ref{}
	for _, c := range drafts {
		out = append(out, Ref{c.ID, c.Version})
	}
	return out
}

func SameRefs(a, b []Ref) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[Ref]bool{}
	for _, r := range a {
		seen[r] = true
	}
	for _, r := range b {
		if !seen[r] {
			return false
		}
	}
	return true
}

func NotesText(notes []Note) string {
	var parts []string
	for _, n := range notes {
		if n.File == "" {
			if n.Line == 0 && n.Quote == "" {
				parts = append(parts, strings.TrimSpace(n.Text))
			}
			continue
		}
		where := n.File
		if n.Repo != "" {
			where = n.Repo + "/" + where
		}
		if n.Line == 0 {
			parts = append(parts, fmt.Sprintf("%s:\n\n%s", where, strings.TrimSpace(n.Text)))
			continue
		}
		where = fmt.Sprintf("%s, line %d", where, n.Line)
		if n.Old {
			where += " before the change"
		}
		parts = append(parts, fmt.Sprintf("%s:\n> %s\n\n%s", where, n.Quote, strings.TrimSpace(n.Text)))
	}
	return strings.Join(parts, "\n\n")
}

type SaveDraft struct {
	Task    string       `json:"task"`
	Comment plan.Comment `json:"comment"`
}
