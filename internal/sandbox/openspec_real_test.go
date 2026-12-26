package sandbox

import (
	"bytes"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/plan"
)

func TestRealOpenSpec(t *testing.T) {
	name := os.Getenv("FLOW_TRIAL_BOX")
	if !strings.HasPrefix(name, "flow-trial-") {
		t.Skip("set FLOW_TRIAL_BOX to a running sandbox named flow-trial-*")
	}
	ctx := t.Context()
	b := Box{CLI: CLI{Program: "sbx"}, Name: name, Task: "trial-a1b2c3"}
	if err := b.Allow(ctx, OpenSpecHosts()); err != nil {
		t.Fatal(err)
	}
	if err := b.InstallOpenSpec(ctx, os.Stderr); err != nil {
		t.Fatal(err)
	}
	const spec = `# login Specification

## Purpose

Protects accounts from password guessing.

## Requirements

### Requirement: Lockout

The system SHALL lock.

#### Scenario: Last failure

- **WHEN** it fails
- **THEN** it locks

#### Scenario: Reset

- **WHEN** it works
- **THEN** it resets
`
	last := plan.Scenario{Name: "Last failure", When: "it fails 6 times", Then: "it locks"}
	reset := plan.Scenario{Name: "Reset", When: "it works", Then: "it resets"}
	change := func(op, name string, s ...plan.Scenario) plan.Requirement {
		return plan.Requirement{Repo: "api", Capability: "login", Operation: op, Name: name, Text: "The system SHALL lock ``` # x ## y.", Reason: "Unused.", Migration: "None.", Scenarios: s}
	}
	for name, c := range map[string]struct {
		reqs    []plan.Requirement
		problem string
	}{
		"skip":             {nil, ""},
		"added":            {[]plan.Requirement{change(plan.Added, "New", last)}, ""},
		"modified":         {[]plan.Requirement{change(plan.Modified, "Lockout", last, reset)}, ""},
		"missing":          {[]plan.Requirement{change(plan.Modified, "Missing", last)}, "openspec archive: "},
		"lost scenario":    {[]plan.Requirement{change(plan.Modified, "Lockout", last)}, "Reset"},
		"removed":          {[]plan.Requirement{change(plan.Removed, "Lockout")}, ""},
		"replaced":         {[]plan.Requirement{change(plan.Removed, "Lockout"), change(plan.Added, "New", last)}, ""},
		"added twice":      {[]plan.Requirement{change(plan.Added, "Lockout", last)}, "openspec"},
		"two of one name":  {[]plan.Requirement{change(plan.Added, "New", last), change(plan.Added, "New", last)}, "openspec"},
		"both of one name": {[]plan.Requirement{change(plan.Removed, "Lockout"), change(plan.Added, "Lockout", last)}, "openspec"},
	} {
		p := plan.Plan{Created: "2026-12-26", Goal: "Lock.", Steps: []plan.Step{{Repo: "api", Text: "Count <b>failures</b>."}}, Tests: []plan.Test{{Repo: "api", Text: "Test."}}, Behavior: c.reqs}
		openspec.Compare(&p, "api", map[string]string{"login": spec})
		files := map[string]string{openspec.SpecPath("login"): spec}
		for f, text := range openspec.Files(p, "api") {
			files[openspec.ChangeDir("trial")+"/"+f] = text
		}
		got, err := b.CheckChange(ctx, "trial", files)
		if err != nil {
			t.Fatal(name, err)
		}
		if (len(got) == 0) != (c.problem == "") || !strings.Contains(strings.Join(got, "\n"), c.problem) {
			t.Errorf("%s: %q", name, got)
		}
		t.Logf("%s: %q", name, got)
		if name == "added" {
			in, _ := pack(maps.Clone(files))
			var out bytes.Buffer
			err := b.Script(ctx, in, &out, useOpenSpec+`mkdir -p "$t/x" && cd "$t/x" && tar -xf - && "$openspec" list && "$openspec" show trial --json && "$openspec" instructions apply --change trial --json; ls -A "$t"`)
			t.Logf("%v %.3000s", err, out.String())
		}
	}
	guides, err := b.Guides(ctx, "trial", map[string]string{openspec.Config: "schema: spec-driven\ncontext: Our stack\nrules:\n  tasks:\n    - Keep it short\n", openspec.SpecPath("login"): spec})
	if err != nil || len(guides) != 4 || guides[0].Context != "Our stack" || len(guides[3].Rules) != 1 {
		t.Fatal(guides, err)
	}
	skills, err := b.OpenSpecSkills(ctx)
	if err != nil || len(skills) != 2 || strings.Contains(skills[openspec.VerifySkill], "allowed-tools") {
		t.Fatal(skills, err)
	}
}
