package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/termtext"
)

const maxLine = 64 << 20

type event struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`

	APIKeySource string                   `json:"apiKeySource"`
	Version      string                   `json:"claude_code_version"`
	Model        string                   `json:"model"`
	Tools        *[]string                `json:"tools"`
	Servers      *[]struct{ Name string } `json:"mcp_servers"`

	Error   json.RawMessage `json:"error"`
	Attempt int             `json:"attempt"`

	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`

	RateLimit *struct {
		Status    string  `json:"status"`
		ResetsAt  float64 `json:"resetsAt"`
		ErrorCode string  `json:"errorCode"`
	} `json:"rate_limit_info"`

	IsError    *bool           `json:"is_error"`
	Result     string          `json:"result"`
	Errors     []string        `json:"errors"`
	Structured json.RawMessage `json:"structured_output"`
	Turns      int             `json:"num_turns"`
	DurationMS float64         `json:"duration_ms"`
}

type block struct {
	Type  string                     `json:"type"`
	Text  string                     `json:"text"`
	Name  string                     `json:"name"`
	Input map[string]json.RawMessage `json:"input"`
}

type stream struct {
	log    io.Writer
	check  func(event)
	logErr error

	line    []byte
	tooLong bool

	init       bool
	category   string
	rejected   bool
	credits    bool
	resetsAt   float64
	last       *event
	structured json.RawMessage
}

func (s *stream) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		part, rest, found := bytes.Cut(p, []byte("\n"))
		if s.tooLong = s.tooLong || len(s.line)+len(part) > maxLine; s.tooLong {
			s.line = nil
		} else {
			s.line = append(s.line, part...)
		}
		if found {
			s.end()
		}
		p = rest
	}
	return n, s.logErr
}

func (s *stream) end() {
	if s.tooLong {
		s.printf("[skipped an event longer than %d MB]", maxLine>>20)
	} else if len(bytes.TrimSpace(s.line)) > 0 {
		s.handle(s.line)
	}
	s.line, s.tooLong = s.line[:0], false
}

func (s *stream) printf(format string, args ...any) {
	if _, err := io.WriteString(s.log, termtext.Strip(fmt.Sprintf(format, args...))+"\n"); err != nil && s.logErr == nil {
		s.logErr = err
	}
}

func (s *stream) handle(line []byte) {
	var e event
	if err := json.Unmarshal(line, &e); err != nil {
		if _, ok := err.(*json.UnmarshalTypeError); !ok {
			s.printf("[unreadable line: %s]", short(string(line)))
			return
		}
	}
	switch e.Type {
	case "system":
		switch e.Subtype {
		case "init":
			s.init = true
			s.printf("[Claude Code %s, model %s, apiKeySource %s]", e.Version, e.Model, e.APIKeySource)
			s.check(e)
		case "api_retry":
			s.category = text(e.Error)
			s.printf("[API error: %s, retry %d]", s.category, e.Attempt)
		}
	case "assistant":
		s.category = text(e.Error)
		s.assistant(e.Message.Content)
	case "rate_limit_event":
		if e.RateLimit == nil {
			return
		}
		s.rejected = e.RateLimit.Status == "rejected"
		s.resetsAt = e.RateLimit.ResetsAt
		s.credits = e.RateLimit.ErrorCode == "credits_required"
		if e.RateLimit.Status != "allowed" {
			s.printf("[subscription limit: %s]", e.RateLimit.Status)
		}
	case "result":
		s.last = &e
		if len(e.Structured) > 0 && string(e.Structured) != "null" {
			s.structured = e.Structured
		}
		name := "done"
		if e.IsError == nil || *e.IsError {
			name = "error"
		}
		s.printf("[%s: turns %d, time %s] %s", name, e.Turns,
			(time.Duration(e.DurationMS) * time.Millisecond).Round(time.Second), e.message())
	}
}

func (s *stream) assistant(content json.RawMessage) {
	var raw []json.RawMessage
	if json.Unmarshal(content, &raw) != nil {
		return
	}
	for _, r := range raw {
		var b block
		_ = json.Unmarshal(r, &b)
		switch b.Type {
		case "text":
			s.printf("%s", b.Text)
		case "tool_use":
			s.printf("> %s", strings.TrimSpace(b.Name+" "+toolInput(b.Input)))
		}
	}
}

func toolInput(input map[string]json.RawMessage) string {
	for _, key := range []string{"command", "file_path", "pattern", "path", "url", "query", "description"} {
		if v := text(input[key]); v != "" {
			return short(v)
		}
	}
	return ""
}

func text(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func short(s string) string {
	r := []rune(strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " "))
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return string(r)
}

func (e *event) message() string {
	if msg := strings.TrimSpace(e.Result); msg != "" {
		return msg
	}
	if msg := strings.Join(e.Errors, "; "); msg != "" {
		return msg
	}
	if e.Subtype != "success" {
		return e.Subtype
	}
	return ""
}

func (s *stream) result(code int, stderr string) (json.RawMessage, error) {
	if s.logErr != nil {
		return nil, fmt.Errorf("writing the agent log: %w", s.logErr)
	}
	if code == 0 && s.last != nil && s.last.IsError != nil && !*s.last.IsError {
		if !s.init {
			return nil, &engine.ClaudeFailure{Reason: state.ClaudeError,
				Message: "Claude did not say how it logged in (no init event), so it is unknown whether it used the subscription"}
		}
		return s.structured, nil
	}
	detail := ""
	if s.last != nil {
		detail = s.last.message()
	}
	if detail == "" {
		detail = short(stderr)
	}
	switch {
	case s.rejected:
		f := &engine.ClaudeFailure{Reason: state.UsageLimit, Message: "the subscription limit is used up"}
		if s.credits {
			f.Message = "the subscription limit is used up and further work would need paid usage credits"
		}
		f.RetryAfter = unixTime(s.resetsAt)
		return nil, with(f, detail)
	case s.category == "authentication_failed":
		return nil, with(&engine.ClaudeFailure{Reason: state.AuthError, Message: "Claude is not logged in to the subscription, run: flow login"}, detail)
	case s.last != nil && s.last.Subtype == "error_max_structured_output_retries":
		return nil, engine.ErrNoOutput
	case s.last == nil:
		return nil, with(&engine.ClaudeFailure{Reason: state.ClaudeError,
			Message: fmt.Sprintf("Claude finished without a result (code %d)", code)}, detail)
	}
	return nil, with(&engine.ClaudeFailure{Reason: state.ClaudeError, Message: fmt.Sprintf("Claude finished with an error (code %d)", code)}, detail)
}

func with(f *engine.ClaudeFailure, detail string) *engine.ClaudeFailure {
	if detail != "" {
		f.Message += ": " + short(detail)
	}
	return f
}

func unixTime(v float64) time.Time {
	switch {
	case v <= 0:
		return time.Time{}
	case v > 1e11:
		return time.UnixMilli(int64(v)).UTC()
	}
	return time.Unix(int64(v), 0).UTC()
}
