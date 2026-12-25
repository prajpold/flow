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

const e2eToken = "sk-ant-oat01-atrapa-tokenu-do-testu"

// e2eClaude udaje Claude Code: review za pierwszym razem odrzuca zmiany.
const e2eClaude = `#!/bin/sh
if [ "$1" = --version ]; then echo "2.1.999 (atrapa)"; exit; fi
mkdir -p /tmp/atrapa
say() { printf '%s\n' "$1"; }
result() { say '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"duration_ms":1000,"result":"gotowe"'"$1"'}'; }
say '{"type":"system","subtype":"init","apiKeySource":"none","claude_code_version":"2.1.999","model":"atrapa"}'
say '{"type":"assistant","message":{"content":[{"type":"text","text":"token to '"$CLAUDE_CODE_OAUTH_TOKEN"'"}]}}'
case "$*" in
*plan_markdown*)
	cat >/tmp/atrapa/plan
	result ',"structured_output":{"plan_markdown":"# Plan\n\nDopisz zmianę."}' ;;
*verdict*)
	cat >/tmp/atrapa/review
	if [ -e /tmp/atrapa/byl-review ]; then
		result ',"structured_output":{"verdict":"PASS","summary":"dobrze","findings":[]}'
	else
		: >/tmp/atrapa/byl-review
		result ',"structured_output":{"verdict":"FAIL","summary":"brak poprawki","findings":[{"severity":"blocking","file":"plik","line":2,"message":"dodaj poprawkę"}]}'
	fi ;;
*)
	if grep -q '^Popraw zmiany' >/dev/null; then echo poprawka >>plik; else echo zmiana >>plik; fi
	git commit -qam "praca agenta" || exit 1
	result ;;
esac
`

// TestE2E prowadzi zadanie od planu do merge w prawdziwym kontenerze z atrapą
// Claude'a. Jest domyślnie wyłączony:
//
//	FLOW_E2E=1 go test -run TestE2E ./internal/cli
//
// Potrzebuje działającego Dockera, devcontainer CLI w PATH i obrazu bazowego.
// Usuwa tylko kontener i obraz, które sam utworzył.
func TestE2E(t *testing.T) {
	if os.Getenv("FLOW_E2E") != "1" {
		t.Skip("ustaw FLOW_E2E=1")
	}
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// Colima udostępnia kontenerom tylko katalog domowy.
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
	write("plik", "start\n")
	write(".flow/config.json", `{"test_cmd":"grep zmiana plik","base_branch":"main"}`)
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
		// Etykieta zawiera niepowtarzalny katalog tego testu.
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
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", e2eToken) // Keychain zostaje nietknięty
	h := newHost(t)
	real := host.Host{Home: home, Config: h.env.Config, Tokens: h}
	h.env.Engine, h.env.Trust = real.Here, real.Trust
	h.env.Repos = repos.Index{Root: host.StateDir(home)}
	e, err := h.env.Engine(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	h.root, h.ws, h.id = e.Store.Root, e.New.Main().Worktree, e.New.Main().ID

	h.want(0, "tak\n", "trust")
	// Prompt większy niż bufor potoku i z polską treścią musi dojść w całości.
	task := strings.Repeat("zażółć gęślą jaźń ", 5000) + "KONIEC"
	h.want(0, "", "plan", task)
	h.wantPhase(state.PlanReview)
	id := containers()[0]
	if prompt := output("docker", "exec", id, "cat", "/tmp/atrapa/plan"); !strings.HasPrefix(prompt, "Przygotuj plan") || !strings.Contains(prompt, task) {
		t.Fatalf("prompt nie doszedł w całości: %.100q", prompt)
	}
	h.want(0, "tak\n", "approve")
	h.wantPhase(state.HumanReview)
	h.contains(&h.stdout, "token to ***")
	if text := output("git", "show", "feat/x:plik"); text != "start\nzmiana\npoprawka" {
		t.Fatalf("plik na hoście: %q", text)
	}
	if review := output("docker", "exec", id, "cat", "/tmp/atrapa/review"); !strings.Contains(review, "+poprawka") {
		t.Fatalf("review nie dostało diffu:\n%s", review)
	}
	h.want(0, "tak\n", "done")
	h.want(0, "tak\n", "merge")
	output("git", "merge-base", "--is-ancestor", "feat/x", "main")

	// Token nie zostaje nigdzie poza pamięcią procesów.
	if strings.Contains(output("docker", "inspect", id), e2eToken) {
		t.Fatal("token w docker inspect")
	}
	if out := output("docker", "exec", "-u", "root", id, "sh", "-c", `grep -rlF "$1" /tmp /home /workspaces /var/tmp || true`, "sh", e2eToken); out != "" {
		t.Fatal("token w plikach kontenera: ", out)
	}
	err = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), e2eToken) {
			t.Errorf("token w %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
