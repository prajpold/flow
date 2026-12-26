package state

import (
	"errors"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/plan"
)

func TestNotesOfAnOlderFlow(t *testing.T) {
	task := Store{Root: t.TempDir()}.Task("x")
	if err := task.Write(NotesFile, []byte(`[{"file":"a.go","line":1,"quote":"x","text":"one"},{"file":"a.go","line":2,"quote":"y","text":"two"}]`)); err != nil {
		t.Fatal(err)
	}
	notes, err := task.Notes()
	if err != nil || len(notes) != 2 || notes[0].ID == notes[1].ID || notes[0].Version == "" {
		t.Fatal(notes, err)
	}
	one, two := notes[0], notes[1]
	one.Text = ""
	if notes, err = task.SaveNote(one); err != nil || len(notes) != 1 {
		t.Fatal(notes, err)
	}
	if notes, err = task.Notes(); err != nil || len(notes) != 1 || notes[0] != two {
		t.Fatal(notes, err)
	}
	text, _ := task.Read(NotesFile)
	if strings.Contains(text, "version") {
		t.Fatal(text)
	}
	changed := two
	changed.Text = "three"
	if _, err = task.SaveNote(changed); err != nil {
		t.Fatal(err)
	}
	if _, err = task.SaveNote(changed); err != nil {
		t.Fatal("the same note saved twice:", err)
	}
	two.Text = "four"
	var taken *plan.Conflict
	if _, err = task.SaveNote(two); !errors.As(err, &taken) || taken.Text != "three" {
		t.Fatal(err)
	}
	one.Text, one.Version = "back", "seen"
	if _, err = task.SaveNote(one); !errors.As(err, &taken) || !taken.Gone {
		t.Fatal(err)
	}
}
