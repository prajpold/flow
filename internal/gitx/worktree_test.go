package gitx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddWorktreeKeepsForeignPaths(t *testing.T) {
	l := newLab(t, false)
	ctx := t.Context()
	foreign := filepath.Join(filepath.Dir(l.main), "foreign")
	l.git(l.main, "worktree", "add", "-q", "-b", "own-work", foreign)
	l.write(foreign, "file", "unsaved\n")
	if _, err := l.r.AddWorktree(ctx, foreign, "task", l.base); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatal(err)
	}
	if err := l.r.DropWorktree(ctx, foreign, "task", l.base); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(foreign, "file")); err != nil || string(data) != "unsaved\n" {
		t.Fatal("a foreign worktree was touched", err)
	}

	away := foreign + "-away"
	if err := os.Rename(foreign, away); err != nil {
		t.Fatal(err)
	}
	if _, err := l.r.AddWorktree(ctx, foreign, "task", l.base); err == nil || !strings.Contains(err.Error(), "registered") {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(l.main), "trees", "task")
	if _, err := l.r.AddWorktree(ctx, path, "bad..name", l.base); err == nil {
		t.Fatal("bad branch name accepted")
	}
	if _, err := l.r.AddWorktree(ctx, path, "task", l.base); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := l.r.DropWorktree(ctx, path, "task", l.base); err != nil {
		t.Fatal(err)
	}
	list := l.git(l.main, "worktree", "list", "--porcelain")
	if !strings.Contains(list, foreign) || strings.Contains(list, path) {
		t.Fatalf("worktrees: %s", list)
	}
	if got := l.git(l.main, "branch", "--list", "task"); got != "" {
		t.Fatal(got)
	}
	if err := os.Rename(away, foreign); err != nil {
		t.Fatal(err)
	}
	l.git(foreign, "status")
}
