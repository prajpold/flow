package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/state"
)

// newRepo tworzy prawdziwe repozytorium bez konfiguracji użytkownika.
func newRepo(t *testing.T) (dir string, run func(args ...string)) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(root, "projekt")
	run = func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	os.Mkdir(dir, 0o700)
	run("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "plik"), []byte("stara\n"), 0o600)
	run("add", ".")
	run("commit", "-q", "-m", "start")
	return dir, run
}

// project to prawdziwe repozytorium i silnik z prawdziwymi modułami, ale bez
// Dockera i Claude'a.
func project(t *testing.T) (h *host, dir string, run func(args ...string)) {
	t.Helper()
	dir, run = newRepo(t)
	run("switch", "-q", "-c", "feat/x")
	t.Chdir(dir)
	h = newHost(t)
	home := os.Getenv("HOME")
	h.env.Engine = func(ctx context.Context) (*engine.Engine, error) {
		return hostEngine(ctx, home, h.env.Config, h)
	}
	e, err := h.env.Engine(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h.root, h.ws = e.Store.Root, e.Workspace
	return h, dir, run
}

func TestHostStateCommands(t *testing.T) {
	h, _, _ := project(t)
	task := state.Store{Root: h.root}.Task(state.Slug("feat/x"))
	task.Save(state.State{
		SchemaVersion: 1, Phase: state.Blocked, LoopCount: 2, MaxLoops: 2, Round: 1,
		Blocked:      &state.Block{Reason: state.MaxLoops, ResumePhase: state.AutoReview},
		Devcontainer: state.Devcontainer{WorkspaceFolder: h.ws},
	})
	task.Write(state.ConfigFile, []byte(`{"test_cmd":"x"}`))
	h.want(0, "", "status")
	h.contains(&h.stdout, "[BLOCKED max_loops] feat/x")
	h.want(0, "", "reset-loops")
	h.want(2, "", "resume")
	h.contains(&h.stderr, "flow trust")
	h.wantPhase(state.Blocked)
	h.want(0, "", "reset")
	h.wantPhase(state.Idle)

	t.Chdir(t.TempDir())
	h.want(2, "", "status")
	h.contains(&h.stderr, "repozytorium Gita")
}

// Zgoda i merge na prawdziwym repozytorium.
func TestHostDoneAndMerge(t *testing.T) {
	h, dir, run := project(t)
	e, _ := h.env.Engine(t.Context())
	base, err := e.Repo.Head(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("nowe\n"), 0o600)
	run("add", ".")
	run("commit", "-q", "-m", "zadanie")
	tree, err := e.Repo.WorkTree(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	task := state.Store{Root: h.root}.Task(state.Slug("feat/x"))
	task.Save(state.State{
		SchemaVersion: 1, Phase: state.HumanReview, MaxLoops: 2, Round: 1, BaseCommit: base, VerifiedTree: tree,
		Devcontainer: state.Devcontainer{WorkspaceFolder: h.ws},
	})
	task.Write(state.ConfigFile, []byte(`{"test_cmd":"x","base_branch":"main"}`))
	run("config", "core.hooksPath", ".husky")
	h.user.ReviewCmd = []string{"true"}
	h.want(0, "", "review")
	h.contains(&h.stdout, "CLAUDE.md", "core.hooksPath wskazuje na .husky")
	h.want(0, "tak\n", "done")
	run("config", "user.name", "t")
	run("config", "user.email", "t@example.com")
	h.want(0, "tak\n", "merge")
	h.contains(&h.stdout, "feat/x -> main", "Commity: 1", "git push origin main")
	run("merge-base", "--is-ancestor", "feat/x", "main")
}

func TestHostTrust(t *testing.T) {
	h, dir, _ := project(t)
	h.want(1, "tak\n", "trust")
	h.contains(&h.stderr, "devcontainer.json")
	os.Mkdir(filepath.Join(dir, ".devcontainer"), 0o700)
	path := filepath.Join(dir, ".devcontainer", "devcontainer.json")
	os.WriteFile(path, []byte("{\"image\":\"x\",\"initializeCommand\":\"echo \x1b]0;tytuł\x07host\"}\n"), 0o600)
	h.want(2, "", "up")
	h.contains(&h.stderr, "flow trust")
	h.want(1, "tak\n", "trust") // surowy znak sterujący w JSON to błąd

	os.WriteFile(path, []byte("{\"image\":\"x\",\"initializeCommand\":\"echo host\"} // \x1b[2J\n"), 0o600)
	h.want(130, "nie\n", "trust")
	h.want(2, "", "up")
	h.want(0, "tak\n", "trust")
	h.contains(&h.stdout, `+{"image":"x"`, "initializeCommand: \"echo host\"", "poza kontenerem", "Zatwierdzone.")
	if strings.Contains(h.stdout.String(), "\x1b") {
		t.Fatal("sekwencja sterująca w diffie")
	}
	h.want(0, "", "trust")
	h.contains(&h.stdout, "już zatwierdzona")
	os.WriteFile(path, []byte("{\"image\":\"inny\"}\n"), 0o600)
	h.want(2, "", "up")
	h.env.Interactive = false
	h.want(2, "tak\n", "trust")
}

func TestUpAndDown(t *testing.T) {
	h := newHost(t)
	h.want(0, "", "up")
	h.contains(&h.stdout, "spełnia wymagania")
	h.want(0, "", "down")
	lock, err := state.Store{Root: h.root}.Lock(state.WorkspaceID(h.ws))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	h.want(3, "", "down")
	h.want(3, "", "up")
}

func TestReviewWithoutTool(t *testing.T) {
	dir, run := newRepo(t)
	run("tag", "c0") // atrapa nazywa tak commit początkowy
	os.WriteFile(filepath.Join(dir, "plik"), []byte("nowa\x1b]0;x\x07\n"), 0o600)
	h := newHost(t)
	h.ws = dir
	h.want(0, "", "plan", "zadanie")
	h.want(0, "", "approve")
	h.user = config.DefaultUser()
	h.user.ReviewCmd = []string{"flow-nie-ma-takiego-programu", "{scope}"}
	h.env.Interactive = false
	h.want(0, "", "review")
	h.contains(&h.stdout, "-stara\n+nowa\n", "flow rework")
}
