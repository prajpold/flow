package tui

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/client"
	"github.com/prajpold/flow/internal/daemon/daemontest"
	"github.com/prajpold/flow/internal/plan"
)

func TestPlanScreenOnARealTask(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	b := client.NewWindow(l.Client())
	slug := ""
	daemontest.Must(t, b.Create(t.Context(), "op", api.NewTask{Repos: []string{"me/api"}, Description: "Say hello"}, func(made string, _ []string) { slug = made }))
	d, err := b.Plan(t.Context(), slug)
	daemontest.Must(t, err)
	if len(d.View.Plan.Steps) != 1 {
		t.Fatalf("%+v", d)
	}
	id := d.View.Plan.Steps[0].ID
	_, err = b.Draft(t.Context(), slug, plan.Comment{ID: id, Revision: 1, Text: "louder"})
	daemontest.Must(t, err)
	d, err = b.Plan(t.Context(), slug)
	daemontest.Must(t, err)
	for {
		over, err := b.Next(t.Context())
		daemontest.Must(t, err)
		if len(over.Items) == 1 && over.Items[0].Drafts == 1 && over.Items[0].Group == api.GroupBlocked {
			break
		}
	}
	text := ""
	r := review{column: planColumn}
	r.cols, r.rows, r.p = 120, 44, newPalette(true)
	r.set(pagesOf(d, nil, 120, target{}, r.p))
	for i := range r.pages {
		r.open(i)
		lines, _ := r.view(40, "Say hello", nil)
		text += strings.Join(lines, "\n")
	}
	for _, want := range []string{"Say hello", "file", "start", "louder", plan.NoBehaviorText} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	daemontest.Must(t, b.Act(t.Context(), api.Act{Task: slug, Action: api.ActReplan, Text: "and shorter", Notes: api.DraftRefs(d.View.Comments.Drafts)}))
	if prompt := l.BoxFile("prompt"); !strings.Contains(prompt, "louder") || !strings.Contains(prompt, "and shorter") {
		t.Fatalf("%s", prompt)
	}
	d, err = b.Plan(t.Context(), slug)
	daemontest.Must(t, err)
	if len(d.View.Comments.Drafts) != 0 || len(d.View.Comments.Sent) != 1 || len(d.View.Comments.Sent[0].Comments) != 2 {
		t.Fatalf("%+v", d.View.Comments)
	}
	daemontest.Must(t, b.SaveLastRepos([]string{"api-1"}))
	if got := b.LastRepos(); !slices.Equal(got, []string{"api-1"}) {
		t.Fatal(got)
	}
}

func TestWindowKnowsOnlyTheClientSide(t *testing.T) {
	const module = "github.com/prajpold/flow/internal/"
	allowed := []string{"api", "client", "openspec", "plan", "sock", "split", "termtext", "tui"}
	out, err := exec.Command("go", "list", "-deps", module+"client", module+"tui").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, name := range strings.Fields(string(out)) {
		if short, ours := strings.CutPrefix(name, module); ours && !slices.Contains(allowed, short) {
			t.Errorf("the window depends on %s", name)
		}
	}
}
