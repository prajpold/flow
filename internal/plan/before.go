package plan

import (
	"regexp"
	"strings"
)

var (
	scenarioTitle = regexp.MustCompile(`^#{4}\s+Scenario:\s*(.*)$`)
	scenarioStep  = regexp.MustCompile(`^[-*]\s+\*\*(GIVEN|WHEN|THEN|AND|BUT)\*\*:?\s*(.*)$`)
)

func (r Requirement) Previous() (text string, scenarios []Scenario) {
	var words []string
	then := false
	join := func(to *string, more, with string) {
		if *to != "" {
			*to += with
		}
		*to += more
	}
	for _, l := range r.Before {
		if m := scenarioTitle.FindStringSubmatch(l); m != nil {
			scenarios, then = append(scenarios, Scenario{Name: strings.TrimSpace(m[1])}), false
			continue
		}
		if len(scenarios) == 0 {
			words = append(words, l)
			continue
		}
		s := &scenarios[len(scenarios)-1]
		with := " "
		if m := scenarioStep.FindStringSubmatch(l); m != nil {
			l, with = m[2], ", and "
			then = then || m[1] == "THEN"
		}
		if then {
			join(&s.Then, l, with)
		} else {
			join(&s.When, l, with)
		}
	}
	return strings.Join(words, " "), scenarios
}
