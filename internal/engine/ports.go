package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/openspec"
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
	Guides(ctx context.Context, change string, files map[string]string) ([]openspec.Guide, error)
	CheckChange(ctx context.Context, change string, files map[string]string) (problems []string, err error)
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
	WriteFiles(ctx context.Context, dir string, files map[string]string, message string) error
	ArchiveChange(ctx context.Context, change, message string) (problem string, err error)
	ReadFile(ctx context.Context, name string) (string, error)
}

type Repo interface {
	Resolve(ctx context.Context, branch string) (string, error)
	OriginHead(ctx context.Context, branch string) (string, error)
	UpdateBase(ctx context.Context, base string) (head string, err error)
	IsAncestor(ctx context.Context, ancestor, commit string) (bool, error)
	MergeBase(ctx context.Context, a, b string) (string, error)
	CommitTree(ctx context.Context, commit string) (string, error)
	Diff(ctx context.Context, from, to, prefix string) (Diff, error)
	Digests(ctx context.Context, from, to string) ([]string, error)
	Files(ctx context.Context, commit, dir string) (map[string]string, error)
	File(ctx context.Context, commit, name string) (content string, found bool, err error)
	Exists(ctx context.Context, commit, name string) (bool, error)
	Changed(ctx context.Context, from, to string) ([]string, error)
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
	Plan(ctx context.Context, req PlanRequest) (answer []byte, err error)
	Implement(ctx context.Context, req ImplementRequest) (message string, err error)
	Review(ctx context.Context, req ReviewRequest) (Review, error)
	Fix(ctx context.Context, req FixRequest) ([]api.Reply, error)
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
	Tracks   int
	Guides   []RepoGuides
	Previous string
	Comments string
	Hint     string
	Rejected string
	Problems []string
}

type RepoGuides struct {
	Name   string
	Guides []openspec.Guide
}

type PlanText struct {
	Change   string
	Repos    []string
	Files    string
	Evidence string
	Archived bool
}

type ImplementRequest struct {
	Call
	Plan PlanText
	Hint string
}

type ReviewRequest struct {
	Call
	Plan      PlanText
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
	Plan       PlanText
	Review     string
	TestsTail  string
	HumanNotes string
	NoteIDs    []string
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
	Blocking = api.Blocking
	Minor    = api.Minor
)

type ClaudeFailure struct {
	Reason     state.Reason
	Message    string
	RetryAfter time.Time
}

func (e *ClaudeFailure) Error() string { return e.Message }
