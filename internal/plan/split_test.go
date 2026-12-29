package plan

import (
	"reflect"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/split"
)

func fiveSteps() Plan {
	p := Plan{Goal: "g"}
	for i, track := range []string{"a", "a", "b", "c", "c"} {
		p.Steps = append(p.Steps, Step{ID: "step-" + string(rune('1'+i)), Repo: "api", Text: "t", Track: track, Files: []string{}, NewFiles: []string{}, Needs: []string{}})
	}
	p.Steps[2].NewFiles, p.Steps[3].Files = []string{"x.go"}, []string{"x.go"}
	return p
}

func TestSplitIsPartOfThePlan(t *testing.T) {
	p := fiveSteps()
	before, err := p.Marshal()
	if err != nil || strings.Contains(string(before), "split") {
		t.Fatal(string(before), err)
	}
	old, err := Parse(before)
	if err != nil || old.Split != nil || old.Divided().Single != split.Older || len(old.Tracks()) != 0 || len(old.Divided().Tracks) != 1 {
		t.Fatalf("%+v %v", old, err)
	}
	p.Divide(4)
	data, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(data)
	if err != nil || !reflect.DeepEqual(again.Split, p.Split) || Sum(data) == Sum(before) {
		t.Fatalf("%+v %v", again.Split, err)
	}
	if quote, ok := p.Quote("track/b"); !ok || quote != "steps 3, 4, 5" || p.Label("track/b") != "Track b" {
		t.Fatal(quote, ok)
	}
	if _, ok := p.Quote("track/c"); ok {
		t.Fatal("a joined track is still there")
	}
	text := View{Plan: p}.Text()
	for _, want := range []string{"\nTracks\n  a: api, steps 1, 2\n  b: api, steps 3, 4, 5\n    c joined b: both change x.go\n", "does not run tracks at the same time yet"} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
	if text = (View{Plan: old}).Text(); !strings.Contains(text, "1 track: an older flow made this plan") {
		t.Fatal(text)
	}
}
