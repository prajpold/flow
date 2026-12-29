package api

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"time"
)

const Prefix = "/v1"

func DataDir(home string) string   { return filepath.Join(home, ".local", "share", "flow") }
func ConfigDir(home string) string { return filepath.Join(home, ".config", "flow") }

type Hello struct {
	Protocol int       `json:"protocol"`
	Build    string    `json:"build"`
	PID      int       `json:"pid"`
	Started  time.Time `json:"started"`
	Windows  int       `json:"windows"`
	Work     []Work    `json:"work"`
}

func (h Hello) Idle() bool { return h.Windows == 0 && len(h.Work) == 0 }

type StopRequest struct {
	IfIdle bool `json:"if_idle"`
}

type Work struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	Task  string    `json:"task,omitempty"`
	Text  string    `json:"text,omitempty"`
	Since time.Time `json:"since"`
}

type Item struct {
	ID      string `json:"id"`
	Group   Group  `json:"group"`
	Making  string `json:"making,omitempty"`
	Ending  bool   `json:"ending,omitempty"`
	Op      string `json:"op,omitempty"`
	Path    string `json:"path,omitempty"`
	Name    string `json:"name"`
	Label   string `json:"label"`
	State   State  `json:"state"`
	Running bool   `json:"running"`
	Drafts  int    `json:"drafts"`
	Done    int    `json:"done"`
	All     int    `json:"all"`
	Stamp   string `json:"stamp"`
	Seen    int    `json:"seen,omitempty"`
	Pages   int    `json:"pages,omitempty"`
	Marks   string `json:"marks,omitempty"`
}

type Group string

const (
	GroupBlocked Group = "blocked"
	GroupWorking Group = "working"
	GroupIdle    Group = "idle"
	GroupDone    Group = "done"
)

func GroupOf(st State, running bool) Group {
	switch {
	case st.Removing:
		return GroupWorking
	case running && st.Run.Queued:
		return GroupIdle
	case running && (st.Phase.Working() || st.Phase == Idle):
		return GroupWorking
	case st.Phase == Idle, st.Stopped():
		return GroupIdle
	case st.Merged():
		return GroupDone
	}
	return GroupBlocked
}

type View struct {
	Items  []Item      `json:"items"`
	Repos  []RepoEntry `json:"repos"`
	Listed time.Time   `json:"listed"`
	Errors []string    `json:"errors"`
	Work   []Work      `json:"work"`
	Limits *Limits     `json:"limits"`
}

type Limit struct {
	Percent  int       `json:"percent"`
	ResetsAt time.Time `json:"resets_at,omitzero"`
	ReadAt   time.Time `json:"read_at"`
}

type Limits struct {
	FiveHours *Limit `json:"five_hours"`
	SevenDays *Limit `json:"seven_days"`
}

const limitLasts = 15 * time.Minute

func (l *Limits) Current(now time.Time) *Limits {
	if l == nil {
		return nil
	}
	out := *l
	for _, w := range []**Limit{&out.FiveHours, &out.SevenDays} {
		if v := *w; v != nil && (now.Sub(v.ReadAt) > limitLasts || !v.ResetsAt.IsZero() && !now.Before(v.ResetsAt)) {
			*w = nil
		}
	}
	if out.FiveHours == nil && out.SevenDays == nil {
		return nil
	}
	return &out
}

type RepoView struct {
	List   []RepoEntry `json:"list"`
	Listed time.Time   `json:"listed"`
}

type Change struct {
	Seq    uint64        `json:"seq"`
	Full   bool          `json:"full,omitempty"`
	Items  []Item        `json:"items,omitempty"`
	Gone   []string      `json:"gone,omitempty"`
	Repos  *RepoView     `json:"repos,omitempty"`
	Errors *[]string     `json:"errors,omitempty"`
	Work   *[]Work       `json:"work,omitempty"`
	Limits *LimitsChange `json:"limits,omitempty"`
}

type LimitsChange struct {
	Known *Limits `json:"known"`
}

func (c Change) Empty() bool {
	return !c.Full && len(c.Items) == 0 && len(c.Gone) == 0 && c.Repos == nil && c.Errors == nil && c.Work == nil && c.Limits == nil
}

func (v View) find(id string) int {
	return slices.IndexFunc(v.Items, func(it Item) bool { return it.ID == id })
}

func SortItems(items []Item) {
	slices.SortStableFunc(items, func(a, b Item) int {
		return cmp.Or(b.State.UpdatedAt.Compare(a.State.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
}

func Diff(old, now View) (c Change) {
	for _, it := range now.Items {
		if i := old.find(it.ID); i < 0 || !reflect.DeepEqual(old.Items[i], it) {
			c.Items = append(c.Items, it)
		}
	}
	for _, it := range old.Items {
		if now.find(it.ID) < 0 {
			c.Gone = append(c.Gone, it.ID)
		}
	}
	if !old.Listed.Equal(now.Listed) || !slices.Equal(old.Repos, now.Repos) {
		c.Repos = &RepoView{now.Repos, now.Listed}
	}
	if !slices.Equal(old.Errors, now.Errors) {
		list := append([]string{}, now.Errors...)
		c.Errors = &list
	}
	if !slices.Equal(old.Work, now.Work) {
		list := append([]Work{}, now.Work...)
		c.Work = &list
	}
	if !reflect.DeepEqual(old.Limits, now.Limits) {
		c.Limits = &LimitsChange{now.Limits}
	}
	return c
}

func (v View) Apply(c Change) View {
	if c.Full {
		v = View{}
	}
	v.Items = slices.DeleteFunc(slices.Clone(v.Items), func(it Item) bool { return slices.Contains(c.Gone, it.ID) })
	for _, it := range c.Items {
		if i := v.find(it.ID); i >= 0 {
			v.Items[i] = it
		} else {
			v.Items = append(v.Items, it)
		}
	}
	SortItems(v.Items)
	if c.Repos != nil {
		v.Repos, v.Listed = c.Repos.List, c.Repos.Listed
	}
	if c.Errors != nil {
		v.Errors = *c.Errors
	}
	if c.Work != nil {
		v.Work = *c.Work
	}
	if c.Limits != nil {
		v.Limits = c.Limits.Known
	}
	return v
}

type Link struct {
	Down   bool
	Failed bool
	Text   string
	Log    string
	Note   string
}

type Overview struct {
	View
	Link  Link
	Known bool
}

type Kind string

const (
	KindCreate        Kind = "create"
	KindAct           Kind = "act"
	KindDelete        Kind = "delete"
	KindRecover       Kind = "recover"
	KindCheck         Kind = "check"
	KindAcceptPreview Kind = "accept-preview"
	KindAccept        Kind = "accept"
	KindMergePreview  Kind = "merge-preview"
	KindMerge         Kind = "merge"
	KindPushPreview   Kind = "push-preview"
	KindPush          Kind = "push"
	KindSandboxStop   Kind = "sandbox-stop"
	KindSandboxReset  Kind = "sandbox-reset"
	KindRepoAdd       Kind = "repo-add"
	KindRepoRemove    Kind = "repo-remove"
)

const SpawnedEnv = "FLOW_DAEMON_SPAWNED"

const ActRetry Action = "retry"

type Start struct {
	ID   string          `json:"id"`
	Kind Kind            `json:"kind"`
	Args json.RawMessage `json:"args"`
}

type Event struct {
	N        int             `json:"n"`
	Task     string          `json:"task,omitempty"`
	Progress string          `json:"progress,omitempty"`
	Warnings []string        `json:"warnings,omitempty"`
	Output   string          `json:"output,omitempty"`
	Done     bool            `json:"done,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    *Error          `json:"error,omitempty"`
}

type NewTask struct {
	Repos       []string `json:"repos"`
	Branch      string   `json:"branch,omitempty"`
	Description string   `json:"description"`
	MaxTracks   int      `json:"max_tracks,omitempty"`
}

type Target struct {
	Task   string `json:"task"`
	Action Action `json:"action,omitempty"`
}

type DeleteRequest struct {
	Task  string `json:"task"`
	Phase Phase  `json:"phase"`
	RunID string `json:"run_id"`
}

type MergeRequest struct {
	Task string    `json:"task"`
	Info MergeInfo `json:"info"`
}

type PushRequest struct {
	Task string   `json:"task"`
	Info PushInfo `json:"info"`
}

type Forced struct {
	Force bool `json:"force"`
}

type Named struct {
	Name string `json:"name"`
}

const (
	CallTask        = "task"
	CallTasks       = "tasks"
	CallPlan        = "plan"
	CallPlanFile    = "plan-file"
	CallReviewText  = "review-text"
	CallCode        = "code"
	CallNotes       = "notes"
	CallSaveNote    = "save-note"
	CallDraft       = "draft"
	CallSentNotes   = "sent-notes"
	CallReviews     = "reviews"
	CallSaveReview  = "save-review"
	CallLog         = "log"
	CallCancel      = "cancel"
	CallRepos       = "repos"
	CallRepo        = "repo"
	CallRemovable   = "removable-repo"
	CallFiles       = "files"
	CallSetFile     = "set-file"
	CallRemoveFile  = "remove-file"
	CallSandbox     = "sandbox"
	CallDoctor      = "doctor"
	CallCheckConfig = "check-config"
)

type SaveNote struct {
	Task string `json:"task"`
	Note Note   `json:"note"`
}

type LogRequest struct {
	Task string `json:"task"`
	Name string `json:"name"`
	Seen string `json:"seen,omitempty"`
}

type LogText struct {
	Text  string `json:"text"`
	Stamp string `json:"stamp"`
}

type RepoQuery struct {
	Local bool `json:"local"`
	Fresh bool `json:"fresh"`
}

type RepoAnswer struct {
	List    []RepoEntry `json:"list"`
	Visible int         `json:"visible"`
	Listed  time.Time   `json:"listed"`
	Problem string      `json:"problem,omitempty"`
}

type File struct {
	RepoID  string `json:"repo_id"`
	Name    string `json:"name"`
	Content []byte `json:"content,omitempty"`
}

type Check struct {
	Name    string `json:"name"`
	Detail  string `json:"detail,omitempty"`
	Problem string `json:"problem,omitempty"`
	Sandbox bool   `json:"sandbox,omitempty"`
}
