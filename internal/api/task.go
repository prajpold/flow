package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

const (
	SchemaVersion = 5
	LegacyVersion = 4
)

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
	StepTests   Step = "tests"
	StepReview  Step = "review"
	StepFix     Step = "fix"
	StepArchive Step = "archive"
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
	Stopped           Reason = "stopped"
	Interrupted       Reason = "interrupted"
	Timeout           Reason = "timeout"
	UsageLimit        Reason = "usage_limit"
	AuthError         Reason = "auth_error"
	ClaudeError       Reason = "claude_error"
	EnvError          Reason = "env_error"
	TestCmdError      Reason = "test_cmd_error"
	PlanMissing       Reason = "plan_missing"
	PlanInvalid       Reason = "plan_invalid"
	OpenSpecFailed    Reason = "openspec_failed"
	AgentPaused       Reason = "agent_paused"
	NoChanges         Reason = "no_changes"
	ReviewUnreadable  Reason = "review_unreadable"
	WorkspaceModified Reason = "workspace_modified"
	GitImportFailed   Reason = "git_import_failed"
	InternalError     Reason = "internal_error"
)

type State struct {
	SchemaVersion int     `json:"schema_version"`
	Title         string  `json:"title,omitempty"`
	Branch        string  `json:"branch"`
	Slug          string  `json:"slug"`
	PortBase      int     `json:"port_base"`
	Abandoned     bool    `json:"abandoned,omitempty"`
	Removing      bool    `json:"removing,omitempty"`
	Unprepared    bool    `json:"unprepared,omitempty"`
	ClaudeVersion string  `json:"claude_version,omitempty"`
	Phase         Phase   `json:"phase"`
	Step          Step    `json:"step"`
	Round         int     `json:"round"`
	LoopCount     int     `json:"loop_count"`
	MaxLoops      int     `json:"max_loops"`
	MaxTracks     int     `json:"max_tracks,omitempty"`
	PlanRevision  int     `json:"plan_revision"`
	PlanSHA       string  `json:"plan_sha256"`
	Change        string  `json:"change"`
	LastVerdict   Verdict `json:"last_verdict"`
	LastTests     Verdict `json:"last_tests,omitempty"`
	LastReview    Verdict `json:"last_review,omitempty"`
	Blocked       *Block  `json:"blocked"`

	Repos []Repo `json:"repos"`

	Iteration  *Iteration `json:"iteration"`
	HumanNotes bool       `json:"human_notes"`

	Run       Run       `json:"run"`
	UpdatedAt time.Time `json:"updated_at"`

	StageSince time.Time     `json:"stage_since,omitzero"`
	StageTimes map[Stage]int `json:"stage_times,omitempty"`
}

type Repo struct {
	ID             string `json:"repo_id"`
	Name           string `json:"name"`
	Main           bool   `json:"main"`
	Dir            string `json:"dir"`
	URL            string `json:"url"`
	BaseBranch     string `json:"base_branch"`
	BaseCommit     string `json:"base_commit"`
	ImportedCommit string `json:"imported_commit"`
	ImportPending  bool   `json:"import_pending"`
	ChangeArchived string `json:"change_archived"`
	VerifiedTree   string `json:"verified_tree"`
	ApprovedCommit string `json:"approved_commit"`
	MergeCommit    string `json:"merge_commit"`
	PushedCommit   string `json:"pushed_commit,omitempty"`
}

func (r Repo) ToMerge() bool {
	return r.ApprovedCommit != "" && r.ApprovedCommit != r.BaseCommit && r.MergeCommit == ""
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

func (s State) Stopped() bool {
	return s.Phase == Blocked && s.Blocked != nil && s.Blocked.Reason == Stopped
}

func (s State) Exists() bool { return s.Phase != Idle || s.PortBase != 0 }

func (s State) Unfinished() bool { return s.Phase != Idle && !s.Merged() }

func (s State) sent() bool {
	return !slices.ContainsFunc(s.Repos, func(r Repo) bool { return r.ToMerge() && r.PushedCommit != r.ApprovedCommit })
}

func (s State) Check() error {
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
	ActShowPlan   Action = "show-plan"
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
	ActPush       Action = "push"
	ActShell      Action = "shell"
)

func (s State) Legacy() bool { return s.SchemaVersion == LegacyVersion }

func (s State) Allowed() []Action {
	if s.Removing {
		return nil
	}
	list := s.allowed()
	if s.Legacy() {
		if s.Phase.Working() {
			return []Action{ActReset, ActReview, ActShowPlan}
		}
		return slices.DeleteFunc(list, func(a Action) bool { return a != ActClean && a != ActReset && a != ActReview && a != ActShowPlan })
	}
	return list
}

func (s State) allowed() []Action {
	switch s.Phase {
	case Idle:
		if s.PortBase == 0 {
			return nil
		}
		return []Action{ActClean, ActShell, ActReset}
	case PlanReview:
		return []Action{ActApprove, ActShowPlan, ActReplan, ActShell, ActReset}
	case HumanReview:
		return []Action{ActReview, ActRework, ActVerify, ActDone, ActPush, ActShowPlan, ActShell, ActReset}
	case Done:
		switch {
		case s.Merged():
			return []Action{ActClean, ActReview, ActReset}
		case s.sent():
			return []Action{ActMerge, ActPush, ActClean, ActVerify, ActReview, ActShell, ActReset}
		}
		return []Action{ActMerge, ActPush, ActVerify, ActReview, ActShell, ActReset}
	case Blocked:
		if s.Unprepared {
			return []Action{ActResume, ActClean, ActReset}
		}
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
		return append(out, ActReview, ActShowPlan, ActShell, ActReset)
	}
	return nil
}

func (s State) Allows(a Action) bool { return slices.Contains(s.Allowed(), a) }
