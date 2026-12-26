package gitx

import (
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/github"
)

type hub struct {
	*lab
	remote string
	repo   Repo
}

func newHub(t *testing.T) *hub {
	t.Helper()
	l := newLab(t)
	h := &hub{lab: l, remote: filepath.Join(filepath.Dir(l.main), "hub.git")}
	l.git(l.main, "clone", "-q", "--bare", l.main, h.remote)
	l.git(h.remote, "symbolic-ref", "HEAD", "refs/heads/main")
	repo, base, err := Clone(t.Context(), filepath.Join(filepath.Dir(l.main), "bare"), Remote{URL: h.remote})
	if err != nil || base != "main" {
		t.Fatal(base, err)
	}
	h.repo = repo
	return h
}

func (h *hub) task(parent, file, text string) string {
	h.t.Helper()
	h.git(h.main, "fetch", "-q", h.repo.Dir, parent)
	h.git(h.main, "checkout", "-q", "--detach", parent)
	h.write(h.main, file, text)
	c := h.commit(h.main, "task "+file)
	h.git(h.repo.Dir, "fetch", "-q", h.main, c)
	return c
}

func (h *hub) upstream(file, text string) string {
	h.t.Helper()
	h.git(h.main, "fetch", "-q", h.remote, "main")
	h.git(h.main, "checkout", "-q", "--detach", "FETCH_HEAD")
	h.write(h.main, file, text)
	c := h.commit(h.main, "upstream "+file)
	h.git(h.main, "push", "-q", h.remote, c+":refs/heads/main")
	return c
}

func (h *hub) hook(text string) {
	h.t.Helper()
	path := filepath.Join(h.remote, "hooks", "pre-receive")
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho '"+text+"' >&2\nexit 1\n"), 0o700); err != nil {
		h.t.Fatal(err)
	}
}

func TestCloneAndFetch(t *testing.T) {
	h := newHub(t)
	ctx := t.Context()
	if refs := h.git(h.repo.Dir, "for-each-ref", "--format=%(refname)"); refs != "refs/remotes/origin/feat/x\nrefs/remotes/origin/main" {
		t.Fatal(refs)
	}
	h.git(h.repo.Dir, "update-ref", "refs/heads/feat/mine", h.base)
	next := h.upstream("file", "changed\n")
	h.git(h.remote, "branch", "-D", "feat/x")
	h.git(h.remote, "tag", "v1", next)
	if head, err := h.repo.UpdateBase(ctx, "main"); head != next || err != nil {
		t.Fatal(head, err)
	}
	if refs := h.git(h.repo.Dir, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/feat/mine\nrefs/remotes/origin/main" {
		t.Fatal(refs)
	}
	if _, err := h.repo.UpdateBase(ctx, "gone"); err == nil || !strings.Contains(err.Error(), "no branch gone on GitHub") {
		t.Fatal(err)
	}
	if text, _ := os.ReadFile(filepath.Join(h.repo.Dir, "config")); strings.Contains(string(text), h.remote) {
		t.Fatal("the address was saved in the repository")
	}
}

func TestFailedCloneLeavesNothing(t *testing.T) {
	h := newHub(t)
	empty := filepath.Join(t.TempDir(), "empty.git")
	h.git(h.main, "init", "-q", "--bare", empty)
	for _, url := range []string{empty, filepath.Join(t.TempDir(), "missing")} {
		dir := filepath.Join(t.TempDir(), "clone")
		if _, _, err := Clone(t.Context(), dir, Remote{URL: url}); err == nil {
			t.Error("cloned", url)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Error("left", dir)
		}
	}
}

func TestMergeAndPush(t *testing.T) {
	h := newHub(t)
	ctx := t.Context()
	commit := h.task(h.base, "new", "x\n")
	up := h.upstream("other", "y\n")
	base, err := h.repo.UpdateBase(ctx, "main")
	if err != nil || base != up {
		t.Fatal(base, err)
	}
	if err := h.repo.CheckMerge(ctx, base, commit); err != nil {
		t.Fatal(err)
	}
	merged, err := h.repo.Merge(ctx, "main", base, commit, "Merge branch 'feat/x'")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.git(h.remote, "log", "-1", "--format=%H %P", "main"); got != merged+" "+up+" "+commit {
		t.Fatal(got)
	}
	if files := h.git(h.remote, "ls-tree", "--name-only", "main"); files != "file\nnew\nother" {
		t.Fatal(files)
	}
	if head, err := h.repo.OriginHead(ctx, "main"); head != merged || err != nil {
		t.Fatal(head, err)
	}

	again := h.task(merged, "late", "x\n")
	moved := h.upstream("other", "z\n")
	if _, err := h.repo.Merge(ctx, "main", merged, again, "x"); !errors.Is(err, engine.ErrBaseMoved) {
		t.Fatal(err)
	}
	conflict := h.task(merged, "other", "conflict\n")
	base, err = h.repo.UpdateBase(ctx, "main")
	if err != nil || base != moved {
		t.Fatal(base, err)
	}
	if err := h.repo.CheckMerge(ctx, base, conflict); !errors.Is(err, engine.ErrMergeConflict) {
		t.Fatal(err)
	}
	if _, err := h.repo.Merge(ctx, "main", base, conflict, "x"); !errors.Is(err, engine.ErrMergeConflict) {
		t.Fatal(err)
	}
	if head := h.git(h.remote, "rev-parse", "main"); head != moved {
		t.Fatal("a refused merge changed the remote:", head)
	}

	for text, check := range map[string]func(error) bool{
		"error: GH006: Protected branch update failed for refs/heads/main.":   func(err error) bool { return errors.Is(err, engine.ErrProtected) },
		"error: GH013: Repository rule violations found for refs/heads/main.": func(err error) bool { return errors.Is(err, engine.ErrProtected) },
		"refusing to allow an OAuth App to create or update workflow without `workflow` scope": func(err error) bool {
			return err != nil && strings.Contains(err.Error(), "flow login github")
		},
		"some other reason": func(err error) bool { return err != nil && strings.Contains(err.Error(), "some other reason") },
	} {
		h.hook(text)
		if _, err := h.repo.Merge(ctx, "main", moved, again, "x"); !check(err) {
			t.Errorf("%s: %v", text, err)
		}
	}
	if head, _ := h.repo.OriginHead(ctx, "main"); head != moved {
		t.Fatal("a refused push moved the local copy of main")
	}
}

func TestPushBranch(t *testing.T) {
	h := newHub(t)
	commit := h.task(h.base, "new", "x\n")
	if err := h.repo.Push(t.Context(), commit, "feat/new"); err != nil {
		t.Fatal(err)
	}
	if got := h.git(h.remote, "rev-parse", "feat/new"); got != commit {
		t.Fatal(got)
	}
	if err := h.repo.Push(t.Context(), h.base, "feat/new"); !errors.Is(err, engine.ErrBaseMoved) {
		t.Fatal(err)
	}
}

func TestCompareURL(t *testing.T) {
	r := Bare("/x", Remote{URL: "https://github.com/me/api.git"})
	if got := r.CompareURL("main", "feat/a b#1"); got != "https://github.com/me/api/compare/main...feat/a%20b%231?expand=1" {
		t.Fatal(got)
	}
}

func TestCredentialsFromGH(t *testing.T) {
	h := newHub(t)
	execPath := h.git(h.main, "--exec-path")
	backend := &cgi.Handler{
		Path: filepath.Join(execPath, "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + filepath.Dir(h.remote), "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=me"},
	}
	var refused atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, _ := r.BasicAuth(); password != "gh-secret" {
			refused.Add(1)
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer server.Close()

	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$1 $2\" = 'auth git-credential' ] || exit 1\n[ \"$3\" = get ] || exit 0\n[ -z \"$GH_TOKEN\" ] && echo username=me && echo password=gh-secret\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_TOKEN", "other")
	h.git(h.main, "config", "--global", "credential.helper", "!echo password=wrong; false")
	h.git(h.main, "config", "--global", "url.ssh://nowhere/.insteadOf", server.URL)

	remote := Remote{URL: server.URL + "/hub.git", Helper: "!gh auth git-credential"}
	repo, base, err := Clone(t.Context(), filepath.Join(t.TempDir(), "clone"), remote)
	if err != nil || base != "main" || refused.Load() == 0 {
		t.Fatal(base, refused.Load(), err)
	}
	if err := repo.Push(t.Context(), h.base, "feat/http"); err != nil {
		t.Fatal(err)
	}
	remote.Helper = "!false"
	if _, _, err := Clone(t.Context(), filepath.Join(t.TempDir(), "clone"), remote); !errors.Is(err, github.ErrNotLoggedIn) {
		t.Fatal("cloned without a login:", err)
	}
}
