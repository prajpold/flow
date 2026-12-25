package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const SchemaVersion = 1

type Phase string

const (
	Idle        Phase = "IDLE"
	Plan        Phase = "PLAN"
	PlanReview  Phase = "PLAN_REVIEW"
	Implement   Phase = "IMPLEMENT"
	AutoReview  Phase = "AUTO_REVIEW"
	HumanReview Phase = "HUMAN_REVIEW"
	Blocked     Phase = "BLOCKED"
	Done        Phase = "DONE"
)

func (p Phase) Working() bool {
	return p == Plan || p == Implement || p == AutoReview
}

type Step string

const (
	StepTests  Step = "tests"
	StepReview Step = "review"
	StepFix    Step = "fix"
)

func (s Step) MarshalJSON() ([]byte, error) {
	if s == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(s))
}

type Verdict string

const (
	Pass Verdict = "PASS"
	Fail Verdict = "FAIL"
)

type Reason string

const (
	MaxLoops          Reason = "max_loops"
	Interrupted       Reason = "interrupted"
	Timeout           Reason = "timeout"
	UsageLimit        Reason = "usage_limit"
	AuthError         Reason = "auth_error"
	ClaudeError       Reason = "claude_error"
	ContainerError    Reason = "container_error"
	TestCmdError      Reason = "test_cmd_error"
	PlanMissing       Reason = "plan_missing"
	NoChanges         Reason = "no_changes"
	ReviewUnreadable  Reason = "review_unreadable"
	WorkspaceModified Reason = "workspace_modified"
	TrustChanged      Reason = "trust_changed"
	GitImportFailed   Reason = "git_import_failed"
	GitChanged        Reason = "git_changed"
	InternalError     Reason = "internal_error"
)

type State struct {
	SchemaVersion int     `json:"schema_version"`
	Branch        string  `json:"branch"`
	Slug          string  `json:"slug"`
	Phase         Phase   `json:"phase"`
	Step          Step    `json:"step"`
	Round         int     `json:"round"`
	LoopCount     int     `json:"loop_count"`
	MaxLoops      int     `json:"max_loops"`
	LastVerdict   Verdict `json:"last_verdict"`
	LastTests     Verdict `json:"last_tests,omitempty"`
	LastReview    Verdict `json:"last_review,omitempty"`
	Blocked       *Block  `json:"blocked"`

	Repos []Repo `json:"repos"`

	Iteration  *Iteration `json:"iteration"`
	HumanNotes bool       `json:"human_notes"`

	Run          Run          `json:"run"`
	Devcontainer Devcontainer `json:"devcontainer"`
	UpdatedAt    time.Time    `json:"updated_at"`

	StageSince time.Time     `json:"stage_since,omitzero"`
	StageTimes map[Stage]int `json:"stage_times,omitempty"`
}

type Repo struct {
	ID        string `json:"repo_id"`
	Name      string `json:"name"`
	Main      bool   `json:"main"`
	Worktree  string `json:"worktree"`
	GitDir    string `json:"git_dir"`
	CommonDir string `json:"common_dir"`
	Created   bool   `json:"created"`

	BaseBranch     string `json:"base_branch"`
	BaseCommit     string `json:"base_commit"`
	ImportedCommit string `json:"imported_commit"`
	ImportPending  bool   `json:"import_pending"`
	TrustHash      string `json:"trust_hash"`
	VerifiedTree   string `json:"verified_tree"`
	ApprovedCommit string `json:"approved_commit"`
	MergeCommit    string `json:"merge_commit"`
}

func (r Repo) ToMerge() bool {
	return r.ApprovedCommit != "" && r.ApprovedCommit != r.BaseCommit && r.MergeCommit == ""
}

func (r Repo) Workspace() Repo {
	return Repo{
		ID: r.ID, Name: r.Name, Main: r.Main, Worktree: r.Worktree,
		GitDir: r.GitDir, CommonDir: r.CommonDir, Created: r.Created,
	}
}

type Block struct {
	Reason      Reason    `json:"reason"`
	Message     string    `json:"message"`
	ResumePhase Phase     `json:"resume_phase"`
	RetryAfter  time.Time `json:"retry_after,omitzero"`
}

type Iteration struct {
	Repos []RepoResult `json:"repos"`
}

type RepoResult struct {
	Tree          string `json:"tree"`
	TestsExitCode int    `json:"tests_exit_code"`
	TestsTimedOut bool   `json:"tests_timed_out"`
}

func (r RepoResult) TestsPassed() bool { return r.TestsExitCode == 0 && !r.TestsTimedOut }

func (i Iteration) TestsPassed() bool {
	return !slices.ContainsFunc(i.Repos, func(r RepoResult) bool { return !r.TestsPassed() })
}

type Run struct {
	Active    bool      `json:"active"`
	Queued    bool      `json:"queued"`
	PID       int       `json:"pid,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Deadline  time.Time `json:"deadline,omitzero"`
}

type Devcontainer struct {
	WorkspaceFolder string `json:"workspace_folder"`
	ContainerID     string `json:"container_id"`
}

func (s State) Clone() State {
	s.Repos = slices.Clone(s.Repos)
	s.StageTimes = maps.Clone(s.StageTimes)
	return s
}

func (s State) Main() Repo {
	if len(s.Repos) == 0 {
		return Repo{}
	}
	return s.Repos[0]
}

func (s State) ImportPending() bool {
	return slices.ContainsFunc(s.Repos, func(r Repo) bool { return r.ImportPending })
}

func (s State) Merged() bool {
	return s.Phase == Done && !slices.ContainsFunc(s.Repos, Repo.ToMerge)
}

func (s State) Uses(worktree string) bool {
	return slices.ContainsFunc(s.Repos, func(r Repo) bool { return r.Worktree == worktree })
}

func (s State) check() error {
	if (s.Phase == Blocked) != (s.Blocked != nil) {
		return fmt.Errorf("phase %s does not match the blocked field", s.Phase)
	}
	if len(s.Repos) == 0 && s.Phase != Idle {
		return errors.New("no list of repositories")
	}
	for i, r := range s.Repos {
		if r.Main != (i == 0) {
			return errors.New("exactly the first repository must be the main one")
		}
	}
	if s.Iteration != nil && len(s.Iteration.Repos) != len(s.Repos) {
		return errors.New("test results do not match the list of repositories")
	}
	return nil
}

func (s State) Label() string {
	switch {
	case s.Phase == AutoReview:
		return fmt.Sprintf("[%s %d/%d]", s.Phase, s.LoopCount+1, s.MaxLoops)
	case s.Phase == Blocked && s.Blocked != nil:
		return fmt.Sprintf("[%s %s]", s.Phase, s.Blocked.Reason)
	}
	return fmt.Sprintf("[%s]", s.Phase)
}

type Action string

const (
	ActPlan       Action = "plan"
	ActEditPlan   Action = "edit-plan"
	ActApprove    Action = "approve"
	ActVerify     Action = "verify"
	ActReview     Action = "review"
	ActRework     Action = "rework"
	ActDone       Action = "done"
	ActMerge      Action = "merge"
	ActResume     Action = "resume"
	ActResetLoops Action = "reset-loops"
	ActReset      Action = "reset"
	ActReplan     Action = "replan"
	ActClean      Action = "clean"
)

func (s State) Allowed() []Action {
	switch s.Phase {
	case Idle:
		return []Action{ActPlan, ActReset, ActClean}
	case PlanReview:
		return []Action{ActApprove, ActEditPlan, ActReplan, ActPlan, ActReset}
	case HumanReview:
		return []Action{ActReview, ActRework, ActVerify, ActDone, ActReset}
	case Done:
		if s.Merged() && slices.ContainsFunc(s.Repos, func(r Repo) bool { return r.Created }) {
			return []Action{ActClean, ActPlan, ActReset}
		}
		if s.Merged() {
			return []Action{ActPlan, ActReset, ActClean}
		}
		return []Action{ActMerge, ActVerify, ActPlan, ActReset}
	case Blocked:
		var out []Action
		exhausted := s.LoopCount >= s.MaxLoops
		maxLoops := s.Blocked != nil && s.Blocked.Reason == MaxLoops
		if maxLoops {
			out = append(out, ActResetLoops)
		}
		if !maxLoops || !exhausted {
			out = append(out, ActResume)
		}
		if s.Blocked != nil && s.Blocked.ResumePhase == AutoReview {
			out = append(out, ActRework)
			if !exhausted {
				out = append(out, ActVerify)
			}
		}
		return append(out, ActReview, ActEditPlan, ActReset)
	}
	return nil
}

func (s State) Allows(a Action) bool { return slices.Contains(s.Allowed(), a) }

func Slug(repoID, branch string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_':
			return r
		}
		return '-'
	}, branch)
	if len(clean) > 200 {
		clean = clean[:200]
	}
	return clean + "-" + shortHash(repoID+"\x00"+branch, 6)
}

func RepoID(name, commonGitDir string) string { return name + "-" + shortHash(commonGitDir, 12) }

func WorkspaceID(path string) string { return shortHash(path, 12) }

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}
