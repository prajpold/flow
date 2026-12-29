package state

import (
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func TestReviewProgress(t *testing.T) {
	task := Task{Dir: t.TempDir()}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	save := func(c api.ReviewChange) api.Reviews {
		t.Helper()
		all, err := task.SaveReview(c, now)
		if err != nil {
			t.Fatal(err)
		}
		if again := task.Reviews(); !reflect.DeepEqual(again, all) {
			t.Fatalf("%+v is not %+v", again, all)
		}
		return all
	}
	if got := task.Reviews(); got.Stamp() != "" || !reflect.DeepEqual(got, api.Reviews{}) {
		t.Fatalf("%+v", got)
	}
	one, two := map[string]string{"a": "1", "b": "2"}, map[string]string{"c": "3"}
	save(api.ReviewChange{Kind: api.CodeKind, Pages: &api.Pages{Of: "v1", Parts: map[string]string{"step-1": api.PartsSum(one), "tests": api.PartsSum(two)}}})
	save(api.ReviewChange{Kind: api.CodeKind, Seen: &api.Seen{Page: "step-1", Parts: one}})
	all := save(api.ReviewChange{Kind: api.CodeKind, Seen: &api.Seen{Page: "tests", Parts: map[string]string{"c": "old"}}})
	if seen, pages := all.Code.Count("v1"); seen != 1 || pages != 2 || !all.Code.Seen["tests"].At.Equal(now) || len(all.Plan.Seen) != 0 {
		t.Fatalf("%d %d %+v", seen, pages, all)
	}
	if _, pages := all.Code.Count("v2"); pages != 0 {
		t.Fatal("counts pages of another code")
	}
	stamp := all.Stamp()
	all = save(api.ReviewChange{Kind: api.CodeKind, Place: &api.Place{Of: "v1", Page: "tests", Side: "x", Right: true}})
	if all.Stamp() != stamp || all.Code.Place.Page != "tests" {
		t.Fatal("the place changes the marks")
	}
	all = save(api.ReviewChange{Kind: api.CodeKind, NotSeen: "step-1"})
	if len(all.Code.Seen) != 1 || all.Stamp() == stamp {
		t.Fatalf("%+v", all)
	}
	text := func(window, text string) api.ReviewChange {
		return api.ReviewChange{Kind: api.PlanKind, Unfinished: &api.Unfinished{Window: window, Comment: &plan.Comment{ID: "goal", Text: text}}}
	}
	save(text("a", "one"))
	save(text("b", "two"))
	save(text("a", "one more"))
	if all = save(text("b", "")); len(all.Plan.Unfinished) != 1 || all.Plan.Unfinished[0].Text() != "one more" || len(all.Code.Seen) != 1 {
		t.Fatalf("%+v", all.Plan)
	}
	if err := os.WriteFile(task.Path(ReviewedFile), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := task.Reviews(); !reflect.DeepEqual(got, api.Reviews{}) {
		t.Fatalf("%+v", got)
	}
	save(api.ReviewChange{Kind: api.PlanKind, Seen: &api.Seen{Page: "goal"}})
}
