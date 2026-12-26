package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/state"
)

func (l *lab) answer(text string) {
	l.t.Helper()
	must(l.t, os.WriteFile(filepath.Join(l.sbx.Home(l.sandboxName()), "naming"), []byte(text), 0o600))
}

func TestClaudeNamesTheTask(t *testing.T) {
	l := newLab(t, "api")
	first := l.plan("Zr\u00f3b wyszukiwanie", "api")
	if first.New.Title != "" || first.New.Branch != "zrob-wyszukiwanie" || len(first.Warnings) != 0 {
		t.Fatalf("without a sandbox: %+v %v", first.New, first.Warnings)
	}
	l.answer(`{"title":" \"Add search\u001b[31m by  name.\" ","branch":"Feature/Add_search BY ../name"}`)
	var names []string
	for range 2 {
		c := l.plan("zrob mi wyszukiwanie po nazwie", "api")
		st, _, err := c.Status(t.Context())
		must(t, err)
		if st.Title != "Add search by name" || st.Phase != state.PlanReview || len(c.Warnings) != 0 {
			t.Fatalf("%+v %v", st, c.Warnings)
		}
		if _, err := os.Stat(l.project(c, "api")); err != nil || !strings.HasPrefix(c.Slug, st.Branch+"-") {
			t.Fatal("the worktree does not have the name of the branch:", c.Slug, err)
		}
		names = append(names, st.Branch)
		must(t, c.Reset(t.Context(), false))
		if st, _, _ := c.Status(t.Context()); st.Title != "Add search by name" {
			t.Fatal("reset lost the title")
		}
	}
	if names[0] != "feature-add-search-by-name" || names[1] != "feature-add-search-by-name-2" {
		t.Fatal(names)
	}
	if status := l.sbx.Status(l.sandboxName()); status != "stopped" {
		t.Fatal("after the plan the sandbox is", status)
	}
	if left, _ := filepath.Glob(filepath.Join(l.sbx.Home(l.sandboxName()), ".flow", "naming-*")); len(left) != 0 {
		t.Fatal("left in the sandbox:", left)
	}
	c, err := l.NewTask(t.Context(), NewTask{Repos: []string{"api"}, Description: "x", Branch: "feat/Own"})
	must(t, err)
	if c.New.Branch != "feat/Own" || c.New.Title != "Add search by name" {
		t.Fatalf("%+v", c.New)
	}
	must(t, c.Discard(t.Context()))
	for _, call := range l.sbx.Calls() {
		if strings.Contains(call, "wyszukiwanie po") {
			t.Fatal("the prompt is in the arguments of sbx")
		}
	}
}

func TestTaskWithoutAName(t *testing.T) {
	l := newLab(t, "api")
	l.plan("First", "api")
	for name, text := range map[string]string{"no title": `{"title":" ","branch":"x"}`, "not JSON": `null`} {
		l.answer(text)
		c := l.create("Crash on start", "api")
		if c.New.Title != "" || c.New.Branch != "crash-on-start" || len(c.Warnings) != 1 {
			t.Fatalf("%s: %+v %v", name, c.New, c.Warnings)
		}
		must(t, c.Discard(t.Context()))
		if status := l.sbx.Status(l.sandboxName()); status != "stopped" {
			t.Fatal("the sandbox still runs:", status)
		}
	}
	l.answer(`{"title":"Fix the crash","branch":"\u65e5\u672c"}`)
	c := l.create("Crash on start", "api")
	if c.New.Title != "Fix the crash" || c.New.Branch != "crash-on-start" {
		t.Fatalf("%+v", c.New)
	}
	must(t, c.Discard(t.Context()))
	l.git(l.src("me/api"), "rm", "-q", ".flow/config.json")
	l.save("me/api", nil)
	if _, err := l.NewTask(t.Context(), NewTask{Repos: []string{"api"}, Description: "x"}); err == nil {
		t.Fatal("a repository without a configuration was accepted")
	}
	if own, err := l.Store().OwnSandbox(); err != nil || own == nil {
		t.Fatal("the sandbox stayed in use", err)
	} else {
		own.Release()
	}
}

func TestCleanTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Add search":                 "Add search",
		" 'Fix\n the\tcrash.' ":      "Fix the crash",
		"\x1b]0;x\x07Add search":     "Add search",
		"...":                        "",
		strings.Repeat("\u017c", 70): strings.Repeat("\u017c", 59) + "\u2026",
	} {
		if got := cleanTitle(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestBrokenSandboxStopsNaming(t *testing.T) {
	l := newLab(t, "api")
	c := l.plan("First", "api")
	must(t, errors.Join(c.Reset(t.Context(), false), c.Clean(t.Context())))
	l.sbx.Set("fail-policy", "broken")
	if _, err := l.NewTask(t.Context(), NewTask{Repos: []string{"api"}, Description: "x"}); !errors.Is(err, engine.ErrSandbox) {
		t.Fatal(err)
	}
}
