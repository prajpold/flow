package plan

import (
	"slices"
	"testing"
)

func TestPrevious(t *testing.T) {
	r := Requirement{Before: []string{
		"The system SHALL lock", "the account.",
		"#### Scenario: Last failure", "- **GIVEN** an account", "- **WHEN** it fails", "- **THEN** it locks", "for an hour", "- **AND** writes to the log",
		"#### Scenario: Reset", "* **WHEN**: it works", "* **THEN**: it resets",
	}}
	text, list := r.Previous()
	want := []Scenario{{"Last failure", "an account, and it fails", "it locks for an hour, and writes to the log"}, {"Reset", "it works", "it resets"}}
	if text != "The system SHALL lock the account." || !slices.Equal(list, want) {
		t.Fatalf("%q %+v", text, list)
	}
	if text, list = (Requirement{}).Previous(); text != "" || list != nil {
		t.Fatal(text, list)
	}
}
