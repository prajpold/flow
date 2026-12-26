package api

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestChangesRebuildTheView(t *testing.T) {
	at := func(n int) time.Time { return time.Date(2026, 12, 26, 12, n, 0, 0, time.UTC) }
	item := func(id string, n int, phase Phase) Item {
		return Item{ID: id, Group: GroupBlocked, State: State{Slug: id, Phase: phase, UpdatedAt: at(n)}}
	}
	views := []View{
		{},
		{Items: []Item{item("b", 2, Plan), item("a", 1, Done)}, Errors: []string{"broken"}, Listed: at(1), Repos: []RepoEntry{{ID: "r"}}},
		{Items: []Item{item("a", 3, Done), item("b", 2, Plan)}, Work: []Work{{ID: "1", Since: at(3)}}, Limits: &Limits{FiveHours: &Limit{Percent: 9}}},
		{Items: []Item{item("c", 4, Plan), item("a", 3, Done)}},
		{},
	}
	var client View
	for i := 1; i < len(views); i++ {
		c := Diff(views[i-1], views[i])
		if c.Empty() || !Diff(views[i], views[i]).Empty() {
			t.Fatal("wrong difference in step", i)
		}
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		var back Change
		if err := json.Unmarshal(data, &back); err != nil {
			t.Fatal(err)
		}
		client = client.Apply(back)
		if !Diff(client, views[i]).Empty() || !reflect.DeepEqual(ids(client), ids(views[i])) {
			t.Fatalf("step %d: %+v, want %+v", i, client, views[i])
		}
	}
	if got := views[1].Apply(Change{Full: true}); len(got.Items) != 0 {
		t.Fatalf("a full view keeps old tasks: %+v", got)
	}
}

func ids(v View) (out []string) {
	for _, it := range v.Items {
		out = append(out, it.ID)
	}
	return out
}

func TestEveryTaskHasOneGroup(t *testing.T) {
	blocked := func(r Reason) State { return State{Phase: Blocked, Blocked: &Block{Reason: r}} }
	merged := Repo{ApprovedCommit: "b", BaseCommit: "a", MergeCommit: "c"}
	waiting := Repo{ApprovedCommit: "b", BaseCommit: "a"}
	for _, x := range []struct {
		st      State
		running bool
		want    Group
	}{
		{State{Phase: PlanReview}, false, GroupBlocked},
		{State{Phase: HumanReview}, false, GroupBlocked},
		{blocked(Interrupted), false, GroupBlocked},
		{blocked(Stopped), false, GroupIdle},
		{State{Phase: Idle}, false, GroupIdle},
		{State{Phase: Idle}, true, GroupWorking},
		{State{Phase: Implement}, true, GroupWorking},
		{State{Phase: Plan, Run: Run{Queued: true}}, true, GroupIdle},
		{State{Phase: Done, Repos: []Repo{merged, waiting}}, false, GroupBlocked},
		{State{Phase: Done, Repos: []Repo{merged}}, false, GroupDone},
		{State{Phase: Done, Removing: true}, false, GroupWorking},
	} {
		if got := GroupOf(x.st, x.running); got != x.want {
			t.Errorf("%s running %v: %s, want %s", x.st.Label(), x.running, got, x.want)
		}
	}
}
