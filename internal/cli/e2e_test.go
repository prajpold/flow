package cli

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
)

const e2eToken = "sk-ant-oat01-fake-token-for-test"

const e2eClaude = `#!/bin/sh
if [ "$1" = --version ]; then echo "2.1.999 (fake)"; exit; fi
mkdir -p /tmp/fake
say() { printf '%s\n' "$1"; }
result() { say '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"duration_ms":1000,"result":"finished"'"$1"'}'; }
say '{"type":"system","subtype":"init","apiKeySource":"none","claude_code_version":"2.1.999","model":"fake"}'
say '{"type":"assistant","message":{"content":[{"type":"text","text":"the token is '"$CLAUDE_CODE_OAUTH_TOKEN"'"}]}}'
case "$*" in
*plan_markdown*)
	cat >/tmp/fake/plan
	result ',"structured_output":{"plan_markdown":"# Plan\n\nAdd the change."}' ;;
*verdict*)
	cat >/tmp/fake/review
	if [ -e /tmp/fake/reviewed ]; then
		result ',"structured_output":{"verdict":"PASS","summary":"good","findings":[]}'
	else
		: >/tmp/fake/reviewed
		result ',"structured_output":{"verdict":"FAIL","summary":"no fix","findings":[{"severity":"blocking","file":"file","line":2,"message":"add the fix"}]}'
	fi ;;
*)
	if grep -q '^Fix the changes' >/dev/null; then echo fix >>file; else echo change >>file; fi
	git commit -qam "agent work" || exit 1
	result ;;
esac
`

func TestE2E(t *testing.T) {
	if os.Getenv("FLOW_E2E") != "1" {
		t.Skip("set FLOW_E2E=1")
	}
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp(realHome, ".flow-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	dir := filepath.Join(home, strings.ToLower(strings.TrimPrefix(filepath.Base(home), "."))+"-cli")
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write("file", "start\n")
	write(".flow/config.json", `{"test_cmd":"grep change file","base_branch":"main"}`)
	write(".devcontainer/devcontainer.json", `{"build":{"dockerfile":"Dockerfile"},"remoteUser":"vscode"}`)
	write(".devcontainer/claude", e2eClaude)
	write(".devcontainer/Dockerfile", "FROM mcr.microsoft.com/devcontainers/base:ubuntu-24.04\nCOPY claude /usr/local/bin/claude\nRUN chmod 755 /usr/local/bin/claude\n")
	output("git", "init", "-q", "-b", "main")
	for k, v := range map[string]string{"user.name": "Test", "user.email": "test@example.com", "commit.gpgsign": "false"} {
		output("git", "config", k, v)
	}
	output("git", "add", ".")
	output("git", "commit", "-q", "-m", "start")
	output("git", "switch", "-q", "-c", "feat/x")
	containers := func() []string {
		return strings.Fields(output("docker", "ps", "-aq", "--filter", "label=devcontainer.local_folder="+dir))
	}
	t.Cleanup(func() {
		for _, id := range containers() {
			image := output("docker", "inspect", "-f", "{{.Config.Image}}", id)
			exec.Command("docker", "rm", "-f", id).Run()
			if strings.HasPrefix(image, "vsc-"+filepath.Base(dir)) {
				exec.Command("docker", "rmi", image).Run()
			}
		}
	})

	t.Chdir(dir)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", e2eToken)
	h := newHost(t)
	real := host.Host{Home: home, Config: h.env.Config, Tokens: h}
	h.env.Engine, h.env.New, h.env.Trust = real.Engine, real.NewTask, real.Trust
	h.env.Repos = repos.Index{Root: host.StateDir(home)}
	e, err := h.env.Engine(t.Context(), host.Target{Own: true})
	if err != nil {
		t.Fatal(err)
	}
	h.root, h.ws, h.id = e.Store.Root, e.New.Main().Worktree, e.New.Main().ID

	h.want(0, "yes\n", "trust")
	task := strings.Repeat("naïve café 日本語 ", 5000) + "THE-END"
	h.want(0, "", "plan", "--here", task)
	h.wantPhase(state.PlanReview)
	id := containers()[0]
	if prompt := output("docker", "exec", id, "cat", "/tmp/fake/plan"); !strings.HasPrefix(prompt, "Prepare a plan") || !strings.Contains(prompt, task) {
		t.Fatalf("the prompt did not arrive in full: %.100q", prompt)
	}
	h.want(0, "yes\n", "approve")
	h.wantPhase(state.HumanReview)
	h.contains(&h.stdout, "the token is ***")
	if text := output("git", "show", "feat/x:file"); text != "start\nchange\nfix" {
		t.Fatalf("file on the host: %q", text)
	}
	if review := output("docker", "exec", id, "cat", "/tmp/fake/review"); !strings.Contains(review, "+fix") {
		t.Fatalf("the review did not get the diff:\n%s", review)
	}
	h.want(0, "yes\n", "done")
	h.want(0, "yes\n", "merge")
	output("git", "merge-base", "--is-ancestor", "feat/x", "main")

	if strings.Contains(output("docker", "inspect", id), e2eToken) {
		t.Fatal("token in docker inspect")
	}
	if out := output("docker", "exec", "-u", "root", id, "sh", "-c", `grep -rlF "$1" /tmp /home /workspaces /var/tmp || true`, "sh", e2eToken); out != "" {
		t.Fatal("token in container files: ", out)
	}
	err = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), e2eToken) {
			t.Errorf("token in %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
