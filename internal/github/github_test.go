package github

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeGH(t *testing.T, script string) (Client, func() string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "gh")
	log := filepath.Join(dir, "log")
	text := "#!/bin/sh\nprintf '%s\\n' \"$*|$GH_TOKEN$GITHUB_TOKEN\" >>'" + log + "'\n" + script + "\n"
	if err := os.WriteFile(bin, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	return Client{Bin: bin}, func() string {
		data, _ := os.ReadFile(log)
		return string(data)
	}
}

const repoA = `{"id":1,"name":"a","owner":{"login":"me"},"default_branch":"main","private":true,"permissions":{"push":true},"clone_url":"https://github.com/me/a.git"}`
const repoB = `{"id":2,"name":"b","owner":{"login":"org"},"default_branch":"dev","archived":true,"permissions":{"push":false},"clone_url":"https://github.com/org/b.git"}`

func TestRepositories(t *testing.T) {
	t.Setenv("GH_TOKEN", "secret")
	t.Setenv("GITHUB_TOKEN", "secret")
	c, log := fakeGH(t, `echo '[[`+repoA+`],[`+repoA+`,`+repoB+`]]'`)
	list, err := c.Repositories(t.Context())
	if err != nil || len(list) != 2 {
		t.Fatal(list, err)
	}
	if a := list[0]; a.FullName() != "me/a" || !a.CanPush || !a.Private || a.Archived || a.ID != 1 {
		t.Errorf("%+v", a)
	}
	if b := list[1]; b.CanPush || !b.Archived || b.DefaultBranch != "dev" {
		t.Errorf("%+v", b)
	}
	if got := log(); !strings.Contains(got, "--paginate --slurp user/repos?") || !strings.Contains(got, "organization_member") || strings.Contains(got, "secret") {
		t.Error(got)
	}
	c, _ = fakeGH(t, `echo '[[]]'`)
	if list, err := c.Repositories(t.Context()); err != nil || list == nil || len(list) != 0 {
		t.Error(list, err)
	}
}

func TestRepository(t *testing.T) {
	c, log := fakeGH(t, `echo '`+repoA+`'`)
	if r, err := c.Repository(t.Context(), "me/a"); err != nil || r.ID != 1 {
		t.Fatal(r, err)
	}
	for _, bad := range []string{"a", "me/a/b", "../x", "me/..", "-x/a", "me/a?x", ""} {
		if _, err := c.Repository(t.Context(), bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if strings.Count(log(), "\n") != 1 {
		t.Error("gh was called for a bad name")
	}
}

func TestErrors(t *testing.T) {
	for script, want := range map[string]error{
		`exit 4`: ErrNotLoggedIn,
		`echo 'gh: Bad credentials (HTTP 401)' >&2; exit 1`: ErrNotLoggedIn,
		`echo 'gh: Not Found (HTTP 404)' >&2; exit 1`:       ErrNotFound,
	} {
		c, _ := fakeGH(t, script)
		if _, err := c.Repository(t.Context(), "me/a"); !errors.Is(err, want) {
			t.Errorf("%s: %v", script, err)
		}
	}
	for script, want := range map[string]string{
		`echo 'error connecting to api.github.com' >&2; exit 1`: "error connecting",
		`echo '<html>'`:                  "unexpected",
		`echo '[[{"id":0,"name":"a"}]]'`: "incomplete",
		`echo '[[{"id":3,"name":"..","owner":{"login":"me"},"clone_url":"x"}]]'`: "incomplete",
	} {
		c, _ := fakeGH(t, script)
		if _, err := c.Repositories(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", script, err)
		}
	}
	if _, err := (Client{Bin: "no-such-gh"}).Repositories(t.Context()); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Error(err)
	}
	c, _ := fakeGH(t, `exec sleep 30`)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.Repositories(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
}

func TestCanPushWorkflows(t *testing.T) {
	for headers, want := range map[string]bool{
		`X-Oauth-Scopes: gist, repo, workflow\r\n`: true,
		`x-oauth-scopes: gist, repo\r\n`:           false,
		`X-Oauth-Scopes: \r\n`:                     false,
		`Server: github.com\r\n`:                   true,
	} {
		c, _ := fakeGH(t, `printf 'HTTP/2.0 200 OK\r\n`+headers+`\r\n{"bio":"X-Oauth-Scopes: none"}'`)
		if got, err := c.CanPushWorkflows(t.Context()); got != want || err != nil {
			t.Errorf("%s: %v %v", headers, got, err)
		}
	}
	c, _ := fakeGH(t, "exit 4")
	if _, err := c.CanPushWorkflows(t.Context()); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatal(err)
	}
}
