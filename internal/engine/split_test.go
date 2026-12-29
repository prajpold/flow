package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/state"
)

func TestPlanKeepsItsSplit(t *testing.T) {
	w, e := newWorld(t)
	e.Tracks = 6
	w.planned(e)
	task := e.Store.Task(slug)
	p, first, _, err := task.Plan()
	must(t, err)
	if p.Split == nil || p.Split.Limit != 6 || w.plans[0].Tracks != 6 {
		t.Fatalf("%+v %+v", p.Split, w.plans[0])
	}
	wantCode(t, e.Replan(t.Context(), "", nil, 13), 2)
	wantCode(t, e.Replan(t.Context(), "", nil, -1), 2)
	must(t, e.Replan(t.Context(), "", nil, 3))
	w.wantPhase(e, state.PlanReview)
	p, second, _, err := task.Plan()
	must(t, err)
	if len(w.plans) != 1 || p.Revision != 1 || p.Split.Limit != 3 || second == first {
		t.Fatalf("%d %+v", len(w.plans), p.Split)
	}
	wantErr(t, e.Approve(t.Context(), api.PlanRef{Revision: 1, SHA: first}), api.CodeStale)
	must(t, e.Replan(t.Context(), "shorter", nil, 0))
	if last := w.plans[len(w.plans)-1]; last.Tracks != 3 || strings.Contains(last.Previous, "split") {
		t.Fatal(last.Tracks, last.Previous)
	}
	must(t, e.Replan(t.Context(), "shorter", nil, 5))
	if p, _, _, err := task.Plan(); err != nil || p.Split.Limit != 5 || w.state(e).MaxTracks != 5 {
		t.Fatalf("%+v %v", p.Split, err)
	}
}

func TestPlanOfAnOlderFlowCanBeApproved(t *testing.T) {
	w, e := newWorld(t)
	w.planned(e)
	task := e.Store.Task(slug)
	text, err := task.Read(state.PlanFile)
	must(t, err)
	var saved map[string]json.RawMessage
	must(t, json.Unmarshal([]byte(text), &saved))
	delete(saved, "split")
	data, err := json.MarshalIndent(saved, "", "  ")
	must(t, err)
	must(t, task.Write(state.PlanFile, data))
	v, _, err := e.PlanView(t.Context())
	must(t, err)
	if v.Plan.Split != nil || !strings.Contains(v.Text(), "an older flow made this plan") {
		t.Fatal(v.Text())
	}
	must(t, approve(t.Context(), e))
	w.wantPhase(e, state.HumanReview)
	if after, err := task.Read(state.PlanFile); err != nil || after != string(data) {
		t.Fatal("the plan was rewritten", err)
	}
}
