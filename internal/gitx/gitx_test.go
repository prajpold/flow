package gitx

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/engine"
)

var _ engine.Repo = Repo{}

type lab struct {
	t     *testing.T
	r     Repo
	main  string
	agent string
	base  string
}

func newLab(t *testing.T, linked bool) *lab {
	t.Helper()
	isolate(t)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := &lab{t: t, main: filepath.Join(tmp, "project"), agent: filepath.Join(tmp, "agent")}
	os.Mkdir(l.main, 0o700)
	l.git(l.main, "init", "-q", "-b", "main")
	l.write(l.main, "file", "start\n")
	l.commit(l.main, "start")
	dir := l.main
	if linked {
		dir = filepath.Join(tmp, "task")
		l.git(l.main, "worktree", "add", "-q", "-b", "feat/x", dir)
	} else {
		l.git(l.main, "switch", "-q", "-c", "feat/x")
	}
	if l.r, err = Find(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if l.r.Linked() != linked {
		t.Fatalf("Linked() = %v", l.r.Linked())
	}
	l.base = l.git(dir, "rev-parse", "HEAD")
	return l
}

func isolate(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	config := "[user]\n\tname = Test\n\temail = test@example.com\n[protocol \"file\"]\n\tallow = always\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (l *lab) git(dir string, args ...string) string {
	l.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		l.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (l *lab) write(dir, name, text string) {
	l.t.Helper()
	path := filepath.Join(dir, name)
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) commit(dir, msg string) string {
	l.t.Helper()
	l.git(dir, "add", "-A")
	l.git(dir, "commit", "-q", "-m", msg)
	return l.git(dir, "rev-parse", "HEAD")
}

func (l *lab) startAgent() {
	l.t.Helper()
	var b bytes.Buffer
	must(l.t, l.r.WriteBundle(l.t.Context(), "feat/x", &b))
	file := filepath.Join(l.t.TempDir(), "in.bundle")
	must(l.t, os.WriteFile(file, b.Bytes(), 0o600))
	l.git(filepath.Dir(l.agent), "init", "-q", "-b", "feat/x", l.agent)
	l.git(l.agent, "fetch", "-q", file, "refs/heads/feat/x")
	l.git(l.agent, "reset", "-q", "--hard", "FETCH_HEAD")
}

func (l *lab) bundle(args ...string) string {
	l.t.Helper()
	file := filepath.Join(l.t.TempDir(), "out.bundle")
	l.git(l.agent, append([]string{"bundle", "create", "-q", file}, args...)...)
	return file
}

func (l *lab) refs() string { return l.git(l.r.Root, "for-each-ref") }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func both(t *testing.T, fn func(t *testing.T, l *lab)) {
	for name, linked := range map[string]bool{"plain": false, "worktree": true} {
		t.Run(name, func(t *testing.T) { fn(t, newLab(t, linked)) })
	}
}

func TestFind(t *testing.T) {
	l := newLab(t, true)
	os.Mkdir(filepath.Join(l.main, "sub"), 0o700)
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(l.main, link)
	t.Setenv("GIT_DIR", "/no/such")
	want := Repo{Root: l.main, GitDir: l.main + "/.git", Common: l.main + "/.git"}
	for _, from := range []string{l.main, l.main + "/sub", link} {
		if r, err := Find(t.Context(), from); err != nil || r != want {
			t.Fatalf("%s: %+v, %v", from, r, err)
		}
	}
	if l.r.Common != want.Common || l.r.ID() != want.ID() || l.r.GitDir == want.GitDir {
		t.Fatalf("%+v", l.r)
	}
	if _, err := Find(t.Context(), t.TempDir()); !errors.Is(err, ErrNotRepo) {
		t.Fatal(err)
	}
}

func TestBranchAndHead(t *testing.T) {
	both(t, func(t *testing.T, l *lab) {
		l.git(l.r.Root, "tag", "feat/x")
		if b, err := l.r.Branch(t.Context()); b != "feat/x" || err != nil {
			t.Fatal(b, err)
		}
		if h, err := l.r.Head(t.Context()); h != l.base || err != nil {
			t.Fatal(h, err)
		}
		if _, err := l.r.Resolve(t.Context(), "missing"); err == nil {
			t.Fatal("found a branch that does not exist")
		}
		l.git(l.r.Root, "checkout", "-q", "--detach")
		if b, err := l.r.Branch(t.Context()); b != "" || err != nil {
			t.Fatal(b, err)
		}
	})
}

func TestDefaultBranch(t *testing.T) {
	l := newLab(t, false)
	want := func(b string) {
		t.Helper()
		if got, err := l.r.DefaultBranch(t.Context()); got != b || err != nil {
			t.Fatalf("%q, %v, want %q", got, err, b)
		}
	}
	want("main")
	l.git(l.main, "update-ref", "refs/remotes/origin/develop", l.base)
	l.git(l.main, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop")
	want("")
	l.git(l.main, "branch", "develop")
	want("develop")
}

func TestWorkTree(t *testing.T) {
	both(t, func(t *testing.T, l *lab) {
		ctx := t.Context()
		tree := func() string {
			t.Helper()
			index, _ := os.ReadFile(l.r.GitDir + "/index")
			got, err := l.r.WorkTree(ctx)
			must(t, err)
			if after, _ := os.ReadFile(l.r.GitDir + "/index"); !bytes.Equal(index, after) {
				t.Fatal("the real index changed")
			}
			return got
		}
		start := tree()
		if want, _ := l.r.CommitTree(ctx, l.base); start != want {
			t.Fatal(start, want)
		}
		l.write(l.r.Root, "new", "x")
		untracked := tree()
		if untracked == start {
			t.Fatal("untracked file is invisible")
		}
		if clean, _ := l.r.Clean(ctx); clean {
			t.Fatal("untracked file does not make the directory dirty")
		}
		l.write(l.r.Root, ".gitignore", "new\n")
		ignoring := tree()
		l.write(l.r.Root, "new", "y")
		if tree() != ignoring {
			t.Fatal("ignored file changes the fingerprint")
		}
		l.commit(l.r.Root, "ignore")
		before := tree()
		path := filepath.Join(l.r.Root, "file")
		info, _ := os.Stat(path)
		l.write(l.r.Root, "file", "STARt\n")
		os.Chtimes(path, info.ModTime(), info.ModTime())
		if tree() == before {
			t.Fatal("change hidden by the file time")
		}
	})
}

func TestNestedRepoIsRejected(t *testing.T) {
	l := newLab(t, false)
	l.git(l.main, "init", "-q", "foreign-dir")
	l.write(l.main, "foreign-dir/a", "a")
	l.commit(filepath.Join(l.main, "foreign-dir"), "a")
	if _, err := l.r.WorkTree(t.Context()); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatal(err)
	}
	l.git(l.main, "add", "foreign-dir")
	if ok, err := l.r.HasSubmodules(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestNothingRunsFromWorkspace(t *testing.T) {
	both(t, func(t *testing.T, l *lab) {
		mark := filepath.Join(t.TempDir(), "executed")
		script := filepath.Join(l.r.Root, "bad.sh")
		must(t, os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+mark+"'\ncat\n"), 0o700))
		hooks := filepath.Join(l.r.Root, "hooks")
		os.Mkdir(hooks, 0o700)
		for _, h := range []string{"reference-transaction", "post-index-change", "pre-commit", "post-merge", "pre-merge-commit"} {
			must(t, os.Symlink(script, filepath.Join(hooks, h)))
		}
		l.git(l.r.Root, "config", "core.hooksPath", "hooks")
		l.git(l.r.Root, "config", "core.fsmonitor", script)
		l.git(l.r.Root, "config", "diff.bad.command", script)
		l.git(l.r.Root, "config", "diff.bad.textconv", script)
		l.write(l.r.Root, ".gitattributes", "* diff=bad\n")
		if p, err := l.r.HooksInWorkspace(t.Context()); p != "hooks" || err != nil {
			t.Fatal(p, err)
		}
		tree, err := l.r.WorkTree(t.Context())
		must(t, err)
		_, err = l.r.Clean(t.Context())
		must(t, err)
		_, err = l.r.Diff(t.Context(), l.base, tree, "")
		must(t, err)
		must(t, l.r.advance(t.Context(), "feat/x", l.base, l.base))
		if _, err := os.Stat(mark); err == nil {
			t.Fatal("a program from the workspace ran on the host")
		}
	})
}

func TestHooksPathOutside(t *testing.T) {
	l := newLab(t, false)
	for _, path := range []string{"", "/usr/local/hooks", l.main + "/.git/hooks", "~/hooks"} {
		if path != "" {
			l.git(l.main, "config", "core.hooksPath", path)
		}
		if p, err := l.r.HooksInWorkspace(t.Context()); p != "" || err != nil {
			t.Fatalf("%q: %q, %v", path, p, err)
		}
	}
}

func TestDiff(t *testing.T) {
	l := newLab(t, false)
	l.git(l.main, "config", "diff.noprefix", "true")
	l.git(l.main, "config", "color.ui", "always")
	l.git(l.main, "mv", "file", "é ñandu")
	c := l.commit(l.main, "name")
	d, err := l.r.Diff(t.Context(), l.base, c, "")
	must(t, err)
	if !slices.Equal(d.Files, []string{"file", "é ñandu"}) || strings.Contains(d.Text, "\x1b") || d.Stat == "" {
		t.Fatalf("%+v", d)
	}
	if !strings.Contains(d.Text, "a/file") {
		t.Fatalf("diff without prefixes: %s", d.Text)
	}
	d, err = l.r.Diff(t.Context(), c, c, "")
	must(t, err)
	if d.Text != "" || len(d.Files) != 0 {
		t.Fatalf("%+v", d)
	}
}

func TestDiffPrefix(t *testing.T) {
	l := newLab(t, false)
	l.write(l.r.Root, "file", "new\n")
	c := l.commit(l.r.Root, "x")
	d, err := l.r.Diff(t.Context(), l.base, c, "api")
	must(t, err)
	if !strings.Contains(d.Text, "--- a/api/file\n+++ b/api/file\n") || !slices.Equal(d.Files, []string{"file"}) {
		t.Fatalf("%+v", d)
	}
}

func TestBehindOriginAndIdentity(t *testing.T) {
	l := newLab(t, false)
	if behind, err := l.r.BehindOrigin(t.Context(), "main"); behind || err != nil {
		t.Fatal(behind, err)
	}
	l.write(l.main, "a", "a")
	c := l.commit(l.main, "a")
	l.git(l.main, "update-ref", "refs/remotes/origin/main", c)
	if behind, err := l.r.BehindOrigin(t.Context(), "main"); !behind || err != nil {
		t.Fatal(behind, err)
	}
	if n, e, err := l.r.Identity(t.Context()); n != "Test" || e != "test@example.com" || err != nil {
		t.Fatal(n, e, err)
	}
	os.Remove(filepath.Join(os.Getenv("HOME"), ".gitconfig"))
	if _, _, err := l.r.Identity(t.Context()); err == nil {
		t.Fatal("a missing author is not an error")
	}
}

func TestBundleHasOnlyTaskBranch(t *testing.T) {
	l := newLab(t, false)
	l.git(l.main, "branch", "secret")
	l.git(l.main, "tag", "v1")
	l.startAgent()
	if got := l.git(l.agent, "for-each-ref", "--format=%(refname)"); got != "refs/heads/feat/x" {
		t.Fatal(got)
	}
}

func TestImport(t *testing.T) {
	both(t, func(t *testing.T, l *lab) {
		l.startAgent()
		l.write(l.agent, "new", "agent\n")
		l.commit(l.agent, "step 1")
		l.write(l.agent, "file", "change\n")
		want := l.commit(l.agent, "step 2")
		l.write(l.r.Root, "new", "agent\n")
		l.write(l.r.Root, "file", "change\n")
		mainBefore := l.git(l.r.Root, "rev-parse", "main")
		file := l.bundle(l.base + "..feat/x")
		for range 2 {
			got, err := l.r.ImportBundle(t.Context(), "feat/x", file)
			if err != nil || got != want {
				t.Fatal(got, err)
			}
		}
		if h, _ := l.r.Head(t.Context()); h != want {
			t.Fatal(h)
		}
		if clean, err := l.r.Clean(t.Context()); !clean || err != nil {
			t.Fatal("the directory is not clean", err)
		}
		if l.git(l.r.Root, "rev-parse", "main") != mainBefore || strings.Contains(l.refs(), "refs/flow") {
			t.Fatalf("refs: %s", l.refs())
		}
	})
}

func TestImportRejects(t *testing.T) {
	cases := map[string]func(l *lab) string{
		"diverged history": func(l *lab) string {
			l.write(l.agent, "a", "a")
			l.commit(l.agent, "agent")
			file := l.bundle(l.base + "..feat/x")
			l.write(l.r.Root, "b", "b")
			l.commit(l.r.Root, "human")
			return file
		},
		"rewritten history": func(l *lab) string {
			l.git(l.agent, "commit", "-q", "--amend", "-m", "different start")
			return l.bundle("feat/x")
		},
		"submodule, also when removed later": func(l *lab) string {
			l.git(l.agent, "update-index", "--add", "--cacheinfo", "160000,"+l.base+",module")
			l.git(l.agent, "commit", "-q", "-m", "submodule")
			l.git(l.agent, "rm", "-q", "--cached", "module")
			l.git(l.agent, "commit", "-q", "-m", "already without")
			return l.bundle(l.base + "..feat/x")
		},
		"no task branch": func(l *lab) string {
			l.git(l.agent, "switch", "-q", "-c", "main")
			l.write(l.agent, "a", "a")
			l.commit(l.agent, "agent on main")
			return l.bundle(l.base + "..main")
		},
		".git file in the tree": func(l *lab) string {
			blob := l.git(l.agent, "hash-object", "-w", "file")
			cmd := exec.Command("git", "mktree")
			cmd.Dir, cmd.Stdin = l.agent, strings.NewReader("100644 blob "+blob+"\t.git\n")
			tree, err := cmd.Output()
			must(l.t, err)
			c := l.git(l.agent, "commit-tree", strings.TrimSpace(string(tree)), "-p", l.base, "-m", "bad")
			l.git(l.agent, "update-ref", "refs/heads/feat/x", c)
			return l.bundle(l.base + "..feat/x")
		},
		"garbage": func(l *lab) string {
			l.write(l.t.TempDir(), "x", "")
			file := filepath.Join(l.t.TempDir(), "bad.bundle")
			must(l.t, os.WriteFile(file, []byte("not a bundle"), 0o600))
			return file
		},
	}
	for name, make := range cases {
		t.Run(name, func(t *testing.T) {
			l := newLab(t, false)
			l.startAgent()
			file := make(l)
			before := l.refs()
			if got, err := l.r.ImportBundle(t.Context(), "feat/x", file); err == nil {
				t.Fatal("accepted", got)
			}
			if after := l.refs(); after != before {
				t.Fatalf("host refs changed:\n%s\n%s", before, after)
			}
		})
	}
}

func TestImportIgnoresAgentMain(t *testing.T) {
	l := newLab(t, false)
	l.startAgent()
	l.write(l.agent, "a", "a")
	want := l.commit(l.agent, "task")
	l.git(l.agent, "branch", "main")
	before := l.git(l.main, "rev-parse", "main")
	got, err := l.r.ImportBundle(t.Context(), "feat/x", l.bundle(l.base+"..feat/x", "main"))
	if err != nil || got != want || l.git(l.main, "rev-parse", "main") != before {
		t.Fatal(got, err, l.refs())
	}
}

func TestImportRollsBackWhenIndexLocked(t *testing.T) {
	l := newLab(t, false)
	l.startAgent()
	l.write(l.agent, "a", "a")
	l.commit(l.agent, "a")
	file := l.bundle(l.base + "..feat/x")
	before := l.refs()
	l.write(l.r.GitDir, "index.lock", "")
	if _, err := l.r.ImportBundle(t.Context(), "feat/x", file); err == nil {
		t.Fatal("import with a locked index")
	}
	if l.refs() != before {
		t.Fatal(l.refs())
	}
}

func TestMerge(t *testing.T) {
	both(t, func(t *testing.T, l *lab) {
		l.write(l.r.Root, "new", "x")
		c := l.commit(l.r.Root, "task")
		got, err := l.r.Merge(t.Context(), "main", l.base, c, "Merge branch 'feat/x'")
		must(t, err)
		if p := l.git(l.main, "rev-list", "--parents", "-1", "main"); p != got+" "+l.base+" "+c {
			t.Fatal(p)
		}
		if l.git(l.main, "log", "-1", "--format=%s", "main") != "Merge branch 'feat/x'" {
			t.Fatal("bad message")
		}
		for _, dir := range []string{l.main, l.r.Root} {
			if s := l.git(dir, "status", "--porcelain"); s != "" {
				t.Fatalf("%s: %s", dir, s)
			}
		}
		if _, err := l.r.Merge(t.Context(), "main", l.base, c, "x"); err == nil {
			t.Fatal("merge into a changed main")
		}
	})
}

func TestMergeConflict(t *testing.T) {
	both(t, func(t *testing.T, l *lab) {
		l.write(l.r.Root, "file", "task\n")
		c := l.commit(l.r.Root, "task")
		dir := l.main
		if !l.r.Linked() {
			dir = filepath.Join(filepath.Dir(l.main), "tmp")
			l.git(l.main, "worktree", "add", "-q", dir, "main")
		}
		l.write(dir, "file", "main\n")
		head := l.commit(dir, "main")
		if !l.r.Linked() {
			l.git(l.main, "worktree", "remove", dir)
		}
		before := l.refs()
		if err := l.r.CheckMerge(t.Context(), "main", head, c); !errors.Is(err, engine.ErrMergeConflict) {
			t.Fatal(err)
		}
		if _, err := l.r.Merge(t.Context(), "main", head, c, "x"); !errors.Is(err, engine.ErrMergeConflict) {
			t.Fatal(err)
		}
		if l.refs() != before {
			t.Fatal("the conflict changed refs")
		}
		if s := l.git(l.main, "status", "--porcelain"); s != "" {
			t.Fatalf("the conflict left changes: %s", s)
		}
	})
}

func TestMergeNeedsCleanBase(t *testing.T) {
	l := newLab(t, true)
	l.write(l.r.Root, "new", "x")
	c := l.commit(l.r.Root, "task")
	l.write(l.main, "wip", "x")
	if _, err := l.r.Merge(t.Context(), "main", l.base, c, "x"); err == nil {
		t.Fatal("merge into a dirty directory")
	}
	if err := l.r.CheckMerge(t.Context(), "main", l.base, c); err == nil || !strings.Contains(err.Error(), l.main) {
		t.Fatal(err)
	}
	if l.git(l.main, "rev-parse", "main") != l.base {
		t.Fatal("main changed")
	}
}

func TestRemoveWorktree(t *testing.T) {
	l := newLab(t, true)
	l.write(l.r.Root, "new", "x")
	if err := l.r.RemoveWorktree(t.Context()); err == nil {
		t.Fatal("an uncommitted file was removed")
	}
	os.Remove(filepath.Join(l.r.Root, "new"))
	l.write(l.main, ".git/info/exclude", "*.log\n")
	l.write(l.r.Root, "a.log", "x")
	must(t, l.r.RemoveWorktree(t.Context()))
	must(t, l.r.RemoveWorktree(t.Context()))
	if _, err := os.Stat(l.r.Root); err == nil || l.git(l.main, "rev-parse", "feat/x") != l.base {
		t.Fatal("the directory was left or the branch is gone")
	}
	l.git(l.main, "worktree", "add", "-q", l.r.Root, "feat/x")
	os.RemoveAll(l.r.Root)
	must(t, l.r.RemoveWorktree(t.Context()))
	if s := l.git(l.main, "worktree", "list"); strings.Contains(s, "feat/x") {
		t.Fatal(s)
	}
	main, _ := Find(t.Context(), l.main)
	if main.RemoveWorktree(t.Context()) == nil {
		t.Fatal("main directory")
	}
}
