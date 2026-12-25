package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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

func TestFindGit(t *testing.T) {
	dir, run := newRepo(t)
	run("switch", "-q", "-c", "feat/x")
	os.Mkdir(filepath.Join(dir, "sub"), 0o700)
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(dir, link)
	// Zmienna z hooka nie może wskazać innego repozytorium.
	t.Setenv("GIT_DIR", "/nie/ma")

	want := git{workTree: dir, gitDir: filepath.Join(dir, ".git"), common: filepath.Join(dir, ".git")}
	for _, from := range []string{dir, filepath.Join(dir, "sub"), link} {
		if g, err := findGit(t.Context(), from); err != nil || g != want {
			t.Fatalf("%s: %+v, %v", from, g, err)
		}
	}
	os.Unsetenv("GIT_DIR")

	wt := filepath.Join(filepath.Dir(dir), "drugi")
	run("worktree", "add", "-q", wt, "main")
	g, err := findGit(t.Context(), wt)
	if err != nil || g.workTree != wt || g.common != want.common || g.gitDir == want.gitDir || g.repoID() != want.repoID() {
		t.Fatalf("%+v, %v", g, err)
	}
	if b, err := g.branch(t.Context()); b != "main" || err != nil {
		t.Fatal(b, err)
	}
	// Tag o tej samej nazwie nie zmienia nazwy brancha.
	run("tag", "feat/x")
	if b, err := want.branch(t.Context()); b != "feat/x" || err != nil {
		t.Fatal(b, err)
	}
	run("checkout", "-q", "--detach")
	if b, err := want.branch(t.Context()); b != "" || err != nil {
		t.Fatal(b, err)
	}

	var usage *engine.UsageError
	if _, err := findGit(t.Context(), t.TempDir()); !errors.As(err, &usage) {
		t.Fatal(err)
	}
}

// Bez modułów Gita i kontenera działają komendy, którym wystarcza branch.
func TestHostEngine(t *testing.T) {
	dir, run := newRepo(t)
	run("switch", "-q", "-c", "feat/x")
	t.Chdir(dir)
	h := newHost(t)
	e, err := hostEngine(t.Context(), h.root, h.env.Config, h)
	if err != nil {
		t.Fatal(err)
	}
	h.root, h.ws = e.Store.Root, e.Workspace
	e.Store.Task(state.Slug("feat/x")).Save(state.State{
		SchemaVersion: 1, Phase: state.Blocked, LoopCount: 2, MaxLoops: 2, Round: 1,
		Blocked:      &state.Block{Reason: state.MaxLoops, ResumePhase: state.AutoReview},
		Devcontainer: state.Devcontainer{WorkspaceFolder: e.Workspace},
	})
	e.Store.Task(state.Slug("feat/x")).Write(state.ConfigFile, []byte(`{"test_cmd":"x"}`))
	h.env.Engine = func(ctx context.Context) (*engine.Engine, error) {
		return hostEngine(ctx, filepath.Dir(h.root), h.env.Config, h)
	}
	h.env.Missing = errMissing
	h.want(0, "", "status")
	h.contains(&h.stdout, "[BLOCKED max_loops] feat/x")
	h.want(0, "", "reset-loops")
	h.want(1, "", "resume")
	h.wantPhase(state.Blocked)
	h.want(0, "", "reset")
	h.wantPhase(state.Idle)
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
