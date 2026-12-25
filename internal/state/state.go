// Package state trzyma stan zadań na hoście: state.json, artefakty, archiwum
// i blokady. Nic z tego katalogu nie jest
// montowane do kontenera.
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SchemaVersion to jedyna wersja state.json, którą rozumie ten kod.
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

// Working mówi, czy w tej fazie pracuje proces flow. Gdy blokada jest wolna,
// a faza jest robocza, poprzedni proces padł.
func (p Phase) Working() bool {
	return p == Plan || p == Implement || p == AutoReview
}

// Step to krok pętli w AUTO_REVIEW. Pusty krok zapisuje się jako null.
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
	// InternalError obejmuje błędy hosta, które nie pasują do żadnego
	// innego powodu, na przykład nieudane wywołanie Gita albo pełny dysk.
	InternalError Reason = "internal_error"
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
	Blocked       *Block  `json:"blocked"`

	// Repos: pierwsze jest główne. Daje konfigurację kontenera i max_loops.
	Repos []Repo `json:"repos"`

	// Iteration to wynik testów bieżącej iteracji. Dzięki niemu resume może
	// zacząć od review bez powtarzania testów.
	Iteration *Iteration `json:"iteration"`
	// HumanNotes oznacza rundę zleconą przez flow rework: agent dostaje
	// human-review.md przy każdej poprawce aż do PASS.
	HumanNotes bool `json:"human_notes"`

	Run          Run          `json:"run"`
	Devcontainer Devcontainer `json:"devcontainer"`
	UpdatedAt    time.Time    `json:"updated_at"`
}

// Repo to jedno repozytorium zadania. Wszystkie pracują na branchu o tej samej
// nazwie.
type Repo struct {
	ID string `json:"repo_id"`
	// Name to nazwa katalogu w kontenerze i przedrostek ścieżek w review.
	// W jednym zadaniu się nie powtarza.
	Name      string `json:"name"`
	Main      bool   `json:"main"`
	Worktree  string `json:"worktree"`
	GitDir    string `json:"git_dir"`    // katalog Gita tego worktree
	CommonDir string `json:"common_dir"` // wspólny dla wszystkich worktree
	// Created: worktree założył flow, więc flow clean może go usunąć.
	Created bool `json:"created"`

	BaseBranch     string `json:"base_branch"`
	BaseCommit     string `json:"base_commit"`
	ImportedCommit string `json:"imported_commit"`
	// ImportPending jest prawdą od startu agenta do przeniesienia jego
	// commitów na hosta. Przeżywa awarię, więc commity się nie gubią.
	ImportPending bool `json:"import_pending"`
	// TrustHash to odcisk konfiguracji zatwierdzonej dla tego zadania.
	TrustHash      string `json:"trust_hash"`
	VerifiedTree   string `json:"verified_tree"`
	ApprovedCommit string `json:"approved_commit"`
	MergeCommit    string `json:"merge_commit"`
}

// ToMerge mówi, czy zaakceptowane zmiany czekają na merge.
func (r Repo) ToMerge() bool {
	return r.ApprovedCommit != "" && r.ApprovedCommit != r.BaseCommit && r.MergeCommit == ""
}

// Workspace zostawia tylko to, co opisuje katalog roboczy, a nie pracę w nim.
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

// Iteration ma wynik dla każdego repozytorium, w tej samej kolejności co Repos.
type Iteration struct {
	Repos []RepoResult `json:"repos"`
}

type RepoResult struct {
	Tree          string `json:"tree"`
	TestsExitCode int    `json:"tests_exit_code"`
	TestsTimedOut bool   `json:"tests_timed_out"`
}

func (r RepoResult) TestsPassed() bool { return r.TestsExitCode == 0 && !r.TestsTimedOut }

// TestsPassed mówi, czy przeszły testy wszystkich repozytoriów.
func (i Iteration) TestsPassed() bool {
	return !slices.ContainsFunc(i.Repos, func(r RepoResult) bool { return !r.TestsPassed() })
}

type Run struct {
	Active bool `json:"active"`
	// Queued: praca czeka na wolne miejsce, bo inne zadania zajęły wszystkie.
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

// Clone kopiuje stan razem z listą repozytoriów.
func (s State) Clone() State {
	s.Repos = slices.Clone(s.Repos)
	return s
}

// Main zwraca główne repozytorium.
func (s State) Main() Repo {
	if len(s.Repos) == 0 {
		return Repo{}
	}
	return s.Repos[0]
}

// ImportPending mówi, czy w którymś repozytorium zostały commity agenta.
func (s State) ImportPending() bool {
	return slices.ContainsFunc(s.Repos, func(r Repo) bool { return r.ImportPending })
}

// Merged: zadanie jest przyjęte i nic już nie czeka na merge.
func (s State) Merged() bool {
	return s.Phase == Done && !slices.ContainsFunc(s.Repos, Repo.ToMerge)
}

// Uses mówi, czy zadanie pracuje w tym katalogu.
func (s State) Uses(worktree string) bool {
	return slices.ContainsFunc(s.Repos, func(r Repo) bool { return r.Worktree == worktree })
}

func (s State) check() error {
	if (s.Phase == Blocked) != (s.Blocked != nil) {
		return fmt.Errorf("faza %s nie pasuje do pola blocked", s.Phase)
	}
	if len(s.Repos) == 0 && s.Phase != Idle {
		return errors.New("brak listy repozytoriów")
	}
	for i, r := range s.Repos {
		if r.Main != (i == 0) {
			return errors.New("główne musi być dokładnie pierwsze repozytorium")
		}
	}
	if s.Iteration != nil && len(s.Iteration.Repos) != len(s.Repos) {
		return errors.New("wyniki testów nie pasują do listy repozytoriów")
	}
	return nil
}

// Label zwraca krótki opis stanu, na przykład [AUTO_REVIEW 2/2].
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
)

// Allowed zwraca komendy dozwolone w tym stanie, gdy nic nie działa. To jedyne
// miejsce z regułami przejść: korzystają z niego silnik, CLI i TUI.
func (s State) Allowed() []Action {
	switch s.Phase {
	case Idle:
		return []Action{ActPlan, ActReset}
	case PlanReview:
		return []Action{ActApprove, ActEditPlan, ActPlan, ActReset}
	case HumanReview:
		return []Action{ActReview, ActRework, ActVerify, ActDone, ActReset}
	case Done:
		if s.Merged() {
			return []Action{ActPlan, ActReset}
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

// Slug tworzy nazwę katalogu zadania z brancha i głównego repozytorium. Skrót
// rozróżnia repozytoria oraz branche, które po zamianie znaków wyglądałyby tak
// samo.
func Slug(repoID, branch string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_':
			return r
		}
		return '-'
	}, branch)
	// Limit nazwy pliku to zwykle 255 bajtów.
	if len(clean) > 200 {
		clean = clean[:200]
	}
	return clean + "-" + shortHash(repoID+"\x00"+branch, 6)
}

// RepoID identyfikuje repozytorium po ścieżce wspólnego katalogu Gita.
func RepoID(name, commonGitDir string) string { return name + "-" + shortHash(commonGitDir, 12) }

// WorkspaceID identyfikuje worktree po jego ścieżce.
func WorkspaceID(path string) string { return shortHash(path, 12) }

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}
