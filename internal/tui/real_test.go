package tui

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/plan"
	"github.com/prajpold/flow/internal/sandbox/sbxtest"
	"github.com/prajpold/flow/internal/state"
)

const planner = `
if [ "$1" = --version ]; then echo "2.1.300 (Claude Code)"; exit; fi
case "$*" in *'"title"'*) exit 1 ;; esac
cat >"$HOME/prompt"
echo '{"type":"system","subtype":"init","apiKeySource":"none","claude_code_version":"2.1.300","model":"fake","tools":["Read"],"mcp_servers":[]}'
echo '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"duration_ms":1000,"result":"","structured_output":{"goal":"Greet people.","questions":[],"decisions":[],"steps":[{"ref":null,"repo":"api","change":"modify","text":"Say hello","new_files":[],"evidence":[{"file":"file","start":1,"end":2,"focus_start":2,"focus_end":2,"focus_text":"second","reason":"It is silent"}]}],"api_db":[],"tests":[{"ref":null,"repo":"api","step":1,"text":"It says hello"}],"out_of_scope":[],"behavior":[]}}'
`

type hub struct{ r github.Repository }

func (h hub) Repositories(context.Context) ([]github.Repository, error) {
	return []github.Repository{h.r}, nil
}

func (h hub) Repository(context.Context, string) (github.Repository, error) { return h.r, nil }

func TestPlanScreenOnARealTask(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	check(err)
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	out, err := exec.Command("sh", "-ec", `cd "$1"
git config --global user.name Test
git config --global user.email test@example.com
git init -q -b main src
mkdir src/.flow
echo '{"test_cmd":"true"}' >src/.flow/config.json
printf 'first\nsecond\n' >src/file
git -C src add -A
git -C src commit -qm start
git clone -q --bare src hub.git`, "sh", root).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	box := sbxtest.New(t)
	box.Program("claude", planner)
	b := Real{Host: host.Host{
		Home: root, Config: func() (config.User, error) { return config.DefaultUser(), nil }, Sbx: box.CLI(), BoxHome: box.Home,
		Free:   func(string) (uint64, error) { return 100 << 30, nil },
		GitHub: hub{github.Repository{ID: 1, Owner: "me", Name: "api", DefaultBranch: "main", CanPush: true, CloneURL: filepath.Join(root, "hub.git")}},
	}}
	slug, _, run, err := b.Create(t.Context(), []string{"me/api"}, "Say hello", func(string) {})
	check(err)
	check(run())

	d, err := b.Plan(t.Context(), slug)
	check(err)
	data, err := json.Marshal(d)
	check(err)
	var back api.PlanData
	check(json.Unmarshal(data, &back))
	if again, _ := json.Marshal(back); string(again) != string(data) || len(d.View.Plan.Steps) != 1 {
		t.Fatalf("the plan does not survive JSON: %s", data)
	}
	id := d.View.Plan.Steps[0].ID
	comments, err := b.Draft(t.Context(), slug, plan.Comment{ID: id, Revision: 1, Text: "louder"})
	check(err)
	d, err = b.Plan(t.Context(), slug)
	check(err)
	if !reflect.DeepEqual(d.View.Comments.Drafts, comments.Drafts) {
		t.Fatalf("%+v", d.View.Comments)
	}
	all, err := b.Overview()
	check(err)
	if len(all.Items) != 1 || all.Items[0].Drafts != 1 {
		t.Fatalf("%+v", all.Items)
	}
	text := ""
	for _, x := range planBlocks(d, 90, true, map[string]bool{id: true}, newPalette(true)) {
		for _, l := range x.head {
			text += l.render(90, nil) + "\n"
		}
		for _, l := range append(x.body, x.draft...) {
			text += l.render(90) + "\n"
		}
	}
	for _, want := range []string{"Say hello", "file:2", "second", "louder", plan.NoBehaviorText} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	check(b.Act(t.Context(), api.Act{Task: slug, Action: state.ActReplan, Text: "and shorter"}))
	prompt, err := os.ReadFile(filepath.Join(box.Home("flow"), "prompt"))
	check(err)
	if !strings.Contains(string(prompt), "louder") || !strings.Contains(string(prompt), "and shorter") {
		t.Fatalf("%s", prompt)
	}
	d, err = b.Plan(t.Context(), slug)
	check(err)
	if len(d.View.Comments.Drafts) != 0 || len(d.View.Comments.Sent) != 1 || len(d.View.Comments.Sent[0].Comments) != 2 {
		t.Fatalf("%+v", d.View.Comments)
	}
}
