package gitx

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDigests(t *testing.T) {
	l := newLab(t)
	many := func(n int) string { return strings.Repeat("line\n", n) }
	files := map[string]string{"a text": many(20) + "old\n" + many(20), "logo.png": "a\x00b", "run.sh": "run\n", "moved": many(30), "end": "one\n", "zółć": "1\n"}
	for name, text := range files {
		l.write(l.main, name, text)
	}
	base := l.commit(l.main, "base")
	change := func(do func()) (string, []string) {
		t.Helper()
		l.git(l.main, "checkout", "-q", "--detach", base)
		do()
		head := l.load(l.commit(l.main, "change"))
		got, err := l.r.Digests(t.Context(), base, head)
		must(t, err)
		diff, err := l.r.Diff(t.Context(), base, head, "")
		must(t, err)
		if n := strings.Count("\n"+diff.Text, "\ndiff --git "); n != len(got) || slices.Contains(got, "") {
			t.Fatalf("%d files, digests %q", n, got)
		}
		return head, got
	}
	text := func(before, now string) func() { return func() { l.write(l.main, "a text", before+now+many(20)) } }
	_, first := change(text(many(20), "new\n"))
	if _, again := change(text(many(20), "new\n")); !slices.Equal(first, again) {
		t.Fatal(first, again)
	}
	seen := map[string]string{first[0]: "text"}
	for name, do := range map[string]func(){
		"indent":        text(many(20), "  new\n"),
		"other text":    text(many(20), "newer\n"),
		"binary":        func() { l.write(l.main, "logo.png", "a\x00c") },
		"other binary":  func() { l.write(l.main, "logo.png", "a\x00d") },
		"mode":          func() { must(t, os.Chmod(filepath.Join(l.main, "run.sh"), 0o755)) },
		"rename":        func() { l.git(l.main, "mv", "moved", "there") },
		"other rename":  func() { l.git(l.main, "mv", "moved", "elsewhere") },
		"rename + edit": func() { l.git(l.main, "mv", "moved", "there"); l.write(l.main, "there", many(30)+"more\n") },
		"no last line":  func() { l.write(l.main, "end", "one") },
		"empty":         func() { l.write(l.main, "empty", "") },
		"like a header": func() { l.write(l.main, "end", "one\ndiff --git a/x b/x\ncommit "+strings.Repeat("1", 40)+"\n") },
		"unicode":       func() { l.write(l.main, "zółć", "2\n") },
		"long line":     func() { l.write(l.main, "end", strings.Repeat("diff --git ", 9000)+"\n") },
	} {
		_, got := change(do)
		if len(got) != 1 || seen[got[0]] != "" {
			t.Errorf("%s: %q is like %q", name, got, seen[got[0]])
		}
		seen[got[0]] = name
	}
	if _, got := change(func() {
		must(t, os.Remove(filepath.Join(l.main, "end")))
		must(t, os.Symlink("run.sh", filepath.Join(l.main, "end")))
		text(many(20), "new\n")()
	}); len(got) != 3 || got[0] != first[0] {
		t.Fatal(got)
	}
	l.git(l.main, "checkout", "-q", "--detach", base)
	l.write(l.main, "a text", "top\n"+many(20)+"old\n"+many(20))
	main := l.load(l.commit(l.main, "main moved"))
	l.write(l.main, "a text", "top\n"+many(20)+"new\n"+many(20))
	head := l.load(l.commit(l.main, "task on the new main"))
	if got, err := l.r.Digests(t.Context(), main, head); err != nil || !slices.Equal(got, first) {
		t.Fatal(got, first, err)
	}
	if got, err := l.r.Digests(t.Context(), head, head); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	if _, err := l.r.Digests(t.Context(), base, strings.Repeat("0", 39)+"1"); err == nil {
		t.Fatal("no error for an unknown commit")
	}
}
