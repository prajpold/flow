package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/state"
)

var (
	ErrContainer     = errors.New("container error")
	ErrUntrusted     = errors.New("the project or container configuration is not approved, run: flow trust")
	ErrNoOutput      = errors.New("Claude did not return a result in the required format")
	ErrMergeConflict = errors.New("merge conflict")
	ErrBaseMoved     = errors.New("the branch changed on GitHub")
	ErrProtected     = errors.New("GitHub does not accept direct pushes to this branch")
)

type Container interface {
	Up(ctx context.Context) (containerID string, err error)
	Dirs() ([]string, error)
	RunTests(ctx context.Context, runID, dir, cmd string, out io.Writer) (exitCode int, err error)
	Alive(ctx context.Context, runID string) (bool, error)
	Signal(ctx context.Context, runID string, sig syscall.Signal) error
	Stop(ctx context.Context) error
	Remove(ctx context.Context) error
}

type Host interface {
	Tools(st state.State, output io.Writer) *Tools
}

type Tools struct {
	Container Container
	Claude    Claude
	Repos     []RepoTools
}

type RepoTools struct {
	Git   Repo
	Agent AgentRepo
	Trust Trust
}

type AgentRepo interface {
	Prepare(ctx context.Context, branch, head string) error
	CommitLeftovers(ctx context.Context, message string) error
	Import(ctx context.Context, branch, since string) (head string, err error)
	Remove() error
}

type Repo interface {
	Gone() bool
	Branch(ctx context.Context) (string, error)
	Head(ctx context.Context) (string, error)
	DefaultBranch(ctx context.Context) (string, error)
	Resolve(ctx context.Context, branch string) (string, error)
	UpdateBase(ctx context.Context, base string) (head string, err error)
	Clean(ctx context.Context) (bool, error)
	HasSubmodules(ctx context.Context) (bool, error)
	IsAncestor(ctx context.Context, ancestor, commit string) (bool, error)
	MergeBase(ctx context.Context, a, b string) (string, error)
	WorkTree(ctx context.Context) (string, error)
	CommitTree(ctx context.Context, commit string) (string, error)
	Diff(ctx context.Context, from, to, prefix string) (Diff, error)
	CountCommits(ctx context.Context, from, to string) (int, error)
	BehindOrigin(ctx context.Context, branch string) (bool, error)
	CheckMerge(ctx context.Context, base, baseHead, commit string) error
	Merge(ctx context.Context, base, baseHead, commit, message string) (mergeCommit string, err error)
	RemoveWorktree(ctx context.Context) error
}

type Diff struct {
	Text  string
	Stat  string
	Files []string
}

type Trust interface {
	Current(ctx context.Context) (hash string, err error)
	Check(ctx context.Context, hash string) error
	RepoConfig(ctx context.Context, hash string) ([]byte, error)
}

type Auth interface {
	Preflight(ctx context.Context, workspace string) error
}

type Claude interface {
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
	Repos   []CallRepo
}

type CallRepo struct{ Name, Dir string }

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
