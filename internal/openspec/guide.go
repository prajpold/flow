package openspec

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var Artifacts = []string{"proposal", "specs", "design", "tasks"}

type Guide struct {
	Artifact    string   `json:"artifactId"`
	Instruction string   `json:"instruction"`
	Context     string   `json:"context"`
	Rules       []string `json:"rules"`
}

func Guides(parts [][]byte) (out []Guide, err error) {
	for i, name := range Artifacts {
		var g Guide
		if i >= len(parts) || json.Unmarshal(parts[i], &g) != nil || g.Artifact != name || g.Instruction == "" {
			return nil, fmt.Errorf("openspec instructions %s gave no result", name)
		}
		out = append(out, g)
	}
	return out, nil
}

var (
	skillHeader = regexp.MustCompile(`(?s)\A---\n(.*?\n)---\n`)
	skillTools  = regexp.MustCompile(`(?m)^allowed-tools:.*\n(?:[ \t-].*\n)*`)
	skillRuns   = regexp.MustCompile("!`|```!")
)

func Skill(name, text string) (string, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	at := skillHeader.FindStringSubmatchIndex(text)
	if at == nil || !strings.Contains(text[at[2]:at[3]], "name: "+name+"\n") {
		return "", fmt.Errorf("the OpenSpec skill %s has an unknown format", name)
	}
	header := skillTools.ReplaceAllString(text[at[2]:at[3]], "")
	if strings.Contains(header, "allowed-tools") || strings.Contains(header, "hooks") || skillRuns.MatchString(text) {
		return "", fmt.Errorf("the OpenSpec skill %s runs commands or allows tools by itself", name)
	}
	return "---\n" + header + "---\n" + text[at[1]:], nil
}
