package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/prajpold/flow/internal/plan"
)

func (s Store) LockNotes(ctx context.Context, slug string) (*Lock, error) {
	return WaitLock(ctx, filepath.Join(s.Root, "locks", "notes-"+slug+".lock"))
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
	for i := range notes {
		n := &notes[i]
		if n.ID == "" {
			n.ID = fmt.Sprintf("note-%d", i+1)
		}
		n.Version = n.Hash()
	}
	return notes, nil
}

func (t Task) SaveNote(n Note) ([]Note, error) {
	notes, err := t.Notes()
	if err != nil {
		return nil, err
	}
	seen := n.Version
	n.Version = n.Hash()
	i := slices.IndexFunc(notes, func(o Note) bool { return o.ID == n.ID })
	switch {
	case n.ID == "":
		return nil, errors.New("the comment has no id")
	case i < 0 && n.Text == "":
		return notes, nil
	case i < 0 && seen != "":
		return nil, &plan.Conflict{Gone: true}
	case i < 0:
		notes = append(notes, n)
	case notes[i].Version == n.Version:
		return notes, nil
	case notes[i].Version != seen:
		return nil, &plan.Conflict{Text: notes[i].Text, Version: notes[i].Version}
	case n.Text == "":
		notes = slices.Delete(notes, i, i+1)
	default:
		notes[i] = n
	}
	return notes, t.saveNotes(notes)
}

func (t Task) saveNotes(notes []Note) error {
	if len(notes) == 0 {
		return t.Remove(NotesFile)
	}
	saved := slices.Clone(notes)
	for i := range saved {
		saved[i].Version = ""
	}
	data, err := json.MarshalIndent(saved, "", "  ")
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
