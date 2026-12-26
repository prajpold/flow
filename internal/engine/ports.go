package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/state"
)

var (
	ErrSandbox       = errors.New("sandbox error")
	ErrNoOutput      = errors.New("Claude did not return a result in the required format")
	ErrMergeConflict = errors.New("merge conflict")
	ErrBaseMoved     = errors.New("the branch changed on GitHub")
	ErrProtected     = errors.New("GitHub does not accept direct pushes to this branch")
)

type Sandbox interface {
	Prepare(ctx context.Context, cfg []config.Repo, log io.Writer) (claudeVersion string, err error)
	Check(ctx context.Context) error
	RunTests(ctx context.Context, runID string, repo int, cmd string, out io.Writer) (exitCode int, err error)
	Shell(ctx context.Context, ports []int, in, out, errOut *os.File) error
	End(ctx context.Context) error
	Remove(ctx context.Context) error
}

type Host interface {
	Tools(st state.State) *Tools
	Use(ctx context.Context) (leave func() error, err error)
	Setup(ctx context.Context) (release func(), err error)
}

type Tools struct {
	Sandbox Sandbox
	Claude  Claude
	Repos   []RepoTools
}

type RepoTools struct {
	Git   Repo
	Agent AgentRepo
}

type Work struct {
	Head     string
	OnBranch bool
	Commits  []string
	Changes  []string
}

type AgentRepo interface {
	State(ctx context.Context, since string) (Work, error)
	CommitLeftovers(ctx context.Context, message string) error
	Import(ctx context.Context, since string) (head string, err error)
	UpdateBase(ctx context.Context, base string) error
}

type Repo interface {
	Resolve(ctx context.Context, branch string) (string, error)
	OriginHead(ctx context.Context, branch string) (string, error)
	UpdateBase(ctx context.Context, base string) (head string, err error)
	IsAncestor(ctx context.Context, ancestor, commit string) (bool, error)
	MergeBase(ctx context.Context, a, b string) (string, error)
	CommitTree(ctx context.Context, commit string) (string, error)
	Diff(ctx context.Context, from, to, prefix string) (Diff, error)
	CountCommits(ctx context.Context, from, to string) (int, error)
	CheckMerge(ctx context.Context, baseHead, commit string) error
	Merge(ctx context.Context, base, baseHead, commit, message string) (mergeCommit string, err error)
	Push(ctx context.Context, commit, branch string) error
	CompareURL(base, branch string) string
}

type Diff struct {
	Text  string
	Stat  string
	Files []string
}

type Claude interface {
	Preflight(ctx context.Context) error
	Plan(ctx context.Context, req PlanRequest) (planMarkdown string, err error)
	Implement(ctx context.Context, req ImplementRequest) error
	Review(ctx context.Context, req ReviewRequest) (Review, error)
	Fix(ctx context.Context, req FixRequest) error
}

type Call struct {
	RunID   string
	Partial bool
	Log     io.Writer
	Raw     io.Writer
}

type PlanRequest struct {
	Call
	Task     string
	Previous string
	Notes    string
	Hint     string
}

type ImplementRequest struct {
	Call
	Plan string
	Hint string
}

type ReviewRequest struct {
	Call
	Plan      string
	Files     []string
	TestFiles []string
	Diff      string
	DiffStat  string
	Tests     []TestResult
	TestsTail string
}

type TestResult struct {
	Name string
	state.RepoResult
}

func (r TestResult) String() string {
	text := "passed"
	switch {
	case r.TestsTimedOut:
		text = "time limit exceeded"
	case r.TestsExitCode != 0:
		text = fmt.Sprintf("failed (code %d)", r.TestsExitCode)
	}
	if r.Name != "" {
		text = text + " in " + r.Name
	}
	return text
}

type FixRequest struct {
	Call
	Plan       string
	Review     string
	TestsTail  string
	HumanNotes string
}

type Review struct {
	Verdict  state.Verdict `json:"verdict"`
	Summary  string        `json:"summary"`
	Findings []Finding     `json:"findings"`
}

type Finding struct {
	Severity string `json:"severity"`
	Repo     string `json:"repo"`
	File     string `json:"file"`
	Line     *int   `json:"line"`
	Message  string `json:"message"`
}

const (
	Blocking = "blocking"
	Minor    = "minor"
)

type ClaudeFailure struct {
	Reason     state.Reason
	Message    string
	RetryAfter time.Time
}

func (e *ClaudeFailure) Error() string { return e.Message }
