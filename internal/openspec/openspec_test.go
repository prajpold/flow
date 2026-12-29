package openspec

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/plan"
)

func example() plan.Plan {
	return plan.Plan{
		Created: "2026-12-26", Goal: "Lock accounts.",
		Questions: []plan.Question{{ID: "question-1", Text: "Notify the user?", Assumption: "No."}},
		Decisions: []plan.Item{{ID: "decision-1", Text: "Count in Redis."}},
		Steps: []plan.Step{
			{ID: "step-1", Repo: "api", Text: "Count failures.", Track: "quiet-track", Files: []string{"quiet/file.go"}, MissingFiles: []string{"quiet/gone.go"}, Needs: []string{"step-7"}, Evidence: []plan.Evidence{{File: "secret/Evidence.java", Reason: "why"}}},
			{ID: "step-7", Repo: "api", Text: "Lock."}, {ID: "step-3", Repo: "web", Text: "Show it."},
		},
		APIDB: []plan.Item{{ID: "api-1", Text: "New column."}},
		Tests: []plan.Test{{ID: "test-1", Repo: "api", Step: "step-7", Text: "the lock test passes"}, {ID: "test-2", Repo: "api", Step: "step-7", Text: "It unlocks."}, {ID: "test-3", Repo: "api", Text: "Test it all."}},
		Behavior: []plan.Requirement{
			{ID: "req-1", Repo: "api", Step: "step-7", Capability: "login", Purpose: "Protects accounts.", Operation: plan.Added, Name: "Lockout", Text: "The system SHALL lock.",
				Scenarios: []plan.Scenario{{Name: "Last failure", When: "it fails", Then: "it locks"}}},
			{ID: "req-2", Repo: "api", Capability: "login", Operation: plan.Removed, Name: "Old", Reason: "Unused.", Migration: "None."},
		},
	}
}

func TestFiles(t *testing.T) {
	p := example()
	files := Files(p, "api")
	want := map[string]string{
		".openspec.yaml": "schema: spec-driven\ncreated: 2026-12-26\n",
		"proposal.md":    "# Proposal\n\n## Why\n\nLock accounts.\n\n## What Changes\n\n- Count failures.\n- Lock.\n\n## Capabilities\n\n### New Capabilities\n\n- `login`: Protects accounts.\n\n## Impact\n\n- New column.\n",
		"design.md":      "# Design\n\n## Decisions\n\n- Count in Redis.\n\n## Open Questions\n\n- Notify the user? Assumption: No.\n",
		"tasks.md":       "# Tasks\n\n## 1. Implementation\n\n- [ ] 1.1 Count failures.\n- [ ] 1.2 Lock - verify: the lock test passes; It unlocks.\n\n## 2. Verification\n\n- [ ] 2.1 Test it all.\n",
		"specs/login/spec.md": "# Spec Delta\n\n## Purpose\n\nProtects accounts.\n\n## ADDED Requirements\n\n### Requirement: Lockout\n\nThe system SHALL lock.\n\n" +
			"#### Scenario: Last failure\n\n- **WHEN** it fails\n- **THEN** it locks\n\n## REMOVED Requirements\n\n### Requirement: Old\n\n**Reason**: Unused.\n\n**Migration**: None.\n",
	}
	if !maps.Equal(files, want) {
		t.Errorf("%q", files)
	}
	if !maps.Equal(files, Files(p, "api")) {
		t.Error("the files are not the same twice")
	}
	web := Files(p, "web")
	if got := slices.Sorted(maps.Keys(web)); !slices.Equal(got, []string{".openspec.yaml", "design.md", "proposal.md", "tasks.md"}) || !strings.Contains(web[".openspec.yaml"], "skip_specs: true\n") {
		t.Errorf("%q", web)
	}
	if strings.Contains(web["tasks.md"], "Count failures") || Files(p, "docs") != nil {
		t.Error("a repository has steps of another one")
	}
	for _, text := range files {
		for _, own := range []string{"step-1", "step-7", "req-1", "Evidence.java", "why", "quiet"} {
			if strings.Contains(text, own) {
				t.Errorf("%q reached the repository", own)
			}
		}
	}
}

func TestMarks(t *testing.T) {
	approved := "# Tasks\n\n- [ ] 1.1 A\n- [ ] 1.2 B\n- [ ] 1.3 B\n"
	got := KeepMarks(approved, "# Hacked\n- [x] 1.1 A\n- [ ] 1.2 B\n- [X] 1.3 B\n- [x] 9.9 New\n")
	if got != "# Tasks\n\n- [x] 1.1 A\n- [ ] 1.2 B\n- [x] 1.3 B\n" {
		t.Errorf("%q", got)
	}
	if done, all := Count(got); done != 2 || all != 3 || KeepMarks(approved, "") != approved {
		t.Errorf("%d/%d", done, all)
	}
}

func TestNames(t *testing.T) {
	taken := Names([]string{"openspec/changes/feat-x-1a2b3c/tasks.md", "openspec/changes/archive/2026-01-02-feat-x-1a2b3c-2/tasks.md", "openspec/specs/a/spec.md"})
	if got := ChangeName("feat.X_1a2b3c", taken); got != "feat-x-1a2b3c-3" {
		t.Error(got)
	}
	if got := ChangeName("Fix--_x-", nil); got != "fix-x" {
		t.Error(got)
	}
}

func TestConfig(t *testing.T) {
	for text, ok := range map[string]bool{
		"": true, "schema: spec-driven\ncontext: |\n  schema: other\n": true, "schema: \"spec-driven\" # default\r\n": true,
		"schema: custom\n": false, "store: team\n": false, "\"store\": x\n": false,
	} {
		if err := CheckConfig(text); (err == nil) != ok {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestCompare(t *testing.T) {
	spec := "# Login\n\n### Requirement: Old\n\nText.\n\n#### Scenario: A\n\n- **WHEN** x\n- **THEN** y\n"
	p := example()
	Compare(&p, "api", map[string]string{"login": spec})
	if strings.Join(p.Behavior[1].Before, "|") != "Text.|#### Scenario: A|- **WHEN** x|- **THEN** y" || p.Behavior[1].Retires {
		t.Errorf("%+v", p.Behavior[1])
	}
	p.Behavior = p.Behavior[1:]
	Compare(&p, "api", map[string]string{"login": spec})
	if !p.Behavior[0].Retires || !strings.HasSuffix(Files(p, "api")[".openspec.yaml"], "retire_capabilities: true\n") || !strings.Contains(Files(p, "api")["proposal.md"], "### Modified Capabilities\n\n- `login`: removed Old\n") {
		t.Errorf("%+v", p.Behavior[0])
	}
	if got := Compare(&p, "api", nil); len(got) != 1 || !strings.Contains(got[0], "needs a purpose") {
		t.Errorf("%q", got)
	}
}

func TestResults(t *testing.T) {
	good := `{"items":[{"id":"x","type":"change","valid":true,"issues":[{"level":"INFO","path":"x","message":"Archive would refuse"}]}]}`
	done := `{"archive":{"change":"x","archivedAs":"2026-12-26-x"}}`
	if got, err := Problems([]byte(good), []byte(done)); err != nil || len(got) != 0 {
		t.Error(got, err)
	}
	refused := `{"archive":null,"status":[{"severity":"error","code":"archive_spec_update_failed","message":"not found"}]}`
	if got, err := Problems([]byte(good), []byte(refused)); err != nil || !slices.Equal(got, []string{"openspec archive: not found"}) {
		t.Error(got, err)
	}
	bad := `{"items":[{"valid":false,"issues":[{"level":"ERROR","path":"specs","message":"No scenario"}]}]}`
	if got, err := Problems([]byte(bad), nil); err != nil || !slices.Equal(got, []string{"openspec validate: specs: No scenario"}) {
		t.Error(got, err)
	}
	for _, text := range []string{"", "Error", "{}"} {
		if _, err := Problems([]byte(text), []byte(done)); err == nil {
			t.Errorf("accepted %q", text)
		}
		if _, _, err := Archived([]byte(text)); err == nil {
			t.Errorf("accepted %q", text)
		}
	}
}
