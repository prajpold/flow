// Package claude uruchamia Claude Code w kontenerze i zamienia jego strumień
// zdarzeń na wynik fazy. O sposobie logowania wie tylko auth.Provider.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/state"
)

// Box uruchamia skrypt w kontenerze. Robi to devcontainer.Container.
type Box interface {
	Exec(ctx context.Context, runID, script string, args []string, in io.Reader, out, errOut io.Writer) (exitCode int, err error)
}

type Claude struct {
	Box  Box
	Auth auth.Provider
	// ExtraArgs to claude_extra_args z konfiguracji użytkownika.
	ExtraArgs []string
}

var commonArgs = []string{
	"-p", "--output-format", "stream-json", "--verbose",
	"--no-session-persistence", "--permission-prompts", "none",
}

const (
	planSchema = `{"type":"object","properties":{"plan_markdown":{"type":"string"}},` +
		`"required":["plan_markdown"],"additionalProperties":false}`
	reviewSchema = `{"type":"object","properties":{` +
		`"verdict":{"type":"string","enum":["PASS","FAIL"]},` +
		`"summary":{"type":"string"},` +
		`"findings":{"type":"array","items":{"type":"object","properties":{` +
		`"severity":{"type":"string","enum":["blocking","minor"]},` +
		`"file":{"type":"string"},` +
		`"line":{"type":["integer","null"]},` +
		`"message":{"type":"string"}},` +
		`"required":["severity","file","line","message"],"additionalProperties":false}}},` +
		`"required":["verdict","summary","findings"],"additionalProperties":false}`
	reviewTools = "Read,Grep,Glob"
)

func (c *Claude) Plan(ctx context.Context, req engine.PlanRequest) (string, error) {
	out, err := c.run(ctx, req.Call, planPrompt(req), "--permission-mode", "plan", "--json-schema", planSchema)
	if err != nil {
		return "", err
	}
	var res struct {
		Plan string `json:"plan_markdown"`
	}
	if json.Unmarshal(out, &res) != nil || strings.TrimSpace(res.Plan) == "" {
		return "", engine.ErrNoOutput
	}
	return res.Plan, nil
}

func (c *Claude) Implement(ctx context.Context, req engine.ImplementRequest) error {
	_, err := c.run(ctx, req.Call, implementPrompt(req), "--dangerously-skip-permissions")
	return err
}

func (c *Claude) Fix(ctx context.Context, req engine.FixRequest) error {
	_, err := c.run(ctx, req.Call, fixPrompt(req), "--dangerously-skip-permissions")
	return err
}

func (c *Claude) Review(ctx context.Context, req engine.ReviewRequest) (engine.Review, error) {
	out, err := c.run(ctx, req.Call, reviewPrompt(req),
		"--permission-mode", "dontAsk", "--tools", reviewTools, "--allowedTools", reviewTools,
		"--json-schema", reviewSchema)
	if err != nil {
		return engine.Review{}, err
	}
	return parseReview(out)
}

func parseReview(data []byte) (engine.Review, error) {
	var rev engine.Review
	if json.Unmarshal(data, &rev) != nil || rev.Findings == nil ||
		rev.Verdict != state.Pass && rev.Verdict != state.Fail {
		return engine.Review{}, engine.ErrNoOutput
	}
	for _, f := range rev.Findings {
		if f.Severity != engine.Blocking && f.Severity != engine.Minor || f.Message == "" {
			return engine.Review{}, engine.ErrNoOutput
		}
	}
	return rev, nil
}

// run wykonuje jedną fazę i zwraca structured_output, jeśli Claude go podał.
// Proces, który został w kontenerze po błędzie, zatrzymuje silnik.
func (c *Claude) run(ctx context.Context, call engine.Call, prompt string, args ...string) (json.RawMessage, error) {
	secret, err := c.Auth.Secret(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, authFailure(err)
	}
	if secret == "" || strings.ContainsAny(secret, "\r\n\x00") {
		return nil, authFailure(errors.New("token Claude'a ma zły format, uruchom ponownie: flow login"))
	}
	env := c.Auth.Env()
	argv := slices.Clone(c.ExtraArgs)
	if len(call.Repos) > 1 {
		// Bez tej zmiennej Claude nie czyta CLAUDE.md dodatkowych katalogów.
		env.Set = maps.Clone(env.Set)
		if env.Set == nil {
			env.Set = map[string]string{}
		}
		env.Set["CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD"] = "1"
		for _, r := range call.Repos[1:] {
			argv = append(argv, "--add-dir", r.Dir)
		}
	}
	script, err := launcher(env)
	if err != nil {
		return nil, err
	}
	// Opcje flow są na końcu, więc wygrywają z opcjami użytkownika.
	argv = append(append(argv, commonArgs...), args...)

	runCtx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	events := &stream{
		log: call.Log,
		checkSource: func(source string) {
			if err := c.Auth.CheckAPIKeySource(source); err != nil {
				abort(authFailure(err))
			}
		},
	}
	stderr := &tail{max: 4 << 10}
	out := &mask{secret: []byte(secret), w: io.MultiWriter(call.Raw, events)}
	errOut := &mask{secret: []byte(secret), w: stderr}
	in := io.MultiReader(strings.NewReader(secret+"\n"), strings.NewReader(prompt))
	code, err := c.Box.Exec(runCtx, call.RunID, script, argv, in, out, errOut)
	flushErr := errors.Join(out.flush(), errOut.flush())
	events.end()

	// Zły sposób logowania jest ważniejszy niż wynik, który zdążył nadejść.
	var failure *engine.ClaudeFailure
	if errors.As(context.Cause(runCtx), &failure) {
		return nil, failure
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if flushErr != nil {
		return nil, fmt.Errorf("zapis logu agenta: %w", flushErr)
	}
	if err != nil {
		if text := stderr.String(); text != "" {
			err = fmt.Errorf("%w: %s", err, text)
		}
		return nil, err
	}
	return events.result(code, stderr.String())
}

func authFailure(err error) *engine.ClaudeFailure {
	return &engine.ClaudeFailure{Reason: state.AuthError, Message: err.Error()}
}
