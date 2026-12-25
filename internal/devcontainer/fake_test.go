package devcontainer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/trust"
)

// Program testowy udaje docker, devcontainer, setsid i claude, gdy jest
// uruchomiony pod taką nazwą. "Kontener" to katalog $FAKE_BOX: skrypty flow
// naprawdę się w nim wykonują, a montowanie zastępują dowiązania.
func TestMain(m *testing.M) {
	args := os.Args[1:]
	switch filepath.Base(os.Args[0]) {
	case "docker":
		os.Exit(fakeDocker(args))
	case "devcontainer":
		os.Exit(fakeDevcontainer(args))
	case "setsid":
		cmd := exec.Command(args[1], args[2:]...) // args[0] to -w
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		os.Exit(pass(cmd))
	case "claude":
		data, _ := os.ReadFile(boxPath("claude-version"))
		fmt.Print(string(data))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const boxID = "0123456789abcdef0123456789abcdef"

func boxPath(name string) string { return filepath.Join(os.Getenv("FAKE_BOX"), name) }

func isRunning() bool { return exists("running") }

func exists(name string) bool {
	_, err := os.Stat(boxPath(name))
	return err == nil
}

func pass(cmd *exec.Cmd) int {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode()
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func fakeDocker(args []string) int {
	f, _ := os.OpenFile(boxPath("docker.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	fmt.Fprintln(f, strings.Join(args, " "))
	switch args[0] {
	case "ps":
		if isRunning() || slices.Contains(args, "--all") && exists("labels") {
			fmt.Println(boxID)
		}
	case "inspect":
		labels, _ := os.ReadFile(boxPath("labels"))
		if len(labels) == 0 {
			labels = []byte("{}")
		}
		data, err := os.ReadFile(boxPath("inspect.json"))
		if err != nil || !isRunning() {
			data = fmt.Appendf(nil, `[{"Id":%q,"State":{"Running":%v},"Config":{"Labels":%s}}]`, boxID, isRunning(), labels)
		}
		os.Stdout.Write(data)
	case "stop":
		os.Remove(boxPath("running"))
	case "rm":
		os.Remove(boxPath("running"))
		os.Remove(boxPath("labels"))
	}
	return 0
}

func fakeDevcontainer(args []string) int {
	sub, override, rest := args[0], args[4], args[5:]
	folder := "/workspaces/" + filepath.Base(args[2])
	ws := boxPath(folder)
	inBox := func(s string) string {
		s = strings.ReplaceAll(s, workspaceVar, folder)
		s = strings.ReplaceAll(s, "/workspaces/", boxPath("workspaces")+"/")
		s = strings.ReplaceAll(s, linkedGit, boxPath("flow-git"))
		return strings.ReplaceAll(s, "/tmp/flow-", boxPath("tmp/flow-"))
	}
	if sub == "up" {
		env := strings.Join(os.Environ(), "\n")
		os.WriteFile(boxPath("env"), []byte(env), 0o600)
		fmt.Fprintln(os.Stderr, "buduję")
		if data, err := os.ReadFile(boxPath("up.out")); err == nil {
			os.Stdout.Write(data)
			return 1
		}
		data, _ := os.ReadFile(override)
		var cfg struct{ Mounts, RunArgs []string }
		if err := json.Unmarshal(data, &cfg); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		for _, m := range cfg.Mounts {
			src := mountSource(m)
			if !strings.Contains(src, "/agent-git/") {
				continue // montowania projektu nie są tu potrzebne
			}
			target := inBox(strings.Split(strings.Split(m, "target=")[1], ",")[0])
			os.Remove(target)
			os.MkdirAll(filepath.Dir(target), 0o700)
			if strings.HasSuffix(m, "readonly") {
				text, _ := os.ReadFile(src)
				os.WriteFile(target, []byte(inBox(string(text))), 0o400)
			} else if err := os.Symlink(src, target); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
		// Istniejący kontener zachowuje swoje etykiety.
		if !exists("labels") || slices.Contains(rest, "--remove-existing-container") {
			labels := map[string]string{}
			for i, a := range cfg.RunArgs {
				if a == "--label" {
					k, v, _ := strings.Cut(cfg.RunArgs[i+1], "=")
					labels[k] = v
				}
			}
			data, _ := json.Marshal(labels)
			os.WriteFile(boxPath("labels"), data, 0o600)
		}
		os.WriteFile(boxPath("running"), nil, 0o600)
		fmt.Printf("log na stdout\n{\"outcome\":\"success\",\"containerId\":%q,\"remoteWorkspaceFolder\":%q}\n", boxID, folder)
		return 0
	}
	if !isRunning() {
		fmt.Fprintln(os.Stderr, "Dev container not found.")
		return 1
	}
	for i := range rest {
		rest[i] = inBox(rest[i])
	}
	cmd := exec.Command(rest[0], rest[1:]...)
	cmd.Dir = ws
	return pass(cmd)
}

// lab to host z prawdziwym repozytorium i atrapa kontenera.
type lab struct {
	t   *testing.T
	c   *Container
	r   AgentRepo
	box string
	ws  string // workspace widziany w kontenerze
}

const branch = "feat/x"

func newLab(t *testing.T, linked bool, others ...string) *lab {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("DOCKER_HOST", "unix://"+home+"/.colima/docker.sock")
	write(t, home, ".gitconfig", "[user]\n\tname = Test\n\temail = test@example.com\n[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = false\n")
	write(t, home, ".config/git/ignore", ".DS_Store\n")

	l := &lab{t: t, box: filepath.Join(home, "box")}
	os.MkdirAll(filepath.Join(l.box, "tmp"), 0o700)
	bin := filepath.Join(home, "bin")
	os.Mkdir(bin, 0o700)
	self, _ := os.Executable()
	for _, name := range []string{"docker", "devcontainer", "setsid", "claude"} {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_BOX", l.box)
	// Detektor wyścigów czeka sekundę przy końcu każdego procesu atrapy.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	write(t, l.box, "claude-version", "2.1.259 (Claude Code)\n")

	main := filepath.Join(home, "projekt")
	os.Mkdir(main, 0o700)
	git(t, main, "init", "-q", "-b", "main")
	write(t, main, "plik", "start\n")
	write(t, main, ".devcontainer/devcontainer.json", `{ /* obraz */ "image": "x", }`)
	git(t, main, "add", ".")
	git(t, main, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "start")
	root := main
	if linked {
		root = filepath.Join(home, "zadanie")
		git(t, main, "worktree", "add", "-q", "-b", branch, root)
	} else {
		git(t, main, "switch", "-q", "-c", branch)
	}
	stateDir := filepath.Join(home, ".local", "state", "flow", "repos")
	l.c = &Container{
		Task: "zadanie", Home: home,
		Trust:   trust.Store{Dir: filepath.Join(stateDir, "projekt", "trust"), Workspace: root},
		Private: []string{filepath.Join(home, ".local/state/flow"), filepath.Join(home, ".config/flow")},
	}
	add := func(name, root string) {
		repo, err := gitx.Find(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		l.c.Repos = append(l.c.Repos, Repo{Git: repo, Name: name, StateDir: filepath.Join(stateDir, name)})
	}
	add("projekt", root)
	for _, name := range others {
		main, root := filepath.Join(home, "glowne", name), filepath.Join(home, name)
		os.MkdirAll(main, 0o700)
		git(t, main, "init", "-q", "-b", "main")
		write(t, main, "plik", name+"\n")
		git(t, main, "add", ".")
		git(t, main, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "start")
		git(t, main, "worktree", "add", "-q", "-b", branch, root)
		add(name, root)
	}
	l.ws = l.dir(0)
	l.r = AgentRepo{Box: l.c}
	l.approve()
	l.sync()
	return l
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, name)
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// config zmienia i zatwierdza devcontainer.json.
func (l *lab) config(text string) {
	l.t.Helper()
	write(l.t, l.c.root(), ".devcontainer/devcontainer.json", text)
	l.approve()
}

func (l *lab) approve() {
	l.t.Helper()
	files, err := l.c.Trust.Files()
	must(l.t, err)
	l.c.Hash, err = l.c.Trust.Approve(files)
	must(l.t, err)
}

// sync kopiuje pliki hosta do kontenera, bo bez montowania ich nie dzielą.
func (l *lab) sync() {
	for i, r := range l.c.Repos {
		os.MkdirAll(l.dir(i), 0o700)
		l.copy(r.Git.Root, l.dir(i))
	}
}

// dir to katalog repozytorium i w udawanym kontenerze.
func (l *lab) dir(i int) string {
	return filepath.Join(l.box, "workspaces", filepath.Base(l.c.Repos[i].Git.Root))
}

// syncBack robi to samo w drugą stronę.
func (l *lab) syncBack() {
	for i, r := range l.c.Repos {
		l.copy(l.dir(i), r.Git.Root)
	}
}

func (l *lab) copy(from, to string) {
	l.t.Helper()
	entries, err := os.ReadDir(from)
	must(l.t, err)
	for _, e := range entries {
		if e.Name() == ".git" {
			continue
		}
		must(l.t, os.RemoveAll(filepath.Join(to, e.Name())))
		if out, err := exec.Command("cp", "-R", filepath.Join(from, e.Name()), to).CombinedOutput(); err != nil {
			l.t.Fatalf("cp: %v %s", err, out)
		}
	}
}

func (l *lab) up() {
	l.t.Helper()
	id, err := l.c.Up(l.t.Context())
	must(l.t, err)
	if id != boxID {
		l.t.Fatal(id)
	}
}

func (l *lab) head() string {
	l.t.Helper()
	h, err := l.c.main().Git.Head(l.t.Context())
	must(l.t, err)
	return h
}

func (l *lab) commit(name string) string {
	l.t.Helper()
	write(l.t, l.ws, name, name+"\n")
	git(l.t, l.ws, "add", name)
	git(l.t, l.ws, "commit", "-q", "-m", name)
	return git(l.t, l.ws, "rev-parse", "HEAD")
}

func (l *lab) dockerLog() string {
	data, _ := os.ReadFile(filepath.Join(l.box, "docker.log"))
	return string(data)
}

func (l *lab) contains(text string, want ...string) {
	l.t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			l.t.Fatalf("brak %q w:\n%s", w, text)
		}
	}
}

func both(t *testing.T, fn func(l *lab)) {
	for name, linked := range map[string]bool{"zwykłe": false, "worktree": true} {
		t.Run(name, func(t *testing.T) { fn(newLab(t, linked)) })
	}
}
