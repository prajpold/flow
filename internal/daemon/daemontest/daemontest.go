package daemontest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/client"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/daemon"
	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/sandbox"
	"github.com/prajpold/flow/internal/sandbox/sbxtest"
	"github.com/prajpold/flow/internal/state"
)

const (
	labEnv      = "FLOW_TEST_LAB"
	buildEnv    = "FLOW_TEST_BUILD"
	protocolEnv = "FLOW_TEST_PROTOCOL"
	crashEnv    = "FLOW_TEST_CRASH"
	Build       = "test-build"
)

const claude = `
if [ "$1" = --version ]; then echo "2.1.300 (Claude Code)"; exit; fi
[ "$1" != mcp ] || exit 0
case "$*" in *'"title"'*) exit 1 ;; esac
result() { printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"duration_ms":1000,"result":"finished"'"$1"'}'; }
printf '%s\n' '{"type":"system","subtype":"init","apiKeySource":"none","claude_code_version":"2.1.300","model":"fake","tools":["Read"],"mcp_servers":[]}'
cat >"$HOME/prompt"
env >"$HOME/env"
marks=$HOME
[ -z "$FAKE_BOX" ] || marks=$FAKE_BOX/../..
hold() { : >"$marks/at-$1"; while [ -e "$marks/hold-$1" ]; do sleep 0.05; done; }
case "$*" in
*out_of_scope*)
	hold plan
	repo=$(basename "$PWD")
	result ',"structured_output":{"goal":"Add the change.","questions":[],"decisions":[],"steps":[{"ref":null,"repo":"'$repo'","change":"modify","text":"Say hello","track":"work","files":["file"],"new_files":[],"needs":[],"evidence":[{"file":"file","start":1,"end":1,"focus_start":1,"focus_end":1,"focus_text":"start","reason":"It is silent"}]}],"api_db":[],"tests":[{"ref":null,"repo":"'$repo'","step":1,"text":"It says hello"}],"out_of_scope":[],"behavior":[]}' ;;
*verdict*)
	hold review
	result ',"structured_output":{"verdict":"PASS","summary":"good","findings":[]}' ;;
*)
	for f in openspec/changes/*/tasks.md; do [ ! -e "$f" ] || { sed "s/^- \[ \]/- [x]/" "$f" >"$HOME/marks" && cat "$HOME/marks" >"$f"; }; done
	echo change >>file && git commit -qam "agent work"
	echo loose >loose.txt
	hold code
	result ;;
esac
`

type settings struct {
	Root string
	Sbx  string
	Real string
	Hub  []github.Repository
}

type hub []github.Repository

func (h hub) Repositories(context.Context) ([]github.Repository, error) { return h, nil }

func (h hub) Repository(_ context.Context, name string) (github.Repository, error) {
	for _, r := range h {
		if r.FullName() == name {
			return r, nil
		}
	}
	return github.Repository{}, github.ErrNotFound
}

func (s settings) host() host.Host {
	if s.Real != "" {
		return host.Host{
			Home: filepath.Join(s.Root, "home"), Config: func() (config.User, error) { return config.DefaultUser(), nil },
			Sbx: sandbox.CLI{Program: s.Sbx}, GitHub: hub(s.Hub), Sandbox: s.Real,
		}
	}
	return host.Host{
		Home: filepath.Join(s.Root, "home"), Config: func() (config.User, error) { return config.DefaultUser(), nil },
		Sbx: sandbox.CLI{Program: filepath.Join(s.Sbx, "sbx")}, GitHub: hub(s.Hub),
		BoxHome: func(name string) string { return filepath.Join(s.Sbx, "boxes", name, "home") },
		Free:    func(string) (uint64, error) { return 100 << 30, nil },
	}
}

func Main(m *testing.M) {
	if root := os.Getenv(labEnv); root != "" && len(os.Args) == 3 && os.Args[1] == "daemon" {
		if err := serve(root); err != nil {
			fmt.Fprintln(os.Stderr, "flow:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	sbxtest.Main(m)
}

func serve(root string) error {
	if os.Getenv(crashEnv) != "" {
		return fmt.Errorf("crashed on purpose")
	}
	data, err := os.ReadFile(filepath.Join(root, "lab.json"))
	if err != nil {
		return err
	}
	var s settings
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	h := s.host()
	d := &daemon.Server{Host: h, Engine: h.Engine, New: h.NewTask, Build: os.Getenv(buildEnv)}
	fmt.Sscan(os.Getenv(protocolEnv), &d.Protocol)
	return d.Run(context.Background())
}

type Lab struct {
	host.Host
	T    testing.TB
	Root string
	Sbx  *sbxtest.Fake
	wait time.Duration
}

func New(t testing.TB, names ...string) *Lab {
	t.Helper()
	return create(t, false, names)
}

func NewReal(t testing.TB, names ...string) *Lab {
	t.Helper()
	sbxtest.NeedReal(t)
	return create(t, true, names)
}

func create(t testing.TB, real bool, names []string) *Lab {
	t.Helper()
	base, err := filepath.EvalSymlinks("/tmp")
	Must(t, err)
	root, err := os.MkdirTemp(base, "flow-test-")
	Must(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	home := filepath.Join(root, "home")
	Must(t, os.Mkdir(home, 0o700))
	Must(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\nname = Test\nemail = test@example.com\n[commit]\ngpgsign = false\n"), 0o600))
	l, s := &Lab{T: t, Root: root, wait: 20 * time.Second}, settings{Root: root}
	if real {
		l.wait = 2 * time.Minute
		s.Sbx, s.Real = sbxtest.Real(t, root, claude)
	} else {
		l.Sbx = sbxtest.New(t)
		l.Sbx.Program("claude", claude)
		s.Sbx = l.Sbx.Dir
	}
	for i, name := range names {
		src := filepath.Join(root, "src", name)
		Must(t, os.MkdirAll(filepath.Join(src, ".flow"), 0o700))
		Must(t, os.WriteFile(filepath.Join(src, ".flow", "config.json"), []byte(`{"test_cmd":"true"}`), 0o600))
		Must(t, os.WriteFile(filepath.Join(src, "file"), []byte("start\n"), 0o600))
		l.Git(src, "init", "-q", "-b", "main")
		l.Git(src, "add", "-A")
		l.Git(src, "commit", "-qm", "start")
		l.Git(root, "clone", "-q", "--bare", src, l.Remote(name))
		s.Hub = append(s.Hub, github.Repository{ID: int64(i + 1), Owner: "me", Name: name, DefaultBranch: "main", CanPush: true, CloneURL: l.Remote(name)})
	}
	data, err := json.Marshal(s)
	Must(t, err)
	Must(t, os.WriteFile(filepath.Join(root, "lab.json"), data, 0o600))
	l.Host = s.host()
	t.Cleanup(l.Kill)
	return l
}

func Must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (l *Lab) env() []string {
	return []string{"HOME=" + filepath.Join(l.Root, "home"), "XDG_CONFIG_HOME=" + filepath.Join(l.Root, "home"), "GIT_CONFIG_NOSYSTEM=1", "GORACE=atexit_sleep_ms=0"}
}

func (l *Lab) Remote(name string) string { return filepath.Join(l.Root, "hub", name+".git") }

func (l *Lab) Git(dir string, args ...string) string {
	l.T.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), l.env()...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		l.T.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (l *Lab) Client(env ...string) *client.Client {
	l.T.Helper()
	program, err := os.Executable()
	Must(l.T, err)
	return &client.Client{
		Home: l.Home, Build: Build, Program: program,
		Env: append(append(l.env(), labEnv+"="+l.Root, buildEnv+"="+Build), env...),
	}
}

func Other(build string, protocol int) []string {
	return []string{buildEnv + "=" + build, fmt.Sprintf("%s=%d", protocolEnv, protocol)}
}

func Crash() string { return crashEnv + "=1" }

func (l *Lab) PID() int {
	h, err := (&client.Client{Home: l.Home}).Hello(context.Background())
	if err != nil {
		return 0
	}
	return h.PID
}

func (l *Lab) Kill() {
	pid := l.PID()
	if pid <= 1 || pid == os.Getpid() {
		return
	}
	syscall.Kill(pid, syscall.SIGKILL)
	l.Until("the daemon is gone", func() bool { return syscall.Kill(pid, 0) != nil })
}

func (l *Lab) Until(what string, ok func() bool) {
	l.T.Helper()
	for until := time.Now().Add(l.wait); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	log, _ := os.ReadFile(filepath.Join(host.DataDir(l.Home), client.LogFile))
	l.T.Fatalf("not in time: %s\n%s", what, log)
}

func (l *Lab) mark(name string) string { return filepath.Join(l.Sbx.Dir, name) }

func (l *Lab) tryInBox(script string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.Host.Sbx.Program, "--no-input", "exec", "-i", "--no-progress", l.Sandbox, "--", "sh", "-c", `cd "$HOME" && `+script)
	if l.Sbx != nil {
		cmd = exec.CommandContext(ctx, "sh", "-c", script)
		cmd.Dir = l.Sbx.Home("flow")
	}
	cmd.WaitDelay = time.Second
	var problem strings.Builder
	cmd.Stderr = &problem
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", script, err, problem.String())
	}
	return strings.TrimSpace(string(out)), err
}

func (l *Lab) InBox(script string) string {
	l.T.Helper()
	out, err := l.tryInBox(script)
	Must(l.T, err)
	return out
}

func (l *Lab) Hold(phase string) {
	l.T.Helper()
	if l.Sbx == nil {
		l.InBox("rm -f at-" + phase + " && : >hold-" + phase)
		return
	}
	os.Remove(l.mark("at-" + phase))
	Must(l.T, os.WriteFile(l.mark("hold-"+phase), []byte("yes"), 0o600))
}

func (l *Lab) Free(phase string) {
	l.T.Helper()
	if l.Sbx == nil {
		l.Until("the sandbox lets "+phase+" go on", func() bool {
			_, err := l.tryInBox("rm -f hold-" + phase)
			if err != nil {
				l.T.Log(err)
			}
			return err == nil
		})
		return
	}
	os.Remove(l.mark("hold-" + phase))
}

func (l *Lab) Reached(phase string) {
	l.T.Helper()
	l.Until("Claude reaches "+phase, func() bool {
		if l.Sbx == nil {
			return l.InBox("[ ! -e at-"+phase+" ] || echo yes") == "yes"
		}
		_, err := os.Stat(l.mark("at-" + phase))
		return err == nil
	})
}

func (l *Lab) BoxFile(name string) string {
	l.T.Helper()
	if l.Sbx == nil {
		return l.InBox("cat " + name)
	}
	data, _ := os.ReadFile(filepath.Join(l.Sbx.Home("flow"), name))
	return string(data)
}

func (l *Lab) State(slug string) api.State {
	l.T.Helper()
	st, err := l.Store().Task(slug).Load()
	Must(l.T, err)
	return st
}

func (l *Lab) Phase(slug string, want state.Phase) {
	l.T.Helper()
	l.Until(fmt.Sprintf("phase %s", want), func() bool {
		st, err := l.Store().Task(slug).Load()
		return err == nil && st.Phase == want && !st.Run.Active
	})
}

func (l *Lab) Create(c *client.Client, description string, repos ...string) (slug string) {
	l.T.Helper()
	_, err := c.Run(l.T.Context(), api.KindCreate, api.NewTask{Repos: repos, Description: description}, func(e api.Event) {
		if e.Task != "" {
			slug = e.Task
		}
	})
	Must(l.T, err)
	return slug
}
