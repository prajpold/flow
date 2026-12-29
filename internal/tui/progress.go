package tui

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/prajpold/flow/internal/api"
)

const (
	placeAfter    = 2 * time.Second
	textAfter     = 3 * time.Second
	unfinishedTag = "not finished"
)

type pageRef string

type progress struct {
	window  string
	queue   []tea.Cmd
	last    chan struct{}
	sending int
	told    bool
	asked   string
	laid    string
	placed  api.Place
	placing bool
	typing  bool
}

type (
	placeMsg  struct{}
	typingMsg struct{}
	reviewMsg struct {
		slug   string
		all    api.Reviews
		err    error
		change *api.ReviewChange
		field  *field
	}
)

func (m *Model) kind() api.ReviewKind {
	if m.data.phase == api.PlanReview {
		return api.PlanKind
	}
	return api.CodeKind
}

func (m *Model) kept() *api.Review { return m.data.reviews.Of(m.kind()) }

func (m *Model) reviewed() string {
	if m.kind() == api.PlanKind {
		return m.data.plan.View.SHA
	}
	return api.CodeVersion(m.data.code.commits())
}

func (c *codeView) commits() (out []api.Commit) {
	for _, r := range c.repos {
		out = append(out, api.Commit{Repo: r.Name, Commit: r.Head})
	}
	return out
}

func (m *Model) store(c api.ReviewChange, f *field) {
	c.Kind = m.kind()
	c.Apply(&m.data.reviews, m.now())
	if c.Seen != nil || c.NotSeen != "" || c.Unfinished != nil {
		m.noteRev++
	}
	b, slug, ctx := m.b, m.data.slug, context.WithoutCancel(m.ctx)
	before, done := m.keep.last, make(chan struct{})
	m.keep.last = done
	m.keep.sending++
	m.keep.queue = append(m.keep.queue, m.background(func() tea.Msg {
		defer close(done)
		if before != nil {
			<-before
		}
		ctx, cancel := context.WithTimeout(ctx, saveWithin)
		defer cancel()
		all, err := b.SaveReview(ctx, slug, c)
		return reviewMsg{slug: slug, all: all, err: err, change: &c, field: f}
	}))
}

func (m *Model) stored(msg reviewMsg) {
	c := msg.change
	if c != nil {
		m.keep.sending--
	}
	if msg.field != nil {
		msg.field.loose = msg.err != nil
	}
	if msg.err != nil {
		if c != nil && (c.Seen != nil || c.NotSeen != "" || c.Unfinished != nil && c.Unfinished.Text() != "") && !m.keep.told && msg.slug == m.open {
			m.keep.told = true
			m.say("The review progress is not saved: "+clean(msg.err.Error()), m.p.grey)
		}
		return
	}
	if msg.slug != m.data.slug || m.keep.sending > 0 {
		return
	}
	old := m.data.reviews
	m.data.reviews = msg.all
	if !reflect.DeepEqual(old, msg.all) {
		m.noteRev++
	}
}

func (m *Model) otherMarks() {
	it, ok := m.item(m.open)
	if !ok || !m.data.loaded || m.data.slug != it.ID || m.keep.sending > 0 || it.Marks == m.keep.asked || it.Marks == m.data.reviews.Stamp() {
		return
	}
	m.keep.asked = it.Marks
	b, slug, ctx := m.b, it.ID, m.ctx
	m.keep.queue = append(m.keep.queue, func() tea.Msg {
		all, err := b.Reviews(ctx, slug)
		return reviewMsg{slug: slug, all: all, err: err}
	})
}

func (m *Model) track() {
	if on := m.screen(); on != screenPlan && on != screenCode {
		return
	}
	m.build()
	if !m.reviewReady() {
		return
	}
	pages := api.Pages{Of: m.reviewed(), Parts: map[string]string{}}
	for _, p := range m.review.every() {
		if p.parts != nil {
			pages.Parts[p.id] = api.PartsSum(p.parts)
		}
	}
	laid := pages.Of + "\x00" + api.PartsSum(pages.Parts)
	if now := m.kept().Pages; len(pages.Parts) > 0 && laid != m.keep.laid {
		m.keep.laid = laid
		if now.Of != pages.Of || !maps.Equal(now.Parts, pages.Parts) {
			m.store(api.ReviewChange{Pages: &pages}, nil)
		}
	}
	if m.place() != m.keep.placed && !m.keep.placing {
		m.keep.placing = true
		m.keep.queue = append(m.keep.queue, m.later(placeAfter, placeMsg{}))
	}
	if f := m.field; f != nil && f.draft != nil && f.area.Value() != f.kept && !m.keep.typing {
		m.keep.typing = true
		m.keep.queue = append(m.keep.queue, m.later(textAfter, typingMsg{}))
	}
}

func (m *Model) place() api.Place {
	p := m.review.place()
	p.Of = m.reviewed()
	return p
}

func (m *Model) keepPlace() {
	if !m.reviewReady() || m.reviewOf == "" {
		return
	}
	if p := m.place(); p != m.keep.placed {
		m.keep.placed = p
		m.store(api.ReviewChange{Place: &p}, nil)
	}
}

func (m *Model) keepText() {
	f := m.field
	if f == nil || f.draft == nil || f.area.Value() == f.kept || m.data.slug == "" {
		return
	}
	f.kept = f.area.Value()
	one := f.draft(strings.TrimSpace(f.kept))
	f.mine = true
	m.store(api.ReviewChange{Unfinished: &one}, f)
}

func (m *Model) dropText(f *field) {
	if f.draft == nil {
		return
	}
	if f.mine {
		one := f.draft("")
		m.store(api.ReviewChange{Unfinished: &one}, nil)
	}
	for _, u := range f.took {
		m.dropLoose(u)
	}
	f.draft, f.took = nil, nil
}

func (m *Model) dropLoose(u api.Unfinished) {
	if u.Note != nil {
		n := *u.Note
		n.Text, u.Note = "", &n
	}
	if u.Comment != nil {
		c := *u.Comment
		c.Text, u.Comment = "", &c
	}
	m.store(api.ReviewChange{Unfinished: &u}, nil)
}

func (m *Model) leftover(is func(u api.Unfinished) bool) (out []api.Unfinished) {
	for _, u := range m.kept().Unfinished {
		if is(u) {
			out = append(out, u)
		}
	}
	slices.SortStableFunc(out, func(a, b api.Unfinished) int { return b.At.Compare(a.At) })
	return out
}

func (m *Model) leftNote(id string) []api.Unfinished {
	return m.leftover(func(u api.Unfinished) bool { return u.Note != nil && u.Note.ID == id })
}

func (m *Model) leftComment(t target) []api.Unfinished {
	return m.leftover(func(u api.Unfinished) bool {
		return u.Comment != nil && u.Comment.ID == t.id && u.Comment.Place == t.place
	})
}

func (m *Model) unfinishedWarnings() []string {
	switch n := len(m.kept().Unfinished); n {
	case 0:
		return nil
	case 1:
		return []string{"1 comment is not finished and stays here"}
	default:
		return []string{plural(n, "comment") + " are not finished and stay here"}
	}
}

func (m *Model) sendBack(it api.Item, action api.Action) tea.Cmd {
	if left := m.unfinishedWarnings(); left != nil {
		m.ask = &question{text: "Send back?", warnings: left, yes: func() tea.Cmd { return m.start(it, action, "") }}
		return nil
	}
	return m.start(it, action, "")
}

func (m *Model) markPage() {
	r := &m.review
	now := r.page()
	if now.parts == nil {
		return
	}
	if seen, _ := r.state(now); seen {
		m.store(api.ReviewChange{NotSeen: now.id}, nil)
		r.seen = m.kept().Seen
		return
	}
	one := api.Seen{Page: now.id, Parts: now.parts}
	if m.kind() == api.PlanKind {
		ref := m.data.plan.Ref()
		one.Plan = &ref
	} else {
		one.Commits = m.data.code.commits()
	}
	m.store(api.ReviewChange{Seen: &one}, nil)
	r.seen = m.kept().Seen
	r.next()
}

func (m *Model) goToPage() bool {
	r := &m.review
	to, ok := pointed[pageRef](r)
	if ok {
		r.open(r.index(string(to)))
	}
	return ok
}

func (m *Model) markHint() []hint {
	r := &m.review
	if r.page().parts == nil {
		return nil
	}
	if seen, _ := r.state(r.page()); seen {
		return []hint{{"m", "not seen"}}
	}
	return []hint{{"m", "seen"}}
}

func (m *Model) land() {
	r := &m.review
	if to := m.kept().Place; to != nil {
		left, gone := r.unseen(), r.index(to.Page) < 0
		if at := slices.IndexFunc(left, func(p unseenPage) bool { return p.changed }); at >= 0 && to.Of != m.reviewed() {
			left = left[at:]
			_, changed := r.partial(page{id: to.Page, parts: map[string]string{}})
			gone = gone || !changed
		}
		switch {
		case to.Of == m.reviewed() && gone && slices.ContainsFunc(r.hidden, func(p page) bool { return p.id == to.Page }):
			r.full = true
			m.rebuild()
			r.restore(*to)
		case (to.Page == summaryID || gone) && to.Of != m.reviewed() && len(left) > 0:
			r.open(r.index(left[0].id))
		default:
			r.restore(*to)
		}
	}
	m.keep.placed = m.place()
}

func (c *codeView) anchorOf(u api.Unfinished) (spot, bool) {
	if u.Note == nil {
		return spot{}, false
	}
	return c.anchor(*u.Note)
}

func unseenParts(left []unseenPage, width int, p palette) (out []part) {
	if len(left) == 0 {
		return nil
	}
	changed := 0
	for _, one := range left {
		if one.changed {
			changed++
		}
	}
	text := "not seen yet: " + plural(len(left), "page")
	if changed > 0 {
		text += ", " + plural(changed, "page") + " changed"
	}
	out = append(out, part{rows: []strip{{line: line{{text: text, fg: p.peach}}.cut(width), center: true}}})
	out = append(out, part{gap: 2, rows: strips([]line{{{text: "Not seen", fg: p.purple}}})})
	for _, one := range left {
		l, tag := line{{text: one.label, fg: p.text}}, line{}
		if one.changed {
			tag = line{{text: "changed", fg: p.peach}}
		}
		out = append(out, part{id: "page\x00" + one.id, ref: pageRef(one.id), pick: true, rows: strips([]line{both(l, tag, width)})})
	}
	return out
}

func fileOf(id string) string {
	parts := strings.SplitN(id, "\x00", 3)
	return strings.Join(parts[:min(2, len(parts))], "\x00")
}

func (m *Model) onPage() bool {
	_, ok := pointed[pageRef](&m.review)
	return ok
}
