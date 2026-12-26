package claude

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

const (
	nameModel  = "haiku"
	maxNamed   = 8 << 10
	nameSchema = `{"type":"object","properties":{"title":{"type":"string"},"branch":{"type":"string"}},` +
		`"required":["title","branch"],"additionalProperties":false}`
	nameSystem = `You name programming tasks. You do not carry them out and you do not answer them.`
)

type Name struct {
	Title  string `json:"title"`
	Branch string `json:"branch"`
}

func (c *Claude) Name(ctx context.Context, call engine.Call, task string) (Name, error) {
	out, err := c.run(ctx, call, namePrompt(task), "StructuredOutput",
		"--model", nameModel, "--system-prompt", nameSystem, "--permission-mode", "dontAsk", "--tools", "", "--json-schema", nameSchema)
	if err != nil {
		return Name{}, err
	}
	var n Name
	if json.Unmarshal(out, &n) != nil || strings.TrimSpace(n.Title) == "" {
		return Name{}, engine.ErrNoOutput
	}
	return n, nil
}

func namePrompt(task string) string {
	if len(task) > maxNamed {
		task = strings.ToValidUTF8(task[:maxNamed], "")
	}
	p := newPrompt(`Name the task below. Always answer in English, even when the task is in another language.

- title: what the task achieves, as a person would write it on a task list. Start with a verb, use sentence case, 2 to 6 words and at most 33 characters, without a full stop or quotes.
- branch: a Git branch name for the same task: 2 to 5 lowercase English words joined with hyphens, at most 40 characters, without a prefix such as feature/.

Name the goal, not the wording of the request.`)
	p.data("task", task)
	return p.String()
}
