package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

type Note struct {
	Repo  string `json:"repo,omitempty"`
	File  string `json:"file,omitempty"`
	Old   bool   `json:"old,omitempty"`
	Line  int    `json:"line"`
	Quote string `json:"quote"`
	Text  string `json:"text"`
}

func (n Note) Same(o Note) bool {
	return n.Repo == o.Repo && n.File == o.File && n.Old == o.Old && n.Line == o.Line && n.Quote == o.Quote
}

func (t Task) Notes() ([]Note, error) {
	text, err := t.Read(NotesFile)
	if err != nil || text == "" {
		return nil, err
	}
	var notes []Note
	if err := json.Unmarshal([]byte(text), &notes); err != nil {
		return nil, fmt.Errorf("corrupted file %s: %w", t.Path(NotesFile), err)
	}
	return notes, nil
}

func (t Task) SaveNotes(notes []Note) error {
	if len(notes) == 0 {
		return t.Remove(NotesFile)
	}
	data, err := json.MarshalIndent(notes, "", "  ")
	if err != nil {
		return err
	}
	return t.Write(NotesFile, append(data, '\n'))
}

func (t Task) Remove(name string) error {
	if err := os.Remove(t.Path(name)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func NotesText(notes []Note, code bool) string {
	var parts []string
	for _, n := range notes {
		if (n.File != "") != code {
			continue
		}
		where := fmt.Sprintf("Line %d", n.Line)
		if code {
			where = n.File
			if n.Repo != "" {
				where = n.Repo + "/" + where
			}
			where = fmt.Sprintf("%s, line %d", where, n.Line)
			if n.Old {
				where += " before the change"
			}
		}
		parts = append(parts, fmt.Sprintf("%s:\n> %s\n\n%s", where, n.Quote, strings.TrimSpace(n.Text)))
	}
	return strings.Join(parts, "\n\n")
}
