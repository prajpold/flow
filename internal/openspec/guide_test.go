package openspec

import (
	"strings"
	"testing"
)

func TestSkill(t *testing.T) {
	const head = "---\nname: " + VerifySkill + "\n"
	got, err := Skill(VerifySkill, head+"allowed-tools: Bash(openspec:*)\nlicense: MIT\n---\n\nDo it.\n")
	if err != nil || got != head+"license: MIT\n---\n\nDo it.\n" {
		t.Errorf("%q %v", got, err)
	}
	if got, err = Skill(VerifySkill, head+"allowed-tools:\n  - Bash\n- Write\nlicense: MIT\n---\nx\n"); err != nil || strings.Contains(got, "Bash") || strings.Contains(got, "Write") {
		t.Errorf("%q %v", got, err)
	}
	for _, bad := range []string{
		"", "Do it.", "---\nname: other\n---\n", head + "---\nNow: !`rm x`\n", head + "---\n```!\nrm x\n```\n",
		head + "\"allowed-tools\": Bash\n---\n", head + "hooks:\n  Stop: x\n---\n",
	} {
		if got, err := Skill(VerifySkill, bad); err == nil {
			t.Errorf("accepted %q as %q", bad, got)
		}
	}
}

func TestGuides(t *testing.T) {
	var parts [][]byte
	for _, name := range Artifacts {
		parts = append(parts, []byte(`{"artifactId":"`+name+`","instruction":"Write `+name+`.","context":"Use Kotlin.","rules":["Be short"]}`))
	}
	got, err := Guides(parts)
	if err != nil || len(got) != 4 || got[1].Instruction != "Write specs." || got[3].Rules[0] != "Be short" || got[0].Context != "Use Kotlin." {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := Guides(parts[1:]); err == nil {
		t.Error("accepted instructions in a wrong order")
	}
}

func TestSkippedActions(t *testing.T) {
	text := "lifecycle:\n  triggers:\n    - on: change.archive.before\n    - on: change.apply.before\n    - on: 'change.create.completed' # change.create.before\n    - on: change.archive.before\n"
	if got := strings.Join(SkippedActions(text), " "); got != "change.archive.before change.create.completed" {
		t.Error(got)
	}
}
