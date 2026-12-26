package tui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

type screen int

const (
	screenList screen = iota
	screenNew
	screenPlan
	screenDrafts
	screenProgress
	screenCode
	screenStuck
)

const (
	spinEvery    = 120 * time.Millisecond
	refreshEvery = 700 * time.Millisecond
	messageFor   = 8 * time.Second
	saveWithin   = 5 * time.Second
)

type job struct {
	cancel   context.CancelFunc
	name     string
	progress *atomic.Pointer[string]
}

type field struct {
	label string
	area  textarea.Model
	send  func(string) tea.Cmd

	save    saver
	version string
	saving  bool
	unsaved bool
	inline  bool
}

type saver func(ctx context.Context, version, text string) (saved, error)

type saved struct {
	slug     string
	notes    *[]api.Note
	comments *plan.Comments
}

type question struct {
	text     string
	warnings []string
	yes      func() tea.Cmd
}

type message struct {
	text  string
	color color.Color
	until time.Time
}

type Model struct {
	ctx context.Context
	b   Backend
	now func() time.Time

	w, h int
	dark bool
	p    palette
	spin int
	tick bool

	over   Overview
	loaded bool
	list   rows
	slugs  []string
	sel    string
	want   string
	asked  int
	seen   int

	open     string
	making   bool
	peek     bool
	phase    api.Phase
	log      bool
	logText  string
	help     bool
	quitting bool
	prev     string

	data    taskData
	dataSeq int
	body    rows
	bodyKey string
	noteRev int
	file    int
	fileCur map[string]pager

	steps    blocks
	drafts   blocks
	onDrafts bool
	shown    map[string]bool

	field  *field
	ask    *question
	notice string
	msg    message

	draft   textarea.Model
	pickAt  int
	onRepos bool
	picked  []string
	filter  string
	asking  bool

	jobs map[string]job
	seq  int
	wg   *sync.WaitGroup
}

type taskData struct {
	slug    string
	stamp   time.Time
	phase   api.Phase
	loaded  bool
	plan    api.PlanData
	notes   []api.Note
	code    *codeView
	problem string
}

type (
	spinMsg     struct{}
	refreshMsg  struct{}
	shutdownMsg struct{}

	overviewMsg struct {
		seq  int
		over Overview
		err  error
	}
	dataMsg struct {
		seq  int
		data taskData
	}
	logMsg struct {
		slug, text string
	}
	reposMsg   struct{ err error }
	createdMsg struct {
		key, slug, name, text string
		warnings              []string
		plan                  func() error
		cancel                context.CancelFunc
		err                   error
	}
	savedMsg struct {
		field *field
		saved saved
		err   error
	}
	workMsg struct {
		key, name string
		err       error
	}
	previewMsg struct {
		key, slug string
		info      api.MergeInfo
		err       error
	}
	mergedMsg struct {
		key, name string
		done      []api.Merged
		err       error
	}
)

func New(ctx context.Context, b Backend) *Model {
	m := &Model{
		ctx: ctx, b: b, now: time.Now, w: 80, h: 24, dark: true,
		jobs: map[string]job{}, wg: &sync.WaitGroup{}, fileCur: map[string]pager{}, shown: map[string]bool{},
	}
	m.p = newPalette(m.dark)
	m.draft = m.newArea()
	return m
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, m.refresh())
}

func (m *Model) refresh() tea.Cmd {
	m.asked++
	b, seq := m.b, m.asked
	return func() tea.Msg {
		over, err := b.Overview()
		return overviewMsg{seq, over, err}
	}
}

func (m *Model) background(run func() tea.Msg) tea.Cmd {
	out := make(chan tea.Msg, 1)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		out <- run()
	}()
	return func() tea.Msg { return <-out }
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		m.p = newPalette(m.dark)
		m.bodyKey = ""
		m.style(&m.draft)
		if m.field != nil {
			m.style(&m.field.area)
		}
	case spinMsg:
		m.tick = false
		m.spin++
		return m, m.spinner()
	case refreshMsg:
		return m, m.refresh()
	case overviewMsg:
		return m, m.gotOverview(msg)
	case onceMsg:
		return m, m.apply(overviewMsg(msg))
	case dataMsg:
		m.gotData(msg)
	case logMsg:
		if msg.slug == m.open {
			m.logText = msg.text
		}
	case reposMsg:
		m.asking = false
		if msg.err != nil && m.making && !errors.Is(msg.err, context.Canceled) {
			m.notice = clean(msg.err.Error())
			if !m.over.Listed.IsZero() {
				m.notice += " (this is the list from " + m.over.Listed.Local().Format("Jan 2, 15:04") + ")"
			}
		}
		return m, m.refreshOnce()
	case createdMsg:
		return m, m.created(msg)
	case savedMsg:
		return m, m.saved(msg)
	case workMsg:
		delete(m.jobs, msg.key)
		if it, ok := m.item(msg.key); ok {
			msg.name = it.Name
		}
		m.fail(msg.name, msg.err)
		return m, m.after()
	case previewMsg:
		delete(m.jobs, msg.key)
		return m, tea.Batch(m.previewed(msg), m.after())
	case mergedMsg:
		delete(m.jobs, msg.key)
		m.merged(msg)
		return m, m.after()
	case shutdownMsg:
		return m, m.quit()
	case tea.PasteMsg:
		msg.Content = strings.Join(cleanLines(msg.Content), "\n")
		return m, m.typed(msg)
	case tea.KeyPressMsg:
		return m, m.key(msg)
	default:
		return m, m.typed(msg)
	}
	return m, nil
}

func (m *Model) after() tea.Cmd {
	if m.quitting && len(m.jobs) == 0 {
		return tea.Quit
	}
	return m.refreshOnce()
}

func (m *Model) refreshOnce() tea.Cmd {
	load := m.refresh()
	return func() tea.Msg { return onceMsg(load().(overviewMsg)) }
}

type onceMsg overviewMsg

func (m *Model) spinner() tea.Cmd {
	if m.tick || !slices.ContainsFunc(m.over.Items, func(it Item) bool { return m.running(it) && !it.State.Run.Queued }) {
		return nil
	}
	m.tick = true
	return tea.Tick(spinEvery, func(time.Time) tea.Msg { return spinMsg{} })
}

func (m *Model) running(it Item) bool {
	_, mine := m.jobs[it.State.Slug]
	return (it.State.Phase.Working() || it.State.Phase == api.Idle) && (it.Running || mine)
}

func (m *Model) dead(it Item) bool { return it.State.Phase.Working() && !m.running(it) }

func (m *Model) can(it Item, a api.Action) bool {
	if _, busy := m.jobs[it.State.Slug]; busy || it.Running {
		return false
	}
	if m.dead(it) {
		return a == api.ActResume
	}
	return it.State.Allows(a)
}

type group int

const (
	waiting group = iota
	working
	finished
)

func (m *Model) group(it Item) group {
	switch {
	case m.running(it):
		return working
	case it.State.Merged(), it.State.Phase == api.Idle:
		return finished
	}
	return waiting
}

func (m *Model) item(slug string) (Item, bool) {
	for _, it := range m.over.Items {
		if it.State.Slug == slug {
			return it, true
		}
	}
	return Item{}, false
}

func (m *Model) screen() screen {
	if m.making {
		return screenNew
	}
	it, ok := m.item(m.open)
	if !ok {
		return screenList
	}
	switch {
	case m.running(it):
		return screenProgress
	case it.State.Phase == api.Idle, (m.dead(it) || it.State.Phase == api.Blocked) && !m.peek:
		return screenStuck
	case it.State.Phase == api.PlanReview && m.onDrafts:
		return screenDrafts
	case it.State.Phase == api.PlanReview:
		return screenPlan
	}
	return screenCode
}

func (m *Model) say(text string, c color.Color) {
	m.msg = message{text: text, color: c, until: m.now().Add(messageFor)}
}

func (m *Model) gotOverview(msg overviewMsg) tea.Cmd {
	next := tea.Tick(refreshEvery, func(time.Time) tea.Msg { return refreshMsg{} })
	return tea.Batch(m.apply(msg), next)
}

func (m *Model) apply(msg overviewMsg) tea.Cmd {
	if msg.seq < m.seen {
		return nil
	}
	m.seen = msg.seq
	if msg.err != nil {
		m.say(clean(msg.err.Error()), m.p.red)
		return nil
	}
	before := m.over.Items
	first := !m.loaded
	m.over, m.loaded = msg.over, true
	was := m.screen()
	for i := range m.over.Items {
		it := &m.over.Items[i]
		it.Name = clean(it.Name)
		if first {
			continue
		}
		j := slices.IndexFunc(before, func(o Item) bool { return o.State.Slug == it.State.Slug })
		if j < 0 || !before[j].State.Phase.Working() && !before[j].Running || m.running(*it) || it.State.Slug == m.open {
			continue
		}
		text, c := m.status(*it)
		m.say("● "+it.Name+": "+text, c)
	}
	if len(m.over.Errors) > 0 {
		m.say(clean(m.over.Errors[0]), m.p.red)
	}
	if first && len(m.picked) == 0 {
		m.defaultRepos()
	}
	m.arrange()
	if m.open != "" {
		it, ok := m.item(m.open)
		if !ok {
			m.back()
		} else if m.phase != it.State.Phase {
			lost := ""
			if f := m.field; f != nil && f.save != nil && strings.TrimSpace(f.area.Value()) != "" {
				lost = "The task moved on and your comment was not saved: " + clean(strings.Join(strings.Fields(f.area.Value()), " "))
			}
			m.phase, m.peek, m.onDrafts, m.field, m.ask, m.notice = it.State.Phase, false, false, nil, nil, lost
		}
	}
	if m.screen() != was {
		m.prev = ""
	}
	return tea.Batch(m.spinner(), m.load(false), m.loadLog())
}

func (m *Model) arrange() {
	items := slices.Clone(m.over.Items)
	slices.SortStableFunc(items, func(a, b Item) int {
		if x, y := m.group(a), m.group(b); x != y {
			return int(x) - int(y)
		}
		return b.State.UpdatedAt.Compare(a.State.UpdatedAt)
	})
	at := max(0, slices.Index(m.slugs, m.sel))
	m.slugs = nil
	for _, it := range items {
		m.slugs = append(m.slugs, it.State.Slug)
	}
	if slices.Contains(m.slugs, m.want) {
		m.sel, m.want = m.want, ""
	}
	if !slices.Contains(m.slugs, m.sel) {
		m.sel = ""
		if len(m.slugs) > 0 {
			m.sel = m.slugs[min(at, len(m.slugs)-1)]
		}
	}
}

func (m *Model) load(force bool) tea.Cmd {
	it, ok := m.item(m.open)
	if !ok || m.running(it) || it.State.Phase == api.Idle {
		return nil
	}
	st := it.State
	if !force && m.data.slug == st.Slug && m.data.stamp.Equal(st.UpdatedAt) && m.data.phase == st.Phase {
		return nil
	}
	keep := m.data.slug == st.Slug && m.data.phase == st.Phase
	old := m.data
	m.data = taskData{slug: st.Slug, stamp: st.UpdatedAt, phase: st.Phase}
	if keep {
		m.data.plan, m.data.code, m.data.notes, m.data.loaded = old.plan, old.code, old.notes, old.loaded
	} else {
		m.body, m.file, m.fileCur = rows{}, 0, map[string]pager{}
		m.steps, m.drafts, m.onDrafts, m.shown = blocks{}, blocks{}, false, map[string]bool{}
	}
	m.bodyKey = ""
	m.dataSeq++
	seq, b, ctx, data := m.dataSeq, m.b, m.ctx, m.data
	return func() tea.Msg {
		data.loaded, data.problem = true, ""
		var err error
		if data.notes, err = b.Notes(ctx, data.slug); err == nil {
			if data.phase == api.PlanReview {
				data.plan, err = b.Plan(ctx, data.slug)
			} else {
				var list []api.RepoCode
				if list, err = b.Code(ctx, data.slug); err == nil {
					data.code = newCode(list)
				}
			}
		}
		if err != nil {
			data.problem = err.Error()
		}
		return dataMsg{seq, data}
	}
}

func (m *Model) gotData(msg dataMsg) {
	if msg.seq != m.dataSeq || msg.data.slug != m.open {
		return
	}
	m.data, m.bodyKey = msg.data, ""
	if m.data.code != nil {
		m.file = max(0, min(m.file, len(m.data.code.files)-1))
	}
}

func (m *Model) loadLog() tea.Cmd {
	it, ok := m.item(m.open)
	if !ok || !m.log || m.screen() != screenProgress {
		return nil
	}
	name := api.AgentLog
	if it.State.Stage() == api.StageTests {
		name = api.TestsLog
	}
	b, slug := m.b, m.open
	return func() tea.Msg {
		text, err := b.Log(slug, name)
		if err != nil {
			text = err.Error()
		}
		return logMsg{slug, text}
	}
}

func (m *Model) fail(name string, err error) {
	if code := api.CodeOf(err); code == "" || code == api.CodeBlocked || code == api.CodeCanceled {
		return
	}
	m.notice = clean(err.Error())
	if m.open == "" && name != "" {
		m.notice = name + ": " + m.notice
	}
}

func (m *Model) start(it Item, action api.Action, text string) tea.Cmd {
	slug := it.State.Slug
	if !m.can(it, action) {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.jobs[slug] = job{cancel: cancel, name: it.Name}
	m.say("Starting", m.p.grey)
	act := api.Act{Task: slug, Action: action, Text: text}
	if m.data.loaded && m.data.slug == slug {
		act.Plan = m.data.plan.Ref()
		act.Notes = api.NoteRefs(m.data.notes)
		if action == api.ActReplan {
			act.Notes = api.DraftRefs(m.data.plan.View.Comments.Drafts)
		}
	}
	b := m.b
	return tea.Batch(m.background(func() tea.Msg {
		defer cancel()
		return workMsg{slug, it.Name, b.Act(ctx, act)}
	}), m.spinner())
}

func (m *Model) create() tea.Cmd {
	text := strings.TrimSpace(m.draft.Value())
	names := m.names()
	if text == "" {
		return nil
	}
	if len(names) == 0 {
		m.notice = "Choose a repository first."
		return nil
	}
	name, _, _ := strings.Cut(text, "\n")
	name = clean(name)
	if err := m.b.SaveLastRepos(m.picked); err != nil {
		m.notice = clean(err.Error())
		return nil
	}
	m.seq++
	key := fmt.Sprintf("new/%d", m.seq)
	ctx, cancel := context.WithCancel(m.ctx)
	progress := &atomic.Pointer[string]{}
	m.jobs[key] = job{cancel: cancel, name: name, progress: progress}
	m.making, m.filter = false, ""
	m.draft.Reset()
	m.say("Creating "+name, m.p.grey)
	b := m.b
	report := func(text string) { progress.Store(&text) }
	return m.background(func() tea.Msg {
		slug, warnings, plan, err := b.Create(ctx, names, text, report)
		return createdMsg{key: key, slug: slug, name: name, text: text, warnings: warnings, plan: plan, cancel: cancel, err: err}
	})
}

func (m *Model) created(msg createdMsg) tea.Cmd {
	delete(m.jobs, msg.key)
	if msg.err != nil {
		msg.cancel()
		if strings.TrimSpace(m.draft.Value()) == "" {
			m.draft.SetValue(msg.text)
		}
		m.fail(msg.name, msg.err)
		return m.after()
	}
	if len(msg.warnings) > 0 {
		m.notice = clean(strings.Join(msg.warnings, " "))
	}
	m.jobs[msg.slug] = job{cancel: msg.cancel, name: msg.name}
	m.want = msg.slug
	return tea.Batch(m.background(func() tea.Msg {
		defer msg.cancel()
		return workMsg{msg.slug, msg.name, msg.plan()}
	}), m.refreshOnce())
}

func (m *Model) preview(it Item) tea.Cmd {
	slug, b, ctx := it.State.Slug, m.b, m.ctx
	m.jobs[slug] = job{}
	return m.background(func() tea.Msg {
		info, err := b.Preview(ctx, slug)
		return previewMsg{slug, slug, info, err}
	})
}

func (m *Model) previewed(msg previewMsg) tea.Cmd {
	it, ok := m.item(msg.slug)
	if m.open != msg.slug || !ok || m.data.code == nil {
		return nil
	}
	if api.CodeOf(msg.err) == api.CodeNeedsVerify {
		m.ask = &question{text: "run tests and review again?", warnings: []string{"the code changed after the last check"}, yes: func() tea.Cmd {
			it, _ := m.item(msg.slug)
			return m.start(it, api.ActVerify, "")
		}}
		return nil
	}
	if msg.err != nil {
		m.fail(it.Name, msg.err)
		return nil
	}
	var parts, warnings []string
	many := len(it.State.Repos) > 1
	critical := 0
	for _, r := range msg.info.Repos {
		i := slices.IndexFunc(m.data.code.repos, func(c api.RepoCode) bool { return c.Name == r.Name })
		if i < 0 || m.data.code.repos[i].Head != r.Commit {
			m.notice = "The code changed since you opened it. Look at it again before you accept."
			return m.load(true)
		}
		name, base := "", clean(r.Base)
		if many {
			name = r.Name + " "
		}
		parts = append(parts, name+"→ "+base)
		critical += len(r.CriticalFiles)
		if r.BaseMoved {
			warnings = append(warnings, name+base+" moved since the task started")
		}
		if r.AlreadyMerged {
			warnings = append(warnings, name+"is already in "+base)
		}
	}
	if critical > 0 {
		warnings = append(warnings, plural(critical, "critical file"))
	}
	if n := len(m.data.notes); n > 0 {
		warnings = append(warnings, plural(n, "comment")+" not sent")
	}
	text := "merge and send to GitHub: " + strings.Join(parts, ", ")
	if len(parts) == 0 {
		text = "accept without changes"
	}
	m.ask = &question{text: text + "?", warnings: warnings, yes: func() tea.Cmd {
		b, ctx := m.b, context.WithoutCancel(m.ctx)
		m.jobs[msg.slug] = job{}
		m.say("Merging", m.p.grey)
		return m.background(func() tea.Msg {
			done, err := b.Merge(ctx, msg.slug, msg.info)
			return mergedMsg{msg.slug, it.Name, done, err}
		})
	}}
	return nil
}

func (m *Model) merged(msg mergedMsg) {
	if msg.err != nil {
		m.fail(msg.name, msg.err)
		return
	}
	var bases []string
	for _, d := range msg.done {
		if !slices.Contains(bases, d.Base) {
			bases = append(bases, d.Base)
		}
	}
	m.say("✓ "+msg.name+" → "+clean(strings.Join(bases, ", ")), m.p.green)
	if m.open == msg.key {
		m.back()
	}
}

func (m *Model) back() {
	m.open, m.peek, m.onDrafts, m.log, m.logText = "", false, false, false, ""
	m.field, m.ask, m.notice, m.prev = nil, nil, "", ""
	m.data = taskData{}
	m.dataSeq++
}

func (m *Model) quit() tea.Cmd {
	m.quitting = true
	m.ask, m.field = nil, nil
	for _, j := range m.jobs {
		if j.cancel != nil {
			j.cancel()
		}
	}
	if len(m.jobs) == 0 {
		return tea.Quit
	}
	return nil
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func (m *Model) repos() []api.RepoEntry {
	want := strings.ToLower(m.filter)
	var out []api.RepoEntry
	for _, r := range m.over.Repos {
		if strings.Contains(strings.ToLower(r.Repository.FullName()), want) {
			out = append(out, r)
		}
	}
	return out
}

func (m *Model) repo(id string) (api.RepoEntry, bool) {
	i := slices.IndexFunc(m.over.Repos, func(r api.RepoEntry) bool { return r.ID == id && r.Refusal == "" })
	if i < 0 {
		return api.RepoEntry{}, false
	}
	return m.over.Repos[i], true
}

func (m *Model) defaultRepos() {
	for _, id := range m.b.LastRepos() {
		if _, ok := m.repo(id); ok && !slices.Contains(m.picked, id) {
			m.picked = append(m.picked, id)
		}
	}
	for _, r := range m.over.Repos {
		if len(m.picked) == 0 && r.Access == api.Local && r.Refusal == "" {
			m.picked = []string{r.ID}
		}
	}
	if len(m.picked) > 0 {
		m.pickAt = max(0, slices.IndexFunc(m.repos(), func(r api.RepoEntry) bool { return r.ID == m.picked[0] }))
	}
}

func (m *Model) names() []string {
	var out []string
	for _, id := range m.picked {
		if r, ok := m.repo(id); ok {
			out = append(out, r.Repository.FullName())
		}
	}
	return out
}

func (m *Model) loadRepos() tea.Cmd {
	if m.asking {
		return nil
	}
	m.asking = true
	b, ctx := m.b, m.ctx
	return func() tea.Msg { return reposMsg{b.RefreshRepos(ctx)} }
}
