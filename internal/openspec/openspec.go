package openspec

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/plan"
)

const (
	Version     = "2.4.2"
	NodeVersion = "22.24.0"

	Root       = "openspec"
	Config     = Root + "/config.yaml"
	OldConfig  = Root + "/config.yml"
	SpecsDir   = Root + "/specs"
	ChangesDir = Root + "/changes"
	ArchiveDir = ChangesDir + "/archive"
	TasksFile  = "tasks.md"

	ApplySkill  = "openspec-apply-change"
	VerifySkill = "openspec-verify-change"

	schemaName = "spec-driven"
)

func ChangeDir(name string) string { return ChangesDir + "/" + name }

func SpecPath(capability string) string { return SpecsDir + "/" + capability + "/spec.md" }

func Capability(file string) (string, bool) {
	name, ok := strings.CutPrefix(file, SpecsDir+"/")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(name, "/spec.md")
}

var (
	notInName = regexp.MustCompile(`[^a-z0-9]+`)
	archived  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-(.+)$`)
)

func ArchivedName(dir string) (string, bool) {
	m := archived.FindStringSubmatch(dir)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func ChangeName(slug string, taken map[string]bool) string {
	base := strings.Trim(notInName.ReplaceAllString(strings.ToLower(slug), "-"), "-")
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

func Names(files []string) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		rest, ok := strings.CutPrefix(f, ChangesDir+"/")
		if !ok {
			continue
		}
		name, rest, _ := strings.Cut(rest, "/")
		if name == "archive" {
			dir, _, _ := strings.Cut(rest, "/")
			if name, ok = ArchivedName(dir); !ok {
				continue
			}
		}
		out[name] = true
	}
	return out
}

func CheckConfig(text string) error {
	for _, l := range strings.Split(text, "\n") {
		key, value, ok := strings.Cut(strings.TrimRight(l, "\r"), ":")
		if !ok {
			continue
		}
		value, _, _ = strings.Cut(value, " #")
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		switch strings.Trim(key, `"'`) {
		case "store":
			return fmt.Errorf("%s uses a store, flow does not support it", Config)
		case "schema":
			if value != "" && value != schemaName {
				return fmt.Errorf("%s uses the schema %q, flow supports only %s", Config, value, schemaName)
			}
		}
	}
	return nil
}

var skipped = regexp.MustCompile(`\bchange\.(?:create|archive)\.(?:before|completed)\b`)

func SkippedActions(text string) (out []string) {
	for _, l := range strings.Split(text, "\n") {
		l, _, _ = strings.Cut(l, "#")
		for _, hook := range skipped.FindAllString(l, -1) {
			if !slices.Contains(out, hook) {
				out = append(out, hook)
			}
		}
	}
	return out
}

func Files(p plan.Plan, repo string) map[string]string {
	if !p.HasRepo(repo) {
		return nil
	}
	reqs := p.RequirementsOf(repo)
	files := map[string]string{
		".openspec.yaml": settings(p.Created, reqs),
		"proposal.md":    proposal(p, repo),
		TasksFile:        tasks(p, repo),
	}
	if len(p.Decisions)+len(p.Questions) > 0 {
		files["design.md"] = design(p)
	}
	for _, r := range reqs {
		name := "specs/" + r.Capability + "/spec.md"
		if files[name] == "" {
			files[name] = delta(reqs, r.Capability)
		}
	}
	return files
}

func settings(created string, reqs []plan.Requirement) string {
	text := "schema: " + schemaName + "\ncreated: " + created + "\n"
	if len(reqs) == 0 {
		return text + "skip_specs: true\n"
	}
	if slices.ContainsFunc(reqs, func(r plan.Requirement) bool { return r.Retires }) {
		text += "retire_capabilities: true\n"
	}
	return text
}

type document struct{ parts []string }

func (d *document) add(part string) { d.parts = append(d.parts, part) }

func (d *document) bullets(title string, lines []string) { d.list("## "+title, lines) }

func (d *document) list(title string, lines []string) {
	if len(lines) > 0 {
		d.add(title)
		d.add("- " + strings.Join(lines, "\n- "))
	}
}

func (d *document) String() string { return strings.Join(d.parts, "\n\n") + "\n" }

func texts(list []plan.Item) (out []string) {
	for _, i := range list {
		out = append(out, i.Text)
	}
	return out
}

func proposal(p plan.Plan, repo string) string {
	d := &document{}
	d.add("# Proposal")
	d.add("## Why")
	d.add(p.Goal)
	var steps []string
	for _, s := range p.Steps {
		if s.Repo == repo {
			steps = append(steps, s.Text)
		}
	}
	d.bullets("What Changes", steps)
	d.capabilities(p.RequirementsOf(repo))
	d.bullets("Impact", texts(p.APIDB))
	d.bullets("Out of Scope", texts(p.OutOfScope))
	return d.String()
}

func (d *document) capabilities(reqs []plan.Requirement) {
	if len(reqs) == 0 {
		return
	}
	var fresh, changed, order []string
	seen := map[string][]plan.Requirement{}
	for _, r := range reqs {
		if seen[r.Capability] == nil {
			order = append(order, r.Capability)
		}
		seen[r.Capability] = append(seen[r.Capability], r)
	}
	for _, name := range order {
		var changes []string
		purpose := ""
		for _, r := range seen[name] {
			if purpose == "" {
				purpose = r.Purpose
			}
			changes = append(changes, r.Operation+" "+r.Name)
		}
		if purpose != "" {
			fresh = append(fresh, "`"+name+"`: "+purpose)
		} else {
			changed = append(changed, "`"+name+"`: "+strings.Join(changes, "; "))
		}
	}
	d.add("## Capabilities")
	d.list("### New Capabilities", fresh)
	d.list("### Modified Capabilities", changed)
}

func design(p plan.Plan) string {
	d := &document{}
	d.add("# Design")
	d.bullets("Decisions", texts(p.Decisions))
	var questions []string
	for _, q := range p.Questions {
		questions = append(questions, q.Text+" Assumption: "+q.Assumption)
	}
	d.bullets("Open Questions", questions)
	return d.String()
}

func tasks(p plan.Plan, repo string) string {
	d := &document{}
	d.add("# Tasks")
	section := func(n int, title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		for i, l := range lines {
			lines[i] = fmt.Sprintf("- [ ] %d.%d %s", n, i+1, l)
		}
		d.add(fmt.Sprintf("## %d. %s", n, title))
		d.add(strings.Join(lines, "\n"))
	}
	var steps, tests []string
	for _, s := range p.Steps {
		if s.Repo == repo {
			steps = append(steps, task(s.Text, p.TestsOf(s.ID)))
		}
	}
	for _, t := range p.Tests {
		if t.Repo == repo && t.Step == "" {
			tests = append(tests, t.Text)
		}
	}
	section(1, "Implementation", steps)
	section(2, "Verification", tests)
	return d.String()
}

func task(text string, tests []plan.Test) string {
	if len(tests) == 0 {
		return text
	}
	var checks []string
	for _, t := range tests {
		checks = append(checks, strings.TrimRight(t.Text, ". "))
	}
	return strings.TrimRight(text, ". ") + " - verify: " + strings.Join(checks, "; ") + "."
}

func delta(reqs []plan.Requirement, capability string) string {
	d := &document{}
	d.add("# Spec Delta")
	for _, r := range reqs {
		if r.Capability == capability && r.Purpose != "" {
			d.add("## Purpose")
			d.add(r.Purpose)
			break
		}
	}
	for _, op := range []string{plan.Added, plan.Modified, plan.Removed} {
		first := true
		for _, r := range reqs {
			if r.Capability != capability || r.Operation != op {
				continue
			}
			if first {
				d.add("## " + strings.ToUpper(op) + " Requirements")
				first = false
			}
			d.add("### Requirement: " + r.Name)
			if op == plan.Removed {
				d.add("**Reason**: " + r.Reason)
				d.add("**Migration**: " + r.Migration)
				continue
			}
			d.add(r.Text)
			for _, s := range r.Scenarios {
				d.add("#### Scenario: " + s.Name)
				d.add("- **WHEN** " + s.When + "\n- **THEN** " + s.Then)
			}
		}
	}
	return d.String()
}

var (
	box         = regexp.MustCompile(`^- \[([ xX])\] (.*)$`)
	requirement = regexp.MustCompile(`^###\s+Requirement:\s*(.*?)\s*$`)
	heading     = regexp.MustCompile(`^#{1,3}\s`)
)

type Task struct {
	Text string
	Done bool
	Line int
}

func Tasks(text string) (out []Task) {
	for i, l := range strings.Split(text, "\n") {
		if m := box.FindStringSubmatch(strings.TrimRight(l, " \r")); m != nil {
			out = append(out, Task{Text: m[2], Done: m[1] != " ", Line: i + 1})
		}
	}
	return out
}

func Count(text string) (done, all int) {
	list := Tasks(text)
	for _, t := range list {
		if t.Done {
			done++
		}
	}
	return done, len(list)
}

func KeepMarks(approved, current string) string {
	marked := map[string][]bool{}
	for _, t := range Tasks(current) {
		marked[t.Text] = append(marked[t.Text], t.Done)
	}
	lines := strings.Split(approved, "\n")
	for i, l := range lines {
		m := box.FindStringSubmatch(l)
		if m == nil || len(marked[m[2]]) == 0 {
			continue
		}
		if marked[m[2]][0] {
			lines[i] = "- [x] " + m[2]
		}
		marked[m[2]] = marked[m[2]][1:]
	}
	return strings.Join(lines, "\n")
}

func MarkAll(approved string) string {
	return KeepMarks(approved, strings.ReplaceAll(approved, "- [ ] ", "- [x] "))
}

func Requirements(spec string) map[string][]string {
	out := map[string][]string{}
	name := ""
	fence := false
	for _, l := range strings.Split(strings.ReplaceAll(spec, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
		}
		if !fence && heading.MatchString(l) {
			name = ""
			if m := requirement.FindStringSubmatch(l); m != nil {
				name = m[1]
				out[name] = []string{}
				continue
			}
		}
		if name != "" && strings.TrimSpace(l) != "" {
			out[name] = append(out[name], strings.TrimSpace(l))
		}
	}
	return out
}

func Compare(p *plan.Plan, repo string, specs map[string]string) (problems []string) {
	purpose := map[string]bool{}
	left := map[string]map[string][]string{}
	for i := range p.Behavior {
		r := &p.Behavior[i]
		if r.Repo != repo {
			continue
		}
		if left[r.Capability] == nil {
			left[r.Capability] = Requirements(specs[r.Capability])
		}
		if _, known := specs[r.Capability]; known {
			r.Purpose = ""
		} else if r.Purpose != "" {
			purpose[r.Capability] = true
		}
		if before := left[r.Capability][r.Name]; before != nil && r.Operation != plan.Added {
			r.Before = before
		}
	}
	for i := range p.Behavior {
		r := &p.Behavior[i]
		if r.Repo != repo {
			continue
		}
		switch r.Operation {
		case plan.Removed:
			delete(left[r.Capability], r.Name)
		case plan.Added:
			left[r.Capability][r.Name] = []string{}
		}
	}
	for i := range p.Behavior {
		r := &p.Behavior[i]
		if r.Repo == repo && r.Operation == plan.Removed {
			r.Retires = len(left[r.Capability]) == 0
		}
		if _, known := specs[r.Capability]; r.Repo == repo && !known && !purpose[r.Capability] {
			problems = append(problems, fmt.Sprintf("the capability %s is new in %s, so one of its requirements needs a purpose", r.Capability, repo))
			purpose[r.Capability] = true
		}
	}
	return problems
}

func Describe(files map[string]string, dir string) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if name == ".openspec.yaml" {
			continue
		}
		fmt.Fprintf(&b, "=== %s ===\n%s\n", path.Join(dir, name), files[name])
	}
	return b.String()
}

type status struct {
	Severity string `json:"severity"`
	Level    string `json:"level"`
	Path     string `json:"path"`
	Message  string `json:"message"`
}

func Problems(validate, archive []byte) (out []string, err error) {
	var v struct {
		Items []struct {
			Valid  bool     `json:"valid"`
			Issues []status `json:"issues"`
		} `json:"items"`
		Status []status `json:"status"`
	}
	if err := json.Unmarshal(validate, &v); err != nil || len(v.Items)+len(v.Status) == 0 {
		return nil, fmt.Errorf("openspec validate gave no result: %.200s", validate)
	}
	valid := len(v.Items) > 0
	for _, s := range v.Status {
		out = append(out, "openspec validate: "+s.Message)
	}
	for _, item := range v.Items {
		valid = valid && item.Valid
		for _, i := range item.Issues {
			if !item.Valid && i.Level != "INFO" {
				out = append(out, fmt.Sprintf("openspec validate: %s: %s", i.Path, i.Message))
			}
		}
	}
	if !valid {
		if len(out) == 0 {
			out = append(out, "openspec validate refused the change")
		}
		return out, nil
	}
	_, problem, err := Archived(archive)
	if problem != "" {
		out = append(out, "openspec archive: "+problem)
	}
	return out, err
}

func Archived(data []byte) (dir, problem string, err error) {
	var a struct {
		Archive *struct {
			As string `json:"archivedAs"`
		} `json:"archive"`
		Status []status `json:"status"`
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return "", "", fmt.Errorf("openspec archive gave no result: %.200s", data)
	}
	if a.Archive != nil && a.Archive.As != "" {
		return a.Archive.As, "", nil
	}
	var messages []string
	for _, s := range a.Status {
		messages = append(messages, s.Message)
	}
	if len(messages) == 0 {
		return "", "", fmt.Errorf("openspec archive gave no result: %.200s", data)
	}
	return "", strings.Join(messages, "; "), nil
}
