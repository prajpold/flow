package repos

import (
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/state"
)

func TestTasks(t *testing.T) {
	store := state.Store{Root: t.TempDir()}
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	save := func(slug string, st state.State) {
		t.Helper()
		st.SchemaVersion, st.Repos = state.SchemaVersion, []state.Repo{{ID: "api-1", Name: "api", Main: true}, {ID: "web-1", Name: "web"}}
		if err := store.Task(slug).Save(st); err != nil {
			t.Fatal(err)
		}
	}
	limit := func(d time.Duration) *state.Block {
		return &state.Block{Reason: state.UsageLimit, ResumePhase: state.Plan, RetryAfter: now.Add(d)}
	}
	save("old", state.State{Phase: state.PlanReview, UpdatedAt: now})
	save("limited", state.State{Phase: state.Blocked, Blocked: limit(time.Hour), UpdatedAt: now.Add(time.Minute)})
	save("passed", state.State{Phase: state.Blocked, Blocked: limit(-time.Hour), UpdatedAt: now.Add(-time.Minute)})
	save("reset", state.State{Phase: state.Idle, Sandbox: "flow-reset", UpdatedAt: now.Add(-time.Hour)})
	save("cleaned", state.State{Phase: state.Idle})
	if err := store.Task("v1").Write(state.StateFile, []byte(`{"schema_version":1}`)); err != nil {
		t.Fatal(err)
	}
	lock, err := store.Lock("old")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	all, err := Tasks(store, now)
	if err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for _, x := range all.Tasks {
		slugs = append(slugs, x.State.Slug)
	}
	if got := strings.Join(slugs, " "); got != "limited old passed reset" || !all.LimitUntil.Equal(now.Add(time.Hour)) {
		t.Fatal(got, all.LimitUntil)
	}
	if len(all.Errors) != 1 || !strings.Contains(all.Errors[0], "older flow") {
		t.Fatal(all.Errors)
	}
	if old := all.Tasks[1]; !old.Running || len(old.Allowed) != 0 || old.Names() != "api, web" {
		t.Fatalf("%+v", old)
	}
}
