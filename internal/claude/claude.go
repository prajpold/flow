package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/plan"
	"github.com/prajpold/flow/internal/state"
)

type Box interface {
	Exec(ctx context.Context, runID, script string, args []string, in io.Reader, out, errOut io.Writer) (exitCode int, err error)
	Script(ctx context.Context, in io.Reader, out io.Writer, script string, args ...string) error
	RestoreClaudeHome(ctx context.Context, saved []byte) error
	WithSkills(home []byte, skills map[string]string) ([]byte, error)
}

type Repo struct {
	Name  string
	Dir   string
	Tools string
}

type Claude struct {
	Box       Box
	Auth      auth.Provider
	ExtraArgs []string
	Repos     []Repo
	Port      int
	Home      func() ([]byte, error)
	Skills    func() (map[string]string, error)
}

func (c *Claude) context() place { return place{c.Repos, c.Port} }

const settingsScript = `
cd "$1" || exit 1
for f in .claude/settings.json .claude/settings.local.json; do
	[ -e "$f" ] || [ -L "$f" ] || continue
	[ ! -L .claude ] && [ ! -L "$f" ] && [ -f "$f" ] && [ "$(wc -c <"$f")" -le 262144 ] || { printf '%s\nunreadable\0' "$f"; continue; }
	printf '%s\nfile\n' "$f"
	cat "$f"
	printf '\0'
done
`

const maxSettings = 1 << 20

func (c *Claude) Preflight(ctx context.Context) error {
	for _, r := range c.Repos {
		var out bytes.Buffer
		if err := c.Box.Script(ctx, nil, &bounded{w: &out, left: maxSettings}, settingsScript, r.Dir); err != nil {
			return fmt.Errorf("%w: reading the Claude settings of %s: %v", engine.ErrSandbox, r.Name, err)
		}
		for _, part := range strings.Split(strings.TrimSuffix(out.String(), "\x00"), "\x00") {
			if part == "" {
				continue
			}
			name, rest, _ := strings.Cut(part, "\n")
			kind, data, _ := strings.Cut(rest, "\n")
			name = r.Name + "/" + name
			if kind != "file" {
				return fmt.Errorf("cannot check %s: it is not a small regular file", name)
			}
			if err := c.Auth.CheckSettings(name, []byte(data)); err != nil {
				return err
			}
		}
	}
	return nil
}

type bounded struct {
	w    io.Writer
	left int
}

func (b *bounded) Write(p []byte) (int, error) {
	if b.left -= len(p); b.left < 0 {
		return 0, errors.New("too much data")
	}
	return b.w.Write(p)
}

var commonArgs = []string{
	"-p", "--output-format", "stream-json", "--verbose",
	"--no-session-persistence", "--permission-prompts", "none", "--strict-mcp-config",
}

const (
	reviewSchema = `{"type":"object","properties":{` +
		`"verdict":{"type":"string","enum":["PASS","FAIL"]},` +
		`"summary":{"type":"string"},` +
		`"findings":{"type":"array","items":{"type":"object","properties":{` +
		`"severity":{"type":"string","enum":["blocking","minor"]},` +
		`"repo":{"type":"string"},` +
		`"file":{"type":"string"},` +
		`"line":{"type":["integer","null"]},` +
		`"message":{"type":"string"}},` +
		`"required":["severity","repo","file","line","message"],"additionalProperties":false}}},` +
		`"required":["verdict","summary","findings"],"additionalProperties":false}`
	repliesSchema = `{"type":"object","properties":{` +
		`"replies":{"type":"array","items":{"type":"object","properties":{` +
		`"id":{"type":"string"},` +
		`"status":{"type":"string","enum":["done","partial","not_done"]},` +
		`"reply":{"type":"string"}},` +
		`"required":["id","status","reply"],"additionalProperties":false}}},` +
		`"required":["replies"],"additionalProperties":false}`
	reviewTools = "Read,Grep,Glob"
	specReads   = "Bash(openspec list *),Bash(openspec show *)"
	verifyReads = specReads + ",Bash(openspec status *),Bash(openspec instructions *)"
	workTools   = "Bash,Read,Edit,Write,Glob,Grep,NotebookEdit,Task,TaskStop,Skill,WebFetch,WebSearch"
)

func (c *Claude) Plan(ctx context.Context, req engine.PlanRequest) ([]byte, error) {
	out, err := c.run(ctx, req.Call, planPrompt(req, c.context()), workTools+",StructuredOutput", "--permission-mode", "plan", "--tools", workTools, "--allowedTools", specReads, "--json-schema", plan.Schema())
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(out, &fields) != nil || len(fields) == 0 {
		return nil, engine.ErrNoOutput
	}
	return out, nil
}

func (c *Claude) Implement(ctx context.Context, req engine.ImplementRequest) (string, error) {
	_, message, err := c.talk(ctx, req.Call, true, implementPrompt(req, c.context()), workTools, "--dangerously-skip-permissions", "--tools", workTools)
	return message, err
}

func (c *Claude) Fix(ctx context.Context, req engine.FixRequest) ([]api.Reply, error) {
	tools, args := workTools, []string{"--dangerously-skip-permissions", "--tools", workTools}
	if len(req.NoteIDs) > 0 {
		tools, args = tools+",StructuredOutput", append(args, "--json-schema", repliesSchema)
	}
	out, err := c.run(ctx, req.Call, fixPrompt(req, c.context()), tools, args...)
	if len(req.NoteIDs) > 0 && errors.Is(err, engine.ErrNoOutput) {
		return nil, nil
	}
	return parseReplies(out), err
}

const maxReply = 4000

func parseReplies(data []byte) []api.Reply {
	var answer struct{ Replies []api.Reply }
	if json.Unmarshal(data, &answer) != nil {
		return nil
	}
	for i := range answer.Replies {
		if r := &answer.Replies[i]; len(r.Text) > maxReply {
			r.Text = strings.ToValidUTF8(r.Text[:maxReply], "") + "…"
		}
	}
	return answer.Replies
}

func (c *Claude) Review(ctx context.Context, req engine.ReviewRequest) (engine.Review, error) {
	tools, allowed := reviewTools, reviewTools
	if !req.Plan.Archived {
		tools, allowed = tools+",Bash", allowed+","+verifyReads
	}
	out, _, err := c.talk(ctx, req.Call, !req.Plan.Archived, reviewPrompt(req, c.context()), tools+",StructuredOutput",
		"--permission-mode", "dontAsk", "--tools", tools, "--allowedTools", allowed,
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

const runScript = `
cd "$1" || exit 1
shift
PATH=$HOME/.flow/tools/openspec/bin:$PATH
export PATH
[ "$1" = 1 ] || export CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD=1
shift
exec claude "$@"
`

func (c *Claude) run(ctx context.Context, call engine.Call, prompt, tools string, args ...string) (json.RawMessage, error) {
	out, _, err := c.talk(ctx, call, false, prompt, tools, args...)
	return out, err
}

func (c *Claude) home(skills bool) ([]byte, error) {
	home, err := c.Home()
	if err != nil || !skills {
		return home, err
	}
	files, err := c.Skills()
	if err == nil && len(files) == 0 {
		err = fmt.Errorf("%w: the OpenSpec skills are missing, run: flow sandbox reset", engine.ErrSandbox)
	}
	if err != nil {
		return nil, err
	}
	return c.Box.WithSkills(home, files)
}

func (c *Claude) talk(ctx context.Context, call engine.Call, skills bool, prompt, tools string, args ...string) (_ json.RawMessage, message string, _ error) {
	home, err := c.home(skills)
	if err != nil {
		return nil, "", err
	}
	if err := c.Box.RestoreClaudeHome(ctx, home); err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", fmt.Errorf("%w: restoring the Claude configuration: %v", engine.ErrSandbox, err)
	}
	argv := append([]string{c.Repos[0].Dir, strconv.Itoa(len(c.Repos))}, c.ExtraArgs...)
	for _, r := range c.Repos[1:] {
		argv = append(argv, "--add-dir", r.Dir)
	}
	argv = append(append(argv, commonArgs...), args...)

	runCtx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	events := &stream{
		log: call.Log,
		check: func(e event) {
			if err := c.Auth.CheckAPIKeySource(e.APIKeySource); err != nil {
				abort(authFailure(err))
			} else if err := checkTools(e, strings.Split(tools, ",")); err != nil {
				abort(&engine.ClaudeFailure{Reason: state.EnvError, Message: err.Error()})
			}
		},
	}
	stderr := &tail{max: 4 << 10}
	code, err := c.Box.Exec(runCtx, call.RunID, runScript, argv, strings.NewReader(prompt), io.MultiWriter(call.Raw, events), stderr)
	events.end()

	var failure *engine.ClaudeFailure
	if errors.As(context.Cause(runCtx), &failure) {
		return nil, "", failure
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if err != nil {
		if text := stderr.String(); text != "" {
			err = fmt.Errorf("%w: %s", err, text)
		}
		return nil, "", err
	}
	out, err := events.result(code, stderr.String())
	if err == nil {
		message = events.last.Result
	}
	return out, message, err
}

func checkTools(e event, allowed []string) error {
	if e.Tools == nil || e.Servers == nil {
		return errors.New("Claude did not list its tools, so flow cannot tell what the agent could do")
	}
	for _, name := range *e.Tools {
		if !slices.Contains(allowed, name) {
			return fmt.Errorf("Claude started with the tool %.80q, which flow does not allow", name)
		}
	}
	for _, server := range *e.Servers {
		return fmt.Errorf("Claude started with the MCP server %.80q, which flow does not allow", server.Name)
	}
	return nil
}

func authFailure(err error) *engine.ClaudeFailure {
	return &engine.ClaudeFailure{Reason: state.AuthError, Message: err.Error()}
}

type tail struct {
	max  int
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if extra := len(t.data) - t.max; extra > 0 {
		t.data = append(t.data[:0], t.data[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(strings.ToValidUTF8(string(t.data), "")) }
