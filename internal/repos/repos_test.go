package repos

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/state"
)

// add tworzy katalog z repozytorium i dopisuje go do indeksu.
func add(t *testing.T, x Index, path string) (Repo, string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(path, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := Of(gitx.Repo{Root: path, GitDir: filepath.Join(path, ".git"), Common: filepath.Join(path, ".git")})
	if err := x.Add(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	return r, path
}

// save zapisuje zadanie w repozytorium r; folder to jego worktree.
func save(t *testing.T, x Index, r Repo, branch, folder string, change func(*state.State)) state.Task {
	t.Helper()
	slug := state.Slug(r.ID, branch)
	st := state.State{SchemaVersion: state.SchemaVersion, Branch: branch, Slug: slug, Phase: state.PlanReview,
		Repos: []state.Repo{{ID: r.ID, Name: r.Name, Main: true, Worktree: folder, CommonDir: filepath.Join(r.Path, ".git")}}}
	if change != nil {
		change(&st)
	}
	task := state.Store{Root: x.Root}.Task(slug)
	if err := task.Save(st); err != nil {
		t.Fatal(err)
	}
	return task
}

func collect(t *testing.T, x Index) Overview {
	t.Helper()
	all, err := x.Collect(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestCollect(t *testing.T) {
	dir := t.TempDir()
	x := Index{Root: filepath.Join(dir, "stan")}
	if all := collect(t, x); len(all.Repos) != 0 {
		t.Fatal(all)
	}
	a, _ := add(t, x, filepath.Join(dir, "praca", "api"))
	b, _ := add(t, x, filepath.Join(dir, "dom", "api"))
	c, _ := add(t, x, filepath.Join(dir, "inne"))
	save(t, x, a, "feat/a", a.Path, nil)
	taskB := save(t, x, b, "feat/b", b.Path, nil)
	save(t, x, b, "stare", b.Path, func(st *state.State) { st.Phase = state.Idle })
	save(t, x, c, "dobre", c.Path, nil)
	// Zadanie z repozytorium spoza indeksu też widać.
	unknown := Of(gitx.Repo{Common: filepath.Join(dir, "nieznane", ".git")})
	save(t, x, unknown, "feat/n", unknown.Path, nil)
	bad := state.Store{Root: x.Root}.Task("zepsute")
	if err := bad.Write(state.StateFile, []byte("{")); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(b.Path)

	all := collect(t, x)
	var labels []string
	for _, r := range all.Repos {
		labels = append(labels, r.Label)
	}
	if !slices.Equal(labels, []string{"praca/api", "dom/api", "inne", "nieznane"}) {
		t.Fatal(labels)
	}
	first, gone := all.Repos[0], all.Repos[1]
	if !first.Available || len(first.Tasks) != 1 || first.Tasks[0].WorkspaceMissing || first.Tasks[0].Allowed[0] != state.ActApprove {
		t.Fatalf("%+v", first)
	}
	if gone.Available || len(gone.Tasks) != 1 || !gone.Tasks[0].WorkspaceMissing {
		t.Fatalf("%+v", gone)
	}
	if len(all.Errors) != 1 || !strings.Contains(all.Errors[0], bad.Path(state.StateFile)) || len(all.Repos[2].Tasks) != 1 || len(all.Repos[3].Tasks) != 1 {
		t.Fatalf("%+v", all)
	}
	if _, err := taskB.Load(); err != nil {
		t.Fatal("stan zniknął:", err)
	}
}

func TestRunningBelongsToOneTask(t *testing.T) {
	x := Index{Root: t.TempDir()}
	r, _ := add(t, x, filepath.Join(t.TempDir(), "p"))
	run := func(pid int) func(*state.State) {
		return func(st *state.State) { st.Phase, st.Run = state.Implement, state.Run{Active: true, PID: pid} }
	}
	mine := save(t, x, r, "moje", r.Path, run(os.Getpid()))
	save(t, x, r, "martwe", r.Path, run(1))
	lock, err := state.Store{Root: x.Root}.Lock(filepath.Base(mine.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	for _, task := range collect(t, x).Repos[0].Tasks {
		if task.Running != (task.State.Branch == "moje") {
			t.Fatalf("%s: %v", task.State.Branch, task.Running)
		}
	}
}

func TestSharedLimit(t *testing.T) {
	x := Index{Root: t.TempDir()}
	now := time.Now().Round(0)
	for i, after := range []time.Duration{-time.Hour, 2 * time.Hour, time.Hour} {
		r, _ := add(t, x, filepath.Join(t.TempDir(), fmt.Sprint("r", i)))
		save(t, x, r, "b", r.Path, func(st *state.State) {
			st.Phase, st.Blocked = state.Blocked, &state.Block{Reason: state.UsageLimit, RetryAfter: now.Add(after)}
		})
	}
	if got := collect(t, x).LimitUntil; !got.Equal(now.Add(2 * time.Hour)) {
		t.Fatal(got)
	}
	all, err := x.Collect(now.Add(3 * time.Hour))
	if err != nil || !all.LimitUntil.IsZero() {
		t.Fatal(all.LimitUntil, err)
	}
}

func TestConcurrentAdd(t *testing.T) {
	x := Index{Root: filepath.Join(t.TempDir(), "stan")}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			// Co drugie wywołanie powtarza to samo repozytorium.
			n := i / 2
			if err := x.Add(t.Context(), Repo{ID: fmt.Sprint("r-", n), Name: "r", Path: fmt.Sprint("/r/", n)}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	list, err := x.Load()
	if err != nil || len(list) != 20 {
		t.Fatal(len(list), err)
	}
	info, err := os.Stat(filepath.Join(x.Root, indexFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode(), err)
	}
}

func TestDamagedIndex(t *testing.T) {
	x := Index{Root: t.TempDir()}
	for _, text := range []string{"{", `{"schema_version":2}`, `{"schema_version":1,"repos":[{"repo_id":"../x","path":"/x"}]}`} {
		if err := os.WriteFile(filepath.Join(x.Root, indexFile), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := x.Add(t.Context(), Repo{ID: "a", Path: "/a"}); err == nil {
			t.Fatalf("%s: nadpisany", text)
		}
	}
}

func TestLabels(t *testing.T) {
	list := []Repo{{Name: "p", Path: "/a/x/p"}, {Name: "p", Path: "/b/x/p"}, {Name: "p", Path: "/p"}, {Name: "q", Path: "/c/q"}}
	if got := labels(list); !slices.Equal(got, []string{"a/x/p", "b/x/p", "p", "q"}) {
		t.Fatal(got)
	}
}

// Worktree zadania należy do tego samego wpisu co katalog główny.
func TestOfWorktree(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main, linked := filepath.Join(dir, "p"), filepath.Join(dir, "w")
	for _, args := range [][]string{
		{"init", "-q", main},
		{"-C", main, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "x"},
		{"-C", main, "worktree", "add", "-q", linked},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	a, errA := gitx.Find(t.Context(), main)
	b, errB := gitx.Find(t.Context(), linked)
	if errA != nil || errB != nil || Of(a) != Of(b) || Of(a).Path != main || Of(a).Name != "p" {
		t.Fatal(Of(a), Of(b), errA, errB)
	}
}
