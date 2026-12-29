package plan

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/split"
)

const (
	Modify = "modify"
	Add    = "add"

	Added    = "added"
	Modified = "modified"
	Removed  = "removed"

	GoalID     = "goal"
	General    = "general"
	NoBehavior = "behavior"

	NoBehaviorText = "No requirement changes"
)

type Plan struct {
	Revision   int            `json:"revision"`
	Created    string         `json:"created"`
	LastIDs    map[string]int `json:"last_ids"`
	Goal       string         `json:"goal"`
	Questions  []Question     `json:"questions"`
	Decisions  []Item         `json:"decisions"`
	Steps      []Step         `json:"steps"`
	Behavior   []Requirement  `json:"behavior"`
	APIDB      []Item         `json:"api_db"`
	Tests      []Test         `json:"tests"`
	OutOfScope []Item         `json:"out_of_scope"`
	Split      *split.Split   `json:"split,omitempty"`
}

type Item struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type Question struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	Assumption string `json:"assumption"`
}

type Step struct {
	ID           string     `json:"id"`
	Repo         string     `json:"repo"`
	Change       string     `json:"change"`
	Text         string     `json:"text"`
	Track        string     `json:"track"`
	Files        []string   `json:"files"`
	MissingFiles []string   `json:"missing_files"`
	NewFiles     []string   `json:"new_files"`
	Needs        []string   `json:"needs"`
	Evidence     []Evidence `json:"evidence"`
}

type Evidence struct {
	File       string   `json:"file"`
	Start      int      `json:"start"`
	End        int      `json:"end"`
	FocusStart int      `json:"focus_start"`
	FocusEnd   int      `json:"focus_end"`
	FocusText  string   `json:"focus_text"`
	Reason     string   `json:"reason"`
	Confirmed  bool     `json:"confirmed"`
	Code       []string `json:"code"`
}

type Test struct {
	ID   string `json:"id"`
	Repo string `json:"repo"`
	Step string `json:"step"`
	Text string `json:"text"`
}

type Requirement struct {
	ID         string     `json:"id"`
	Repo       string     `json:"repo"`
	Step       string     `json:"step"`
	Capability string     `json:"capability"`
	Purpose    string     `json:"purpose"`
	Operation  string     `json:"operation"`
	Name       string     `json:"name"`
	Text       string     `json:"text"`
	Reason     string     `json:"reason"`
	Migration  string     `json:"migration"`
	Scenarios  []Scenario `json:"scenarios"`
	Before     []string   `json:"before"`
	Retires    bool       `json:"retires"`
}

type Scenario struct {
	Name string `json:"name"`
	When string `json:"when"`
	Then string `json:"then"`
}

func Parse(data []byte) (Plan, error) {
	var p Plan
	if err := strict(data, &p); err != nil {
		return Plan{}, fmt.Errorf("the saved plan is not readable: %w", err)
	}
	return p, nil
}

func strict(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("unexpected text after the JSON value")
	}
	return nil
}

func (p Plan) Marshal() ([]byte, error) {
	data, err := json.MarshalIndent(p, "", "  ")
	return append(data, '\n'), err
}

func Sum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (p Plan) HasRepo(repo string) bool {
	for _, s := range p.Steps {
		if s.Repo == repo {
			return true
		}
	}
	return false
}

func (p Plan) Creates(repo, file string) bool {
	return slices.ContainsFunc(p.Steps, func(s Step) bool { return s.Repo == repo && slices.Contains(s.NewFiles, file) })
}

func (p Plan) RequirementsOf(repo string) (out []Requirement) {
	for _, r := range p.Behavior {
		if r.Repo == repo {
			out = append(out, r)
		}
	}
	return out
}

func (p Plan) TestsOf(step string) (out []Test) {
	for _, t := range p.Tests {
		if t.Step == step {
			out = append(out, t)
		}
	}
	return out
}

func (p Plan) Doubts() (out []string) {
	for _, s := range p.Steps {
		if len(p.TestsOf(s.ID)) == 0 {
			out = append(out, fmt.Sprintf("no test says how to check the step %q", s.Text))
		}
		for _, f := range s.MissingFiles {
			out = append(out, fmt.Sprintf("files of the step %q: %s is not in the repository before the change", s.Text, f))
		}
		for _, e := range s.Evidence {
			if !e.Confirmed {
				out = append(out, fmt.Sprintf("evidence of the step %q: %s does not have this text near line %d: %s", s.Text, e.File, e.FocusStart, e.FocusText))
			}
		}
	}
	return out
}

func (p Plan) Quote(id string) (string, bool) {
	if id == GoalID {
		return p.Goal, true
	}
	if id == NoBehavior && len(p.Behavior) == 0 {
		return NoBehaviorText, true
	}
	for _, q := range p.Questions {
		if q.ID == id {
			return q.Text, true
		}
	}
	for _, list := range [][]Item{p.Decisions, p.APIDB, p.OutOfScope} {
		for _, i := range list {
			if i.ID == id {
				return i.Text, true
			}
		}
	}
	for _, s := range p.Steps {
		if s.ID == id {
			return s.Text, true
		}
	}
	for _, t := range p.Tests {
		if t.ID == id {
			return t.Text, true
		}
	}
	for _, r := range p.Behavior {
		if r.ID == id {
			return r.Name, true
		}
	}
	return p.trackQuote(id)
}

func (p Plan) Label(id string) string {
	names := map[string]string{
		"question": "Question", "decision": "Decision", "req": "Behavior", NoBehavior: "Behavior", "api": "Database and API", "test": "Test", "scope": "Out of scope",
	}
	if id == GoalID {
		return "Goal"
	}
	for i, s := range p.Steps {
		if s.ID == id {
			return "Step " + strconv.Itoa(i+1)
		}
	}
	if name, ok := strings.CutPrefix(id, trackID); ok {
		return "Track " + name
	}
	kind, _, _ := strings.Cut(id, "-")
	if name := names[kind]; name != "" {
		return name
	}
	return "General"
}

func (p Plan) Order() []string {
	out := []string{GoalID}
	for _, q := range p.Questions {
		out = append(out, q.ID)
	}
	items := func(list []Item) {
		for _, i := range list {
			out = append(out, i.ID)
		}
	}
	items(p.Decisions)
	for _, s := range p.Steps {
		out = append(out, s.ID)
	}
	if len(p.Behavior) == 0 {
		out = append(out, NoBehavior)
	}
	for _, r := range p.Behavior {
		out = append(out, r.ID)
	}
	items(p.APIDB)
	for _, t := range p.Tests {
		out = append(out, t.ID)
	}
	items(p.OutOfScope)
	for _, t := range p.Tracks() {
		out = append(out, TrackID(t.Name))
	}
	return append(out, General)
}

func (p Plan) Digests() map[string]string {
	out := map[string]string{NoBehavior: Version(NoBehaviorText)}
	add := func(id string, what any) {
		data, _ := json.Marshal(what)
		out[id] = Version(string(data))
	}
	add(GoalID, p.Goal)
	for _, q := range p.Questions {
		add(q.ID, q)
	}
	for _, s := range p.Steps {
		s.Evidence = append([]Evidence{}, s.Evidence...)
		for i := range s.Evidence {
			e := &s.Evidence[i]
			e.FocusStart, e.FocusEnd = e.FocusStart-e.Start, e.FocusEnd-e.Start
			e.Start, e.End = 0, e.End-e.Start
		}
		add(s.ID, s)
	}
	for _, r := range p.Behavior {
		add(r.ID, r)
	}
	for _, t := range p.Tests {
		add(t.ID, t)
	}
	for _, list := range [][]Item{p.Decisions, p.APIDB, p.OutOfScope} {
		for _, i := range list {
			add(i.ID, i)
		}
	}
	return out
}
