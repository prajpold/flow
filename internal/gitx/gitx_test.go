package gitx

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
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

func newLab(t *testing.T) *lab {
	t.Helper()
	isolate(t)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	l := &lab{t: t, main: filepath.Join(tmp, "project"), agent: filepath.Join(tmp, "agent")}
	os.Mkdir(l.main, 0o700)
	l.git(l.main, "init", "-q", "-b", "main")
	l.write(l.main, "file", "start\n")
	l.base = l.commit(l.main, "start")
	l.git(l.main, "switch", "-q", "-c", "feat/x")
	dir := filepath.Join(tmp, "task.git")
	l.git(tmp, "init", "-q", "--bare", dir)
	l.r = Bare(dir, Remote{})
	l.load(l.base)
	must(t, l.r.CreateBranch(t.Context(), "feat/x", l.base))
	l.git(dir, "update-ref", "refs/remotes/origin/main", l.base)
	return l
}

func (l *lab) load(commit string) string {
	l.t.Helper()
	l.git(l.r.Dir, "fetch", "-q", "--no-write-fetch-head", l.main, commit)
	return commit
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
	must(l.t, l.r.Bundle(l.t.Context(), &b, "refs/heads/feat/x"))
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

func (l *lab) refs() string { return l.git(l.r.Dir, "for-each-ref") }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDiff(t *testing.T) {
	l := newLab(t)
	l.git(l.r.Dir, "config", "diff.noprefix", "true")
	l.git(l.r.Dir, "config", "color.ui", "always")
	l.git(l.main, "mv", "file", "é ñandu")
	c := l.load(l.commit(l.main, "name"))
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
	l := newLab(t)
	l.write(l.main, "file", "new\n")
	c := l.load(l.commit(l.main, "x"))
	d, err := l.r.Diff(t.Context(), l.base, c, "api")
	must(t, err)
	if !strings.Contains(d.Text, "--- a/api/file\n+++ b/api/file\n") || !slices.Equal(d.Files, []string{"file"}) {
		t.Fatalf("%+v", d)
	}
}

func TestIdentity(t *testing.T) {
	isolate(t)
	t.Setenv("GIT_AUTHOR_NAME", "other")
	if n, e, err := Identity(t.Context()); n != "Test" || e != "test@example.com" || err != nil {
		t.Fatal(n, e, err)
	}
	os.Remove(filepath.Join(os.Getenv("HOME"), ".gitconfig"))
	if _, _, err := Identity(t.Context()); err == nil || !strings.Contains(err.Error(), "git config --global") {
		t.Fatal("a missing author is not an error")
	}
}

func TestBundleHasOnlyTaskBranch(t *testing.T) {
	l := newLab(t)
	l.git(l.r.Dir, "branch", "secret", "feat/x")
	l.git(l.r.Dir, "tag", "v1", "feat/x")
	l.startAgent()
	if got := l.git(l.agent, "for-each-ref", "--format=%(refname)"); got != "refs/heads/feat/x" {
		t.Fatal(got)
	}
}

func TestImport(t *testing.T) {
	l := newLab(t)
	l.startAgent()
	l.write(l.agent, "new", "agent\n")
	l.commit(l.agent, "step 1")
	l.write(l.agent, "file", "change\n")
	want := l.commit(l.agent, "step 2")
	file := l.bundle(l.base + "..feat/x")
	for range 2 {
		got, err := l.r.ImportBundle(t.Context(), "feat/x", file)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	if h, _ := l.r.Resolve(t.Context(), "feat/x"); h != want {
		t.Fatal(h)
	}
	if h, _ := l.r.OriginHead(t.Context(), "main"); h != l.base || strings.Contains(l.refs(), "refs/flow") {
		t.Fatalf("refs: %s", l.refs())
	}
}

func TestTwoTasksImportAtOnce(t *testing.T) {
	l := newLab(t)
	l.startAgent()
	must(t, l.r.CreateBranch(t.Context(), "feat/y", l.base))
	l.write(l.agent, "x", "x")
	l.commit(l.agent, "x")
	x := l.bundle(l.base + "..feat/x")
	l.git(l.agent, "switch", "-q", "-c", "feat/y", l.base)
	l.write(l.agent, "y", "y")
	l.commit(l.agent, "y")
	y := l.bundle(l.base + "..feat/y")
	errs := make(chan error, 2)
	for branch, file := range map[string]string{"feat/x": x, "feat/y": y} {
		go func() {
			_, err := l.r.ImportBundle(t.Context(), branch, file)
			errs <- err
		}()
	}
	must(t, errors.Join(<-errs, <-errs))
	for branch, want := range map[string]string{"feat/x": "file\nx", "feat/y": "file\ny"} {
		if got := l.git(l.r.Dir, "ls-tree", "--name-only", branch); got != want {
			t.Fatalf("%s: %q", branch, got)
		}
	}
}

func TestImportRejects(t *testing.T) {
	cases := map[string]func(l *lab) string{
		"diverged history": func(l *lab) string {
			l.write(l.agent, "a", "a")
			l.commit(l.agent, "agent")
			file := l.bundle(l.base + "..feat/x")
			l.write(l.main, "b", "b")
			l.git(l.r.Dir, "update-ref", "refs/heads/feat/x", l.load(l.commit(l.main, "human")))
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
		"garbage": func(l *lab) string {
			l.write(l.t.TempDir(), "x", "")
			file := filepath.Join(l.t.TempDir(), "bad.bundle")
			must(l.t, os.WriteFile(file, []byte("not a bundle"), 0o600))
			return file
		},
	}
	for name, make := range cases {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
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

func TestImportRejectsBadTrees(t *testing.T) {
	for _, name := range []string{".git", ".GIT", "git~1", ".g\u200cit", ".", "..", "a/b"} {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q nested %v", name, nested), func(t *testing.T) {
				l := newLab(t)
				l.startAgent()
				write := func(kind, content string) string {
					cmd := exec.Command("git", "hash-object", "-t", kind, "-w", "--stdin", "--literally")
					cmd.Dir, cmd.Stdin = l.agent, strings.NewReader(content)
					out, err := cmd.Output()
					must(t, err)
					return strings.TrimSpace(string(out))
				}
				entry := func(mode, name, id string) string {
					raw, err := hex.DecodeString(id)
					must(t, err)
					return mode + " " + name + "\x00" + string(raw)
				}
				tree := write("tree", entry("100644", name, write("blob", "x")))
				if nested {
					tree = write("tree", entry("40000", "dir", tree))
				}
				bad := l.git(l.agent, "commit-tree", tree, "-p", l.base, "-m", "bad")
				hidden := l.git(l.agent, "commit-tree", l.base+"^{tree}", "-p", bad, "-m", "looks clean")
				l.git(l.agent, "update-ref", "refs/heads/feat/x", hidden)
				before := l.refs()
				if got, err := l.r.ImportBundle(t.Context(), "feat/x", l.bundle(l.base+"..feat/x")); err == nil || !strings.Contains(err.Error(), "rejected objects") {
					t.Fatal(got, err)
				}
				if after := l.refs(); after != before {
					t.Fatalf("host refs changed:\n%s\n%s", before, after)
				}
			})
		}
	}
}

func TestImportIgnoresAgentMain(t *testing.T) {
	l := newLab(t)
	l.startAgent()
	l.write(l.agent, "a", "a")
	want := l.commit(l.agent, "task")
	l.git(l.agent, "branch", "main")
	got, err := l.r.ImportBundle(t.Context(), "feat/x", l.bundle(l.base+"..feat/x", "main"))
	if err != nil || got != want || strings.Contains(l.refs(), "refs/heads/main") {
		t.Fatal(got, err, l.refs())
	}
}

func TestBranches(t *testing.T) {
	l := newLab(t)
	ctx := t.Context()
	for name, want := range map[string]bool{"feat/x": true, "main": true, "feat/new": false} {
		if taken, err := l.r.BranchTaken(ctx, name); taken != want || err != nil {
			t.Error(name, taken, err)
		}
	}
	if err := l.r.CreateBranch(ctx, "feat/x", l.base); err == nil {
		t.Fatal("created a branch twice")
	}
	must(t, l.r.DeleteBranch(ctx, "feat/x", l.base))
	if _, err := l.r.Resolve(ctx, "feat/x"); err == nil {
		t.Fatal("the branch is still there")
	}
}

func TestSubmodulesAndHostConfig(t *testing.T) {
	l := newLab(t)
	ctx := t.Context()
	if found, err := l.r.HasSubmodules(ctx, l.base); found || err != nil {
		t.Fatal(found, err)
	}
	l.git(l.main, "update-index", "--add", "--cacheinfo", "160000,"+l.base+",a/module")
	l.git(l.main, "commit", "-q", "-m", "submodule")
	if found, err := l.r.HasSubmodules(ctx, l.load(l.git(l.main, "rev-parse", "HEAD"))); !found || err != nil {
		t.Fatal(found, err)
	}
	if out, err := l.r.run(ctx, "config", "--get", "user.name"); err == nil {
		t.Fatal("the bare repository uses the configuration of the host:", out)
	}
}

func TestExists(t *testing.T) {
	l := newLab(t)
	l.write(l.main, "src/[a].txt", "text")
	l.write(l.main, "big", strings.Repeat("x", maxFile+1))
	must(t, os.Symlink("big", filepath.Join(l.main, "link")))
	c := l.load(l.commit(l.main, "files"))
	for name, want := range map[string]bool{"src/[a].txt": true, "big": true, "link": true, "src": false, "src/a.txt": false, "gone": false} {
		if got, err := l.r.Exists(t.Context(), c, name); err != nil || got != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if got, err := l.r.Exists(t.Context(), l.base, "big"); err != nil || got {
		t.Error("a file of a later commit exists", err)
	}
}
