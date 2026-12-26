package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

type subscription struct{}

func (subscription) LoginProgram() ([]string, string) {
	return []string{"claude"}, "Type /login, choose the Claude subscription and finish in the browser. Then leave with /exit."
}

func (subscription) CheckAPIKeySource(source string) error {
	if source != "none" {
		return fmt.Errorf("Claude did not use the subscription (apiKeySource %.40q), remove the API key", source)
	}
	return nil
}

func (subscription) CheckSettings(name string, data []byte) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(data, &settings); err != nil {
		return fmt.Errorf("cannot check %s: %w", name, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cannot check %s: %w", name, err)
		}
		if text, ok := token.(string); ok && paid(text) {
			return fmt.Errorf("%s contains %.40s, which could replace the subscription with a paid API, remove it from the project", name, text)
		}
	}
}

func paid(name string) bool {
	return name == "apiKeyHelper" || strings.HasPrefix(name, "ANTHROPIC_") || strings.HasPrefix(name, "CLAUDE_CODE_USE_")
}
