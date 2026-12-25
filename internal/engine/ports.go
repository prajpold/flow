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

// Ten plik opisuje wszystko, czego silnik potrzebuje od świata: kontener,
// Gita, Claude'a, zatwierdzenia i logowanie. Testy podstawiają tu atrapy.

var (
	// ErrContainer opakowuje błąd, gdy kontener nie wstał albo zniknął.
	ErrContainer = errors.New("błąd kontenera")
	// ErrUntrusted: pliki z §4.1 pkt 3 różnią się od zatwierdzonych.
	ErrUntrusted = errors.New("konfiguracja projektu lub kontenera nie jest zatwierdzona, uruchom: flow trust")
	// ErrNoOutput: Claude skończył poprawnie, ale nie zwrócił wyniku zgodnego
	// ze schematem.
	ErrNoOutput = errors.New("Claude nie zwrócił wyniku w wymaganym formacie")
	// ErrMergeConflict: merge się nie udał i niczego nie zmienił.
	ErrMergeConflict = errors.New("konflikt przy merge")
)

// Container uruchamia rzeczy w Dev Containerze.
//
// Metody z runID startują grupę procesów, którą potem da się znaleźć po tym
// identyfikatorze. Po anulowaniu ctx wracają od razu, nie czekając na proces w
// kontenerze: jego zatrzymaniem zajmuje się silnik przez Signal i Stop.
type Container interface {
	// Up podnosi kontener, jeśli nie działa, sprawdza wymagania z §6.1
	// i zwraca jego identyfikator.
	Up(ctx context.Context) (containerID string, err error)
	// Dirs zwraca katalogi repozytoriów w kontenerze, w kolejności z zadania.
	Dirs() ([]string, error)
	// RunTests uruchamia w katalogu dir komendę testów i zwraca jej kod
	// wyjścia. Błąd oznacza, że kodu nie udało się poznać.
	RunTests(ctx context.Context, runID, dir, cmd string, out io.Writer) (exitCode int, err error)
	// Alive mówi, czy grupa procesów istnieje. Gdy kontener nie działa,
	// zwraca false bez błędu.
	Alive(ctx context.Context, runID string) (bool, error)
	Signal(ctx context.Context, runID string, sig syscall.Signal) error
	// Stop zatrzymuje kontener. Zatrzymany kontener nie jest błędem.
	Stop(ctx context.Context) error
	// Remove usuwa kontener i dane flow o nim. Brak kontenera nie jest błędem.
	Remove(ctx context.Context) error
}

// Host buduje narzędzia zadania według listy repozytoriów w jego stanie.
// Niczego przy tym nie uruchamia ani nie sprawdza.
type Host interface {
	Tools(st state.State, output io.Writer) *Tools
}

type Tools struct {
	Container Container
	Claude    Claude
	Repos     []RepoTools // w kolejności z zadania
}

// RepoTools obsługuje jedno repozytorium zadania.
type RepoTools struct {
	Git   Repo
	Agent AgentRepo
	Trust Trust
}

// AgentRepo to osobne repozytorium agenta w kontenerze (§6.2).
type AgentRepo interface {
	// Prepare doprowadza repozytorium agenta do stanu, w którym istnieje
	// tylko branch wskazujący na head z hosta. Wszystko inne, także
	// pozostałości po innym zadaniu, znika. Plików workspace nie zmienia.
	// Implementacja może dosłać tylko brakujące commity.
	Prepare(ctx context.Context, branch, head string) error
	// CommitLeftovers commituje w kontenerze niezacommitowane zmiany.
	// Gdy ich nie ma, nic nie robi.
	CommitLeftovers(ctx context.Context, message string) error
	// Import przenosi commity po since na branch hosta i zwraca jego nowy
	// commit, albo since, gdy nowych nie ma. Przy błędzie branch hosta się
	// nie zmienia. Błąd inny niż ErrContainer oznacza odrzucone commity.
	Import(ctx context.Context, branch, since string) (head string, err error)
	// Remove kasuje repozytorium agenta po usunięciu kontenera.
	Remove() error
}

// Repo to prawdziwe repozytorium na hoście.
type Repo interface {
	// Branch zwraca pusty tekst przy odłączonym HEAD.
	Branch(ctx context.Context) (string, error)
	Head(ctx context.Context) (string, error)
	// DefaultBranch szuka głównego brancha według §4.3 i zwraca pusty
	// tekst, gdy go nie znajdzie.
	DefaultBranch(ctx context.Context) (string, error)
	// Resolve zwraca commit lokalnego brancha.
	Resolve(ctx context.Context, branch string) (string, error)
	Clean(ctx context.Context) (bool, error)
	HasSubmodules(ctx context.Context) (bool, error)
	// IsAncestor zwraca true także dla dwóch takich samych commitów.
	IsAncestor(ctx context.Context, ancestor, commit string) (bool, error)
	MergeBase(ctx context.Context, a, b string) (string, error)
	// WorkTree liczy odcisk kodu w workspace razem z plikami nieśledzonymi.
	WorkTree(ctx context.Context) (string, error)
	CommitTree(ctx context.Context, commit string) (string, error)
	// Diff porównuje dwa drzewa lub commity. prefix to nazwa repozytorium
	// dopisana na początku ścieżek w Text, albo pusty tekst.
	Diff(ctx context.Context, from, to, prefix string) (Diff, error)
	CountCommits(ctx context.Context, from, to string) (int, error)
	// BehindOrigin mówi, czy lokalny branch jest za origin według
	// ostatniego fetch.
	BehindOrigin(ctx context.Context, branch string) (bool, error)
	// CheckMerge sprawdza to samo co Merge, ale niczego nie zmienia.
	CheckMerge(ctx context.Context, base, baseHead, commit string) error
	// Merge tworzy merge commit w base, ale tylko jeśli base nadal wskazuje
	// na baseHead. Zwraca ErrMergeConflict, gdy zmian nie da się połączyć.
	Merge(ctx context.Context, base, baseHead, commit, message string) (mergeCommit string, err error)
	// RemoveWorktree usuwa ten worktree. Odmawia, gdy ma niezacommitowane
	// zmiany. Brak katalogu nie jest błędem.
	RemoveWorktree(ctx context.Context) error
}

type Diff struct {
	Text  string
	Stat  string
	Files []string
}

// Trust pilnuje zatwierdzonych plików z §4.1 pkt 3 w jednym worktree.
type Trust interface {
	// Current zwraca odcisk plików z worktree, jeśli człowiek je zatwierdził,
	// a inaczej ErrUntrusted.
	Current(ctx context.Context) (hash string, err error)
	// Check zwraca ErrUntrusted, gdy pliki mają inny odcisk niż hash, także
	// wtedy, gdy tamten też jest zatwierdzony.
	Check(ctx context.Context, hash string) error
	// RepoConfig zwraca zatwierdzoną kopię .flow/config.json, a nie plik
	// z workspace. Gdy projekt go nie ma, zwraca pustą treść.
	RepoConfig(ctx context.Context, hash string) ([]byte, error)
}

// Auth to część auth.Provider, której potrzebuje silnik.
type Auth interface {
	Preflight(ctx context.Context, workspace string) error
}

// Claude wykonuje jedną fazę w świeżym kontekście. Zasady dla ctx i RunID są
// takie same jak w Container.
type Claude interface {
	Plan(ctx context.Context, req PlanRequest) (planMarkdown string, err error)
	Implement(ctx context.Context, req ImplementRequest) error
	Review(ctx context.Context, req ReviewRequest) (Review, error)
	Fix(ctx context.Context, req FixRequest) error
}

// Call to wspólna część wywołań Claude'a.
type Call struct {
	RunID string
	// Partial oznacza wznowienie: kod może zawierać część pracy.
	Partial bool
	Log     io.Writer // agent.log
	Raw     io.Writer // agent.jsonl
	// Repos są podane tylko wtedy, gdy zadanie ma kilka repozytoriów.
	// Pierwsze to katalog startowy.
	Repos []CallRepo
}

type CallRepo struct{ Name, Dir string }

type PlanRequest struct {
	Call
	Task string
}

type ImplementRequest struct {
	Call
	Plan string
}

type ReviewRequest struct {
	Call
	Plan  string
	Files []string
	// TestFiles to zmienione pliki testów. Reviewer sprawdza, czy testy nie
	// zostały osłabione.
	TestFiles []string
	// Diff jest pusty, gdy był za duży. Zostaje wtedy DiffStat.
	Diff      string
	DiffStat  string
	Tests     []TestResult
	TestsTail string
}

// TestResult to wynik testów jednego repozytorium.
type TestResult struct {
	Name string // pusta, gdy repozytorium jest jedno
	state.RepoResult
}

// String opisuje wynik tak samo dla człowieka i dla Claude'a.
func (r TestResult) String() string {
	text := "przeszły"
	switch {
	case r.TestsTimedOut:
		text = "przekroczony limit czasu"
	case r.TestsExitCode != 0:
		text = fmt.Sprintf("nieudane (kod %d)", r.TestsExitCode)
	}
	if r.Name != "" {
		text = text + " w " + r.Name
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

// ClaudeFailure to rozpoznany błąd Claude'a. Reason to UsageLimit, AuthError
// albo ClaudeError.
type ClaudeFailure struct {
	Reason     state.Reason
	Message    string
	RetryAfter time.Time
}

func (e *ClaudeFailure) Error() string { return e.Message }
