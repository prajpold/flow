package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Nazwy artefaktów w katalogu zadania.
const (
	StateFile       = "state.json"
	ConfigFile      = "config.json"
	TaskFile        = "task.txt"
	PlanFile        = "plan.md"
	ReviewFile      = "review.md"
	HumanReviewFile = "human-review.md"
	TestsLog        = "tests.log"
	AgentLog        = "agent.log"
	AgentJSONL      = "agent.jsonl"
)

// artifacts: state.json jest pierwszy celowo. Jeśli archiwizacja zostanie
// przerwana, zadanie jest już w IDLE, a resztę plików zbierze następna.
var artifacts = []string{
	StateFile, ConfigFile, TaskFile, PlanFile, ReviewFile,
	HumanReviewFile, TestsLog, AgentLog, AgentJSONL,
}

// Store to katalog ~/.local/state/flow/<repo-id>.
type Store struct{ Root string }

func (s Store) Task(slug string) Task {
	return Task{Dir: filepath.Join(s.Root, "tasks", slug)}
}

// Slugs zwraca nazwy katalogów wszystkich zadań, także zakończonych.
func (s Store) Slugs() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Root, "tasks"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// States wczytuje stany wszystkich zadań repozytorium.
func (s Store) States() ([]State, error) {
	slugs, err := s.Slugs()
	if err != nil {
		return nil, err
	}
	var out []State
	for _, slug := range slugs {
		st, err := s.Task(slug).Load()
		if err != nil {
			return nil, err
		}
		if st.Phase != Idle {
			out = append(out, st)
		}
	}
	return out, nil
}

// Task to katalog jednego zadania.
type Task struct{ Dir string }

func (t Task) Path(name string) string { return filepath.Join(t.Dir, name) }

// Load zwraca stan IDLE, gdy zadania nie ma.
func (t Task) Load() (State, error) {
	data, err := os.ReadFile(t.Path(StateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return State{SchemaVersion: SchemaVersion, Phase: Idle}, nil
	}
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, fmt.Errorf("uszkodzony plik %s: %w", t.Path(StateFile), err)
	}
	if st.SchemaVersion != SchemaVersion {
		return State{}, fmt.Errorf("plik %s ma wersję %d, a ten flow obsługuje %d",
			t.Path(StateFile), st.SchemaVersion, SchemaVersion)
	}
	if (st.Phase == Blocked) != (st.Blocked != nil) {
		return State{}, fmt.Errorf("uszkodzony plik %s: faza %s nie pasuje do pola blocked", t.Path(StateFile), st.Phase)
	}
	return st, nil
}

func (t Task) Save(st State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return t.Write(StateFile, append(data, '\n'))
}

// Write zapisuje plik atomowo: po awarii zostaje stara albo nowa treść.
func (t Task) Write(name string, data []byte) (err error) {
	if err := os.MkdirAll(t.Dir, 0o700); err != nil {
		return err
	}
	// CreateTemp tworzy plik z prawami 0600.
	f, err := os.CreateTemp(t.Dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), t.Path(name)); err != nil {
		return err
	}
	return syncDir(t.Dir)
}

// Read zwraca pusty tekst, gdy pliku nie ma.
func (t Task) Read(name string) (string, error) {
	data, err := os.ReadFile(t.Path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

// OpenLog otwiera log do dopisywania.
func (t Task) OpenLog(name string) (*os.File, error) {
	if err := os.MkdirAll(t.Dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(t.Path(name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// Tail zwraca najwyżej tyle ostatnich linii pliku i nie więcej niż maxBytes.
func (t Task) Tail(name string, lines int, maxBytes int64) (string, error) {
	f, err := os.Open(t.Path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.NewSectionReader(f, max(0, info.Size()-maxBytes), maxBytes))
	if err != nil {
		return "", err
	}
	seen := 0
	for i := len(data) - 2; i >= 0; i-- {
		if data[i] == '\n' {
			if seen++; seen == lines {
				return string(data[i+1:]), nil
			}
		}
	}
	return string(data), nil
}

// Archive przenosi podane artefakty do archive/<timestamp>/. Bez nazw
// przenosi wszystkie. Brakujące pliki pomija.
func (t Task) Archive(now time.Time, names ...string) error {
	if len(names) == 0 {
		names = artifacts
	}
	dir := ""
	for _, name := range names {
		if _, err := os.Lstat(t.Path(name)); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if dir == "" {
			var err error
			if dir, err = t.newArchiveDir(now); err != nil {
				return err
			}
		}
		if err := os.Rename(t.Path(name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if dir == "" {
		return nil
	}
	return errors.Join(syncDir(dir), syncDir(t.Dir))
}

func (t Task) newArchiveDir(now time.Time) (string, error) {
	root := t.Path("archive")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	stamp := now.UTC().Format("20060102T150405Z")
	for i := 1; ; i++ {
		dir := filepath.Join(root, stamp)
		if i > 1 {
			dir = fmt.Sprintf("%s-%d", dir, i)
		}
		err := os.Mkdir(dir, 0o700)
		if !errors.Is(err, fs.ErrExist) {
			return dir, err
		}
	}
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
