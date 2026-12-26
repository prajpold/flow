package claude

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/engine"
)

var nameInit = strings.Replace(initEvent, `["Read"]`, `["StructuredOutput"]`, 1)

func TestName(t *testing.T) {
	r := newRun(t, nameInit, structured(`{"title":"Add search","branch":"add-search"}`))
	r.ExtraArgs = nil
	n, err := r.Name(t.Context(), r.call(), "zrob wyszukiwanie "+strings.Repeat("\u017c", maxNamed)+"THE-END")
	if err != nil || n != (Name{"Add search", "add-search"}) {
		t.Fatal(n, err)
	}
	args := strings.Split(strings.TrimSuffix(r.box.read("args"), "\n"), "\n")
	if i := slices.Index(args, "--tools"); i < 0 || args[i+1] != "" || args[slices.Index(args, "--model")+1] != "haiku" {
		t.Fatal(args)
	}
	if stdin := r.box.read("stdin"); !strings.Contains(stdin, "zrob wyszukiwanie") || strings.Contains(stdin, "THE-END") || strings.Contains(strings.Join(args, " "), "wyszukiwanie") {
		t.Fatalf("%.200q", stdin)
	}
}

func TestNameWithoutAnAnswer(t *testing.T) {
	for _, answer := range []string{`null`, `{"title":" ","branch":"x"}`} {
		r := newRun(t, nameInit, structured(answer))
		if _, err := r.Name(t.Context(), r.call(), "x"); !errors.Is(err, engine.ErrNoOutput) {
			t.Errorf("%s: %v", answer, err)
		}
	}
	r := newRun(t, initEvent, structured(`{"title":"Add search","branch":"add-search"}`))
	if _, err := r.Name(t.Context(), r.call(), "x"); err == nil || !strings.Contains(err.Error(), "Read") {
		t.Fatal("naming got a tool:", err)
	}
}
