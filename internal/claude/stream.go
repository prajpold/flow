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

// maxLine chroni pamięć. Dłuższe zdarzenie zostaje w agent.jsonl, ale flow go
// nie czyta.
const maxLine = 64 << 20

// Format zdarzeń: https://code.claude.com/docs/en/agent-sdk/typescript
// i https://code.claude.com/docs/en/headless.
type event struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`

	APIKeySource string `json:"apiKeySource"` // system/init
	Version      string `json:"claude_code_version"`
	Model        string `json:"model"`

	Error   json.RawMessage `json:"error"` // assistant i system/api_retry
	Attempt int             `json:"attempt"`

	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`

	RateLimit *struct {
		Status    string  `json:"status"`
		ResetsAt  float64 `json:"resetsAt"`
		ErrorCode string  `json:"errorCode"`
	} `json:"rate_limit_info"`

	// result; brak is_error nie może oznaczać sukcesu.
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

// stream czyta stream-json linia po linii, pisze czytelny log i pamięta to,
// z czego wynika powodzenie fazy.
type stream struct {
	log         io.Writer
	checkSource func(string)
	logErr      error

	line    []byte
	tooLong bool

	init       bool
	category   string // ostatnia kategoria błędu API
	rejected   bool   // ostatni rate_limit_event miał status rejected
	credits    bool
	resetsAt   float64
	last       *event // ostatnie zdarzenie result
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

// end kończy linię. Ostatnia może nie mieć znaku końca.
func (s *stream) end() {
	if s.tooLong {
		s.printf("[pominięte zdarzenie dłuższe niż %d MB]", maxLine>>20)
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
		// Pole innego typu niż w dokumentacji nie unieważnia reszty zdarzenia.
		if _, ok := err.(*json.UnmarshalTypeError); !ok {
			s.printf("[nieczytelna linia: %s]", short(string(line)))
			return
		}
	}
	switch e.Type {
	case "system":
		switch e.Subtype {
		case "init":
			s.init = true
			s.printf("[Claude Code %s, model %s]", e.Version, e.Model)
			s.checkSource(e.APIKeySource)
		case "api_retry":
			s.category = text(e.Error)
			s.printf("[błąd API: %s, ponowienie %d]", s.category, e.Attempt)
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
			s.printf("[limit subskrypcji: %s]", e.RateLimit.Status)
		}
	case "result":
		// Praca w tle może dać kilka wyników. Liczy się ostatni, ale
		// structured_output mógł być we wcześniejszym.
		s.last = &e
		if len(e.Structured) > 0 && string(e.Structured) != "null" {
			s.structured = e.Structured
		}
		name := "koniec"
		if e.IsError == nil || *e.IsError {
			name = "błąd"
		}
		s.printf("[%s: tury %d, czas %s] %s", name, e.Turns,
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
		_ = json.Unmarshal(r, &b) // nieznany blok zostaje pusty
		switch b.Type {
		case "text":
			s.printf("%s", b.Text)
		case "tool_use":
			s.printf("> %s", strings.TrimSpace(b.Name+" "+toolInput(b.Input)))
		}
	}
}

// toolInput wybiera pole, które najlepiej opisuje użycie narzędzia.
func toolInput(input map[string]json.RawMessage) string {
	for _, key := range []string{"command", "file_path", "pattern", "path", "url", "query", "description"} {
		if v := text(input[key]); v != "" {
			return short(v)
		}
	}
	return ""
}

// text zwraca napis z JSON, a dla innych wartości pusty tekst.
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

// result ocenia skończoną fazę. subtype nie wystarcza, bo przy błędzie API
// zostaje "success".
func (s *stream) result(code int, stderr string) (json.RawMessage, error) {
	if s.logErr != nil {
		return nil, fmt.Errorf("zapis logu agenta: %w", s.logErr)
	}
	if code == 0 && s.last != nil && s.last.IsError != nil && !*s.last.IsError {
		if !s.init {
			return nil, &engine.ClaudeFailure{Reason: state.ClaudeError,
				Message: "Claude nie podał sposobu logowania (brak zdarzenia init), więc nie wiadomo, czy użył subskrypcji"}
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
		f := &engine.ClaudeFailure{Reason: state.UsageLimit, Message: "wyczerpany limit subskrypcji"}
		if s.credits {
			f.Message = "wyczerpany limit subskrypcji, a dalsza praca wymagałaby płatnych usage credits"
		}
		f.RetryAfter = unixTime(s.resetsAt)
		return nil, with(f, detail)
	case s.category == "authentication_failed":
		return nil, with(&engine.ClaudeFailure{Reason: state.AuthError, Message: "Claude odrzucił token, uruchom ponownie: flow login"}, detail)
	case s.last == nil:
		return nil, with(&engine.ClaudeFailure{Reason: state.ClaudeError,
			Message: fmt.Sprintf("Claude skończył bez wyniku (kod %d)", code)}, detail)
	}
	return nil, with(&engine.ClaudeFailure{Reason: state.ClaudeError, Message: fmt.Sprintf("Claude skończył z błędem (kod %d)", code)}, detail)
}

func with(f *engine.ClaudeFailure, detail string) *engine.ClaudeFailure {
	if detail != "" {
		f.Message += ": " + short(detail)
	}
	return f
}

// unixTime: dokumentacja nie podaje jednostki resetsAt. Sąsiednie pole
// resets_at w api_retry jest w sekundach, a milisekundy poznajemy po wielkości.
func unixTime(v float64) time.Time {
	switch {
	case v <= 0:
		return time.Time{}
	case v > 1e11:
		return time.UnixMilli(int64(v)).UTC()
	}
	return time.Unix(int64(v), 0).UTC()
}
