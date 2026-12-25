package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/state"
)

func TestFromPlanToMerge(t *testing.T) {
	h := newHost(t)
	h.log = "\x1b[31mczytam kod\x1b[0m\n"
	h.want(0, "", "plan", "zadanie")
	h.contains(&h.stdout, "czytam kod", "# Plan zadania", "[PLAN_REVIEW] feat/x", "Dalej: flow approve")
	if strings.ContainsAny(h.stdout.String(), "\x1b\a") {
		t.Fatalf("sekwencje sterujące na ekranie: %q", &h.stdout)
	}

	h.want(0, "", "approve")
	h.contains(&h.stdout, "testy: ok", "VERDICT: PASS", "[HUMAN_REVIEW]", "Dalej: flow review")

	h.diff.Files = []string{"main.go", "CLAUDE.md"}
	h.user.ReviewCmd = []string{h.script(`echo "args: $@"`), "{scope}", "{base}"}
	h.want(0, "", "review")
	h.contains(&h.stdout, "Zmienione pliki krytyczne:\n  CLAUDE.md\n", "args: -r c0..HEAD -w c0", "flow rework")

	h.want(0, "", "rework", "popraw nazwy")
	h.wantPhase(state.HumanReview)

	h.want(0, "tak\n", "done")
	h.contains(&h.stdout, "flow merge", "git push -u origin feat/x")
	h.wantPhase(state.Done)

	h.main, h.behind = "c9", true
	h.want(0, "tak\n", "merge")
	h.contains(&h.stdout, "feat/x -> main", "Commity: 3", "CLAUDE.md", "za origin", "nikt nie testował", "git push origin main")
	if st := h.wantPhase(state.Done); st.MergeCommit != "scalony" {
		t.Fatalf("stan: %+v", st)
	}
}

func TestMergeConflict(t *testing.T) {
	h := reviewed(t)
	h.want(0, "tak\n", "done")
	h.conflict = true
	h.want(1, "tak\n", "merge")
	if st := h.wantPhase(state.Done); st.MergeCommit != "" {
		t.Fatal("konflikt zapisano jako merge")
	}
}

func reviewed(t *testing.T) *host {
	t.Helper()
	h := newHost(t)
	h.want(0, "", "plan", "zadanie")
	h.want(0, "", "approve")
	return h
}

func TestConfirmationNeedsHuman(t *testing.T) {
	h := reviewed(t)
	for _, answer := range []string{"", "\n", "nie\n", "t\n"} {
		h.want(130, answer, "done")
		h.wantPhase(state.HumanReview)
		h.want(130, answer, "reset", "--force")
		h.wantPhase(state.HumanReview)
	}
	// Potok z "tak" to nie człowiek przy terminalu.
	h.env.Interactive = false
	h.want(2, "tak\n", "done")
	h.want(2, "tak\n", "done", "--force")
	h.want(2, "tak\n", "reset", "--force")
	h.wantPhase(state.HumanReview)

	h.env.Interactive = true
	h.want(0, "tak\n", "done")
	h.want(130, "nie\n", "merge")
	h.env.Interactive = false
	h.want(2, "tak\n", "merge")
	if h.main != "c0" {
		t.Fatal("merge bez zgody")
	}
	// Zwykły reset niczego nie porzuca, więc nie pyta.
	h.want(0, "", "reset")
	h.wantPhase(state.Idle)
}

// Odmowa ma przyjść przed pytaniem o zgodę.
func TestRefusesBeforeAsking(t *testing.T) {
	h := newHost(t)
	for _, cmd := range []string{"done", "merge"} {
		h.want(2, "tak\n", cmd)
		if h.stdout.Len() != 0 {
			t.Fatalf("flow %s zapytał: %s", cmd, &h.stdout)
		}
	}
}

func TestDoneForce(t *testing.T) {
	h := reviewed(t)
	h.head = "ręczna zmiana"
	h.want(2, "tak\n", "done")
	h.contains(&h.stderr, "flow verify")
	h.want(0, "tak\n", "done", "--force")
	h.wantPhase(state.Done)
}

func TestUsageErrors(t *testing.T) {
	h := newHost(t)
	for _, args := range [][]string{
		{"nieznana"}, {"plan"}, {"plan", ""}, {"plan", "a", "b"}, {"status", "x"}, {"status", "--xml"},
		{"rework", "a", "b"}, {"approve"}, {"rework", "x"}, {"edit-plan"}, {"cancel"}, {"help", "nieznana"},
	} {
		h.want(2, "", args...)
		if !strings.HasPrefix(h.stderr.String(), "flow: ") {
			t.Errorf("%v: %s", args, &h.stderr)
		}
	}
	h.wantPhase(state.Idle)
	reviewed(t).want(2, "", "rework") // brak uwag
}

func TestHelp(t *testing.T) {
	h := newHost(t)
	for _, args := range [][]string{{}, {"--help"}, {"help"}} {
		h.want(0, "", args...)
		h.contains(&h.stdout, "Komendy:", "approve", "reset-loops")
	}
	h.want(0, "", "done", "--help")
	h.contains(&h.stdout, "flow done [--force]", "--force")
}

func TestLocked(t *testing.T) {
	h := newHost(t)
	lock, err := state.Store{Root: h.root}.Lock(state.WorkspaceID(h.ws))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	h.want(3, "", "plan", "zadanie")
	h.want(0, "", "status", "--json")
	var got statusJSON
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Running || got.Allowed == nil || len(got.Allowed) != 0 {
		t.Fatalf("status: %s", &h.stdout)
	}
}

func TestStatusJSON(t *testing.T) {
	h := reviewed(t)
	h.want(0, "", "status", "--json")
	var got statusJSON
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Running || got.State.Phase != state.HumanReview || got.State.Branch != "feat/x" ||
		!slices.Equal(got.Allowed, got.State.Allowed()) {
		t.Fatalf("status: %s", &h.stdout)
	}
}

func TestEscapeControls(t *testing.T) {
	in := "{\n\"a\": \"ż\u009b31m\u202e\"\n}"
	out := escapeControls([]byte(in))
	if bytes.ContainsAny(out, "\u009b\u202e") {
		t.Fatalf("%q", out)
	}
	var a, b any
	if json.Unmarshal([]byte(in), &a) != nil || json.Unmarshal(out, &b) != nil || a.(map[string]any)["a"] != b.(map[string]any)["a"] {
		t.Fatalf("dane się zmieniły: %q", out)
	}
}

func TestDescribeBlocked(t *testing.T) {
	retry := time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)
	st := state.State{Branch: "feat/x", Phase: state.Blocked, MaxLoops: 2, Blocked: &state.Block{
		Reason: state.UsageLimit, Message: "limit planu", ResumePhase: state.Implement, RetryAfter: retry,
	}}
	got := describe(st, false)
	for _, want := range []string{"[BLOCKED usage_limit]", "limit planu", retry.Local().Format("2006-01-02 15:04"), "Dalej: flow resume"} {
		if !strings.Contains(got, want) {
			t.Fatalf("brak %q w:\n%s", want, got)
		}
	}
	st.Blocked.Reason, st.Blocked.ResumePhase, st.LoopCount = state.MaxLoops, state.AutoReview, 2
	if next(st) != "flow reset-loops" {
		t.Fatal(next(st))
	}
	st.LoopCount = 0
	if next(st) != "flow resume" {
		t.Fatal(next(st))
	}
	st = state.State{Branch: "feat/x", Phase: state.AutoReview, Step: state.StepTests, LoopCount: 1, MaxLoops: 2}
	if got := describe(st, true); !strings.Contains(got, "[AUTO_REVIEW 2/2]") || !strings.Contains(got, "flow cancel") {
		t.Fatal(got)
	}
	if got := describe(st, false); !strings.Contains(got, "został zabity") {
		t.Fatal(got)
	}
}

func TestLoopLimitThenReset(t *testing.T) {
	h := newHost(t)
	h.verdict = state.Fail
	h.want(0, "", "plan", "zadanie")
	h.want(1, "", "approve")
	h.contains(&h.stderr, "max_loops")
	h.contains(&h.stdout, "Dalej: flow reset-loops")
	h.want(2, "", "resume")
	h.want(0, "", "reset-loops")
	h.contains(&h.stdout, "Dalej: flow resume")
	h.verdict = state.Pass
	h.want(0, "", "resume")
	h.wantPhase(state.HumanReview)
}

// Ctrl+C i flow cancel wysyłają ten sam sygnał.
func TestInterrupt(t *testing.T) {
	for name, stop := range map[string]func(h *host){
		"SIGINT":      func(*host) { syscall.Kill(os.Getpid(), syscall.SIGINT) },
		"SIGHUP":      func(*host) { syscall.Kill(os.Getpid(), syscall.SIGHUP) },
		"flow cancel": func(h *host) { h.engine().Cancel() },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			h.onPlan = func(ctx context.Context) error {
				stop(h)
				<-ctx.Done()
				return ctx.Err()
			}
			h.want(130, "", "plan", "zadanie")
			if st := h.wantPhase(state.Blocked); st.Blocked.Reason != state.Interrupted {
				t.Fatalf("stan: %+v", st)
			}
			h.contains(&h.stdout, "Dalej: flow resume")
			h.contains(&h.stderr, "Przerywam")
		})
	}
}

// Ctrl+C w edytorze trafia też do flow, ale nie przerywa komendy.
func TestInterruptInChildIsIgnored(t *testing.T) {
	h := newHost(t)
	h.want(0, "", "plan", "zadanie")
	h.user.EditorCmd = []string{h.script("kill -INT $PPID; sleep 0.2")}
	h.want(0, "", "edit-plan")
}

func TestEditPlan(t *testing.T) {
	h := newHost(t)
	h.want(0, "", "plan", "zadanie")
	h.user.EditorCmd = []string{h.script(`pwd -P > pwd.txt; echo "$1" > "$2"; chmod 644 "$2"`), "nowy plan"}
	h.want(0, "", "edit-plan")
	task := state.Store{Root: h.root}.Task(state.Slug("feat/x"))
	if got, _ := task.Read(state.PlanFile); got != "nowy plan\n" {
		t.Fatalf("plan: %q", got)
	}
	want, _ := filepath.EvalSymlinks(task.Dir)
	if got, _ := task.Read("pwd.txt"); strings.TrimSpace(got) != want {
		t.Fatalf("edytor wystartował w %s", got)
	}
	if info, _ := os.Stat(task.Path(state.PlanFile)); info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	h.user.EditorCmd = []string{"flow-nie-ma-takiego-edytora"}
	h.want(1, "", "edit-plan")
	h.contains(&h.stderr, "editor_cmd")
}

func TestReviewReplacesNotes(t *testing.T) {
	h := reviewed(t)
	task := state.Store{Root: h.root}.Task(state.Slug("feat/x"))
	h.user.ReviewCmd = []string{h.script("echo pierwsze")}
	h.want(0, "", "review")
	h.user.ReviewCmd = []string{h.script("echo drugie; exit 3")}
	h.want(1, "", "review")
	if got, _ := task.Read(state.HumanReviewFile); got != "pierwsze\n" {
		t.Fatalf("nieudane review nadpisało uwagi: %q", got)
	}
	h.user.ReviewCmd = []string{"true"}
	h.want(0, "", "review")
	h.contains(&h.stdout, "flow done")
	if got, _ := task.Read(state.HumanReviewFile); got != "" {
		t.Fatalf("zostały stare uwagi: %q", got)
	}
}

func TestExpandReview(t *testing.T) {
	cmd := []string{"tuicr", "--stdout", "{scope}", "--od={base}"}
	got := expandReview(cmd, engine.ReviewInfo{Base: "a", Head: "a"})
	if !slices.Equal(got, []string{"tuicr", "--stdout", "-w", "--od=a"}) {
		t.Fatal(got)
	}
	got = expandReview(cmd, engine.ReviewInfo{Base: "a", Head: "b"})
	if !slices.Equal(got, []string{"tuicr", "--stdout", "-r", "a..HEAD", "-w", "--od=a"}) {
		t.Fatal(got)
	}
}

func TestLogin(t *testing.T) {
	h := newHost(t)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	token := "sk-ant-oat01-tajne\n"
	h.env.ReadToken = func(context.Context) (string, error) { return token, nil }
	h.want(0, "", "login")
	if h.saved != "sk-ant-oat01-tajne" {
		t.Fatal(h.saved)
	}
	if strings.Contains(h.stdout.String()+h.stderr.String(), "tajne") {
		t.Fatal("token na ekranie")
	}
	token = "sk-ant-api03-tajne"
	h.want(2, "", "login")
	h.contains(&h.stderr, "subskrypcji")
	if strings.Contains(h.stderr.String(), "tajne") || h.saved != "sk-ant-oat01-tajne" {
		t.Fatal("klucz API zapisany albo pokazany")
	}
	token = "sk-ant-oat01-b"
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "x")
	h.want(0, "", "login")
	h.contains(&h.stdout, "ma pierwszeństwo")
}

func TestMissingModules(t *testing.T) {
	h := newHost(t)
	h.env.Missing = errMissing
	h.env.Engine = func(context.Context) (*engine.Engine, error) {
		return nil, errors.New("silnik nie powinien ruszyć")
	}
	for _, args := range [][]string{
		{"plan", "x"}, {"approve"}, {"verify"}, {"review"}, {"rework", "x"}, {"resume"}, {"done"}, {"merge"},
	} {
		h.want(1, "tak\n", args...)
		h.contains(&h.stderr, "czeka na moduły")
	}
	for _, name := range []string{"trust", "up", "down", "tui"} {
		h.want(1, "", name)
		h.contains(&h.stderr, "następnym etapie")
	}
}

func TestQuote(t *testing.T) {
	if quote("feat/x-1") != "feat/x-1" || quote("a;$(x)'b") != `'a;$(x)'\''b'` {
		t.Fatal(quote("a;$(x)'b"))
	}
}
