package cli

import (
	"context"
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

func newRepo(t *testing.T) (dir string, run func(args ...string)) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(root, "project")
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
	os.WriteFile(filepath.Join(dir, "file"), []byte("old\n"), 0o600)
	run("add", ".")
	run("commit", "-q", "-m", "start")
	return dir, run
}

func project(t *testing.T) (h *world, dir string, run func(args ...string)) {
	t.Helper()
	dir, run = newRepo(t)
	run("switch", "-q", "-c", "feat/x")
	t.Chdir(dir)
	h = newHost(t)
	home := os.Getenv("HOME")
	real := host.Host{Home: home, Config: h.env.Config, Tokens: h}
	h.env.Engine, h.env.New, h.env.Trust = real.Engine, real.NewTask, real.Trust
	h.env.Repos = repos.Index{Root: host.StateDir(home)}
	e, err := h.env.Engine(t.Context(), host.Target{Own: true})
	if err != nil {
		t.Fatal(err)
	}
	h.root, h.ws, h.id = e.Store.Root, e.New.Main().Worktree, e.New.Main().ID
	return h, dir, run
}

func TestHostStateCommands(t *testing.T) {
	h, _, _ := project(t)
	e, _ := h.env.Engine(t.Context(), host.Target{Own: true})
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
	h.contains(&h.stderr, "Git repository")
}

func TestHostDoneAndMerge(t *testing.T) {
	h, dir, run := project(t)
	e, _ := h.env.Engine(t.Context(), host.Target{Own: true})
	git := host.Git(e.New.Main())
	base, err := git.Head(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("new\n"), 0o600)
	run("add", ".")
	run("commit", "-q", "-m", "task")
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
	h.contains(&h.stdout, "CLAUDE.md", "core.hooksPath points to .husky")
	h.want(0, "yes\n", "done")
	run("config", "user.name", "t")
	run("config", "user.email", "t@example.com")
	h.want(0, "yes\n", "merge")
	h.contains(&h.stdout, "feat/x -> main", "Commits: 1", "git push origin main")
	run("merge-base", "--is-ancestor", "feat/x", "main")
}

func TestHostTrust(t *testing.T) {
	h, dir, _ := project(t)
	h.want(1, "yes\n", "trust")
	h.contains(&h.stderr, "devcontainer.json")
	os.Mkdir(filepath.Join(dir, ".devcontainer"), 0o700)
	path := filepath.Join(dir, ".devcontainer", "devcontainer.json")
	os.WriteFile(path, []byte("{\"image\":\"x\",\"initializeCommand\":\"echo \x1b]0;title\x07host\"}\n"), 0o600)
	h.want(2, "", "up")
	h.contains(&h.stderr, "flow trust")
	h.want(1, "yes\n", "trust")

	os.WriteFile(path, []byte("{\"image\":\"x\",\"initializeCommand\":\"echo host\"} // \x1b[2J\n"), 0o600)
	h.want(130, "no\n", "trust")
	h.want(2, "", "up")
	h.want(0, "yes\n", "trust")
	h.contains(&h.stdout, `+{"image":"x"`, "initializeCommand: \"echo host\"", "outside the container", "Approved.")
	if strings.Contains(h.stdout.String(), "\x1b") {
		t.Fatal("control sequence in the diff")
	}
	h.want(0, "", "trust")
	h.contains(&h.stdout, "already approved")
	os.WriteFile(path, []byte("{\"image\":\"other\"}\n"), 0o600)
	h.want(2, "", "up")
	h.env.Interactive = false
	h.want(2, "yes\n", "trust")
}

func TestStatusAll(t *testing.T) {
	h, dir, run := project(t)
	outside := t.TempDir()
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "does not know any")

	os.Mkdir(filepath.Join(dir, ".devcontainer"), 0o700)
	os.WriteFile(filepath.Join(dir, ".devcontainer", "devcontainer.json"), []byte(`{"image":"x"}`), 0o600)
	run("worktree", "add", "-q", "-b", "feat/y", dir+"-y")
	t.Chdir(outside)
	h.want(2, "", "status")
	h.want(2, "", "--repo", "", "status")
	h.want(2, "", "status", "--repo", outside)
	h.want(2, "", "status", "--repo", filepath.Join(outside, "missing"))
	h.want(2, "", "status", "--all", "--repo", dir)
	h.want(0, "yes\n", "trust", "--repo", dir)
	h.want(0, "", "trust", "--repo", dir)
	h.want(0, "", "status", "--repo", dir)
	h.contains(&h.stdout, "[IDLE] feat/x")
	h.want(0, "", "status", "--repo", dir+"-y")
	h.contains(&h.stdout, "[IDLE] feat/y")

	until := time.Now().Add(time.Hour)
	for path, st := range map[string]state.State{
		dir:        {Phase: state.PlanReview},
		dir + "-y": {Phase: state.Blocked, Blocked: &state.Block{Reason: state.UsageLimit, ResumePhase: state.Implement, RetryAfter: until}},
	} {
		e, err := h.env.Engine(t.Context(), host.Target{Dir: path, Own: true})
		if err != nil {
			t.Fatal(err)
		}
		st.SchemaVersion, st.Branch, st.Slug, st.Repos = state.SchemaVersion, e.New.Branch, e.Slug, e.New.Repos
		if err := e.Store.Task(e.Slug).Save(st); err != nil {
			t.Fatal(err)
		}
	}
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "project ("+dir+")", "[PLAN_REVIEW] feat/x\n    Task: "+h.slug("feat/x")+"\n    Next: flow approve", "[BLOCKED usage_limit] feat/y\n    Task: "+h.slug("feat/y")+"\n    Directory: "+dir+"-y")
	if n := strings.Count(h.stdout.String(), localTime(until)); n != 1 {
		t.Fatalf("limit shown %d times:\n%s", n, &h.stdout)
	}
	h.want(0, "", "status", "--all", "--json")
	var got repos.Overview
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil || len(got.Repos) != 1 || len(got.Repos[0].Tasks) != 2 || !got.LimitUntil.Equal(until) {
		t.Fatal(err, &h.stdout)
	}
	os.RemoveAll(dir + "-y")
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "The task directory is gone")
	os.Rename(dir, dir+"-moved")
	h.want(0, "", "status", "--all")
	h.contains(&h.stdout, "Unavailable", "feat/x")
}

func TestUpAndDown(t *testing.T) {
	h := newHost(t)
	h.want(0, "", "up")
	h.contains(&h.stdout, "meets the requirements")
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
	run("tag", "c0")
	os.WriteFile(filepath.Join(dir, "file"), []byte("new\x1b]0;x\x07\n"), 0o600)
	h := newHost(t)
	h.ws = dir
	h.want(0, "", "plan", "--here", "task")
	h.want(0, "", "approve")
	h.user = config.DefaultUser()
	h.user.ReviewCmd = []string{"flow-no-such-program", "{scope}"}
	h.env.Interactive = false
	h.want(0, "", "review")
	h.contains(&h.stdout, "-old\n+new\n", "flow rework")
}

func TestPlanInNewWorktree(t *testing.T) {
	h, dir, run := project(t)
	docker := h.script("exit 0\n")
	if err := os.Rename(docker, filepath.Join(filepath.Dir(docker), "docker")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(docker)+":"+os.Getenv("PATH"))
	h.user.WorktreeRoot = filepath.Join(filepath.Dir(dir), "worktrees")
	real := h.env.New
	h.env.New = func(ctx context.Context, n host.NewTask) (*host.Created, error) {
		c, err := real(ctx, n)
		if err == nil {
			c.Host, c.Auth = h, box{h}
		}
		return c, err
	}
	run("switch", "-q", "main")
	os.Mkdir(filepath.Join(dir, ".devcontainer"), 0o700)
	os.Mkdir(filepath.Join(dir, ".flow"), 0o700)
	os.WriteFile(filepath.Join(dir, ".devcontainer", "devcontainer.json"), []byte(`{"image":"x","runArgs":["--name=box","-p","8080:80","-p","90"]}`), 0o600)
	os.WriteFile(filepath.Join(dir, ".flow", "config.json"), []byte(`{"test_cmd":"x"}`), 0o600)
	h.want(0, "yes\n", "trust")
	h.contains(&h.stdout, "would collide", "--name box", "--publish 8080:80")
	if strings.Contains(h.stdout.String(), "--publish 90") {
		t.Fatalf("a random port shown as fixed: %s", &h.stdout)
	}
	h.want(2, "", "plan", "Add search")
	h.contains(&h.stderr, "commit it to main")
	run("add", ".")
	run("commit", "-q", "-m", "config")

	for _, args := range [][]string{
		{"plan", "x", "--here", "--branch", "y"}, {"plan", "x", "--here", "--repo", dir, "--repo", dir},
		{"plan", "x", "--repo", dir, "--repo", dir}, {"plan", "x", "--task", "missing"},
		{"plan", "x", "--task", "missing", "--branch", "y"}, {"status", "--repo", dir, "--repo", dir}, {"status", "--task", "missing"},
	} {
		h.want(2, "", args...)
	}
	h.branch = "add-search"
	h.want(0, "", "plan", "Add search")
	h.contains(&h.stdout, "Task add-search-", h.user.WorktreeRoot, "[PLAN_REVIEW] add-search")
	h.want(0, "", "status")
	h.contains(&h.stdout, "[PLAN_REVIEW] add-search")
	h.want(2, "", "clean")
	h.want(0, "", "reset")
	h.want(0, "", "clean")
	h.contains(&h.stdout, "Removed "+h.user.WorktreeRoot, "Branch add-search")
	if entries, _ := os.ReadDir(h.user.WorktreeRoot); len(entries) != 0 {
		t.Fatal(entries)
	}
	run("rev-parse", "--verify", "refs/heads/add-search")
}
