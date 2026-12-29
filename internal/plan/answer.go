package plan

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/prajpold/flow/internal/termtext"
)

const (
	maxGoal   = 300
	maxText   = 600
	maxReason = 200
	maxName   = 120
	maxTrack  = 40
	maxSteps  = 60
	maxItems  = 20
	maxCode   = 40
)

type answer struct {
	Goal       string           `json:"goal"`
	Questions  []answerQuestion `json:"questions"`
	Decisions  []answerItem     `json:"decisions"`
	Steps      []answerStep     `json:"steps"`
	APIDB      []answerItem     `json:"api_db"`
	Tests      []answerTest     `json:"tests"`
	OutOfScope []answerItem     `json:"out_of_scope"`
	Behavior   []answerReq      `json:"behavior"`
}

type answerItem struct {
	Ref  *string `json:"ref"`
	Text string  `json:"text"`
}

type answerQuestion struct {
	Ref        *string `json:"ref"`
	Text       string  `json:"text"`
	Assumption string  `json:"assumption"`
}

type answerStep struct {
	Ref      *string          `json:"ref"`
	Repo     string           `json:"repo"`
	Change   string           `json:"change"`
	Text     string           `json:"text"`
	Track    string           `json:"track"`
	Files    []string         `json:"files"`
	NewFiles []string         `json:"new_files"`
	Needs    []int            `json:"needs"`
	Evidence []answerEvidence `json:"evidence"`
}

type answerEvidence struct {
	File       string `json:"file"`
	Start      int    `json:"start"`
	End        int    `json:"end"`
	FocusStart int    `json:"focus_start"`
	FocusEnd   int    `json:"focus_end"`
	FocusText  string `json:"focus_text"`
	Reason     string `json:"reason"`
}

type answerTest struct {
	Ref  *string `json:"ref"`
	Repo string  `json:"repo"`
	Step *int    `json:"step"`
	Text string  `json:"text"`
}

type answerReq struct {
	Ref        *string    `json:"ref"`
	Repo       string     `json:"repo"`
	Step       *int       `json:"step"`
	Capability string     `json:"capability"`
	Purpose    *string    `json:"purpose"`
	Operation  string     `json:"operation"`
	Name       string     `json:"name"`
	Text       *string    `json:"text"`
	Reason     *string    `json:"reason"`
	Migration  *string    `json:"migration"`
	Scenarios  []Scenario `json:"scenarios"`
}

func line(s string) string {
	s = strings.Join(strings.Fields(termtext.Strip(s)), " ")
	return strings.ReplaceAll(s, "<!--", "&lt;!--")
}

func paragraph(s string) string {
	s = line(s)
	for {
		next := strings.TrimLeft(s, "#>+ ")
		for _, mark := range []string{"- ", "* ", "```", "~~~"} {
			next = strings.TrimPrefix(next, mark)
		}
		if next == s {
			return s
		}
		s = next
	}
}

func optional(s *string, clean func(string) string) string {
	if s == nil {
		return ""
	}
	return clean(*s)
}

type builder struct {
	repos    []string
	previous *Plan
	last     map[string]int
	used     map[string]bool
	seen     map[string]int
	place    map[string]string
	problems []string
}

func (b *builder) problem(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	id := text[:strings.IndexAny(text+" ", " :")]
	if place := b.place[id]; place != "" {
		text = place + text[len(id):]
	}
	b.problems = append(b.problems, text)
}

func (b *builder) id(kind string, ref *string) string {
	id := b.choose(kind, ref)
	b.seen[kind]++
	b.place[id] = fmt.Sprintf("%s-%d", kind, b.seen[kind])
	return id
}

func (b *builder) choose(kind string, ref *string) string {
	if ref != nil && b.previous != nil && !b.used[*ref] && strings.HasPrefix(*ref, kind+"-") {
		if _, known := b.previous.Quote(*ref); known {
			b.used[*ref] = true
			return *ref
		}
	}
	b.last[kind]++
	return fmt.Sprintf("%s-%d", kind, b.last[kind])
}

func (b *builder) limit(where, text string, most int) {
	if text == "" {
		b.problem("%s is empty", where)
	}
	if n := utf8.RuneCountInString(text); n > most {
		b.problem("%s has %d characters, the limit is %d", where, n, most)
	}
}

func (b *builder) count(where string, n, most int) {
	if n > most {
		b.problem("%s has %d elements, the limit is %d", where, n, most)
	}
}

func (b *builder) repo(where, name string) {
	if !slices.Contains(b.repos, name) {
		b.problem("%s: unknown repository %q, use one of: %s", where, name, strings.Join(b.repos, ", "))
	}
}

func (b *builder) items(kind, name string, list []answerItem) []Item {
	b.count(name, len(list), maxItems)
	out := []Item{}
	for _, i := range list {
		item := Item{ID: b.id(kind, i.Ref), Text: line(i.Text)}
		b.limit(item.ID, item.Text, maxText)
		out = append(out, item)
	}
	return out
}

var capabilityName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func Build(data []byte, previous *Plan, revision int, created string, repos []string) (Plan, []string) {
	var a answer
	if err := strict(data, &a); err != nil {
		return Plan{}, []string{"the answer does not match the schema: " + err.Error()}
	}
	b := &builder{repos: repos, previous: previous, last: map[string]int{}, used: map[string]bool{}, seen: map[string]int{}, place: map[string]string{}}
	if previous != nil {
		for kind, n := range previous.LastIDs {
			b.last[kind] = n
		}
	}
	p := Plan{Revision: revision, Created: created, Goal: paragraph(a.Goal), Questions: []Question{}, Steps: []Step{}, Tests: []Test{}, Behavior: []Requirement{}}
	b.limit("goal", p.Goal, maxGoal)
	b.count("questions", len(a.Questions), maxItems)
	for _, q := range a.Questions {
		x := Question{ID: b.id("question", q.Ref), Text: line(q.Text), Assumption: line(q.Assumption)}
		b.limit(x.ID, x.Text, maxText)
		b.limit(x.ID+" assumption", x.Assumption, maxText)
		p.Questions = append(p.Questions, x)
	}
	p.Decisions = b.items("decision", "decisions", a.Decisions)
	b.steps(&p, a.Steps)
	p.APIDB = b.items("api", "api_db", a.APIDB)
	b.count("tests", len(a.Tests), maxSteps)
	for _, t := range a.Tests {
		x := Test{ID: b.id("test", t.Ref), Repo: t.Repo, Text: line(t.Text)}
		b.repo(x.ID, x.Repo)
		b.limit(x.ID, x.Text, maxText)
		if t.Step != nil {
			x.Step = b.step(&p, x.ID, x.Repo, *t.Step)
		}
		p.Tests = append(p.Tests, x)
	}
	p.OutOfScope = b.items("scope", "out_of_scope", a.OutOfScope)
	b.behavior(&p, a.Behavior)
	order := func(name string) int { return slices.Index(repos, name) }
	slices.SortStableFunc(p.Steps, func(x, y Step) int { return order(x.Repo) - order(y.Repo) })
	slices.SortStableFunc(p.Tests, func(x, y Test) int { return order(x.Repo) - order(y.Repo) })
	slices.SortStableFunc(p.Behavior, func(x, y Requirement) int { return order(x.Repo) - order(y.Repo) })
	for _, name := range repos {
		if p.HasRepo(name) {
			continue
		}
		if len(p.RequirementsOf(name)) > 0 || slices.ContainsFunc(p.Tests, func(t Test) bool { return t.Repo == name }) {
			b.problem("%s has tests or behavior but no steps", name)
		}
	}
	p.LastIDs = b.last
	return p, b.problems
}

func (b *builder) step(p *Plan, id, repo string, n int) string {
	if n < 1 || n > len(p.Steps) {
		b.problem("%s: there is no step %d", id, n)
		return ""
	}
	step := p.Steps[n-1]
	if step.Repo != repo {
		b.problem("%s is in %s, but its step %d is in %s", id, repo, n, step.Repo)
		return ""
	}
	return step.ID
}

func (b *builder) paths(id, name string, list []string) []string {
	b.count(id+" "+name, len(list), maxItems)
	out := []string{}
	for _, f := range list {
		if clean, ok := cleanPath(f); !ok {
			b.problem("%s %s: %q is not a path inside the repository", id, name, line(f))
		} else if !slices.Contains(out, clean) {
			out = append(out, clean)
		}
	}
	return out
}

func (b *builder) needs(p *Plan, list []answerStep) {
	for i, s := range list {
		x := &p.Steps[i]
		for _, n := range s.Needs {
			switch {
			case n < 1 || n > len(p.Steps):
				b.problem("%s needs: there is no step %d", x.ID, n)
			case n == i+1:
				b.problem("%s needs itself", x.ID)
			case !slices.Contains(x.Needs, p.Steps[n-1].ID):
				x.Needs = append(x.Needs, p.Steps[n-1].ID)
			}
		}
	}
}

func (b *builder) steps(p *Plan, list []answerStep) {
	if len(list) == 0 {
		b.problem("the plan has no steps")
	}
	b.count("steps", len(list), maxSteps)
	for _, s := range list {
		x := Step{ID: b.id("step", s.Ref), Repo: s.Repo, Change: s.Change, Text: line(s.Text), Track: trackName(s.Track), MissingFiles: []string{}, Needs: []string{}, Evidence: []Evidence{}}
		b.repo(x.ID, x.Repo)
		b.limit(x.ID, x.Text, maxText)
		if x.Change != Modify && x.Change != Add {
			b.problem("%s: change must be modify or add", x.ID)
		}
		if x.Change == Modify && len(s.Evidence) == 0 {
			b.problem("%s changes existing code, so it needs evidence", x.ID)
		}
		b.limit(x.ID+" track", x.Track, maxTrack)
		x.Files, x.NewFiles = b.paths(x.ID, "files", s.Files), b.paths(x.ID, "new_files", s.NewFiles)
		b.count(x.ID+" evidence", len(s.Evidence), maxItems)
		for _, e := range s.Evidence {
			y := Evidence{
				File: line(e.File), Start: e.Start, End: e.End, FocusStart: e.FocusStart, FocusEnd: e.FocusEnd,
				FocusText: strings.Trim(termtext.Strip(e.FocusText), "\n"), Reason: line(e.Reason), Code: []string{},
			}
			b.limit(x.ID+" evidence reason", y.Reason, maxReason)
			b.limit(x.ID+" focus_text", strings.TrimSpace(y.FocusText), maxCode*maxReason)
			x.Evidence = append(x.Evidence, y)
		}
		p.Steps = append(p.Steps, x)
	}
	b.needs(p, list)
}

var notInTrack = regexp.MustCompile(`[^a-z0-9]+`)

func trackName(s string) string {
	return strings.Trim(notInTrack.ReplaceAllString(strings.ToLower(line(s)), "-"), "-")
}

func cleanPath(name string) (string, bool) {
	clean := path.Clean(name)
	ok := name != "" && name == line(name) && !path.IsAbs(clean) && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
	return clean, ok
}

func (b *builder) behavior(p *Plan, list []answerReq) {
	b.count("behavior", len(list), maxItems)
	for _, r := range list {
		x := Requirement{
			ID: b.id("req", r.Ref), Repo: r.Repo, Capability: strings.TrimSpace(r.Capability), Purpose: optional(r.Purpose, paragraph),
			Operation: r.Operation, Name: line(r.Name), Text: optional(r.Text, paragraph), Reason: optional(r.Reason, line),
			Migration: optional(r.Migration, line), Scenarios: []Scenario{}, Before: []string{},
		}
		b.repo(x.ID, x.Repo)
		if r.Step == nil {
			b.problem("%s has no step", x.ID)
		} else {
			x.Step = b.step(p, x.ID, x.Repo, *r.Step)
		}
		b.limit(x.ID+" name", x.Name, maxName)
		if !capabilityName.MatchString(x.Capability) || len(x.Capability) > maxName {
			b.problem("%s: capability must be a short name such as login-limit, got %q", x.ID, line(x.Capability))
		}
		for _, t := range []struct{ name, text string }{{"purpose", x.Purpose}, {"reason", x.Reason}, {"migration", x.Migration}} {
			if t.text != "" {
				b.limit(x.ID+" "+t.name, t.text, maxText)
			}
		}
		switch x.Operation {
		case Added, Modified:
			b.limit(x.ID+" text", x.Text, maxText)
			if len(r.Scenarios) == 0 {
				b.problem("%s needs at least one scenario", x.ID)
			}
		case Removed:
			b.limit(x.ID+" reason", x.Reason, maxText)
			b.limit(x.ID+" migration", x.Migration, maxText)
		default:
			b.problem("%s: operation must be added, modified or removed", x.ID)
		}
		b.count(x.ID+" scenarios", len(r.Scenarios), maxItems)
		for _, s := range r.Scenarios {
			y := Scenario{Name: line(s.Name), When: line(s.When), Then: line(s.Then)}
			b.limit(x.ID+" scenario name", y.Name, maxName)
			b.limit(x.ID+" scenario when", y.When, maxText)
			b.limit(x.ID+" scenario then", y.Then, maxText)
			x.Scenarios = append(x.Scenarios, y)
		}
		p.Behavior = append(p.Behavior, x)
	}
}

func (p Plan) Answer() string {
	ref := func(id string) *string { return &id }
	text := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	items := func(list []Item) []answerItem {
		out := []answerItem{}
		for _, i := range list {
			out = append(out, answerItem{ref(i.ID), i.Text})
		}
		return out
	}
	number := func(id string) *int {
		if n := slices.IndexFunc(p.Steps, func(s Step) bool { return s.ID == id }) + 1; n > 0 {
			return &n
		}
		return nil
	}
	a := answer{
		Goal: p.Goal, Questions: []answerQuestion{}, Decisions: items(p.Decisions), Steps: []answerStep{}, APIDB: items(p.APIDB),
		Tests: []answerTest{}, OutOfScope: items(p.OutOfScope), Behavior: []answerReq{},
	}
	for _, q := range p.Questions {
		a.Questions = append(a.Questions, answerQuestion{ref(q.ID), q.Text, q.Assumption})
	}
	for _, s := range p.Steps {
		x := answerStep{
			ref(s.ID), s.Repo, s.Change, s.Text, s.Track, append([]string{}, s.Files...), append([]string{}, s.NewFiles...), []int{}, []answerEvidence{},
		}
		for _, id := range s.Needs {
			if n := number(id); n != nil {
				x.Needs = append(x.Needs, *n)
			}
		}
		for _, e := range s.Evidence {
			x.Evidence = append(x.Evidence, answerEvidence{e.File, e.Start, e.End, e.FocusStart, e.FocusEnd, e.FocusText, e.Reason})
		}
		a.Steps = append(a.Steps, x)
	}
	for _, t := range p.Tests {
		a.Tests = append(a.Tests, answerTest{ref(t.ID), t.Repo, number(t.Step), t.Text})
	}
	for _, r := range p.Behavior {
		a.Behavior = append(a.Behavior, answerReq{
			ref(r.ID), r.Repo, number(r.Step), r.Capability, text(r.Purpose), r.Operation, r.Name, text(r.Text), text(r.Reason), text(r.Migration), r.Scenarios,
		})
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return ""
	}
	return string(data)
}
