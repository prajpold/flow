package state

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/prajpold/flow/internal/api"
)

type (
	Phase      = api.Phase
	Step       = api.Step
	Verdict    = api.Verdict
	Reason     = api.Reason
	State      = api.State
	Repo       = api.Repo
	Block      = api.Block
	Iteration  = api.Iteration
	RepoResult = api.RepoResult
	Run        = api.Run
	Action     = api.Action
	Stage      = api.Stage
	Note       = api.Note
	Commit     = api.Commit
)

const (
	SchemaVersion     = api.SchemaVersion
	Idle              = api.Idle
	Plan              = api.Plan
	PlanReview        = api.PlanReview
	Implement         = api.Implement
	AutoReview        = api.AutoReview
	HumanReview       = api.HumanReview
	Blocked           = api.Blocked
	Done              = api.Done
	StepTests         = api.StepTests
	StepReview        = api.StepReview
	StepFix           = api.StepFix
	StepArchive       = api.StepArchive
	Pass              = api.Pass
	Fail              = api.Fail
	MaxLoops          = api.MaxLoops
	Stopped           = api.Stopped
	Interrupted       = api.Interrupted
	Timeout           = api.Timeout
	UsageLimit        = api.UsageLimit
	AuthError         = api.AuthError
	ClaudeError       = api.ClaudeError
	EnvError          = api.EnvError
	TestCmdError      = api.TestCmdError
	PlanMissing       = api.PlanMissing
	PlanInvalid       = api.PlanInvalid
	OpenSpecFailed    = api.OpenSpecFailed
	AgentPaused       = api.AgentPaused
	NoChanges         = api.NoChanges
	ReviewUnreadable  = api.ReviewUnreadable
	WorkspaceModified = api.WorkspaceModified
	GitImportFailed   = api.GitImportFailed
	InternalError     = api.InternalError
	ActPlan           = api.ActPlan
	ActShowPlan       = api.ActShowPlan
	ActApprove        = api.ActApprove
	ActVerify         = api.ActVerify
	ActReview         = api.ActReview
	ActRework         = api.ActRework
	ActDone           = api.ActDone
	ActMerge          = api.ActMerge
	ActResume         = api.ActResume
	ActResetLoops     = api.ActResetLoops
	ActReset          = api.ActReset
	ActReplan         = api.ActReplan
	ActClean          = api.ActClean
	ActPush           = api.ActPush
	ActShell          = api.ActShell
	StagePlan         = api.StagePlan
	StageCode         = api.StageCode
	StageTests        = api.StageTests
	StageReview       = api.StageReview
)

var Stages = api.Stages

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

func RepoID(name, number string) string { return name + "-" + shortHash(number, 12) }

func BranchID(branch string) string { return shortHash(branch, 12) }

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}
