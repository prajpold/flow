// Package devcontainer uruchamia pracę agenta w Dev Containerze i przenosi
// commity między jego repozytorium a hostem. Wszystko, co wraca z kontenera,
// to niezaufane dane.
package devcontainer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/trust"
)

// minClaude: starsze wersje nie mają opcji, z których korzysta flow.
var minClaude = [3]int{2, 1, 259}

// linkedGit to katalog na repozytoria agenta tam, gdzie .git w workspace jest
// plikiem.
const linkedGit = "/flow-git"

// Etykiety, po których flow poznaje własny kontener i jego konfigurację.
const (
	taskLabel   = "flow.task"
	configLabel = "flow.config"
)

// checkFile z losową treścią dowodzi, że w kontenerze widać repozytorium
// agenta, a nie prawdziwe .git.
const checkFile = "flow-check"

// Repo to worktree jednego repozytorium zadania.
type Repo struct {
	Git gitx.Repo
	// Name to nazwa katalogu w kontenerze, obok głównego repozytorium.
	Name string
	// StateDir to katalog danych repozytorium w stanie flow.
	StateDir string
}

func (r Repo) id() string       { return state.WorkspaceID(r.Git.Root) }
func (r Repo) agentGit() string { return filepath.Join(r.StateDir, "agent-git", r.id()) }
func (r Repo) gitFile() string  { return r.agentGit() + ".gitfile" }

// boxGit to katalog repozytorium agenta w kontenerze, gdy .git jest plikiem.
func (r Repo) boxGit() string { return linkedGit + "/" + r.id() }

type Container struct {
	Task string // slug zadania
	// Repos: pierwsze jest główne i daje konfigurację kontenera.
	Repos []Repo
	// Trust i Hash wskazują zatwierdzoną konfigurację głównego repozytorium.
	Trust trust.Store
	Hash  string
	// Private to katalogi flow, których kontener nie może zobaczyć.
	Private     []string
	Home        string
	AllowUnsafe bool
	Log         io.Writer // postęp devcontainer up; nil oznacza ciszę

	// verified to kontener sprawdzony w tym procesie razem z konfiguracją.
	verified, verifiedConfig string
}

func (c *Container) main() Repo   { return c.Repos[0] }
func (c *Container) root() string { return c.main().Git.Root }

func (c *Container) runDir() state.Task {
	return state.Task{Dir: filepath.Join(c.main().StateDir, "devcontainer", c.main().id())}
}

const (
	overrideFile = "devcontainer.json"
	createdFile  = "created.json"
)

// created zapamiętuje, z jaką konfiguracją powstał kontener.
type created struct {
	ID     string `json:"id"`
	Config string `json:"config"`
}

// Up podnosi kontener z zatwierdzonej konfiguracji i sprawdza go (§6.1).
func (c *Container) Up(ctx context.Context) (string, error) {
	if os.Geteuid() == 0 {
		return "", errors.New("flow nie działa jako root, uruchom go na zwykłym koncie")
	}
	for _, tool := range []string{"docker", "devcontainer"} {
		if _, err := exec.LookPath(tool); err != nil {
			hint := ""
			if tool == "devcontainer" {
				hint = ", zainstaluj go: npm install -g @devcontainers/cli"
			}
			return "", fmt.Errorf("nie ma programu %s w PATH%s", tool, hint)
		}
	}
	cfg, hash, err := c.override()
	if err != nil {
		return "", err
	}
	if c.verified != "" && c.verifiedConfig == hash {
		if info, err := c.inspect(ctx, c.verified); err == nil && len(info) == 1 && info[0].State.Running {
			return c.verified, nil
		}
	}
	c.verified = ""
	if err := c.runDir().Write(overrideFile, cfg); err != nil {
		return "", err
	}
	nonces := make([]string, len(c.Repos))
	for i, r := range c.Repos {
		if nonces[i], err = r.agentDir(); err != nil {
			return "", fmt.Errorf("katalog repozytorium agenta: %w", err)
		}
	}
	recreate, err := c.outdated(ctx, hash)
	if err != nil {
		return "", err
	}
	res, err := c.start(ctx, recreate)
	if err != nil {
		return "", err
	}
	if err := c.safe(ctx, res); err != nil {
		if stopErr := c.docker(ctx, io.Discard, "stop", res.ContainerID); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
		return "", err
	}
	if err := c.verify(ctx, res, nonces); err != nil {
		return "", fmt.Errorf("%w\nJeśli kontener powstał poza flow, usuń go i uruchom flow up: docker rm -f %.12s", err, res.ContainerID)
	}
	data, err := json.Marshal(created{ID: res.ContainerID, Config: hash})
	if err != nil {
		return "", err
	}
	if err := c.runDir().Write(createdFile, data); err != nil {
		return "", err
	}
	c.verified, c.verifiedConfig = res.ContainerID, hash
	return res.ContainerID, nil
}

// outdated mówi, że istniejący kontener trzeba utworzyć od nowa, bo powstał
// z innej konfiguracji: devcontainer up podniósłby go bez zmian. Robi to tylko
// z kontenerem, który flow utworzył dla tego zadania. Commity agenta tego nie
// odczuwają, bo ich repozytorium leży na hoście.
func (c *Container) outdated(ctx context.Context, hash string) (bool, error) {
	ids, err := c.find(ctx, "--all")
	if err != nil || len(ids) == 0 {
		return false, err
	}
	boxes, err := c.inspect(ctx, ids...)
	if err != nil {
		return false, err
	}
	old, err := c.created()
	if err != nil {
		return false, err
	}
	recreate := false
	for _, box := range boxes {
		// Compose nie przyjmuje etykiet, więc zostaje zapisany numer.
		compose := box.Config.Labels["com.docker.compose.project"] != "" && old.ID == box.ID
		switch {
		case c.owns(box):
			recreate = recreate || box.Config.Labels[configLabel] != hash
		case compose && old.Config == hash:
		case compose:
			return false, fmt.Errorf("kontener powstał ze starszej konfiguracji; usuń go i uruchom flow up: docker rm -f %.12s", box.ID)
		default:
			return false, fmt.Errorf("dla katalogu %s istnieje kontener utworzony poza tym zadaniem flow, na przykład przez edytor; jeśli jest zbędny, usuń go i uruchom flow up: docker rm -f %.12s", c.root(), box.ID)
		}
	}
	return recreate, nil
}

// owns: kontener ma etykietę, którą flow nadał mu dla tego zadania.
func (c *Container) owns(box containerInfo) bool {
	return c.Task != "" && box.Config.Labels[taskLabel] == c.Task
}

func (c *Container) created() (old created, err error) {
	text, err := c.runDir().Read(createdFile)
	if err != nil || text == "" {
		return old, err
	}
	if err := json.Unmarshal([]byte(text), &old); err != nil {
		return old, fmt.Errorf("uszkodzony plik %s: %w", c.runDir().Path(createdFile), err)
	}
	return old, nil
}

// agentDir tworzy brakujący katalog z pustym repozytorium i zapisuje w nim
// losową wartość. Git nie działa tu na hoście, a os.Root nie pozwala wyjść
// z katalogu dowiązaniem podłożonym przez agenta.
func (r Repo) agentDir() (nonce string, err error) {
	dir := r.agentGit()
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", err
	}
	// Prawa 0755, bo użytkownik w kontenerze może mieć inny numer. Na hoście
	// chroni katalog nadrzędny z prawami 0700.
	err = os.Mkdir(dir, 0o755)
	fresh := err == nil
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if fresh {
		for _, d := range []string{"objects", "refs", "refs/heads"} {
			if err := root.Mkdir(d, 0o755); err != nil {
				return "", err
			}
		}
		if err := writeNew(root, "config", "[core]\n\trepositoryformatversion = 0\n\tbare = false\n"); err != nil {
			return "", err
		}
		// HEAD na końcu: bez niego to nie jest repozytorium i naprawi je
		// git init w kontenerze.
		if err := writeNew(root, "HEAD", "ref: refs/heads/flow\n"); err != nil {
			return "", err
		}
	}
	nonce = rand.Text()
	if err := root.RemoveAll(checkFile); err != nil {
		return "", err
	}
	if err := writeNew(root, checkFile, nonce+"\n"); err != nil {
		return "", err
	}
	if r.Git.Linked() {
		// Treść jest stała, a plik montowany tylko do odczytu.
		if _, err := os.Stat(r.gitFile()); errors.Is(err, fs.ErrNotExist) {
			err = os.WriteFile(r.gitFile(), []byte("gitdir: "+r.boxGit()+"\n"), 0o644)
			if err != nil {
				return "", err
			}
		}
	}
	return nonce, nil
}

func writeNew(root *os.Root, name, text string) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}

type upResult struct {
	Outcome         string `json:"outcome"`
	ContainerID     string `json:"containerId"`
	WorkspaceFolder string `json:"remoteWorkspaceFolder"`
	Message         string `json:"message"`
	Description     string `json:"description"`
}

func (c *Container) start(ctx context.Context, recreate bool) (upResult, error) {
	var out bytes.Buffer
	errOut := &tail{max: 2 << 10}
	log := io.Writer(errOut)
	if c.Log != nil {
		log = io.MultiWriter(errOut, c.Log)
	}
	args := c.args("up")
	if recreate {
		args = append(args, "--remove-existing-container")
	}
	runErr := c.command(ctx, "devcontainer", args...).run(nil, &out, log)
	if ctx.Err() != nil {
		return upResult{}, ctx.Err()
	}
	// Wynik jest w ostatniej linii stdout.
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var res upResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
		return res, fmt.Errorf("devcontainer up nie zwrócił wyniku (%w): %s", errors.Join(runErr, err), errOut)
	}
	if runErr != nil || res.Outcome != "success" || res.ContainerID == "" {
		return res, fmt.Errorf("devcontainer up: %s", strings.TrimSpace(res.Message+" "+res.Description))
	}
	return res, nil
}

func (c *Container) args(sub string) []string {
	return []string{sub, "--workspace-folder", c.root(), "--override-config", c.runDir().Path(overrideFile)}
}

const checkScript = `
[ "$(id -u)" != 0 ] || fail "użytkownik w kontenerze to root, ustaw remoteUser w devcontainer.json"
for t in git setsid kill; do command -v "$t" >/dev/null || fail "w kontenerze nie ma programu $t"; done
setsid -w true 2>/dev/null || fail "setsid w kontenerze nie zna opcji -w, zainstaluj util-linux"
command -v claude >/dev/null || fail "w kontenerze nie ma Claude Code, dodaj feature ghcr.io/anthropics/devcontainer-features/claude-code"
claude --version </dev/null || fail "claude --version w kontenerze nie działa"
`

const checkRepoScript = `
if [ "$linked" = 1 ]; then
	[ -f .git ] && [ "$(cat .git)" = "gitdir: $gd" ] || fail "w miejscu .git nie ma repozytorium agenta"
fi
[ "$(cat "$gd/` + checkFile + `" 2>/dev/null)" = "$1" ] || fail "w miejscu .git nie ma repozytorium agenta"
: >"$gd/` + checkFile + `" 2>/dev/null && rm -f "$gd/` + checkFile + `" || fail "repozytorium agenta nie jest zapisywalne w kontenerze"
if ! g status --porcelain >/dev/null 2>&1; then
	# git init uzupełnia brakujące pliki i niczego nie kasuje.
	GIT_DIR=$gd GIT_WORK_TREE=$PWD g init -q >/dev/null 2>&1 || true
	GIT_DIR=$gd g config --unset core.worktree || true
	err=$(g status --porcelain 2>&1 >/dev/null) || fail "git status w kontenerze nie działa: $err"
fi
`

// verify sprawdza programy w kontenerze i osobno każde repozytorium.
func (c *Container) verify(ctx context.Context, res upResult, nonces []string) error {
	if len(c.Repos) > 1 {
		// Pozostałe repozytoria są obok miejsca policzonego przed startem.
		dirs, err := c.Dirs()
		if err != nil {
			return err
		}
		if res.WorkspaceFolder != dirs[0] {
			return fmt.Errorf("projekt jest w kontenerze w %s, a nie w %s; ustaw workspaceFolder w devcontainer.json", res.WorkspaceFolder, dirs[0])
		}
	}
	var out bytes.Buffer
	if err := c.script(ctx, 0, nil, &out, checkScript); err != nil {
		return err
	}
	if err := checkClaude(out.String()); err != nil {
		return err
	}
	for i, nonce := range nonces {
		if err := c.script(ctx, i, nil, io.Discard, checkRepoScript, nonce); err != nil {
			if len(nonces) > 1 {
				return fmt.Errorf("%s: %w", c.Repos[i].Name, err)
			}
			return err
		}
	}
	return nil
}

func checkClaude(version string) error {
	first, _, _ := strings.Cut(strings.TrimSpace(version), " ")
	var v [3]int
	if _, err := fmt.Sscanf(first, "%d.%d.%d", &v[0], &v[1], &v[2]); err != nil {
		return fmt.Errorf("nieznana wersja Claude Code w kontenerze: %.80q", version)
	}
	for i := range v {
		if v[i] > minClaude[i] {
			return nil
		}
		if v[i] < minClaude[i] {
			return fmt.Errorf("Claude Code w kontenerze ma wersję %s, a potrzebna jest %d.%d.%d lub nowsza",
				first, minClaude[0], minClaude[1], minClaude[2])
		}
	}
	return nil
}

// runScript zapisuje PID grupy, zanim ruszy komenda. Plik .cancel zostawia
// Alive, gdy sprawdza komendę, która jeszcze nie zdążyła wystartować.
const runScript = `
f=/tmp/flow-$1; shift
exec setsid -w sh -c '
f=$1 script=$2; shift 2
echo $$ >"$f.pid"
[ ! -e "$f.cancel" ] || exit 130
sh -c "$script" flow "$@"
c=$?
echo $c >"$f.exit"
exit $c' flow "$f" "$@"
`

// Exec uruchamia skrypt sh w osobnej grupie procesów i zwraca jego kod
// wyjścia. Błąd oznacza, że kodu nie udało się poznać. Treść stderr trafia
// tylko do errOut, bo może zawierać sekret.
func (c *Container) Exec(ctx context.Context, runID, script string, args []string, in io.Reader, out, errOut io.Writer) (int, error) {
	if err := validRunID(runID); err != nil {
		return 0, err
	}
	runErr := c.sh(ctx, in, out, errOut, runScript, append([]string{runID, script}, args...)...)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	// Kod wyjścia devcontainer exec nie rozróżnia nieudanej komendy od
	// kontenera, który zniknął, więc prawdziwy kod jest w pliku.
	var text bytes.Buffer
	err := c.script(ctx, 0, nil, &text, `f=/tmp/flow-$1; cat "$f.exit" && rm -f "$f.exit" "$f.pid"`, runID)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if runErr == nil {
			runErr = err
		}
		return 0, fmt.Errorf("%w: nie wiadomo, jak skończyła się komenda: %v", engine.ErrContainer, runErr)
	}
	code, err := strconv.Atoi(strings.TrimSpace(text.String()))
	if err != nil {
		return 0, fmt.Errorf("%w: zły kod wyjścia komendy: %.40q", engine.ErrContainer, text.String())
	}
	return code, nil
}

func (c *Container) RunTests(ctx context.Context, runID, dir, cmd string, out io.Writer) (int, error) {
	errOut := &tail{max: 2 << 10}
	code, err := c.Exec(ctx, runID, `cd "$2" && exec sh -c "$1" </dev/null 2>&1`, []string{cmd, dir}, nil, out, errOut)
	if errors.Is(err, engine.ErrContainer) && errOut.String() != "" {
		err = fmt.Errorf("%w: %s", err, errOut)
	}
	return code, err
}

const groupScript = `
f=/tmp/flow-$1
# Najpierw zakaz startu, potem sprawdzenie, czy już wystartowało.
[ -e "$f.pid" ] || : >"$f.cancel"
p=$(cat "$f.pid" 2>/dev/null) || p=
case $p in ''|0|1|*[!0-9]*) echo flow:gone; exit 0;; esac
if [ "$2" != 0 ]; then kill -s "$2" -- "-$p" 2>/dev/null; echo flow:sent; exit 0; fi
if kill -s 0 -- "-$p" 2>/dev/null; then echo flow:alive; else echo flow:gone; fi
`

func (c *Container) Alive(ctx context.Context, runID string) (bool, error) {
	ids, err := c.running(ctx)
	if err != nil || len(ids) == 0 {
		return false, err
	}
	out, err := c.group(ctx, runID, "0")
	return out == "flow:alive", err
}

func (c *Container) Signal(ctx context.Context, runID string, sig syscall.Signal) error {
	name, ok := map[syscall.Signal]string{
		syscall.SIGINT: "INT", syscall.SIGTERM: "TERM", syscall.SIGKILL: "KILL",
	}[sig]
	if !ok {
		return fmt.Errorf("nieobsługiwany sygnał %v", sig)
	}
	_, err := c.group(ctx, runID, name)
	return err
}

func (c *Container) group(ctx context.Context, runID, sig string) (string, error) {
	if err := validRunID(runID); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := c.script(ctx, 0, nil, &out, groupScript, runID, sig); err != nil {
		return "", err
	}
	text := strings.TrimSpace(out.String())
	switch text {
	case "flow:alive", "flow:gone", "flow:sent":
		return text, nil
	}
	return "", fmt.Errorf("%w: nieoczekiwana odpowiedź %.80q", engine.ErrContainer, text)
}

// validRunID: identyfikator trafia do nazwy pliku w kontenerze.
func validRunID(id string) error {
	if id == "" || strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
		return fmt.Errorf("zły identyfikator uruchomienia %q", id)
	}
	return nil
}

// Stop zatrzymuje kontener tego worktree. Zatrzymany nie jest błędem.
func (c *Container) Stop(ctx context.Context) error {
	ids, err := c.running(ctx)
	if err != nil || len(ids) == 0 {
		return err
	}
	c.verified = ""
	return c.docker(ctx, io.Discard, append([]string{"stop"}, ids...)...)
}

// Remove usuwa kontener tego worktree razem z jego danymi w stanie flow.
// Kontener spoza zadania zostawia.
func (c *Container) Remove(ctx context.Context) error {
	ids, err := c.find(ctx, "--all")
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		boxes, err := c.inspect(ctx, ids...)
		if err != nil {
			return err
		}
		old, err := c.created()
		if err != nil {
			return err
		}
		for _, box := range boxes {
			if !c.owns(box) && box.ID != old.ID {
				continue
			}
			if err := c.docker(ctx, io.Discard, "rm", "--force", box.ID); err != nil {
				return err
			}
		}
	}
	c.verified = ""
	return os.RemoveAll(c.runDir().Dir)
}

// Remove usuwa repozytorium agenta. Wołać po usunięciu kontenera.
func (r AgentRepo) Remove() error {
	repo := r.Box.Repos[r.I]
	return errors.Join(os.RemoveAll(repo.agentGit()), os.RemoveAll(repo.gitFile()))
}

// running szuka działających kontenerów po etykiecie z devcontainer CLI.
func (c *Container) running(ctx context.Context) ([]string, error) { return c.find(ctx) }

func (c *Container) find(ctx context.Context, args ...string) ([]string, error) {
	var out bytes.Buffer
	args = append([]string{"ps", "--quiet", "--no-trunc", "--filter", "label=devcontainer.local_folder=" + c.root()}, args...)
	err := c.docker(ctx, &out, args...)
	return strings.Fields(out.String()), err
}

func (c *Container) docker(ctx context.Context, out io.Writer, args ...string) error {
	errOut := &tail{max: 2 << 10}
	err := c.command(ctx, "docker", args...).run(nil, out, errOut)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%w: docker %s: %w: %s", engine.ErrContainer, args[0], err, errOut)
	}
	return nil
}

type proc struct{ *exec.Cmd }

// command przygotowuje program na hoście w osobnej grupie: Ctrl+C z terminala
// go nie dosięga, bo o zatrzymaniu decyduje flow.
func (c *Container) command(ctx context.Context, name string, args ...string) proc {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = c.Home
	for _, kv := range os.Environ() {
		// Sekret trafia do kontenera tylko przez stdin fazy Claude'a. Bez tego
		// ${localEnv:...} w devcontainer.json wpisałoby go do docker inspect.
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN":
		default:
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
	return proc{cmd}
}

func (p proc) run(in io.Reader, out, errOut io.Writer) error {
	p.Stdin, p.Stdout, p.Stderr = in, out, errOut
	return p.Run()
}

// refused to kod wyjścia skryptów flow dla rozpoznanej odmowy. Inny kod
// oznacza problem z kontenerem.
const refused = 97

// shellHelpers: fail kończy skrypt z powodem, a g to git bez hooków.
const shellHelpers = `
fail() { printf 'flow: %s\n' "$1" >&2; exit 97; }
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c commit.gpgsign=false "$@"; }
`

// inRepo to początek skryptu, który działa w repozytorium i. Katalog jego
// repozytorium agenta jest w $gd.
func (c *Container) inRepo(i int) (string, error) {
	enter := ""
	if i > 0 {
		dirs, err := c.Dirs()
		if err != nil {
			return "", err
		}
		enter = "cd " + quote(dirs[i]) + " || fail 'w kontenerze nie ma katalogu projektu'\n"
	}
	return shellHelpers + enter +
		"if [ -d .git ]; then linked=0 gd=$PWD/.git; else linked=1 gd=" + c.Repos[i].boxGit() + "; fi\n", nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// script uruchamia skrypt sh w katalogu repozytorium i w kontenerze.
func (c *Container) script(ctx context.Context, i int, in io.Reader, out io.Writer, script string, args ...string) error {
	head, err := c.inRepo(i)
	if err != nil {
		return err
	}
	errOut := &tail{max: 8 << 10}
	err = c.sh(ctx, in, out, errOut, head+script, args...)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == refused {
		if i := strings.LastIndex(errOut.String(), "flow: "); i >= 0 {
			return errors.New(strings.TrimSpace(errOut.String()[i+len("flow: "):]))
		}
	}
	return fmt.Errorf("%w: %w: %s", engine.ErrContainer, err, errOut)
}

func (c *Container) sh(ctx context.Context, in io.Reader, out, errOut io.Writer, script string, args ...string) error {
	argv := append(append(c.args("exec"), "sh", "-c", script, "flow"), args...)
	return c.command(ctx, "devcontainer", argv...).run(in, out, errOut)
}

// tail pamięta koniec tekstu, na przykład długiego logu.
type tail struct {
	max  int
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if extra := len(t.data) - t.max; extra > 0 {
		t.data = append(t.data[:0], t.data[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(strings.ToValidUTF8(string(t.data), "")) }
