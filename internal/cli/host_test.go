package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/repos"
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
func project(t *testing.T) (h *world, dir string, run func(args ...string)) {
	t.Helper()
	dir, run = newRepo(t)
	run("switch", "-q", "-c", "feat/x")
	t.Chdir(dir)
	h = newHost(t)
	home := os.Getenv("HOME")
	real := host.Host{Home: home, Config: h.env.Config, Tokens: h}
	h.env.Engine, h.env.Trust = real.Here, real.Trust
	h.env.Repos = repos.Index{Root: host.StateDir(home)}
	e, err := h.env.Engine(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	h.root, h.ws, h.id = e.Store.Root, e.New.Main().Worktree, e.New.Main().ID
	return h, dir, run
}

func TestHostStateCommands(t *testing.T) {
	h, _, _ := project(t)
	e, _ := h.env.Engine(t.Context(), "")
	task := state.Store{Root: h.root}.Task(h.slug("feat/x"))
	task.Save(state.State{
		SchemaVersion: state.SchemaVersion, Phase: state.Blocked, LoopCount: 2, MaxLoops: 2, Round: 1,
		Blocked: &state.Block{Reason: state.MaxLoops, ResumePhase: state.AutoReview},
		Branch:  e.New.Branch, Slug: e.Slug, Repos: e.New.Repos,
	})
	task.Write(state.ConfigPath(h.id), []byte(`{"test_cmd":"x"}`))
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
	e, _ := h.env.Engine(t.Context(), "")
	git := host.Git(e.New.Main())
	base, err := git.Head(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("nowe\n"), 0o600)
	run("add", ".")
	run("commit", "-q", "-m", "zadanie")
	tree, err := git.WorkTree(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	task := state.Store{Root: h.root}.Task(h.slug("feat/x"))
	r := e.New.Repos[0]
	r.BaseBranch, r.BaseCommit, r.VerifiedTree = "main", base, tree
	task.Save(state.State{
		SchemaVersion: state.SchemaVersion, Phase: state.HumanReview, MaxLoops: 2, Round: 1,
		Branch: e.New.Branch, Slug: e.Slug, Repos: []state.Repo{r},
	})
	task.Write(state.ConfigPath(h.id), []byte(`{"test_cmd":"x","base_branch":"main"}`))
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

// Zadania z kilku repozytoriów widać z dowolnego katalogu.
func TestStatusAll(t *testing.T) {
	h, dir, run := project(t)
	outside := t.TempDir()
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "nie zna jeszcze")

	os.Mkdir(filepath.Join(dir, ".devcontainer"), 0o700)
	os.WriteFile(filepath.Join(dir, ".devcontainer", "devcontainer.json"), []byte(`{"image":"x"}`), 0o600)
	run("worktree", "add", "-q", "-b", "feat/y", dir+"-y")
	t.Chdir(outside)
	h.want(2, "", "status")
	h.want(2, "", "--repo", "", "status")
	h.want(2, "", "status", "--repo", outside)
	h.want(2, "", "status", "--repo", filepath.Join(outside, "nie-ma"))
	h.want(2, "", "status", "--all", "--repo", dir)
	h.want(0, "tak\n", "trust", "--repo", dir)
	h.want(0, "", "trust", "--repo", dir) // drugi raz nie dubluje wpisu
	h.want(0, "", "status", "--repo", dir)
	h.contains(&h.stdout, "[IDLE] feat/x")
	h.want(0, "", "status", "--repo", dir+"-y")
	h.contains(&h.stdout, "[IDLE] feat/y")

	until := time.Now().Add(time.Hour)
	for path, st := range map[string]state.State{
		dir:        {Phase: state.PlanReview},
		dir + "-y": {Phase: state.Blocked, Blocked: &state.Block{Reason: state.UsageLimit, ResumePhase: state.Implement, RetryAfter: until}},
	} {
		e, err := h.env.Engine(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		st.SchemaVersion, st.Branch, st.Slug, st.Repos = state.SchemaVersion, e.New.Branch, e.Slug, e.New.Repos
		if err := e.Store.Task(e.Slug).Save(st); err != nil {
			t.Fatal(err)
		}
	}
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "projekt ("+dir+")", "[PLAN_REVIEW] feat/x\n    Dalej: flow approve", "[BLOCKED usage_limit] feat/y\n    Katalog: "+dir+"-y")
	if n := strings.Count(h.stdout.String(), localTime(until)); n != 1 {
		t.Fatalf("limit pokazany %d razy:\n%s", n, &h.stdout)
	}
	h.want(0, "", "status", "--all", "--json")
	var got repos.Overview
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil || len(got.Repos) != 1 || len(got.Repos[0].Tasks) != 2 || !got.LimitUntil.Equal(until) {
		t.Fatal(err, &h.stdout)
	}
	os.RemoveAll(dir + "-y")
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "Katalog zadania zniknął")
	os.Rename(dir, dir+"-przeniesiony")
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "Niedostępne", "feat/x")
}

func TestUpAndDown(t *testing.T) {
	h := newHost(t)
	h.want(0, "", "up")
	h.contains(&h.stdout, "spełnia wymagania")
	h.want(0, "", "down")
	lock, err := state.Store{Root: h.root}.Lock(h.slug("feat/x"))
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
