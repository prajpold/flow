package state

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSlug(t *testing.T) {
	if got := Slug("feat/aml-risk-rules"); got != "feat-aml-risk-rules-ef0d9b" {
		t.Fatal(got)
	}
	if Slug("feat/a-b") == Slug("feat-a/b") {
		t.Fatal("różne branche mają ten sam katalog")
	}
	if got := Slug(".."); got == ".." || strings.Contains(Slug("a/../b"), "/") {
		t.Fatal(got)
	}
}

func TestSaveLoad(t *testing.T) {
	task := Store{Root: t.TempDir()}.Task("x")
	st, err := task.Load()
	if err != nil || st.Phase != Idle {
		t.Fatal(st, err)
	}
	st.Phase = PlanReview
	if err := task.Save(st); err != nil {
		t.Fatal(err)
	}
	raw, _ := task.Read(StateFile)
	for _, want := range []string{`"step": null`, `"blocked": null`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("brak %s w %s", want, raw)
		}
	}
	if got, err := task.Load(); err != nil || got != st {
		t.Fatal(got, err)
	}
	info, _ := os.Stat(task.Path(StateFile))
	dir, _ := os.Stat(task.Dir)
	if info.Mode().Perm() != 0o600 || dir.Mode().Perm() != 0o700 {
		t.Fatal(info.Mode(), dir.Mode())
	}
	entries, _ := os.ReadDir(task.Dir)
	if len(entries) != 1 {
		t.Fatalf("zostały pliki tymczasowe: %v", entries)
	}
}

func TestLoadRejectsBadFiles(t *testing.T) {
	for _, data := range []string{`{`, `{"schema_version": 2}`, `{"schema_version": 1, "phase": "BLOCKED"}`} {
		task := Store{Root: t.TempDir()}.Task("x")
		if err := task.Write(StateFile, []byte(data)); err != nil {
			t.Fatal(err)
		}
		if _, err := task.Load(); err == nil {
			t.Errorf("przyjęto %s", data)
		}
	}
}

func TestLock(t *testing.T) {
	s := Store{Root: t.TempDir()}
	l, err := s.Lock("w")
	if err != nil {
		t.Fatal(err)
	}
	var locked *LockedError
	if _, err := s.Lock("w"); !errors.As(err, &locked) || locked.PID != os.Getpid() {
		t.Fatal(err)
	}
	other, err := s.Lock("inny")
	if err != nil {
		t.Fatal(err)
	}
	other.Release()
	if pid, held, err := s.LockOwner("w"); err != nil || !held || pid != os.Getpid() {
		t.Fatal(pid, held, err)
	}
	l.Release()
	if _, held, err := s.LockOwner("w"); err != nil || held {
		t.Fatal(held, err)
	}
	if l, err = s.Lock("w"); err != nil {
		t.Fatal(err)
	}
	l.Release()
}

func TestTail(t *testing.T) {
	task := Task{Dir: t.TempDir()}
	task.Write("log", []byte("1\n2\n3\n4\n"))
	for _, c := range []struct {
		lines int
		bytes int64
		want  string
	}{{2, 100, "3\n4\n"}, {9, 100, "1\n2\n3\n4\n"}, {9, 3, "\n4\n"}} {
		if got, err := task.Tail("log", c.lines, c.bytes); err != nil || got != c.want {
			t.Errorf("Tail(%d, %d) = %q, %v", c.lines, c.bytes, got, err)
		}
	}
}

func TestArchiveSameSecond(t *testing.T) {
	task := Task{Dir: t.TempDir()}
	now := time.Now()
	for range 2 {
		task.Write(PlanFile, []byte("x"))
		if err := task.Archive(now); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(task.Path("archive"))
	if len(entries) != 2 {
		t.Fatal(entries)
	}
}

func TestAllowedAfterLimit(t *testing.T) {
	st := State{Phase: Blocked, LoopCount: 2, MaxLoops: 2, Blocked: &Block{Reason: MaxLoops, ResumePhase: AutoReview}}
	if st.Allows(ActResume) || st.Allows(ActVerify) || !st.Allows(ActRework) || !st.Allows(ActResetLoops) {
		t.Fatal(st.Allowed())
	}
	st.LoopCount = 0
	if !st.Allows(ActResume) || !st.Allows(ActVerify) {
		t.Fatal(st.Allowed())
	}
	if (State{Phase: Done, MergeCommit: "x"}).Allows(ActVerify) || slices.Contains(State{Phase: HumanReview}.Allowed(), ActMerge) {
		t.Fatal("niedozwolone przejście")
	}
}
