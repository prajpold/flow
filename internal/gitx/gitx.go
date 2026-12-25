// Package gitx obsługuje prawdziwe repozytorium na hoście. Workspace może
// zmieniać agent, więc każdy plik w nim to dane, a Git nie może uruchomić przez
// nie żadnego programu ani wypisać czegoś innego, niż jest w kodzie.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/state"
)

// ErrNotRepo: katalog nie leży w katalogu roboczym Gita.
var ErrNotRepo = errors.New("to nie jest katalog roboczy repozytorium Gita")

// Repo wskazuje jeden worktree. Ścieżki są bezwzględne i bez dowiązań.
type Repo struct {
	Root   string // katalog roboczy
	GitDir string
	Common string // wspólny dla wszystkich worktree
}

// Find znajduje repozytorium, do którego należy katalog.
func Find(ctx context.Context, dir string) (Repo, error) {
	cmd := Command(ctx, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	cmd.Dir = dir
	out, err := output(ctx, cmd)
	if exitCode(err) > 0 {
		return Repo{}, fmt.Errorf("%w: %s", ErrNotRepo, dir)
	}
	if err != nil {
		return Repo{}, err
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 {
		return Repo{}, fmt.Errorf("nieoczekiwana odpowiedź git rev-parse w %s", dir)
	}
	for i := range lines {
		if lines[i], err = filepath.EvalSymlinks(lines[i]); err != nil {
			return Repo{}, err
		}
	}
	return Repo{Root: lines[0], GitDir: lines[1], Common: lines[2]}, nil
}

// ID to repo-id: nazwa repozytorium i skrót ścieżki wspólnego katalogu Gita.
func (r Repo) ID() string {
	name := filepath.Base(r.Common)
	if name == ".git" {
		name = filepath.Base(filepath.Dir(r.Common))
	}
	return state.RepoID(strings.TrimSuffix(name, ".git"), r.Common)
}

// Linked mówi, czy to dodatkowy worktree, w którym .git jest plikiem.
func (r Repo) Linked() bool { return r.GitDir != filepath.Join(r.Root, ".git") }

// Command to git bez repozytorium. Hooki i fsmonitor są wyłączone, bo
// uruchomiłyby cudzy program.
func Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{
		"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null",
	}, args...)...)
	// GIT_DIR i podobne wskazałyby inne repozytorium niż bieżący katalog.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") || strings.HasPrefix(kv, "GIT_PAGER=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd
}

// Command to git w tym repozytorium.
func (r Repo) Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := Command(ctx, append([]string{
		// Agent może przywrócić plikowi stary czas i rozmiar, ale nie ctime.
		"-c", "core.trustctime=true", "-c", "core.checkStat=default", "-c", "core.untrackedCache=false",
		"-c", "core.safecrlf=false", "-c", "core.quotePath=false",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"--git-dir=" + r.GitDir, "--work-tree=" + r.Root,
	}, args...)...)
	cmd.Dir = r.Root
	return cmd
}

func (r Repo) run(ctx context.Context, args ...string) (string, error) {
	return output(ctx, r.Command(ctx, args...))
}

// line zwraca wynik bez końca linii.
func (r Repo) line(ctx context.Context, args ...string) (string, error) {
	out, err := r.run(ctx, args...)
	return strings.TrimSuffix(out, "\n"), err
}

func output(ctx context.Context, cmd *exec.Cmd) (string, error) {
	var out bytes.Buffer
	err := pipe(ctx, cmd, &out)
	return out.String(), err
}

// pipe uruchamia Gita i dołącza do błędu to, co napisał na stderr.
func pipe(ctx context.Context, cmd *exec.Cmd, out io.Writer) error {
	var errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &errOut
	// Przerwany git ma zdążyć usunąć swoje pliki .lock.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if text := strings.TrimSpace(errOut.String()); text != "" {
		return fmt.Errorf("git: %w: %s", err, text)
	}
	return fmt.Errorf("git: %w", err)
}

// exitCode zwraca -1, gdy błąd nie jest kodem wyjścia Gita.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func (r Repo) Branch(ctx context.Context) (string, error) {
	out, err := r.line(ctx, "symbolic-ref", "--quiet", "HEAD")
	if exitCode(err) == 1 {
		return "", nil
	}
	return strings.TrimPrefix(out, "refs/heads/"), err
}

func (r Repo) commit(ctx context.Context, rev string) (string, error) {
	return r.line(ctx, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
}

func (r Repo) Head(ctx context.Context) (string, error) { return r.commit(ctx, "HEAD") }

func (r Repo) Resolve(ctx context.Context, branch string) (string, error) {
	c, err := r.commit(ctx, "refs/heads/"+branch)
	if exitCode(err) > 0 {
		return "", fmt.Errorf("nie ma lokalnego brancha %s", branch)
	}
	return c, err
}

func (r Repo) refExists(ctx context.Context, ref string) (bool, error) {
	_, err := r.run(ctx, "show-ref", "--verify", "--quiet", ref)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

// DefaultBranch bierze branch, na który wskazuje origin/HEAD, a bez niego main
// albo master. Branch musi istnieć lokalnie.
func (r Repo) DefaultBranch(ctx context.Context) (string, error) {
	const prefix = "refs/remotes/origin/"
	candidates := []string{"main", "master"}
	head, err := r.line(ctx, "symbolic-ref", "--quiet", prefix+"HEAD")
	if err == nil && strings.HasPrefix(head, prefix) {
		// Origin wskazuje jednoznacznie, więc nie zgadujemy innego.
		candidates = []string{strings.TrimPrefix(head, prefix)}
	} else if err != nil && exitCode(err) != 1 {
		return "", err
	}
	for _, b := range candidates {
		if ok, err := r.refExists(ctx, "refs/heads/"+b); err != nil || ok {
			return b, err
		}
	}
	return "", nil
}

func (r Repo) Clean(ctx context.Context) (bool, error) {
	out, err := r.run(ctx, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=all")
	return out == "", err
}

const gitlink = "160000"

func (r Repo) HasSubmodules(ctx context.Context) (bool, error) {
	out, err := r.run(ctx, "ls-files", "--stage")
	return hasGitlink(out), err
}

func hasGitlink(stage string) bool {
	return strings.HasPrefix(stage, gitlink+" ") || strings.Contains(stage, "\n"+gitlink+" ")
}

func (r Repo) IsAncestor(ctx context.Context, ancestor, commit string) (bool, error) {
	_, err := r.run(ctx, "merge-base", "--is-ancestor", ancestor, commit)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

func (r Repo) MergeBase(ctx context.Context, a, b string) (string, error) {
	out, err := r.line(ctx, "merge-base", a, b)
	if exitCode(err) == 1 {
		return "", errors.New("branch zadania i główny branch nie mają wspólnej historii")
	}
	return out, err
}

// WorkTree liczy drzewo na kopii indeksu, więc prawdziwy się nie zmienia.
// Kopia, a nie pusty indeks, bo Git nie musi wtedy czytać wszystkich plików.
func (r Repo) WorkTree(ctx context.Context) (string, error) {
	dir, err := os.MkdirTemp("", "flow-index-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	index := filepath.Join(dir, "index")
	if err := copyIndex(filepath.Join(r.GitDir, "index"), index); err != nil {
		return "", err
	}
	run := func(args ...string) (string, error) {
		cmd := r.Command(ctx, args...)
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
		return output(ctx, cmd)
	}
	if _, err := run("add", "--all", "--", "."); err != nil {
		return "", err
	}
	// Z zagnieżdżonego repozytorium Git zapisałby tylko numer commita, więc
	// zmiany plików w nim byłyby niewidoczne.
	stage, err := run("ls-files", "--stage")
	if err != nil {
		return "", err
	}
	if hasGitlink(stage) {
		return "", errors.New("w katalogu projektu jest zagnieżdżone repozytorium Gita, usuń je albo dodaj do .gitignore")
	}
	tree, err := run("write-tree")
	return strings.TrimSpace(tree), err
}

// copyIndex zachowuje czas pliku, bo po nim Git poznaje wpisy, których nie
// może uznać za niezmienione bez czytania treści.
func copyIndex(from, to string) error {
	data, err := os.ReadFile(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	info, err := os.Stat(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		return err
	}
	return os.Chtimes(to, info.ModTime(), info.ModTime())
}

func (r Repo) CommitTree(ctx context.Context, commit string) (string, error) {
	return r.line(ctx, "rev-parse", "--verify", "--end-of-options", commit+"^{tree}")
}

func (r Repo) CountCommits(ctx context.Context, from, to string) (int, error) {
	out, err := r.line(ctx, "rev-list", "--count", from+".."+to, "--")
	if err != nil {
		return 0, err
	}
	var n int
	_, err = fmt.Sscan(out, &n)
	return n, err
}

func (r Repo) BehindOrigin(ctx context.Context, branch string) (bool, error) {
	remote := "refs/remotes/origin/" + branch
	if ok, err := r.refExists(ctx, remote); err != nil || !ok {
		return false, err
	}
	n, err := r.CountCommits(ctx, "refs/heads/"+branch, remote)
	return n > 0, err
}

// Identity zwraca autora z konfiguracji Gita na hoście.
func (r Repo) Identity(ctx context.Context) (name, email string, err error) {
	if name, err = r.config(ctx, "user.name"); err != nil {
		return "", "", err
	}
	if email, err = r.config(ctx, "user.email"); err != nil {
		return "", "", err
	}
	if name == "" || email == "" {
		return "", "", errors.New("Git nie zna autora commitów, ustaw: git config --global user.name i user.email")
	}
	return name, email, nil
}

func (r Repo) config(ctx context.Context, args ...string) (string, error) {
	out, err := r.line(ctx, append([]string{"config", "--get"}, args...)...)
	if exitCode(err) == 1 {
		return "", nil
	}
	return out, err
}

// HooksInWorkspace zwraca ustawione przez człowieka core.hooksPath, jeśli
// wskazuje do workspace. Jego własny git uruchomiłby wtedy pliki agenta.
func (r Repo) HooksInWorkspace(ctx context.Context) (string, error) {
	// Bez Command, bo on sam nadpisuje core.hooksPath.
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+r.GitDir, "--work-tree="+r.Root,
		"config", "--type=path", "--get", "core.hooksPath")
	cmd.Dir, cmd.Env = r.Root, Command(ctx).Env
	out, err := output(ctx, cmd)
	if exitCode(err) == 1 {
		return "", nil
	}
	path := strings.TrimSuffix(out, "\n")
	if err != nil || path == "" {
		return "", err
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(r.Root, abs)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	rel, err := filepath.Rel(r.Root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") || abs == r.GitDir || strings.HasPrefix(abs, r.GitDir+"/") {
		return "", nil
	}
	return path, nil
}

// maxExcludes mieści się w limicie długości argumentu na Linuksie.
const maxExcludes = 64 << 10

// Excludes zwraca prywatne wzorce ignorowania człowieka. Bez nich agent
// zacommitowałby na przykład .DS_Store, którego host nie widzi jako zmiany.
func (r Repo) Excludes(ctx context.Context) (string, error) {
	global, err := r.config(ctx, "--type=path", "core.excludesFile")
	if err != nil {
		return "", err
	}
	if global == "" {
		dir := os.Getenv("XDG_CONFIG_HOME")
		if dir == "" {
			dir = filepath.Join(os.Getenv("HOME"), ".config")
		}
		global = filepath.Join(dir, "git", "ignore")
	}
	var out strings.Builder
	for _, path := range []string{global, filepath.Join(r.Common, "info", "exclude")} {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		out.Write(data)
		out.WriteByte('\n')
	}
	if out.Len() > maxExcludes {
		return "", errors.New("prywatne pliki ignorowania Gita są za duże")
	}
	return out.String(), nil
}
