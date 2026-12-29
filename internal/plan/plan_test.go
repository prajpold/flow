package plan

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const valid = `{"goal":"Lock\n# accounts","questions":[{"ref":null,"text":"Notify?","assumption":"No."}],
"decisions":[{"ref":null,"text":"Count in Redis."}],
"steps":[
 {"ref":null,"repo":"web","change":"add","text":"Show a message.","track":"Lock page","files":["src/Login.tsx","./src/Login.tsx"],"new_files":["src/Lock.tsx"],"needs":[2,3,2],"evidence":[]},
 {"ref":null,"repo":"api","change":"modify","text":"Count\nfailures.","track":"login-api","files":["a.go"],"new_files":[],"needs":[3],"evidence":[{"file":"a.go","start":1,"end":3,"focus_start":2,"focus_end":2,"focus_text":"two","reason":"here"}]},
 {"ref":null,"repo":"api","change":"add","text":"Add the column.","track":"login-api","files":[],"new_files":["b.sql"],"needs":[],"evidence":[]}],
"api_db":[],"tests":[{"ref":null,"repo":"api","step":2,"text":"Test it."}],"out_of_scope":[],
"behavior":[{"ref":null,"repo":"api","step":2,"capability":"login-limit","purpose":"Limits.","operation":"added","name":"Lockout","text":"The system SHALL lock.","reason":null,"migration":null,"scenarios":[{"name":"Last","when":"it fails","then":"it locks"}]}]}`

var both = []string{"api", "web"}

func build(t *testing.T, text string, previous *Plan) Plan {
	t.Helper()
	p, problems := Build([]byte(text), previous, 1, "2026-01-01", both)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	return p
}

func edit(t *testing.T, change func(a *answer)) string {
	t.Helper()
	var a answer
	if err := json.Unmarshal([]byte(valid), &a); err != nil {
		t.Fatal(err)
	}
	change(&a)
	data, _ := json.Marshal(a)
	return string(data)
}

func TestBuildCleansAndOrders(t *testing.T) {
	p := build(t, valid, nil)
	if p.Goal != "Lock # accounts" || p.Steps[0].Repo != "api" || p.Steps[0].ID != "step-2" || p.Steps[0].Text != "Count failures." || p.Tests[0].Step != "step-2" {
		t.Errorf("%+v", p)
	}
	if paragraph("# Injected\n## Heading") != "Injected ## Heading" || paragraph("- item") != "item" || line("a <!-- b") != "a &lt;!-- b" {
		t.Error("Markdown got through")
	}
}

func TestTracksAndNeeds(t *testing.T) {
	p := build(t, valid, nil)
	count, column, show := p.Steps[0], p.Steps[1], p.Steps[2]
	if count.ID != "step-2" || column.ID != "step-3" || show.ID != "step-1" {
		t.Fatalf("%+v", p.Steps)
	}
	if show.Track != "lock-page" || !slices.Equal(show.Files, []string{"src/Login.tsx"}) || !slices.Equal(show.Needs, []string{"step-2", "step-3"}) {
		t.Errorf("%+v", show)
	}
	if count.Track != "login-api" || !slices.Equal(count.Needs, []string{"step-3"}) || len(column.Needs) != 0 || p.Behavior[0].Step != "step-2" {
		t.Errorf("%+v %+v", count, p.Behavior)
	}
	var a answer
	if err := json.Unmarshal([]byte(p.Answer()), &a); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.Steps[2].Needs, []int{1, 2}) || !slices.Equal(a.Steps[0].Needs, []int{2}) || *a.Behavior[0].Step != 1 {
		t.Errorf("%+v", a)
	}
	if again := build(t, p.Answer(), &p); !reflect.DeepEqual(again, p) {
		t.Errorf("the plan changed:\n%+v\n%+v", p, again)
	}
	if name := trackName(" API: Login/Limit "); name != "api-login-limit" {
		t.Error(name)
	}
}

func TestPlanBeforeTracks(t *testing.T) {
	data, err := os.ReadFile("testdata/before-tracks.json")
	if err != nil {
		t.Fatal(err)
	}
	old, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	var a answer
	if err := json.Unmarshal([]byte(old.Answer()), &a); err != nil {
		t.Fatal(err)
	}
	if a.Steps[0].Files == nil || a.Steps[0].Needs == nil || a.Steps[0].Track != "" || a.Behavior[0].Step != nil {
		t.Fatalf("%+v", a)
	}
	for i := range a.Steps {
		a.Steps[i].Track = "work"
	}
	a.Behavior[0].Step = a.Tests[0].Step
	filled, _ := json.Marshal(a)
	next := build(t, string(filled), &old)
	if next.Steps[0].ID != old.Steps[0].ID || next.Behavior[0].ID != old.Behavior[0].ID || next.Behavior[0].Step != old.Tests[0].Step {
		t.Errorf("%+v", next)
	}
}

func TestSchemaIsStrict(t *testing.T) {
	var s map[string]any
	if err := json.Unmarshal([]byte(Schema()), &s); err != nil {
		t.Fatal(err)
	}
	var walk func(v any)
	walk = func(v any) {
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		if props, ok := m["properties"].(map[string]any); ok && m["type"] == "object" {
			if m["additionalProperties"] != false || len(m["required"].([]any)) != len(props) {
				t.Errorf("object is not strict: %v", m)
			}
		}
		for _, x := range m {
			walk(x)
		}
	}
	walk(s)
}

func TestProblems(t *testing.T) {
	long := strings.Repeat("x", 601)
	for want, change := range map[string]func(a *answer){
		"goal has 601":                              func(a *answer) { a.Goal = long },
		"step-1 has 601":                            func(a *answer) { a.Steps[0].Text = long },
		"goal is empty":                             func(a *answer) { a.Goal = " \n" },
		"no steps":                                  func(a *answer) { a.Steps = nil; a.Tests = nil; a.Behavior = nil },
		"unknown repository":                        func(a *answer) { a.Steps[0].Repo = "other" },
		"needs evidence":                            func(a *answer) { a.Steps[1].Evidence = nil },
		"steps has 61":                              func(a *answer) { a.Steps = slices.Repeat(a.Steps[:1], 61); a.Tests = nil; a.Behavior = nil },
		"tests has 61":                              func(a *answer) { a.Tests = slices.Repeat(a.Tests, 61) },
		"not a path inside":                         func(a *answer) { a.Steps[0].NewFiles = []string{"../../etc/passwd"} },
		"capability must be":                        func(a *answer) { a.Behavior[0].Capability = "../x" },
		"at least one scenario":                     func(a *answer) { a.Behavior[0].Scenarios = nil },
		"operation must be":                         func(a *answer) { a.Behavior[0].Operation = "renamed" },
		"reason is empty":                           func(a *answer) { a.Behavior[0].Operation = Removed },
		"but no steps":                              func(a *answer) { a.Tests[0].Repo = "web"; a.Steps = a.Steps[1:]; a.Steps[0].Needs = nil },
		"there is no step 4":                        func(a *answer) { *a.Tests[0].Step = 4 },
		"its step 1 is in web":                      func(a *answer) { *a.Tests[0].Step = 1 },
		"step-1 track is empty":                     func(a *answer) { a.Steps[0].Track = " /: " },
		"step-1 track has 41":                       func(a *answer) { a.Steps[0].Track = long[:41] },
		"step-1 files: \"../x\" is not a path":      func(a *answer) { a.Steps[0].Files = []string{"../x"} },
		"step-1 needs: there is no step 0":          func(a *answer) { a.Steps[0].Needs = []int{0} },
		"step-1 needs: there is no step 4":          func(a *answer) { a.Steps[0].Needs = []int{4} },
		"step-2 needs itself":                       func(a *answer) { a.Steps[1].Needs = []int{2} },
		"req-1 has no step":                         func(a *answer) { a.Behavior[0].Step = nil },
		"req-1: there is no step 9":                 func(a *answer) { *a.Behavior[0].Step = 9 },
		"req-1 is in api, but its step 1 is in web": func(a *answer) { *a.Behavior[0].Step = 1 },
		"evidence reason has":                       func(a *answer) { a.Steps[1].Evidence[0].Reason = long },
	} {
		_, problems := Build([]byte(edit(t, change)), nil, 1, "2026-01-01", both)
		if !strings.Contains(strings.Join(problems, "\n"), want) {
			t.Errorf("no %q in %q", want, problems)
		}
	}
	for _, bad := range []string{"{}x", `{"goal":1}`, `{"unknown":1}`, ""} {
		if _, problems := Build([]byte(bad), nil, 1, "", both); len(problems) == 0 {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRefs(t *testing.T) {
	first := build(t, valid, nil)
	s := func(v string) *string { return &v }
	next := build(t, edit(t, func(a *answer) {
		a.Steps[0].Ref, a.Steps[1].Ref = s("step-1"), s("step-1")
		a.Tests[0].Ref = s("step-2")
		a.Questions[0].Ref = s("question-99")
		a.Decisions[0].Ref = s("decision-1")
	}), &first)
	if next.Steps[2].ID != "step-1" || next.Steps[0].ID != "step-4" || next.Tests[0].ID != "test-2" || next.Questions[0].ID != "question-2" || next.Decisions[0].ID != "decision-1" {
		t.Errorf("%+v", next)
	}
	empty := build(t, edit(t, func(a *answer) { a.Decisions = nil }), &next)
	if again := build(t, edit(t, func(a *answer) { a.Decisions[0].Ref = s("decision-1") }), &empty); again.Decisions[0].ID != "decision-2" {
		t.Errorf("an old id was used again: %+v", again.Decisions)
	}
	if again := build(t, first.Answer(), &first); again.Steps[0].ID != first.Steps[0].ID || again.Behavior[0].ID != first.Behavior[0].ID || again.Tests[0].Step != "step-2" {
		t.Errorf("the previous plan lost its ids: %+v", again)
	}
}

func TestDoubts(t *testing.T) {
	doubts := strings.Join(build(t, valid, nil).Doubts(), "\n")
	missing := build(t, valid, nil)
	missing.Steps[0].MissingFiles = []string{"gone.go"}
	if !strings.Contains(strings.Join(missing.Doubts(), "\n"), "gone.go is not in the repository") {
		t.Error("a missing file is not a doubt")
	}
	if !strings.Contains(doubts, `no test says how to check the step "Show a message."`) || !strings.Contains(doubts, "a.go does not have this text") || strings.Contains(doubts, `check the step "Count failures."`) {
		t.Error(doubts)
	}
	first := build(t, valid, nil)
	_, problems := Build([]byte(edit(t, func(a *answer) { a.Steps[1].Text = "" })), &first, 2, "", both)
	if !slices.Equal(problems, []string{"step-2 is empty"}) {
		t.Errorf("a problem does not name the place in the answer: %q", problems)
	}
}

func TestEvidence(t *testing.T) {
	file := "one\n\ttwo\nthree\nfour\nfive\ntwo again\n"
	for name, c := range map[string]struct {
		e         Evidence
		confirmed bool
		start     int
		code      string
	}{
		"exact":     {Evidence{Start: 1, End: 3, FocusStart: 2, FocusEnd: 2, FocusText: "two"}, true, 1, "one|    two|three"},
		"moved":     {Evidence{Start: 1, End: 3, FocusStart: 2, FocusEnd: 3, FocusText: "four\nfive"}, true, 3, "three|four|five"},
		"ambiguous": {Evidence{Start: 4, End: 4, FocusStart: 4, FocusEnd: 4, FocusText: "two"}, false, 4, "four"},
		"made up":   {Evidence{Start: 90, End: 99, FocusStart: 95, FocusEnd: 96, FocusText: "none"}, false, 6, "two again"},
	} {
		c.e.Confirm(file, true)
		if c.e.Confirmed != c.confirmed || c.e.Start != c.start || strings.Join(c.e.Code, "|") != c.code {
			t.Errorf("%s: %+v", name, c.e)
		}
	}
	e := Evidence{Start: 1, End: 500, FocusStart: 100, FocusEnd: 101, FocusText: "x\nx"}
	e.Confirm(strings.Repeat("x\n", 600), true)
	if len(e.Code) != 40 || e.Start > 100 || e.End < 101 {
		t.Errorf("%d-%d", e.Start, e.End)
	}
	if e.Confirm("", false); e.Confirmed || len(e.Code) != 0 {
		t.Error("a missing file has code")
	}
	e.Confirm("", true)
}

func TestComments(t *testing.T) {
	p := build(t, valid, nil)
	var c Comments
	draft := func(id, version, text string) {
		t.Helper()
		if err := c.Draft(p, Comment{ID: id, Version: version, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	draft("step-1", "", " first ")
	old := c.Drafts[0].Version
	draft("step-1", old, "second")
	draft("step-1", old, "second")
	draft("step-77", "", "nobody")
	draft(General, "", "all of it")
	if len(c.Drafts) != 2 || c.Drafts[0].Text != "second" || c.Drafts[0].Quote != "Show a message." {
		t.Fatalf("%+v", c.Drafts)
	}
	for _, version := range []string{old, ""} {
		var taken *Conflict
		if err := c.Draft(p, Comment{ID: "step-1", Version: version, Text: "third"}); !errors.As(err, &taken) || taken.Text != "second" || taken.Version != c.Drafts[0].Version {
			t.Fatal(err)
		}
	}
	data, _ := c.Marshal()
	if strings.Contains(string(data), "version") || c.Drafts[0].Version == "" {
		t.Fatalf("%s", data)
	}
	c, err := ParseComments(string(data))
	if err != nil {
		t.Fatal(err)
	}
	version := c.Drafts[1].Version
	draft(General, version, "")
	var gone *Conflict
	if err := c.Draft(p, Comment{ID: General, Version: version, Text: "again"}); !errors.As(err, &gone) || !gone.Gone {
		t.Fatal(err)
	}
	c.Send(p, "extra")
	c.Send(p, "")
	if len(c.Drafts) != 0 || len(c.SentFor(1)) != 2 || TextOf(c.SentFor(1)) != "step-1:\n> Show a message.\n\nsecond\n\ngeneral\n\nextra" {
		t.Errorf("%+v %q", c, TextOf(c.SentFor(1)))
	}
	p.Behavior = nil
	draft(NoBehavior, "", "It does change.")
	if len(c.Drafts) != 1 || c.Drafts[0].Quote != NoBehaviorText || p.Label(NoBehavior) != "Behavior" {
		t.Errorf("%+v", c.Drafts)
	}
}

func TestCommentsOnPlaces(t *testing.T) {
	p := build(t, valid, nil)
	p.Steps[0].Evidence[0].Confirm("one\ntwo\nthree\n", true)
	line := Place{File: "a.go", Line: 2}
	var c Comments
	for _, one := range []Comment{
		{ID: "step-2", Text: "whole"}, {ID: "step-2", Place: line, Text: "line"}, {ID: "req-1", Place: Place{Scenario: "Last"}, Text: "case"},
		{ID: "req-1", Place: Place{Field: Text}, Text: "words"}, {ID: "step-1", Place: Place{File: "src/Lock.tsx", Field: NewFile}, Text: "name"},
		{ID: "step-2", Place: Place{File: "a.go", Line: 77}, Text: "nowhere"}, {ID: "goal", Place: Place{Field: Text}, Text: "nowhere"},
	} {
		if err := c.Draft(p, one); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.Drafts) != 5 || c.Drafts[0].Version == c.Drafts[1].Version || c.Drafts[1].Quote != "two" {
		t.Fatalf("%+v", c.Drafts)
	}
	data, _ := c.Marshal()
	again, err := ParseComments(string(data))
	if err != nil || !reflect.DeepEqual(again, c) {
		t.Fatal(err, again)
	}
	var taken *Conflict
	if err := c.Draft(p, Comment{ID: "step-2", Place: line, Text: "other"}); !errors.As(err, &taken) || taken.Text != "line" {
		t.Fatal(err)
	}
	c.Send(p, "")
	text := TextOf(c.SentFor(1))
	for _, want := range []string{"step-2:\n> Count failures.\n\nwhole", "step-2, a.go:2:\n> two\n\nline", "req-1, scenario \"Last\":\n> when it fails, then it locks\n\ncase",
		"req-1, text:\n> The system SHALL lock.\n\nwords", "step-1, new file src/Lock.tsx:\n> src/Lock.tsx\n\nname"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %q", want, text)
		}
	}
	p.Steps[0].Evidence[0].Confirm("zero\none\ntwo\nthree\ntwo\n", true)
	p.Behavior[0].Scenarios[0].Then = "it waits"
	v := View{Plan: p, Comments: c}
	if got := v.SentAt("step-2", Place{File: "a.go", Line: 3}); len(got) != 1 || got[0].Text != "line" {
		t.Errorf("%+v", got)
	}
	if got := v.SentAt("req-1", Place{}); len(got) != 1 || got[0].Text != "case" {
		t.Errorf("%+v", got)
	}
	if text := v.Text(); !strings.Contains(text, "[sent] a.go:2: line") || !strings.Contains(text, "[sent] whole") {
		t.Error(text)
	}
}

func TestCommentsBeforePlaces(t *testing.T) {
	c, err := ParseComments(`{"drafts":[{"id":"step-1","revision":1,"text":"a","quote":"q"}],"sent":[{"revision":1,"comments":[{"id":"goal","revision":1,"text":"b"}]}]}`)
	if err != nil || len(c.Drafts) != 1 || c.Drafts[0].Place != (Place{}) || len(c.SentFor(1)) != 1 {
		t.Fatal(err, c)
	}
	data, _ := c.Marshal()
	if strings.Contains(string(data), "place") {
		t.Fatalf("%s", data)
	}
}
