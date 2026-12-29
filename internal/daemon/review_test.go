package daemon_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/client"
	"github.com/prajpold/flow/internal/daemon/daemontest"
)

func TestReviewProgressSurvives(t *testing.T) {
	t.Parallel()
	l := daemontest.New(t, "api")
	c := l.Client()
	view, _ := watch(t, c)
	slug := l.Create(c, "Say hello", "me/api")
	l.Phase(slug, api.PlanReview)
	save := func(c *client.Client, change api.ReviewChange) error {
		return c.Call(t.Context(), api.CallSaveReview, api.SaveReview{Task: slug, Change: change}, nil)
	}
	read := func(c *client.Client) (all api.Reviews) {
		t.Helper()
		daemontest.Must(t, c.Call(t.Context(), api.CallReviews, api.Target{Task: slug}, &all))
		return all
	}
	parts := map[string]string{"goal": "x"}
	var d api.PlanData
	daemontest.Must(t, c.Call(t.Context(), api.CallPlan, api.Target{Task: slug}, &d))
	daemontest.Must(t, save(c, api.ReviewChange{Kind: api.PlanKind, Pages: &api.Pages{Of: d.View.SHA, Parts: map[string]string{"goal": api.PartsSum(parts), "tests": "y"}}}))
	l.Until("the list shows the pages", func() bool { o := view(); return len(o.Items) == 1 && o.Items[0].Pages == 2 && o.Items[0].Seen == 0 })
	daemontest.Must(t, save(c, api.ReviewChange{Kind: api.PlanKind, Seen: &api.Seen{Page: "goal", Parts: parts}}))
	l.Until("the list shows the seen page", func() bool { return view().Items[0].Seen == 1 && view().Items[0].Marks != "" })
	daemontest.Must(t, save(c, api.ReviewChange{Kind: api.PlanKind, Place: &api.Place{Page: "tests"}}))
	if err := save(c, api.ReviewChange{Kind: "other"}); err == nil {
		t.Fatal("saved an unknown review")
	}
	before := l.State(slug)
	l.Kill()
	if all := read(l.Client()); len(all.Plan.Seen) != 1 || all.Plan.Place == nil || all.Plan.Place.Page != "tests" {
		t.Fatalf("%+v", all)
	}
	if now := l.State(slug); !now.UpdatedAt.Equal(before.UpdatedAt) || now.SchemaVersion != before.SchemaVersion {
		t.Fatal("the progress changed the state of the task")
	}

	c = l.Client()
	l.Hold("code")
	ended := make(chan error, 1)
	go func() { ended <- act(c, t.Context(), api.Act{Task: slug, Action: api.ActApprove, Plan: d.Ref()}) }()
	l.Reached("code")
	daemontest.Must(t, save(l.Client(), api.ReviewChange{Kind: api.CodeKind, Unfinished: &api.Unfinished{Window: "w", Note: &api.Note{ID: "n", Text: "while it works"}}}))
	l.Free("code")
	daemontest.Must(t, <-ended)
	l.Phase(slug, api.HumanReview)
	var code []api.RepoCode
	daemontest.Must(t, c.Call(t.Context(), api.CallCode, api.Target{Task: slug}, &code))
	if len(code) != 1 || len(code[0].Digests) == 0 || code[0].Digests[0] == "" {
		t.Fatalf("%+v", code)
	}
	of := api.CodeVersion([]api.Commit{{Repo: code[0].Name, Commit: code[0].Head}})
	daemontest.Must(t, save(c, api.ReviewChange{Kind: api.CodeKind, Pages: &api.Pages{Of: of, Parts: map[string]string{"changes": "z"}}}))
	l.Until("the list counts the pages of the code", func() bool { return view().Items[0].Pages == 1 && view().Items[0].Seen == 0 })
	if all := read(c); len(all.Plan.Seen) != 1 || len(all.Code.Unfinished) != 1 {
		t.Fatalf("%+v", all)
	}

	var files []string
	err := filepath.WalkDir(l.Root, func(path string, _ os.DirEntry, err error) error {
		if filepath.Base(path) == "review.json" {
			files = append(files, path)
		}
		return err
	})
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	daemontest.Must(t, os.WriteFile(files[0], []byte("not json"), 0o600))
	if all := read(c); len(all.Plan.Seen)+len(all.Code.Unfinished) != 0 {
		t.Fatalf("%+v", all)
	}
	daemontest.Must(t, save(c, api.ReviewChange{Kind: api.CodeKind, Seen: &api.Seen{Page: "changes", Parts: parts}}))
	if _, err := c.Run(t.Context(), api.KindDelete, api.DeleteRequest{Task: slug, Phase: api.HumanReview, RunID: l.State(slug).Run.RunID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := save(c, api.ReviewChange{Kind: api.CodeKind, Place: &api.Place{Page: "x"}}); err == nil {
		t.Fatal("saved the progress of a deleted task")
	}
	if _, err := os.Stat(files[0]); !os.IsNotExist(err) {
		t.Fatal("the deleted task is back")
	}
}
