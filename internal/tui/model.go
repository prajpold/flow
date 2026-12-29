package tui

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"sync"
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
	screenProgress
	screenCode
	screenStuck
)

const (
	spinEvery  = 120 * time.Millisecond
	logAgain   = time.Second
	messageFor = 8 * time.Second
	saveWithin = 5 * time.Second
)

type job struct {
	name string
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
	ref     any

	draft func(text string) api.Unfinished
	took  []api.Unfinished
	kept  string
	mine  bool
	loose bool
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

	over   api.Overview
	loaded bool
	list   rows
	order  []string
	slugs  []string
	sel    string
	filter filter
	find   *finder
	leader bool

	open    string
	making  bool
	peek    bool
	phase   api.Phase
	log     bool
	logText string
	logOf   string
	logSeq  int
	logStop context.CancelFunc
	help    bool
	prev    string

	data    taskData
	dataSeq int
	bodyKey string
	noteRev int

	review      review
	reviewOf    string
	keep        progress
	contentRows int

	field  *field
	ask    *question
	notice string
	msg    message

	draft   textarea.Model
	pickAt  int
	onRepos bool
	picked  []string
	pick    string
	asking  bool

	jobs  map[string]job
	later func(d time.Duration, msg tea.Msg) tea.Cmd
	fades bool
	wg    *sync.WaitGroup
}

type taskData struct {
	slug    string
	stamp   string
	phase   api.Phase
	loaded  bool
	plan    api.PlanData
	notes   []api.Note
	reviews api.Reviews
	sent    api.SentNotes
	code    *codeView
	problem string

	about        plan.Plan
	aboutProblem string
}

type (
	spinMsg     struct{}
	fadeMsg     struct{}
	shutdownMsg struct{}

	overviewMsg struct {
		over api.Overview
		err  error
	}
	dataMsg struct {
		seq  int
		data taskData
	}
	logMsg struct {
		seq  int
		text api.LogText
		err  error
	}
	logAgainMsg struct {
		seq  int
		seen string
	}
	reposMsg struct{ err error }
	madeMsg  struct {
		slug     string
		warnings []string
	}
	createdMsg struct {
		key, name, text string
		made            bool
		err             error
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
	cancelMsg struct {
		name string
		err  error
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
		jobs: map[string]job{}, wg: &sync.WaitGroup{}, keep: progress{window: rand.Text()},
	}
	m.p = newPalette(m.dark)
	m.draft = m.newArea()
	m.later = func(d time.Duration, msg tea.Msg) tea.Cmd { return tea.Tick(d, func(time.Time) tea.Msg { return msg }) }
	return m
}

func (m *Model) Init() tea.Cmd { return tea.Batch(tea.RequestBackgroundColor, m.next()) }

func (m *Model) next() tea.Cmd {
	b, ctx := m.b, m.ctx
	return func() tea.Msg {
		over, err := b.Next(ctx)
		return overviewMsg{over, err}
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
	cmd := m.update(msg)
	m.track()
	if len(m.keep.queue) > 0 {
		cmd = tea.Batch(append(m.keep.queue, cmd)...)
		m.keep.queue = nil
	}
	if left := m.msg.until.Sub(m.now()); m.msg.text != "" && left > 0 && !m.fades {
		m.fades = true
		cmd = tea.Batch(cmd, m.later(left, fadeMsg{}))
	}
	return m, cmd
}

func (m *Model) update(msg tea.Msg) tea.Cmd {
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
		return m.spinner()
	case fadeMsg:
		m.fades = false
	case overviewMsg:
		if msg.err != nil {
			return nil
		}
		return tea.Batch(m.apply(msg.over), m.next())
	case dataMsg:
		m.gotData(msg)
	case logMsg:
		return m.gotLog(msg)
	case reviewMsg:
		m.stored(msg)
	case placeMsg:
		m.keep.placing = false
		m.keepPlace()
	case typingMsg:
		m.keep.typing = false
		m.keepText()
	case logAgainMsg:
		if msg.seq == m.logSeq {
			return m.readLog(msg.seen)
		}
	case reposMsg:
		m.asking = false
		if msg.err != nil && m.making && !errors.Is(msg.err, context.Canceled) {
			m.notice = clean(msg.err.Error())
			if !m.over.Listed.IsZero() {
				m.notice += " (this is the list from " + m.over.Listed.Local().Format("Jan 2, 15:04") + ")"
			}
		}
	case madeMsg:
		if len(msg.warnings) > 0 {
			m.notice = clean(strings.Join(msg.warnings, " "))
		}
	case createdMsg:
		m.created(msg)
	case savedMsg:
		return m.saved(msg)
	case workMsg:
		delete(m.jobs, msg.key)
		if it, ok := m.item(msg.key); ok {
			msg.name = it.Name
		}
		m.fail(msg.name, msg.err)
		if code := api.CodeOf(msg.err); code == api.CodeNotesChanged || code == api.CodeStale {
			return m.load(true)
		}
	case cancelMsg:
		m.fail(msg.name, msg.err)
	case previewMsg:
		delete(m.jobs, msg.key)
		return m.previewed(msg)
	case mergedMsg:
		delete(m.jobs, msg.key)
		m.merged(msg)
	case shutdownMsg:
		return tea.Quit
	case tea.PasteMsg:
		msg.Content = strings.Join(cleanLines(msg.Content), "\n")
		return m.typed(msg)
	case tea.KeyPressMsg:
		return m.key(msg)
	default:
		return m.typed(msg)
	}
	return nil
}

func (m *Model) spinner() tea.Cmd {
	if m.tick || !slices.ContainsFunc(m.over.Items, func(it api.Item) bool { return it.Group == api.GroupWorking }) {
		return nil
	}
	m.tick = true
	return m.later(spinEvery, spinMsg{})
}

func (m *Model) queued(it api.Item) bool { return it.Running && it.State.Run.Queued }

func (m *Model) running(it api.Item) bool { return it.Group == api.GroupWorking || m.queued(it) }

func (m *Model) dead(it api.Item) bool { return it.State.Phase.Working() && !m.running(it) }

func (m *Model) can(it api.Item, a api.Action) bool {
	if _, busy := m.jobs[it.ID]; busy || it.Running {
		return false
	}
	if m.dead(it) {
		return a == api.ActResume && !it.State.Legacy()
	}
	return it.State.Allows(a)
}

type section int

const (
	waiting section = iota
	working
	stopped
	finished
)

func (m *Model) section(it api.Item) section {
	switch {
	case m.running(it):
		return working
	case it.Group == api.GroupIdle:
		return stopped
	case it.Group == api.GroupDone:
		return finished
	}
	return waiting
}

func (m *Model) item(slug string) (api.Item, bool) {
	for _, it := range m.over.Items {
		if it.ID == slug {
			return it, true
		}
	}
	return api.Item{}, false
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
	case it.State.Phase == api.PlanReview:
		return screenPlan
	}
	return screenCode
}

func (m *Model) say(text string, c color.Color) {
	m.msg = message{text: text, color: c, until: m.now().Add(messageFor)}
}

func (m *Model) apply(over api.Overview) tea.Cmd {
	before, link := m.over.Items, m.over.Link
	first, was := !m.loaded, m.screen()
	m.over, m.loaded = over, over.Known
	m.over.Items = slices.Clone(over.Items)
	if over.Link.Note != "" && over.Link.Note != link.Note {
		m.say(clean(over.Link.Note), m.p.grey)
	}
	for i := range m.over.Items {
		it := &m.over.Items[i]
		it.Name = clean(it.Name)
		if it.Op != "" {
			m.follow(it.Op, it.ID)
		}
		if first {
			continue
		}
		j := slices.IndexFunc(before, func(o api.Item) bool { return o.ID == it.ID })
		if j < 0 || !m.running(before[j]) || m.running(*it) || it.ID == m.open {
			continue
		}
		text, c := m.status(*it)
		m.say("● "+it.Name+": "+text, c)
	}
	if len(m.over.Errors) > 0 {
		m.say(clean(m.over.Errors[0]), m.p.red)
	}
	if m.loaded && first && len(m.picked) == 0 {
		m.defaultRepos()
	}
	m.arrange()
	if m.find != nil {
		m.keepFound()
	}
	if m.open != "" && m.loaded {
		it, ok := m.item(m.open)
		if !ok {
			lost := m.lostComment("The task is gone")
			m.back()
			m.notice = lost
		} else if m.phase != it.State.Phase {
			lost := m.lostComment("The task moved on")
			m.keepText()
			m.phase, m.peek, m.field, m.ask, m.notice = it.State.Phase, false, nil, nil, lost
		}
	}
	if m.screen() != was {
		m.prev = ""
	}
	m.otherMarks()
	return tea.Batch(m.spinner(), m.load(false), m.followLog())
}

func (m *Model) follow(op, slug string) {
	if m.open == op {
		m.open = slug
	}
	if m.sel == op {
		m.sel = slug
	}
	if m.find != nil && m.find.sel == op {
		m.find.sel = slug
	}
}

func (m *Model) lostComment(why string) string {
	f := m.field
	if f == nil || f.save == nil || strings.TrimSpace(f.area.Value()) == "" {
		return ""
	}
	return why + " and your comment was not saved: " + clean(strings.Join(strings.Fields(f.area.Value()), " "))
}

func (m *Model) arrange() {
	items := slices.Clone(m.over.Items)
	slices.SortStableFunc(items, func(a, b api.Item) int {
		x, y := m.section(a), m.section(b)
		if x != y {
			return int(x) - int(y)
		}
		if p, q := m.queued(a), m.queued(b); p != q {
			if q {
				return -1
			}
			return 1
		}
		return b.State.UpdatedAt.Compare(a.State.UpdatedAt)
	})
	m.order = nil
	for _, it := range items {
		m.order = append(m.order, it.ID)
	}
	at := max(0, slices.Index(m.slugs, m.sel))
	m.slugs = m.filtered(m.filter)
	if !slices.Contains(m.slugs, m.sel) {
		m.sel = ""
		if len(m.slugs) > 0 {
			m.sel = m.slugs[min(at, len(m.slugs)-1)]
		}
	}
}

func (m *Model) load(force bool) tea.Cmd {
	it, ok := m.item(m.open)
	if !ok || m.running(it) || it.State.Phase == api.Idle || !m.loaded {
		return nil
	}
	st := it.State
	if !force && m.data.slug == st.Slug && m.data.stamp == it.Stamp && m.data.phase == st.Phase {
		return nil
	}
	keep := m.data.slug == st.Slug && m.data.phase == st.Phase
	old := m.data
	m.data = taskData{slug: st.Slug, stamp: it.Stamp, phase: st.Phase}
	if keep {
		m.data.plan, m.data.code, m.data.notes, m.data.loaded = old.plan, old.code, old.notes, old.loaded
		m.data.about, m.data.aboutProblem, m.data.reviews, m.data.sent = old.about, old.aboutProblem, old.reviews, old.sent
	} else {
		m.reviewOf, m.review = "", review{}
		m.keep.asked, m.keep.laid = "", ""
	}
	m.bodyKey = ""
	m.dataSeq++
	stored := m.keep.last
	seq, b, ctx, data, colors := m.dataSeq, m.b, m.ctx, m.data, m.p
	return func() tea.Msg {
		data.loaded, data.problem = true, ""
		var err error
		if data.notes, err = b.Notes(ctx, data.slug); err == nil {
			if data.phase == api.PlanReview {
				data.plan, err = b.Plan(ctx, data.slug)
			} else {
				var list []api.RepoCode
				if list, err = b.Code(ctx, data.slug); err == nil {
					data.sent, err = b.SentNotes(ctx, data.slug)
				}
				if err == nil {
					data.code, data.about, data.aboutProblem = newCode(list), plan.Plan{}, ""
					data.code.colorAll(colors)
					if d, err := b.Plan(ctx, data.slug); err != nil {
						data.aboutProblem = err.Error()
					} else {
						data.about = d.View.Plan
					}
				}
			}
		}
		if stored != nil {
			<-stored
		}
		if all, err := b.Reviews(ctx, data.slug); err == nil {
			data.reviews = all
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
	if m.keep.sending > 0 {
		msg.data.reviews = m.data.reviews
	}
	m.data, m.bodyKey = msg.data, ""
}

func (m *Model) followLog() tea.Cmd {
	of := ""
	if it, ok := m.item(m.open); ok && m.log && it.Making == "" && m.screen() == screenProgress {
		of = api.AgentLog
		if it.State.Stage() == api.StageTests {
			of = api.TestsLog
		}
		of += "\n" + m.open
	}
	if of == m.logOf {
		return nil
	}
	m.logOf, m.logText = of, ""
	m.logSeq++
	if m.logStop != nil {
		m.logStop()
		m.logStop = nil
	}
	if of == "" {
		return nil
	}
	return m.readLog("")
}

func (m *Model) readLog(seen string) tea.Cmd {
	name, slug, _ := strings.Cut(m.logOf, "\n")
	if m.logStop != nil {
		m.logStop()
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.logStop = cancel
	b, seq := m.b, m.logSeq
	return func() tea.Msg {
		text, err := b.Log(ctx, api.LogRequest{Task: slug, Name: name, Seen: seen})
		return logMsg{seq, text, err}
	}
}

func (m *Model) gotLog(msg logMsg) tea.Cmd {
	if msg.seq != m.logSeq {
		return nil
	}
	if msg.err != nil {
		m.logText = msg.err.Error()
		return m.later(logAgain, logAgainMsg{seq: msg.seq})
	}
	m.logText = msg.text.Text
	return m.readLog(msg.text.Stamp)
}

func (m *Model) fail(name string, err error) {
	if code := api.CodeOf(err); code == "" || code == api.CodeBlocked || code == api.CodeCanceled {
		return
	}
	m.notice = clean(err.Error())
	if api.CodeOf(err) == api.CodeNotesChanged {
		m.notice = "New comments came from another window. Look at them and send again."
	}
	if m.open == "" && name != "" {
		m.notice = name + ": " + m.notice
	}
}

func (m *Model) start(it api.Item, action api.Action, text string) tea.Cmd {
	if !m.can(it, action) && !(action == api.ActRetry && m.canRetry(it)) {
		return nil
	}
	m.jobs[it.ID] = job{it.Name}
	m.say("Starting", m.p.grey)
	act := api.Act{Task: it.ID, Action: action, Text: text}
	if m.data.loaded && m.data.slug == it.ID {
		act.Plan = m.data.plan.Ref()
		act.Notes = api.NoteRefs(m.data.notes)
		if action == api.ActReplan {
			act.Notes = api.DraftRefs(m.data.plan.View.Comments.Drafts)
		}
	}
	b, ctx := m.b, m.ctx
	return tea.Batch(m.background(func() tea.Msg { return workMsg{it.ID, it.Name, b.Act(ctx, act)} }), m.spinner())
}

func (m *Model) canRetry(it api.Item) bool {
	return m.can(it, api.ActResume) || m.can(it, api.ActResetLoops)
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
	key := rand.Text()
	m.jobs[key] = job{name}
	m.making, m.pick, m.sel, m.filter = false, "", key, filter{}
	m.draft.Reset()
	m.say("Creating "+name, m.p.grey)
	b, ctx := m.b, m.ctx
	made := make(chan madeMsg, 1)
	return tea.Batch(m.background(func() tea.Msg {
		defer close(made)
		done := false
		err := b.Create(ctx, key, api.NewTask{Repos: names, Description: text}, func(slug string, warnings []string) {
			if !done {
				done = true
				made <- madeMsg{slug, warnings}
			}
		})
		return createdMsg{key: key, name: name, text: text, made: done, err: err}
	}), func() tea.Msg {
		if msg, ok := <-made; ok {
			return msg
		}
		return nil
	})
}

func (m *Model) created(msg createdMsg) {
	delete(m.jobs, msg.key)
	if msg.err == nil {
		return
	}
	m.fail(msg.name, msg.err)
	if !msg.made && strings.TrimSpace(m.draft.Value()) == "" {
		m.draft.SetValue(msg.text)
		if m.notice == "" {
			m.notice = msg.name + ": stopped before the task was created."
		}
		m.notice += " The description is kept, press o to use it again."
	}
}

func (m *Model) remove(it api.Item) tea.Cmd {
	if it.Making != "" || it.State.Removing {
		return nil
	}
	if _, busy := m.jobs[it.ID]; busy && !it.Running {
		return nil
	}
	warnings := []string{"The worktree and uncommitted changes disappear. The branch stays."}
	if m.running(it) {
		warnings = append(warnings, "This interrupts the work.")
	}
	if it.State.Phase == api.Done {
		var left []string
		merged := false
		for _, r := range it.State.Repos {
			if r.ToMerge() {
				left = append(left, clean(r.Name))
			}
			merged = merged || r.MergeCommit != ""
		}
		if merged && len(left) > 0 {
			warnings = append(warnings, "Not merged yet: "+strings.Join(left, ", ")+".")
		}
	}
	ask := api.DeleteRequest{Task: it.ID, Phase: it.State.Phase, RunID: it.State.Run.RunID}
	m.ask = &question{text: "Delete \"" + it.Name + "\"?", warnings: warnings, yes: func() tea.Cmd {
		b, ctx := m.b, m.ctx
		m.say("Deleting "+it.Name, m.p.grey)
		return m.background(func() tea.Msg { return cancelMsg{it.Name, b.Delete(ctx, ask)} })
	}}
	return nil
}

func (m *Model) interrupt(it api.Item) tea.Cmd {
	if !m.running(it) || it.State.Removing || it.Ending {
		return nil
	}
	m.say("Stopping "+it.Name, m.p.grey)
	b, ctx := m.b, m.ctx
	return m.background(func() tea.Msg { return cancelMsg{it.Name, b.Cancel(ctx, it.ID)} })
}

func (m *Model) preview(it api.Item) tea.Cmd {
	slug, b, ctx := it.ID, m.b, m.ctx
	m.jobs[slug] = job{it.Name}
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
		if head, known := m.data.code.head(r.Name); !known || head != r.Commit {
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
	warnings = append(append(warnings, m.unseenWarnings()...), m.unfinishedWarnings()...)
	if n := len(m.data.notes); n > 0 {
		warnings = append(warnings, plural(n, "comment")+" not sent")
	}
	text := "merge and send to GitHub: " + strings.Join(parts, ", ")
	if len(parts) == 0 {
		text = "accept without changes"
	}
	m.ask = &question{text: text + "?", warnings: warnings, yes: func() tea.Cmd {
		b, ctx := m.b, m.ctx
		m.jobs[msg.slug] = job{it.Name}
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
	m.keepText()
	m.keepPlace()
	m.open, m.peek, m.log, m.logText = "", false, false, ""
	m.field, m.ask, m.notice, m.prev = nil, nil, "", ""
	m.data = taskData{}
	m.dataSeq++
	m.arrange()
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func (m *Model) repos() []api.RepoEntry {
	want := strings.ToLower(m.pick)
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
