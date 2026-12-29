package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

func planOf(limit int, steps ...plan.Step) api.PlanData {
	d := plan.Plan{Revision: 1, Goal: "Lock accounts after failed logins.", Tests: []plan.Test{{ID: "test-1", Repo: steps[0].Repo, Step: "step-1", Text: "The fifth failure locks."}}}
	for i, s := range steps {
		s.ID, s.Change = fmt.Sprintf("step-%d", i+1), plan.Add
		if s.Text == "" {
			s.Text = fmt.Sprintf("Do part %d.", i+1)
		}
		d.Steps = append(d.Steps, s)
	}
	d.Divide(limit)
	return api.PlanData{View: plan.View{Plan: d, SHA: "s"}}
}

func lockPlan(limit int) api.PlanData {
	step := func(repo, track, text, file string, needs ...string) plan.Step {
		return plan.Step{Repo: repo, Track: track, Text: text, Files: []string{file}, Needs: needs}
	}
	return planOf(limit,
		step("aml-service", "contract", "Add the lock fields and status 423.", "openapi.yaml"),
		step("aml-service", "contract", "Count failed attempts in the database.", "db/lock.sql", "step-1"),
		step("aml-service", "lockout", "Lock the account after five failures.", "login.go", "step-2"),
		step("aml-service", "admin-unlock", "Let an admin unlock an account.", "admin/routes.go", "step-2"),
		step("aml-service", "audit", "Record every unlock.", "admin/routes.go", "step-1"),
		step("aml-panel", "login-message", "Show that the account is locked.", "Login.tsx", "step-1"),
		step("aml-panel", "login-message", "Show the time left.", "Countdown.tsx", "step-6"))
}

func openSummary(t *testing.T, w, h int, d api.PlanData) *ui {
	t.Helper()
	u := newUI(t, w, h)
	u.b.plans["reset"] = d
	u.open("reset")
	u.keys("G")
	return u
}

func TestTracksOfThePlan(t *testing.T) {
	for _, w := range []int{40, 60, 80, 112, 123, 124, 160} {
		u := openSummary(t, w, 70, lockPlan(4))
		u.shows("4 tracks", "first contract, then the other", "◐ Plan", "┃ contract", "lockout", "admin-unlock", "login-message", "○ your review",
			"What contract does", "1   Add the lock fields and", "enter  steps", "i  comment")
		for _, s := range strings.Split(u.text(), "\n") {
			if len([]rune(s)) > w {
				t.Fatalf("%d: %q", w, s)
			}
		}
		if wide := strings.Contains(u.text(), "┳"); wide != (w >= 124) {
			t.Fatalf("%d: %s", w, u.text())
		}
		if stages := strings.Contains(u.text(), "○ code ━ ○ tests ━ ○ auto review"); stages != (w >= 60) {
			t.Fatalf("%d: %s", w, u.text())
		}
		u.keys("j", "j")
		u.shows("┃ admin-unlock", "What admin-unlock does", "4   Let an admin", "5   Record every unlock.", "audit joined admin-unlock:")
		u.hides("┃ contract", "What contract does")
		u.keys("j", "j")
		u.shows("┃ ", "What happens after", "·   An automatic review of")
		u.keys("j")
		u.shows("┃  Goal")
		u.keys("k", "k", "enter")
		u.shows("Steps", "aml-panel")
		if at, _ := pointed[target](&u.m.review); at.id != "step-6" {
			t.Fatal(at)
		}
	}
}

func TestShapesOfTheGraph(t *testing.T) {
	apart := openSummary(t, 124, 70, planOf(4, trackStep("a"), trackStep("b"), trackStep("c"), trackStep("d"), trackStep("d")))
	apart.shows("4 tracks", "◐ Plan ━┫", "┏━ ○ code", "○ your review")
	apart.hides("first a")
	small := openSummary(t, 90, 70, planOf(4, trackStep("a"), trackStep("b"), trackStep("a"), trackStep("b"), trackStep("b")))
	small.shows("2 tracks", "┏━ ○ code", "┗━ ○ code")
	deep := openSummary(t, 160, 70, planOf(5, trackStep("a"), trackStep("b", "step-1"), trackStep("c", "step-1"), trackStep("d", "step-2", "step-3"), trackStep("e")))
	deep.shows("5 tracks", "a", "d  also waits for b", "┗━")
	deep.hides("first a", "┳")
}

func TestOneTrack(t *testing.T) {
	u := openSummary(t, 100, 40, samplePlanData())
	u.shows("1 track", "an older flow made this plan")
	u.hides("◐ Plan", "Large plan")
	u.keys("a")
	u.shows("Approve the plan?")
	u.hides("one agent")
	d := lockPlan(1)
	u = openSummary(t, 100, 40, d)
	u.shows("1 track", "the limit is 1 track")
	u = openSummary(t, 100, 40, lockPlan(2))
	u.shows("1 track", "no tracks could work at the same time")
}

func samplePlanData() api.PlanData { return api.PlanData{View: sampleView()} }

func TestApproveSaysOneAgentWorks(t *testing.T) {
	u := openSummary(t, 120, 60, lockPlan(4))
	u.keys("a")
	u.shows("Approve the plan?", "one agent carries out all 4 tracks, they do not work at the same time yet")
}

func TestCommentOnATrack(t *testing.T) {
	for _, w := range []int{60, 130} {
		u := openSummary(t, w, 70, lockPlan(4))
		u.keys("j", "i")
		u.typed("split it more")
		u.keys("enter")
		u.shows("Track lockout", "steps 3", "│ split it more", "comments 1")
		if got := u.b.plans["reset"].View.Comments.Drafts; len(got) != 1 || got[0].ID != "track/lockout" {
			t.Fatalf("%+v", got)
		}
	}
}

func TestLargePlan(t *testing.T) {
	var apart, tied []plan.Step
	for i := range 24 {
		one := plan.Step{Repo: "aml-service", Track: "export"}
		if i%2 == 1 {
			one = plan.Step{Repo: "aml-panel", Track: "panel"}
		}
		apart = append(apart, one)
		if i > 0 {
			one.Needs = []string{"step-1"}
		}
		tied = append(tied, one)
	}
	u := openSummary(t, 100, 80, planOf(4, apart...))
	u.shows("Large plan: 24 steps, 0 files", "It has 2 parts that do not depend", "1  export", "2  panel", "12 steps")
	u = openSummary(t, 60, 80, planOf(4, tied...))
	u.shows("Large plan: 24 steps", "Consider only the", "shared part first")
	u.hides("separate tasks")
	files := lockPlan(4)
	for i := range 41 {
		files.View.Plan.Steps[0].NewFiles = append(files.View.Plan.Steps[0].NewFiles, fmt.Sprint(i))
	}
	openSummary(t, 100, 80, files).shows("Large plan: 7 steps, 47 files")
}

func TestTracksOnASmallScreen(t *testing.T) {
	for _, w := range []int{60, 130} {
		u := openSummary(t, w, 24, lockPlan(4))
		var seen []string
		for range 40 {
			for _, name := range []string{"contract", "lockout", "admin-unlock", "login-message"} {
				if strings.Contains(u.text(), "┃ "+name) && !slices.Contains(seen, name) {
					seen = append(seen, name)
				}
			}
			u.keys("j")
		}
		if len(seen) != 4 {
			t.Fatalf("%d: %v\n%s", w, seen, u.text())
		}
	}
}

func trackStep(track string, needs ...string) plan.Step {
	return plan.Step{Repo: "aml-service", Track: track, Needs: needs}
}
