package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

var clock = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

func samplePlan() plan.Plan {
	evidence := func(file string, start, focus int, reason, code string) plan.Evidence {
		lines := strings.Split(code, "\n")
		return plan.Evidence{File: file, Start: start, End: start + len(lines) - 1, FocusStart: focus, FocusEnd: focus,
			FocusText: strings.TrimSpace(lines[focus-start]), Reason: reason, Confirmed: true, Code: lines}
	}
	guess := evidence("internal/web/routes.go", 9, 9, "New routes go here.", "")
	guess.Confirmed, guess.Code, guess.End, guess.FocusText = false, nil, 9, "func Routes() {"
	return plan.Plan{
		Revision: 2, Created: "2026-03-10",
		Goal:      "Users reset a forgotten password with a link sent by email. The link works once and stops working after an hour, so an old message never opens the account.",
		Questions: []plan.Question{{ID: "question-1", Text: "How long does the link work?", Assumption: "One hour."}},
		Decisions: []plan.Item{{ID: "decision-1", Text: "Only the hash of the token is stored, so a leaked database opens no account."}},
		Steps: []plan.Step{
			{ID: "step-1", Repo: "aml-service", Change: plan.Add, Text: "Add a table for reset tokens.", NewFiles: []string{"migrations/002.sql"}},
			{ID: "step-2", Repo: "aml-service", Change: plan.Modify, Text: "Add POST /password/reset, answer the same way for unknown addresses.", Evidence: []plan.Evidence{
				evidence("internal/auth/login.go", 21, 23, "The answer tells unknown addresses apart.", "func (h Handler) Login(w http.ResponseWriter, r *http.Request) {\n\tif _, err := h.users.Find(r.FormValue(\"email\")); err != nil {\n\t\thttp.Error(w, \"unknown address\", 404) // a very long comment that does not fit into a narrow terminal\n\t}"),
				guess,
			}},
			{ID: "step-4", Repo: "aml-panel", Change: plan.Modify, Text: "Link to the form from the login page.", Evidence: []plan.Evidence{
				evidence("src/Login.tsx", 14, 15, "Nothing on this page helps a user without a password.", "return (\n  <LoginForm onSubmit={login} />\n);"),
			}},
		},
		APIDB:      []plan.Item{{ID: "api-1", Text: "New table reset_tokens and a new endpoint."}},
		Tests:      []plan.Test{{ID: "test-1", Repo: "aml-service", Step: "step-1", Text: "A link works once."}, {ID: "test-2", Repo: "aml-service", Step: "step-2", Text: "Unknown addresses get the same answer."}, {ID: "test-3", Repo: "aml-panel", Step: "step-4", Text: "The login page has the link."}},
		OutOfScope: []plan.Item{{ID: "scope-1", Text: "Changing the password of a logged in user."}},
	}
}

func sampleView() plan.View {
	return plan.View{Plan: samplePlan(), Moved: map[string]bool{"aml-panel/src/Login.tsx": true}, Comments: plan.Comments{Sent: []plan.Round{{Revision: 1, Comments: []plan.Comment{
		{ID: "step-2", Revision: 1, Text: "Do not say which addresses exist.", Quote: "Add POST /password/reset."},
		{ID: "step-3", Revision: 1, Text: "We already have a mailer.", Quote: "Write a mailer."},
	}}}}}
}

const diffText = `diff --git a/internal/mail/send.go b/internal/mail/send.go
index 1..2 100644
--- a/internal/mail/send.go
+++ b/internal/mail/send.go
@@ -5,3 +5,4 @@ package mail
 func Send(to string) error {
-	return post(to)
+	body := "crème 日本"
+	return post(to, body)
 }
diff --git a/migrations/002.sql b/migrations/002.sql
new file mode 100644
index 0..3
--- /dev/null
+++ b/migrations/002.sql
@@ -0,0 +1,2 @@
+CREATE TABLE reset_tokens (hash text PRIMARY KEY);
+-- expires after an hour
`

func behaviorPlan() api.PlanData {
	v := sampleView()
	v.Comments = plan.Comments{}
	v.Plan.Behavior = []plan.Requirement{
		{ID: "req-1", Step: "step-2", Repo: "aml-service", Capability: "login", Operation: plan.Modified, Name: "Failed login",
			Text: "The system SHALL give the same answer to every failed login and reset.",
			Before: []string{"The system SHALL give the same answer to every failed login.",
				"#### Scenario: Unknown address", "- **WHEN** a user logs in with an unknown address", "- **THEN** the answer is the same",
				"#### Scenario: Wrong password", "- **WHEN** a user gives a wrong password", "- **THEN** the answer is 401"},
			Scenarios: []plan.Scenario{
				{Name: "Unknown address", When: "a user logs in or asks for a link with an unknown address", Then: "the answer is the same"},
				{Name: "Wrong password", When: "a user gives a wrong password", Then: "the answer is 401"}}},
		{ID: "req-2", Repo: "aml-service", Capability: "password-reset", Purpose: "Lets users who forgot the password back in without help.", Operation: plan.Added, Name: "Link works once",
			Text: "The system SHALL accept each link once.",
			Scenarios: []plan.Scenario{
				{Name: "A link used for the second time by the same user", When: "a user opens a used link", Then: "the password stays the same and the page offers a new link"}}},
		{ID: "req-3", Step: "step-4", Repo: "aml-panel", Capability: "help-page", Operation: plan.Removed, Name: "Phone number for resets", Retires: true,
			Reason: "Users no longer call.", Migration: "The link on the login page.",
			Before: []string{"The panel SHALL show the phone number.", "#### Scenario: Help", "- **WHEN** a user opens help", "- **THEN** the number is there"}},
	}
	return api.PlanData{View: v}
}

type fakeBackend struct {
	mu      sync.Mutex
	over    api.Overview
	notes   map[string][]api.Note
	plans   map[string]api.PlanData
	reviews map[string]api.Reviews
	sent    map[string]api.SentNotes
	badKeep error
	code    []api.RepoCode
	info    api.MergeInfo
	err     error
	log     string
	act     api.Act
	last    []string
	calls   []string
	started chan string
	block   bool
	failAct error
	badPlan error
	offline error
}

func (f *fakeBackend) call(parts ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(parts, " "))
}

func (f *fakeBackend) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func (f *fakeBackend) change(slug string, fn func(*api.Item)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.over.Items = slices.Clone(f.over.Items)
	for i := range f.over.Items {
		if f.over.Items[i].State.Slug == slug {
			fn(&f.over.Items[i])
			f.over.Items[i].State.UpdatedAt = f.over.Items[i].State.UpdatedAt.Add(time.Second)
			grouped(&f.over.Items[i])
		}
	}
}

func grouped(it *api.Item) {
	it.Group, it.Stamp = api.GroupOf(it.State, it.Running), it.State.UpdatedAt.String()
}

func (f *fakeBackend) now() api.Overview {
	f.mu.Lock()
	defer f.mu.Unlock()
	over := f.over
	over.Items, over.Listed = slices.Clone(over.Items), clock
	return over
}

func (f *fakeBackend) Next(ctx context.Context) (api.Overview, error) {
	<-ctx.Done()
	return api.Overview{}, ctx.Err()
}

func (f *fakeBackend) Reconnect() { f.call("reconnect") }

func (f *fakeBackend) RefreshRepos(context.Context) error { return f.offline }

func (f *fakeBackend) work(slug string) error {
	if !f.block {
		return f.failAct
	}
	f.change(slug, func(it *api.Item) { it.State.Phase, it.State.Blocked, it.Running = api.Implement, nil, true })
	f.started <- slug
	return nil
}

func (f *fakeBackend) Create(_ context.Context, _ string, n api.NewTask, made func(string, []string)) error {
	f.call("create", strings.Join(n.Repos, ","), n.Description)
	if f.err != nil {
		return f.err
	}
	made("new", nil)
	return nil
}

func (f *fakeBackend) Act(_ context.Context, a api.Act) error {
	f.act = a
	f.call("act", a.Task, string(a.Action), a.Text)
	return f.work(a.Task)
}

func (f *fakeBackend) Delete(_ context.Context, r api.DeleteRequest) error {
	f.call("delete", r.Task, string(r.Phase), r.RunID)
	return f.err
}

func (f *fakeBackend) Cancel(_ context.Context, id string) error { f.call("cancel", id); return nil }

func (f *fakeBackend) Plan(_ context.Context, slug string) (api.PlanData, error) {
	if f.badPlan != nil {
		return api.PlanData{}, f.badPlan
	}
	return f.plans[slug], nil
}

func (f *fakeBackend) Draft(_ context.Context, slug string, c plan.Comment) (plan.Comments, error) {
	if f.err != nil {
		return plan.Comments{}, f.err
	}
	d := f.plans[slug]
	d.View.Comments.Drafts = slices.Clone(d.View.Comments.Drafts)
	if err := d.View.Comments.Draft(d.View.Plan, c); err != nil {
		return plan.Comments{}, conflict(err)
	}
	f.plans[slug] = d
	return d.View.Comments, nil
}

func conflict(err error) error {
	var c *plan.Conflict
	errors.As(err, &c)
	return &api.Error{Code: api.CodeNoteConflict, Message: err.Error(), Current: &api.Current{Text: c.Text, Version: c.Version, Gone: c.Gone}}
}

func (f *fakeBackend) Notes(_ context.Context, slug string) ([]api.Note, error) {
	return slices.Clone(f.notes[slug]), nil
}

func (f *fakeBackend) SaveNote(_ context.Context, slug string, n api.Note) ([]api.Note, error) {
	if f.err != nil {
		return nil, f.err
	}
	list, seen := slices.Clone(f.notes[slug]), n.Version
	n.Version = n.Hash()
	i := slices.IndexFunc(list, func(o api.Note) bool { return o.ID == n.ID })
	switch {
	case i < 0 && seen != "":
		return nil, conflict(&plan.Conflict{Gone: true})
	case i < 0:
		list = append(list, n)
	case list[i].Version != seen:
		return nil, conflict(&plan.Conflict{Text: list[i].Text, Version: list[i].Version})
	case n.Text == "":
		list = slices.Delete(list, i, i+1)
	default:
		list[i] = n
	}
	f.notes[slug] = list
	return slices.Clone(list), nil
}

func (f *fakeBackend) SentNotes(_ context.Context, slug string) (api.SentNotes, error) {
	return f.sent[slug], nil
}

func (f *fakeBackend) Reviews(_ context.Context, slug string) (api.Reviews, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reviews[slug], f.badKeep
}

func (f *fakeBackend) SaveReview(_ context.Context, slug string, c api.ReviewChange) (api.Reviews, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.badKeep != nil {
		return api.Reviews{}, f.badKeep
	}
	all := f.reviews[slug]
	c.Apply(&all, clock)
	f.reviews[slug] = all
	return all, nil
}

func (f *fakeBackend) Code(context.Context, string) ([]api.RepoCode, error) { return f.code, nil }

func (f *fakeBackend) Preview(_ context.Context, slug string) (api.MergeInfo, error) {
	f.call("preview", slug)
	return f.info, f.err
}

func (f *fakeBackend) Merge(_ context.Context, slug string, info api.MergeInfo) ([]api.Merged, error) {
	f.call("merge", slug)
	if f.err != nil {
		return nil, f.err
	}
	var out []api.Merged
	for _, r := range info.Repos {
		out = append(out, api.Merged{Name: r.Name, Base: r.Base})
	}
	return out, nil
}

func (f *fakeBackend) Log(ctx context.Context, r api.LogRequest) (api.LogText, error) {
	if r.Seen == "seen" {
		<-ctx.Done()
		return api.LogText{}, ctx.Err()
	}
	return api.LogText{Text: r.Name + "\n" + f.log, Stamp: "seen"}, nil
}

func (f *fakeBackend) LastRepos() []string { return f.last }

func (f *fakeBackend) SaveLastRepos(ids []string) error { f.last = ids; return nil }

func task(slug, name string, phase api.Phase, change func(*api.Item)) api.Item {
	it := api.Item{ID: slug, Name: name, Label: "aml-service", Path: "~/tasks/" + slug + "/aml-service", State: api.State{
		Slug: slug, Branch: "feat/" + slug, Phase: phase, MaxLoops: 3, UpdatedAt: clock.Add(-3 * time.Minute),
		Repos: []api.Repo{{ID: "service", Name: "aml-service", Main: true, BaseBranch: "master",
			BaseCommit: "base", Dir: "aml-service"}},
		PortBase: 20000,
	}}
	if change != nil {
		change(&it)
	}
	grouped(&it)
	return it
}

func samples() []api.Item {
	return []api.Item{
		task("reset", "Reset a forgotten password by email", api.PlanReview, nil),
		task("mail", "Déjà vu crème brûlée 日本語 in message titles", api.HumanReview, func(it *api.Item) {
			it.State.LastTests, it.State.LastReview = api.Pass, api.Fail
			it.State.Repos = append(it.State.Repos, api.Repo{ID: "panel", Name: "aml-panel", BaseBranch: "main"})
			it.State.UpdatedAt = clock.Add(-time.Hour)
		}),
		task("export", "Export the report to CSV", api.Blocked, func(it *api.Item) {
			it.State.Blocked = &api.Block{Reason: api.UsageLimit, ResumePhase: api.Implement, RetryAfter: clock.Add(2 * time.Hour)}
			it.State.UpdatedAt = clock.Add(-2 * time.Hour)
		}),
		task("audit", "Audit log for logins", api.AutoReview, func(it *api.Item) {
			it.Running = true
			it.State.Step, it.State.Run.Active = api.StepTests, true
			it.State.StageSince = clock.Add(-3 * time.Minute)
			it.Done, it.All = 3, 7
			it.State.StageTimes = map[api.Stage]int{api.StagePlan: 130, api.StageCode: 720}
		}),
		task("limits", "Rate limits", api.Implement, func(it *api.Item) {
			it.Running = true
			it.State.Run.Active, it.State.Run.Queued = true, true
			it.State.UpdatedAt = clock.Add(-4 * time.Minute)
		}),
		task("old", "Upgrade the linter", api.Done, func(it *api.Item) {
			it.State.Repos[0].ApprovedCommit, it.State.Repos[0].MergeCommit = "c", "m"
			it.State.UpdatedAt = clock.Add(-48 * time.Hour)
		}),
	}
}

type ui struct {
	t *testing.T
	b *fakeBackend
	m *Model

	quit bool
	wait bool
}

func newUI(t *testing.T, w, h int, items ...api.Item) *ui {
	t.Helper()
	if items == nil {
		items = samples()
	}
	b := &fakeBackend{
		reviews: map[string]api.Reviews{}, sent: map[string]api.SentNotes{}, notes: map[string][]api.Note{}, plans: map[string]api.PlanData{"reset": {View: sampleView()}}, started: make(chan string, 9),
		code: []api.RepoCode{
			{Name: "aml-service", Head: "s1", Diff: diffText, Critical: []string{"migrations/002.sql"}},
			{Name: "aml-panel", Head: "p1", Diff: strings.ReplaceAll(diffText[:strings.Index(diffText, "diff --git a/migr")], "send", "form")},
		},
		info: api.MergeInfo{Branch: "feat/mail", Repos: []api.RepoMerge{
			{Name: "aml-service", Base: "master", Commit: "s1", CriticalFiles: []string{"x"}, BaseMoved: true},
			{Name: "aml-panel", Base: "main", Commit: "p1"},
		}},
	}
	b.over.Items, b.over.Known = items, true
	for _, n := range []string{"service", "panel", "docs", "reports", "archive"} {
		e := api.RepoEntry{ID: n, Repository: api.Repository{Owner: "me", Name: "aml-" + n}, Label: "aml-" + n, Access: api.Local}
		if n == "reports" || n == "archive" {
			e.Access = api.GitHubOnly
		}
		if n == "archive" {
			e.Refusal = "the repository is archived"
		}
		b.over.Repos = append(b.over.Repos, e)
	}
	u := &ui{t: t, b: b, m: New(t.Context(), b)}
	u.m.now = func() time.Time { return clock }
	u.m.later = func(time.Duration, tea.Msg) tea.Cmd { return nil }
	u.send(tea.WindowSizeMsg{Width: w, Height: h})
	u.sync()
	return u
}

func (u *ui) send(msg tea.Msg) {
	_, cmd := u.m.Update(msg)
	u.run(cmd)
}

func (u *ui) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	out := make(chan tea.Msg, 1)
	go func() { out <- cmd() }()
	limit := 500 * time.Millisecond
	if u.wait {
		limit = 30 * time.Second
	}
	select {
	case msg := <-out:
		switch msg := msg.(type) {
		case nil:
		case tea.QuitMsg:
			u.quit = true
		case tea.BatchMsg:
			for _, c := range msg {
				u.run(c)
			}
		default:
			u.send(msg)
		}
	case <-time.After(limit):
	}
}

func (u *ui) sync() {
	u.run(u.m.apply(u.b.now()))
	u.send(nil)
}

func press(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	}
	if rest, ok := strings.CutPrefix(s, "ctrl+"); ok {
		return tea.KeyPressMsg{Code: rune(rest[0]), Mod: tea.ModCtrl}
	}
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

func (u *ui) keys(list ...string) {
	for _, k := range list {
		u.send(press(k))
	}
}

func (u *ui) typed(text string) {
	for _, r := range text {
		if r == ' ' {
			u.keys("space")
		} else {
			u.keys(string(r))
		}
	}
}

func (u *ui) open(slug string) {
	u.t.Helper()
	u.m.back()
	u.keys("a", "g", "g")
	for range u.m.slugs {
		if u.m.sel == slug {
			break
		}
		u.keys("j")
	}
	if u.m.sel != slug {
		u.t.Fatalf("task %s is not on the list", slug)
	}
	before := u.wait
	u.wait = true
	u.keys("l")
	u.wait = before
}

func (u *ui) comments() {
	u.keys("G")
	for u.text(); u.m.onPage(); u.text() {
		u.keys("j")
	}
}

func (u *ui) text() string {
	u.t.Helper()
	content, cursor := u.m.draw()
	lines := strings.Split(ansi.Strip(content), "\n")
	if u.m.h > 0 && len(lines) != u.m.h && u.m.h >= 1 {
		u.t.Fatalf("%d lines on a screen with %d", len(lines), u.m.h)
	}
	for i, l := range lines {
		if u.m.w > 4 && ansi.StringWidth(l) > u.m.w {
			u.t.Fatalf("line %d is %d wide on a screen with %d: %q", i, ansi.StringWidth(l), u.m.w, l)
		}
		lines[i] = strings.TrimRight(l, " ")
	}
	if cursor != nil && (cursor.X >= u.m.w || cursor.Y >= u.m.h) {
		u.t.Fatalf("cursor outside the screen: %+v", cursor.Position)
	}
	return strings.Join(lines, "\n")
}

func (u *ui) shows(want ...string) {
	u.t.Helper()
	text := u.text()
	for _, w := range want {
		if !strings.Contains(text, w) {
			u.t.Fatalf("missing %q in:\n%s", w, text)
		}
	}
}

func (u *ui) hides(bad ...string) {
	u.t.Helper()
	text := u.text()
	for _, w := range bad {
		if strings.Contains(text, w) {
			u.t.Fatalf("unexpected %q in:\n%s", w, text)
		}
	}
}

var (
	errBusy     = errors.New("busy")
	errConflict = errors.New("merge conflict")
)
