package api

import (
	"strings"
	"time"

	"github.com/prajpold/flow/internal/plan"
)

type RepoCode struct {
	Name     string
	Head     string
	Diff     string
	Files    []string
	Critical []string
	Tests    []string
	Digests  []string
	Remarks  []Remark
	Since    []Since
}

type Since struct {
	Commit string
	Diff   string
	Full   bool
}

const (
	Blocking = "blocking"
	Minor    = "minor"
)

type Remark struct {
	Repo     string `json:"repo"`
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Quote    string `json:"quote,omitempty"`
	Severity string `json:"severity"`
	Text     string `json:"text"`
}

type MergeInfo struct {
	Branch string
	Repos  []RepoMerge
}

type RepoMerge struct {
	Name          string
	Base          string
	Commit        string
	BaseHead      string
	Commits       int
	CriticalFiles []string
	BaseMoved     bool
	AlreadyMerged bool
}

type Merged struct{ Name, Base, Commit string }

type PushInfo struct {
	Branch string
	Repos  []RepoPush
}

type RepoPush struct {
	Name          string
	Commit        string
	Commits       int
	CriticalFiles []string
	Verified      bool
	Pushed        bool
	URL           string
}

type Sandbox struct {
	Name          string              `json:"name"`
	Memory        string              `json:"memory"`
	CPUs          int                 `json:"cpus"`
	Disk          string              `json:"disk"`
	DockerDisk    string              `json:"docker_disk"`
	Ready         bool                `json:"ready"`
	ClaudeVersion string              `json:"claude_version,omitempty"`
	AllowHosts    map[string][]string `json:"allow_hosts"`
}

type SandboxStatus struct {
	Info    Sandbox
	Found   bool
	State   string
	Changed bool
	Free    uint64
	Tasks   []State
	Working []string
}

type Repository struct {
	ID            int64  `json:"id"`
	Owner         string `json:"owner"`
	Name          string `json:"name"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	CanPush       bool   `json:"can_push"`
	CloneURL      string `json:"clone_url"`
}

func (r Repository) FullName() string { return r.Owner + "/" + r.Name }

type Access string

const (
	Local      Access = "local"
	GitHubOnly Access = "GitHub only"
	NoAccess   Access = "no access"
)

type RepoEntry struct {
	ID         string     `json:"repo_id"`
	Repository Repository `json:"repository"`
	Label      string     `json:"label"`
	Access     Access     `json:"access"`
	Refusal    string     `json:"refusal,omitempty"`
}

type TaskList struct {
	LimitUntil time.Time `json:"usage_limit_until,omitzero"`
	Tasks      []Task    `json:"tasks"`
	Errors     []string  `json:"errors"`
}

type Task struct {
	State   State    `json:"state"`
	Running bool     `json:"running"`
	Allowed []Action `json:"allowed"`
}

func (t Task) Names() string {
	var out []string
	for _, r := range t.State.Repos {
		out = append(out, r.Name)
	}
	return strings.Join(out, ", ")
}

type Commit struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
}

func (s State) Commits() []Commit {
	out := []Commit{}
	for _, r := range s.Repos {
		if r.ImportedCommit != r.BaseCommit {
			out = append(out, Commit{r.Name, r.ImportedCommit})
		}
	}
	return out
}

type PlanRef struct {
	Revision int    `json:"revision"`
	SHA      string `json:"sha256"`
}

type PlanData struct {
	View plan.View `json:"view"`
	Old  string    `json:"old,omitempty"`
}

func (d PlanData) Ref() PlanRef { return PlanRef{d.View.Plan.Revision, d.View.SHA} }

type Act struct {
	Task      string   `json:"task"`
	Action    Action   `json:"action"`
	Text      string   `json:"text,omitempty"`
	Force     bool     `json:"force,omitempty"`
	MaxTracks int      `json:"max_tracks,omitempty"`
	Plan      PlanRef  `json:"plan"`
	Notes     []Ref    `json:"notes"`
	Commits   []Commit `json:"commits"`
}
