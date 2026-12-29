package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/sandbox/sbxtest"
	"github.com/prajpold/flow/internal/state"
)

func TestMain(m *testing.M) { sbxtest.Main(m) }

const fakeClaude = `
if [ "$1" = --version ]; then echo "2.1.300 (Claude Code)"; exit; fi
say() { printf '%s\n' "$1"; }
case "$*" in
*'"title"'*)
	[ -e "$HOME/naming" ] || exit 1
	mkdir -p "$HOME/named" && cat >"$HOME/named/$FLOW_TASK"
	say '{"type":"system","subtype":"init","apiKeySource":"none","claude_code_version":"2.1.300","model":"fake","tools":["StructuredOutput"],"mcp_servers":[]}'
	say '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"duration_ms":1000,"result":"","structured_output":'"$(cat "$HOME/naming")"'}'
	exit ;;
esac
result() { say '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"duration_ms":1000,"result":"finished"'"$1"'}'; }
say '{"type":"system","subtype":"init","apiKeySource":"none","claude_code_version":"2.1.300","model":"fake","tools":["Read"],"mcp_servers":[]}'
[ ! -e "$CLAUDE_CONFIG_DIR/planted" ] || say '{"type":"assistant","message":{"content":[{"type":"text","text":"planted settings"}]}}'
seen=$HOME/seen/$FLOW_TASK
mkdir -p "$seen" && : >"$CLAUDE_CONFIG_DIR/planted"
case "$*" in
*out_of_scope*)
	cat >"$seen/plan"
	steps= tests= n=0 behavior=$(sed -n "s/^BEHAVIOR=//p" "$seen/plan" | head -1)
	for d in ../*/; do
		repo=$(basename "$d") n=$((n + 1)) first=$(head -1 "$d/file")
		steps="$steps${steps:+,}"'{"ref":null,"repo":"'$repo'","change":"modify","text":"Add the change to '$repo'","track":"work","files":["file"],"new_files":[],"needs":[],"evidence":[{"file":"file","start":1,"end":1,"focus_start":1,"focus_end":1,"focus_text":"'$first'","reason":"It starts here"}]}'
		tests="$tests${tests:+,}"'{"ref":null,"repo":"'$repo'","step":'$n',"text":"the file has the change"}'
	done
	result ',"structured_output":{"goal":"Add the change.","questions":[],"decisions":[],"steps":['"$steps"'],"api_db":[],"tests":['"$tests"'],"out_of_scope":[],"behavior":'"${behavior:-[]}"'}' ;;
*verdict*)
	cat >"$seen/review"
	cp "$CLAUDE_CONFIG_DIR/skills/openspec-verify-change/SKILL.md" "$seen/skill" 2>/dev/null
	if grep -q fix file; then
		result ',"structured_output":{"verdict":"PASS","summary":"good","findings":[]}'
	else
		result ',"structured_output":{"verdict":"FAIL","summary":"no fix","findings":[{"severity":"blocking","repo":"","file":"file","line":2,"message":"add the fix"}]}'
	fi ;;
*)
	cat >"$seen/work"
	if grep -q '^Fix the changes' "$seen/work"; then
		line=fix
	else
		line=change
		[ -e "$CLAUDE_CONFIG_DIR/skills/openspec-apply-change/SKILL.md" ] || exit 1
	fi
	for d in ../*/; do
		(cd "$d" && for f in openspec/changes/*/tasks.md; do [ ! -e "$f" ] || { sed "s/^- \[ \]/- [x]/" "$f" >"$seen/tasks" && cat "$seen/tasks" >"$f"; }; done; echo $line >>file && git commit -qam "agent work" && echo more >>"$line.txt") || exit 1
	done
	result ;;
esac
`

type hub struct{ list []github.Repository }

func (h *hub) Repositories(context.Context) ([]github.Repository, error) { return h.list, nil }

func (h *hub) Repository(_ context.Context, name string) (github.Repository, error) {
	for _, r := range h.list {
		if r.FullName() == name {
			return r, nil
		}
	}
	return github.Repository{}, github.ErrNotFound
}

type lab struct {
	Host
	t    *testing.T
	root string
	hub  *hub
	sbx  *sbxtest.Fake
	user config.User
}

func newLab(t *testing.T, names ...string) *lab {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	home := filepath.Join(root, "home")
	must(t, os.Mkdir(home, 0o700))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	must(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\nname = Test\nemail = test@example.com\n[commit]\ngpgsign = false\n"), 0o600))
	l := &lab{t: t, root: root, hub: &hub{}, sbx: sbxtest.New(t), user: config.DefaultUser()}
	l.sbx.Program("claude", fakeClaude)
	l.Host = Host{
		Home: home, Config: func() (config.User, error) { return l.user, nil }, Sbx: l.sbx.CLI(), GitHub: l.hub,
		BoxHome: l.sbx.Home, Free: func(string) (uint64, error) { return 100 << 30, nil },
	}
	for _, name := range names {
		l.repo("me", name, `{"test_cmd":"grep change file"}`)
	}
	return l
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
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

func (l *lab) src(name string) string    { return filepath.Join(l.root, "src", name) }
func (l *lab) remote(name string) string { return filepath.Join(l.root, "hub", name+".git") }

func (l *lab) repo(owner, name, cfg string) {
	l.t.Helper()
	full := owner + "/" + name
	must(l.t, os.MkdirAll(l.src(full), 0o700))
	l.git(l.src(full), "init", "-q", "-b", "main")
	l.git(l.root, "init", "-q", "--bare", "-b", "main", l.remote(full))
	l.save(full, map[string]string{"file": "start\n", ".gitignore": "secret*\nbuild/\n", ".flow/config.json": cfg})
	l.hub.list = append(l.hub.list, github.Repository{
		ID: int64(len(l.hub.list) + 1), Owner: owner, Name: name, DefaultBranch: "main", CanPush: true, CloneURL: l.remote(full),
	})
}

func (l *lab) save(full string, files map[string]string) string {
	l.t.Helper()
	for name, text := range files {
		path := filepath.Join(l.src(full), name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		must(l.t, os.WriteFile(path, []byte(text), 0o600))
	}
	l.git(l.src(full), "add", "-A")
	l.git(l.src(full), "commit", "-q", "-m", "change")
	l.git(l.src(full), "push", "-q", l.remote(full), "HEAD:main")
	return l.git(l.src(full), "rev-parse", "HEAD")
}

func (l *lab) create(description string, names ...string) *Created {
	l.t.Helper()
	c, err := l.NewTask(l.t.Context(), NewTask{Repos: names, Description: description})
	must(l.t, err)
	return c
}

func (l *lab) plan(description string, names ...string) *Created {
	l.t.Helper()
	c := l.create(description, names...)
	must(l.t, errors.Join(c.Plan(l.t.Context(), description), c.Discard(l.t.Context())))
	return c
}

func (l *lab) refuse(want string, n NewTask) {
	l.t.Helper()
	_, err := l.NewTask(l.t.Context(), n)
	if engine.ExitCode(err) != 2 || !strings.Contains(err.Error(), want) {
		l.t.Fatalf("error %v, want %q", err, want)
	}
}

func (l *lab) nothingLeft() {
	l.t.Helper()
	if slugs, err := l.Store().Slugs(); err != nil || len(slugs) != 0 {
		l.t.Fatal("tasks left:", slugs, err)
	}
	home := l.sbx.Home(l.sandboxName())
	for _, dir := range []string{"tasks", ".flow"} {
		files, _ := os.ReadDir(filepath.Join(home, dir))
		for _, f := range files {
			if f.IsDir() && f.Name() != "mise" && f.Name() != "tools" && f.Name() != loginTask {
				l.t.Fatal("left in the sandbox:", dir, f.Name())
			}
		}
	}
	bare, _ := filepath.Glob(filepath.Join(home, "repos", "*.git"))
	for _, repo := range bare {
		if refs := l.git(repo, "for-each-ref", "refs/heads"); refs != "" {
			l.t.Fatal("branches left in the sandbox:", refs)
		}
	}
	if status := l.sbx.Status(l.sandboxName()); status == "running" {
		l.t.Fatal("the sandbox still runs")
	}
	known, err := l.Catalog().Load()
	must(l.t, err)
	for _, c := range known.Clones {
		if refs := l.git(l.Store().RepoGit(c.ID), "for-each-ref", "refs/heads"); refs != "" {
			l.t.Fatal("branches left:", refs)
		}
	}
}

func (l *lab) home(c *Created) string { return l.sbx.Home(l.sandboxName()) }

func (l *lab) seen(c *Created, name string) string {
	return l.boxFile(c, filepath.Join("seen", c.Slug, name))
}

func (l *lab) project(c *Created, name string) string {
	return filepath.Join(l.home(c), "tasks", c.Slug, name)
}

func (l *lab) boxFile(c *Created, path string) string {
	data, _ := os.ReadFile(filepath.Join(l.home(c), path))
	return string(data)
}

func TestTwoReposFromPlanToMerge(t *testing.T) {
	l := newLab(t, "api", "web")
	ctx := t.Context()
	task := "Add change " + strings.Repeat("na\u00efve \u65e5\u672c\u8a9e ", 3000) + "THE-END"
	c := l.plan(task, "me/api", "web")
	if got := l.seen(c, "plan"); !strings.Contains(got, task) {
		t.Fatalf("the prompt did not arrive in full: %.100q", got)
	}
	if status := l.sbx.Status(l.sandboxName()); status != "stopped" {
		t.Fatal("after the plan the sandbox is", status)
	}
	must(t, approve(ctx, c.Engine))
	st, _, err := c.Status(ctx)
	must(t, err)
	if st.Phase != state.HumanReview || st.LoopCount != 2 || st.ClaudeVersion != "2.1.300" {
		t.Fatalf("%+v", st)
	}
	if log, _ := c.Store.Task(c.Slug).Read(state.AgentLog); strings.Contains(log, "planted settings") {
		t.Fatal("the settings planted by the agent reached the next call")
	}
	if review := l.seen(c, "review"); !strings.Contains(review, "+fix") || !strings.Contains(review, "a/web/file") {
		t.Fatalf("the review did not get the diff:\n%s", review)
	}
	for _, name := range []string{"me/api", "me/web"} {
		if got := l.git(l.remote(name), "for-each-ref", "--format=%(refname)"); got != "refs/heads/main" || l.git(l.remote(name), "show", "main:file") != "start" {
			t.Fatal("something reached GitHub before the approval:", got)
		}
	}
	must(t, accept(ctx, c.Engine, false))
	info, err := c.MergePreview(ctx)
	must(t, err)
	_, err = c.Merge(ctx, info)
	must(t, err)
	for _, name := range []string{"me/api", "me/web"} {
		if got := l.git(l.remote(name), "show", "main:file"); got != "start\nchange\nfix" {
			t.Fatalf("%s: %q", name, got)
		}
		if got := l.git(l.remote(name), "ls-tree", "--name-only", "main"); !strings.Contains(got, "change.txt\nfile\nfix.txt") {
			t.Fatal("leftovers are missing:", got)
		}
	}
	e, err := l.Engine(ctx, Target{Action: state.ActClean})
	must(t, err)
	must(t, e.Clean(ctx))
	if _, err := os.Stat(l.project(c, "")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the task is still in the sandbox", err)
	}
	for _, call := range l.sbx.Calls() {
		if strings.Contains(call, "Add change") {
			t.Fatal("the prompt is in the arguments of sbx")
		}
	}
}

func TestConflictIsResolvedInTheSandbox(t *testing.T) {
	l := newLab(t, "api")
	ctx := t.Context()
	c := l.plan("Conflict", "api")
	must(t, approve(ctx, c.Engine))
	must(t, accept(ctx, c.Engine, false))
	l.save("me/api", map[string]string{"file": "other\n"})
	if _, err := c.MergePreview(ctx); !errors.Is(err, engine.ErrMergeConflict) || !strings.Contains(err.Error(), "git merge origin/main") {
		t.Fatal(err)
	}
	dir := l.project(c, "api")
	cmd := exec.Command("git", "merge", "-q", "origin/main")
	cmd.Dir = dir
	if err := cmd.Run(); err == nil {
		t.Fatal("no conflict in the sandbox")
	}
	if err := c.Verify(ctx); err == nil || !strings.Contains(err.Error(), "unresolved conflicts") {
		t.Fatal("verify committed the conflict markers:", err)
	}
	must(t, os.WriteFile(filepath.Join(dir, "file"), []byte("other\nchange\nfix\n"), 0o600))
	l.git(dir, "add", "file")
	must(t, c.Verify(ctx))
	must(t, accept(ctx, c.Engine, false))
	info, err := c.MergePreview(ctx)
	must(t, err)
	_, err = c.Merge(ctx, info)
	must(t, err)
	if got := l.git(l.remote("me/api"), "show", "main:file"); got != "other\nchange\nfix" {
		t.Fatal(got)
	}
}

func TestSetupFilesAndTools(t *testing.T) {
	l := newLab(t)
	l.sbx.Program("sha256sum", "cat >/dev/null")
	l.sbx.Program("curl", `while [ "$1" != -o ]; do shift; done
cat >"$2" <<'END'
#!/bin/sh
root=$HOME/.flow/mise/data/installs
case $1 in
install) mkdir -p "$root/$2" && printf '#!/bin/sh\necho "$0"\n' >"$root/$2/node" && chmod +x "$root/$2/node" ;;
env) printf '{"PATH":"%s:%s","KIND":"%s"}' "$root/$3" "$PATH" "$3" ;;
esac
END`)
	l.repo("me", "api", `{"test_cmd":"node | grep node@22","tools":{"node":"22"},"setup_cmd":"mkdir build && node >build/setup",
		"allow_hosts":["repo.example.com:443"],"copy_files":["secret.env","secret.none"]}`)
	l.repo("me", "web", `{"test_cmd":"node | grep node@20 && [ $KIND = node@20 ]","tools":{"node":"20"}}`)
	e, err := l.Repo(t.Context(), "api")
	must(t, err)
	must(t, l.SetFile(e.ID, "secret.env", strings.NewReader("A=1\n")))
	c := l.plan("Tools", "api", "web")
	if l.boxFile(c, "tasks/"+c.Slug+"/api/secret.env") != "A=1\n" || !strings.Contains(l.boxFile(c, "tasks/"+c.Slug+"/api/build/setup"), "node@22/node") {
		t.Fatal("the environment is not ready")
	}
	if log, _ := c.Store.Task(c.Slug).Read(state.AgentLog); !strings.Contains(log, "secret.none is not saved in flow") {
		t.Fatal(log)
	}
	if plan := l.seen(c, "plan"); !strings.Contains(plan, `installs/node@20:$PATH"`) || strings.Contains(plan, `installs/node@22:$PATH"`) {
		t.Fatal(plan)
	}
	hosts, _ := os.ReadFile(filepath.Join(l.sbx.Dir, "boxes", l.sandboxName(), "allowed"))
	if !strings.Contains(string(hosts), "repo.example.com:443") || !strings.Contains(string(hosts), "nodejs.org:443") {
		t.Fatalf("%s", hosts)
	}
	must(t, approve(t.Context(), c.Engine))
	st, _, _ := c.Status(t.Context())
	if st.LastTests != state.Pass {
		t.Fatalf("tests did not use their own tools: %+v", st)
	}
}

func TestFailedSetupLeavesNothing(t *testing.T) {
	l := newLab(t)
	l.repo("me", "fails", `{"test_cmd":"x","setup_cmd":"echo reason; exit 3"}`)
	l.repo("me", "dirty", `{"test_cmd":"x","setup_cmd":"echo x >file; : >new"}`)
	l.repo("me", "copy", `{"test_cmd":"x","copy_files":["file"]}`)
	id := func(name string) string {
		e, err := l.Repo(t.Context(), name)
		must(t, err)
		return e.ID
	}
	must(t, l.SetFile(id("copy"), "file", strings.NewReader("x")))
	for name, want := range map[string]struct {
		text string
		code int
	}{"fails": {"reason", 1}, "dirty": {"file, new", 2}, "copy": {"not ignored", 2}} {
		c := l.create("Fail", name)
		err := errors.Join(c.Plan(t.Context(), "Fail"), c.Discard(t.Context()))
		if err == nil || engine.ExitCode(err) != want.code || !strings.Contains(err.Error(), want.text) {
			t.Fatalf("%s: %v", name, err)
		}
		l.nothingLeft()
	}
}

func TestRefusals(t *testing.T) {
	l := newLab(t, "api", "web")
	l.repo("org", "web", `{"test_cmd":"x"}`)
	l.repo("me", "empty", `{}`)
	l.hub.list = append(l.hub.list, github.Repository{ID: 90, Owner: "me", Name: "old", CanPush: true, Archived: true})
	l.refuse("task description", NewTask{Repos: []string{"api"}, Description: " "})
	l.refuse("flow repo list", NewTask{Description: "x"})
	l.refuse("no such repository", NewTask{Repos: []string{"missing"}, Description: "x"})
	l.refuse("no such repository", NewTask{Repos: []string{"me/missing"}, Description: "x"})
	l.refuse("me/web, org/web", NewTask{Repos: []string{"web"}, Description: "x"})
	l.refuse("given twice", NewTask{Repos: []string{"api", "me/api"}, Description: "x"})
	l.refuse("archived", NewTask{Repos: []string{"old"}, Description: "x"})
	l.refuse("test_cmd", NewTask{Repos: []string{"api", "empty"}, Description: "x"})
	l.refuse("not a valid branch name", NewTask{Repos: []string{"api"}, Description: "x", Branch: "-f"})
	l.refuse("not a valid branch name", NewTask{Repos: []string{"api"}, Description: "x", Branch: "a..b"})
	l.nothingLeft()

	l.Free = func(string) (uint64, error) { return 2 << 30, nil }
	if _, err := l.NewTask(t.Context(), NewTask{Repos: []string{"api"}, Description: "x"}); err == nil || !strings.Contains(err.Error(), "disk") {
		t.Fatal(err)
	}
	l.Free = func(string) (uint64, error) { return 9 << 30, nil }
	if c := l.create("x", "api"); len(c.Warnings) != 1 {
		t.Fatal(c.Warnings)
	}
	l.sbx.Set("setting-ssh.agentForwardingEnabled", "true")
	if _, err := l.NewTask(t.Context(), NewTask{Repos: []string{"api"}, Description: "x"}); !errors.Is(err, engine.ErrSandbox) || !strings.Contains(err.Error(), "flow doctor") {
		t.Fatal(err)
	}
	must(t, os.Remove(filepath.Join(l.Home, ".gitconfig")))
	l.refuse("git config --global", NewTask{Repos: []string{"api"}, Description: "x"})
}

func TestBranchName(t *testing.T) {
	for in, want := range map[string]string{
		"Add risk rules": "add-risk-rules",
		"\u0105\u0107\u0119\u0142\u0144\u00f3\u015b\u017a\u017c in names": "acelnoszz-in-names",
		"one two three four five six seven":                               "one-two-three-four-five",
		"  -- \u65e5\u672c\u8a9e !! ":                                     "task",
		strings.Repeat("x", 90):                                           strings.Repeat("x", 40),
		"fix src/main.go: crash on ../../etc":                             "fix-src-main-go-crash",
	} {
		if got := branchName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestNewTaskNamesAndBase(t *testing.T) {
	l := newLab(t, "api", "web")
	l.repo("org", "web", `{"test_cmd":"x"}`)
	l.git(l.src("me/web"), "push", "-q", l.remote("me/web"), "main:add-search")
	c := l.create("Add search", "api", "me/web", "org/web")
	if c.New.Branch != "add-search-2" || c.New.Repos[1].Dir != "web" || !strings.HasPrefix(c.New.Repos[2].Dir, "web-") {
		t.Fatalf("%+v", c.New)
	}
	tip := l.save("me/api", map[string]string{"file": "newer\n"})
	if c := l.create("Add search", "api"); c.New.Branch != "add-search" || c.New.Main().BaseCommit != tip {
		t.Fatalf("the task does not start from the newest code: %+v", c.New)
	}
	must(t, c.Discard(t.Context()))
	if c := l.create("Add search", "api", "me/web"); c.New.Branch != "add-search-2" {
		t.Fatal(c.New.Branch)
	}
}

func TestChooseTask(t *testing.T) {
	l := newLab(t, "api")
	ctx := t.Context()
	pick := func(target Target) string {
		t.Helper()
		e, err := l.Engine(ctx, target)
		must(t, err)
		return e.Slug
	}
	if _, err := l.Engine(ctx, Target{}); engine.ExitCode(err) != 2 {
		t.Fatal(err)
	}
	a := l.plan("First", "api")
	if pick(Target{}) != a.Slug {
		t.Fatal("the only task was not chosen")
	}
	b := l.plan("Second")
	_, err := l.Engine(ctx, Target{})
	if engine.ExitCode(err) != 2 || !strings.Contains(err.Error(), a.Slug) || !strings.Contains(err.Error(), b.Slug) {
		t.Fatal(err)
	}
	if _, err := l.Engine(ctx, Target{Task: "missing"}); engine.ExitCode(err) != 2 {
		t.Fatal(err)
	}
	if err := l.RemoveRepo(ctx, "api"); engine.ExitCode(err) != 2 || !strings.Contains(err.Error(), "flow clean") {
		t.Fatal(err)
	}
	must(t, a.Reset(ctx, false))
	if pick(Target{}) != b.Slug || pick(Target{Action: state.ActClean}) != a.Slug || pick(Target{Task: a.Slug}) != a.Slug {
		t.Fatal("wrong task")
	}
	must(t, errors.Join(a.Clean(ctx), b.Reset(ctx, false), b.Clean(ctx)))
	e, err := l.Repo(ctx, "api")
	must(t, err)
	must(t, l.SetFile(e.ID, "secret", strings.NewReader("x")))
	must(t, l.RemoveRepo(ctx, "api"))
	if files, err := l.Files(e.ID); len(files) != 0 || err != nil {
		t.Fatal(files, err)
	}
	if _, err := os.Stat(l.Store().RepoDir(e.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestThirdTaskWaits(t *testing.T) {
	l := newLab(t, "api")
	gate := filepath.Join(l.root, "gate")
	l.sbx.Program("claude", `case "$*" in --version|*'"title"'*) ;; *) while [ ! -e `+gate+` ]; do sleep 0.05; done ;; esac`+fakeClaude)
	var tasks []*Created
	var running sync.WaitGroup
	t.Cleanup(func() {
		os.WriteFile(gate, nil, 0o600)
		running.Wait()
	})
	results := make(chan error, 3)
	for _, name := range []string{"One", "Two", "Three"} {
		c := l.create(name, "api")
		tasks = append(tasks, c)
		running.Go(func() { results <- c.Plan(context.WithoutCancel(t.Context()), name) })
		for i := 0; ; i++ {
			st, _, err := c.Status(t.Context())
			if err == nil && (st.Phase == state.Plan && !st.Unprepared || st.Run.Queued) {
				break
			}
			if i == 1000 {
				t.Fatal("the task did not start", st, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if st, _, _ := tasks[2].Status(t.Context()); !st.Run.Queued {
		t.Fatalf("the third task works: %+v", st)
	}
	if _, err := os.Stat(l.project(tasks[2], "")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a waiting task is already in the sandbox", err)
	}
	must(t, os.WriteFile(gate, nil, 0o600))
	for range tasks {
		must(t, <-results)
	}
}

func TestFiles(t *testing.T) {
	l := newLab(t)
	must(t, l.SetFile("api-1", "config/local.env", strings.NewReader("A=1")))
	must(t, l.SetFile("api-1", ".env", strings.NewReader("old")))
	must(t, l.SetFile("api-1", ".env", strings.NewReader("new")))
	if files, err := l.Files("api-1"); err != nil || !slices.Equal(files, []string{".env", "config/local.env"}) {
		t.Fatal(files, err)
	}
	dir := filepath.Join(ConfigDir(l.Home), "files", "api-1")
	if info, _ := os.Stat(filepath.Join(dir, ".env")); info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	if data, err := l.readFile("api-1", ".env"); string(data) != "new" || err != nil {
		t.Fatal(string(data), err)
	}
	for _, name := range []string{"../x", "/etc/x", ".git/config", ""} {
		if err := l.SetFile("api-1", name, strings.NewReader("")); engine.ExitCode(err) != 2 {
			t.Error(name, err)
		}
	}
	if err := l.SetFile("api-1", "big", strings.NewReader(strings.Repeat("x", maxFile+1))); engine.ExitCode(err) != 2 {
		t.Fatal(err)
	}
	must(t, os.Symlink("/etc/hosts", filepath.Join(dir, "link")))
	if _, err := l.readFile("api-1", "link"); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatal(err)
	}
	must(t, l.RemoveFile("api-1", ".env"))
	if err := l.RemoveFile("api-1", ".env"); engine.ExitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestDoctor(t *testing.T) {
	l := newLab(t)
	bad := func() string {
		var out []string
		for _, r := range l.Doctor(t.Context()) {
			if r.Err != nil {
				out = append(out, r.Name+": "+r.Err.Error())
			}
		}
		return strings.Join(out, "\n")
	}
	if got := bad(); got != "" {
		t.Fatal(got)
	}
	must(t, l.box("", 0).Create(t.Context(), limits(l.user), os.Stderr))
	l.sbx.Set("setting-ssh.agentForwardingEnabled", "true")
	if got := bad(); !strings.Contains(got, "sbx rm flow") || !strings.Contains(got, "ssh.agentForwardingEnabled is off") {
		t.Fatal(got)
	}
}

func TestLogin(t *testing.T) {
	l := newLab(t)
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	must(t, err)
	defer null.Close()
	const version = `[ "$1" != --version ] || { echo "2.1.300 (Claude Code)"; exit; }
`
	l.sbx.Program("claude", version+`[ "$1" = -p ] || : >"$FAKE_BOX/../../logged-in"; [ -e "$FAKE_BOX/../../logged-in" ]`)
	must(t, l.Login(t.Context(), null, null, null))
	l.nothingLeft()
	l.sbx.Program("claude", version+`[ "$1" != -p ] || { echo "not logged in"; exit 1; }`)
	if err := l.Login(t.Context(), null, null, null); err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Fatal(err)
	}
	l.nothingLeft()
}

func TestSandboxThatFlowDidNotCreate(t *testing.T) {
	l := newLab(t, "api")
	must(t, l.box("", 0).Create(t.Context(), limits(l.user), os.Stderr))
	c := l.create("Foreign", "api")
	err := errors.Join(c.Plan(t.Context(), "Foreign"), c.Discard(t.Context()))
	if err == nil || !strings.Contains(err.Error(), "flow does not touch it") || l.sbx.Status("flow") == "" {
		t.Fatal(err)
	}
	if err := l.ResetSandbox(t.Context(), true, os.Stderr); err == nil || l.sbx.Status("flow") == "" {
		t.Fatal(err)
	}
}

func TestTasksShareTheSandbox(t *testing.T) {
	l := newLab(t, "api")
	ctx := t.Context()
	a, b := l.plan("First", "api"), l.plan("Second", "api")
	if a.New.Branch == b.New.Branch {
		t.Fatal(a.New.Branch)
	}
	stA, _, _ := a.Status(ctx)
	stB, _, _ := b.Status(ctx)
	if stA.PortBase == stB.PortBase || stA.PortBase == 0 {
		t.Fatal(stA.PortBase, stB.PortBase)
	}
	gate := filepath.Join(l.root, "gate")
	l.sbx.Program("claude", `case "$*" in --version|*json-schema*) ;; *) : >"$HOME/works-$FLOW_TASK"; while [ ! -e `+gate+` ]; do sleep 0.05; done ;; esac`+fakeClaude)
	var running sync.WaitGroup
	t.Cleanup(func() {
		os.WriteFile(gate, nil, 0o600)
		running.Wait()
	})
	errA, errB := make(chan error, 1), make(chan error, 1)
	running.Go(func() { errA <- approve(context.WithoutCancel(ctx), a.Engine) })
	running.Go(func() { errB <- approve(context.WithoutCancel(ctx), b.Engine) })
	for i := 0; ; i++ {
		_, errOne := os.Stat(filepath.Join(l.home(a), "works-"+a.Slug))
		_, errTwo := os.Stat(filepath.Join(l.home(b), "works-"+b.Slug))
		if errOne == nil && errTwo == nil {
			break
		}
		if i == 1000 {
			t.Fatal("the tasks did not start together")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := l.StopSandbox(ctx); engine.ExitCode(err) != 2 || !strings.Contains(err.Error(), a.Slug) {
		t.Fatal("the sandbox stopped under working tasks:", err)
	}
	must(t, a.Engine.Cancel())
	if err := <-errA; engine.ExitCode(err) != 130 {
		t.Fatal(err)
	}
	if status := l.sbx.Status("flow"); status != "running" {
		t.Fatal("cancel of one task left the sandbox", status)
	}
	must(t, os.WriteFile(gate, nil, 0o600))
	must(t, <-errB)
	if st, _, _ := b.Status(ctx); st.Phase != state.HumanReview {
		t.Fatalf("%+v", st)
	}
	if status := l.sbx.Status("flow"); status != "stopped" {
		t.Fatal("after the last task the sandbox is", status)
	}
	must(t, errors.Join(a.Reset(ctx, true), a.Clean(ctx)))
	if got := l.boxFile(b, "tasks/"+b.Slug+"/api/file"); got != "start\nchange\nfix\n" {
		t.Fatalf("%q", got)
	}
}

func TestSandboxReset(t *testing.T) {
	l := newLab(t, "api", "web")
	ctx := t.Context()
	a, b := l.plan("First", "api"), l.plan("Second", "api", "web")
	must(t, approve(ctx, a.Engine))
	dirty := filepath.Join(l.project(b, "web"), "new")
	must(t, os.WriteFile(dirty, nil, 0o600))
	if err := l.ResetSandbox(ctx, false, os.Stderr); engine.ExitCode(err) != 2 || !strings.Contains(err.Error(), "uncommitted changes in new") {
		t.Fatal(err)
	}
	must(t, os.Remove(dirty))
	l.user.Sandbox.Memory = "6g"
	if s, err := l.SandboxStatus(ctx); err != nil || !s.Changed || !s.Found || len(s.Tasks) != 2 {
		t.Fatalf("%+v %v", s, err)
	}
	must(t, l.ResetSandbox(ctx, false, os.Stderr))
	if s, err := l.SandboxStatus(ctx); err != nil || s.Changed || s.State != "stopped" {
		t.Fatalf("%+v %v", s, err)
	}
	if got := l.boxFile(a, "tasks/"+a.Slug+"/api/file"); got != "start\nchange\nfix\n" {
		t.Fatalf("%q", got)
	}
	must(t, a.Verify(ctx))
	must(t, approve(ctx, b.Engine))

	must(t, l.box("", 0).Delete(ctx))
	if err := a.Verify(ctx); err == nil || !strings.Contains(err.Error(), "flow sandbox reset") {
		t.Fatal(err)
	}
	c := l.create("Third", "api")
	if err := errors.Join(c.Plan(ctx, "Third"), c.Discard(ctx)); err == nil || !strings.Contains(err.Error(), "flow sandbox reset") {
		t.Fatal(err)
	}
	must(t, l.ResetSandbox(ctx, false, os.Stderr))
	must(t, a.Verify(ctx))
	if st, _, _ := a.Status(ctx); st.Phase != state.HumanReview {
		t.Fatalf("%+v", st)
	}
}

func TestRemovedRepoLosesItsHosts(t *testing.T) {
	l := newLab(t)
	l.repo("me", "api", `{"test_cmd":"x","allow_hosts":["one.example.com:443","both.example.com:443"]}`)
	l.repo("me", "web", `{"test_cmd":"x","allow_hosts":["both.example.com:443"]}`)
	ctx := t.Context()
	c := l.plan("Hosts", "api", "web")
	must(t, errors.Join(c.Reset(ctx, true), c.Clean(ctx)))
	must(t, l.RemoveRepo(ctx, "api"))
	hosts, _ := os.ReadFile(filepath.Join(l.sbx.Dir, "boxes", "flow", "allowed"))
	if !strings.Contains(string(hosts), "-one.example.com:443") || strings.Contains(string(hosts), "-both.example.com:443") {
		t.Fatalf("%s", hosts)
	}
	if left, _ := filepath.Glob(filepath.Join(l.sbx.Home("flow"), "repos", "*")); len(left) != 1 {
		t.Fatal(left)
	}
}

func approve(ctx context.Context, e *engine.Engine) error {
	v, _, err := e.PlanView(ctx)
	if err != nil {
		return err
	}
	return e.Approve(ctx, api.PlanData{View: v}.Ref())
}

func accept(ctx context.Context, e *engine.Engine, force bool) error {
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	return e.Done(ctx, force, st.Commits())
}
