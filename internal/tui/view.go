package tui

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"image/color"

	"github.com/prajpold/flow/internal/api"
)

const (
	margin     = 2
	textWidth  = 92
	filesWidth = 32
	nameWidth  = 33
)

var frames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (m *Model) width() int { return max(1, m.w-2*margin) }

func (m *Model) status(it api.Item) (string, color.Color) {
	st := it.State
	switch {
	case st.Removing:
		return "deleting", m.p.grey
	case it.Making != "":
		return clean(it.Making), m.p.blue
	case it.Ending:
		return "finishing", m.p.blue
	case m.queued(it):
		return "queued", m.p.grey
	case m.running(it):
		return m.stage(st) + " " + minutes(m.now().Sub(since(st))), m.p.blue
	case st.Phase == api.Idle:
		return "reset", m.p.grey
	case st.Stopped():
		return "stopped", m.p.grey
	case m.dead(it), st.Phase == api.Blocked:
		return "stuck", m.p.red
	case st.Phase == api.PlanReview:
		text := "review plan"
		if it.Drafts > 0 {
			if m.w < 60 {
				text = "plan"
			}
			text += ", " + plural(it.Drafts, "draft")
		}
		return text, m.p.peach
	case st.Merged():
		return "in " + clean(st.Main().BaseBranch) + ", " + st.UpdatedAt.Local().Format("Jan 2"), m.p.grey
	case st.Phase == api.Done && slices.ContainsFunc(st.Repos, func(r api.Repo) bool { return r.MergeCommit != "" }):
		return "partly merged", m.p.peach
	case st.Phase == api.Done && st.Main().PushedCommit != "":
		return "pushed", m.p.peach
	case st.Phase == api.Done:
		return "to merge", m.p.peach
	}
	return "review code", m.p.peach
}

func (m *Model) stage(st api.State) string {
	if st.Phase == api.Idle || st.Unprepared {
		return "setup"
	}
	if st.Phase == api.AutoReview && st.Step == api.StepFix {
		return "fixes"
	}
	return string(st.Stage())
}

func since(st api.State) time.Time {
	if st.StageSince.IsZero() {
		return st.UpdatedAt
	}
	return st.StageSince
}

func minutes(d time.Duration) string {
	n := int(d.Minutes())
	switch {
	case n < 1:
		return "<1m"
	case n < 60:
		return fmt.Sprintf("%dm", n)
	}
	return fmt.Sprintf("%dh %dm", n/60, n%60)
}

func (m *Model) mark(it api.Item) span {
	switch {
	case m.queued(it):
		return span{text: "○", fg: m.p.off}
	case m.running(it):
		return span{text: frames[m.spin%len(frames)], fg: m.p.blue}
	case it.State.Stopped():
		return span{text: "■", fg: m.p.grey}
	case m.dead(it), it.State.Phase == api.Blocked:
		return span{text: "✗", fg: m.p.red}
	case it.State.Phase == api.Idle:
		return span{text: "■", fg: m.p.off}
	case it.State.Merged():
		return span{text: "✓", fg: m.p.green}
	}
	return span{text: "●", fg: m.p.peach}
}

func (m *Model) bar(it api.Item) line {
	at := slices.Index(api.Stages, it.State.Stage())
	if it.State.Phase == api.Idle {
		at = -1
	} else if at < 0 {
		at = len(api.Stages)
	}
	if m.queued(it) {
		at--
	}
	var out line
	for i := range api.Stages {
		if i > 0 {
			out = append(out, span{text: " "})
		}
		c := m.p.off
		if i <= at {
			c = m.p.blue
		}
		out = append(out, span{text: "━━━", fg: c})
	}
	return out
}

func (m *Model) where(it api.Item, all bool) line {
	name := clean(it.Label)
	if len(it.State.Repos) > 1 {
		if all {
			var names []string
			for _, r := range it.State.Repos {
				names = append(names, clean(r.Name))
			}
			name = strings.Join(names, " ")
		} else {
			name += fmt.Sprintf(" +%d", len(it.State.Repos)-1)
		}
	}
	return line{{text: name, fg: m.p.turquoise}, {text: "  "}, {text: clean(it.State.Branch), fg: m.p.purple}}
}

func pad(l line, width int) line {
	l = l.cut(width)
	return append(l[:len(l):len(l)], span{text: strings.Repeat(" ", max(0, width-l.width()))})
}

func (m *Model) listRows() []row {
	titles := []string{"Waiting for you", "Running", "Stopped", "Done"}
	var out []row
	last := section(-1)
	for _, slug := range m.slugs {
		it, _ := m.item(slug)
		if g := m.section(it); g != last {
			title := row{lines: []line{{{text: titles[g], fg: m.p.grey}}}}
			if last >= 0 {
				title.lines = append([]line{nil}, title.lines...)
			}
			out = append(out, title)
			last = g
		}
		text, c := m.status(it)
		r := row{pick: true, quote: slug}
		name := m.marked(it.Name, m.filter, span{fg: m.p.text})
		info := append(append(m.bar(it), span{text: "  "}), span{text: text, fg: c})
		if m.w >= 112 {
			l := append(line{m.mark(it), {text: " "}}, pad(name, nameWidth)...)
			l = append(append(l, span{text: "  "}), info...)
			r.lines = []line{both(l, m.where(it, false), m.width())}
		} else {
			r.lines = []line{
				append(line{m.mark(it), {text: " "}}, name...),
				append(append(append(line{{text: "  "}}, info...), span{text: "  "}), m.where(it, false)...),
			}
		}
		out = append(out, r)
	}
	return out
}

func (m *Model) build() {
	switch m.screen() {
	case screenList:
		list := m.listRows()
		at := max(0, slices.IndexFunc(list, func(r row) bool { return r.pick && r.quote == m.sel }))
		m.list.cur = at
		m.list.set(list)
	case screenPlan, screenCode:
		id := fmt.Sprint(m.screen(), m.w, m.h, m.file, m.noteRev, m.dataSeq, m.data.loaded, m.data.slug)
		if id == m.bodyKey {
			return
		}
		m.bodyKey = id
		var list []row
		if m.screen() == screenPlan {
			if m.data.loaded {
				m.buildPlan()
			}
			return
		}
		if m.data.code != nil && len(m.data.code.files) > 0 {
			list = diffRows(m.data.code, m.file, m.data.notes, m.diffWidth(), m.p)
		}
		m.body.set(list)
	}
}

func (m *Model) diffWidth() int {
	if m.w >= 90 {
		return m.width() - filesWidth - 2
	}
	return m.width()
}

type hint struct{ key, text string }

func (m *Model) hints() []hint {
	switch {
	case m.ask != nil:
		return []hint{{"y", "yes"}, {"n", "no"}}
	case m.find != nil:
		text := "all"
		if m.find.group != "" {
			text = string(m.find.group)
		}
		return []hint{{"enter", "open"}, {"tab", text}, {"esc", "close"}}
	case m.leader:
		out := []hint{{"space", ""}, {"space", "find task"}}
		if m.making || m.help || m.screen() != screenList {
			out = append(out, hint{"d", "dashboard"})
		}
		return append(out, hint{"esc", "cancel"})
	case m.field != nil && (m.field.label == "Comment" || m.field.inline):
		return []hint{{"enter", "save"}, {"esc", "cancel"}}
	case m.field != nil:
		return []hint{{"enter", "send"}, {"esc", "cancel"}}
	case m.help:
		return []hint{{"esc", "back"}}
	}
	it, _ := m.item(m.open)
	send := hint{"s", "send back"}
	switch on := m.screen(); on {
	case screenNew:
		if m.onRepos {
			return []hint{{"← →", "move"}, {"space", "select"}, {"a-z", "filter"}, {"tab", "prompt"}, {"enter", "order plan"}, {"esc", "back"}}
		}
		return []hint{{"enter", "order plan"}, {"tab", "repositories"}, {"esc", "back"}}
	case screenProgress:
		var out []hint
		if it.Making == "" {
			out = append(out, hint{"L", "log"})
		}
		if !it.State.Removing && !it.Ending {
			out = append(out, hint{"x", "stop"})
		}
		return append(out, hint{"h", "back"})
	case screenStuck:
		var out []hint
		if m.canRetry(it) {
			text := "retry"
			if it.State.Stopped() {
				text = "resume"
			}
			out = append(out, hint{"r", text})
		}
		if m.canHint(it) {
			out = append(out, hint{"i", "hint"})
		}
		if it.State.Allows(api.ActReview) {
			out = append(out, hint{"l", "code"})
		}
		return append(out, hint{"h", "back"})
	case screenPlan:
		return m.planHints(it)
	case screenCode:
		var out []hint
		if n := len(m.data.notes); n > 0 {
			send.text += fmt.Sprintf(" (%d)", n)
		}
		if m.canAccept(it) {
			out = append(out, hint{"a", "accept"})
		}
		if m.can(it, api.ActRework) {
			out = append(out, send, hint{"i", "comment"})
		}
		return append(out, hint{"J K", "file"}, hint{"h", "back"})
	}
	if m.filter.typing {
		return []hint{{"enter", "keep"}, {"esc", "clear"}}
	}
	var out []hint
	if at, ok := m.item(m.sel); ok {
		out = append(out, hint{"l", "open"})
		if m.running(at) && !at.State.Removing && !at.Ending {
			out = append(out, hint{"x", "stop"})
		}
		if at.State.Stopped() && m.can(at, api.ActResume) {
			out = append(out, hint{"r", "resume"})
		}
		if at.Making == "" && !at.State.Removing {
			out = append(out, hint{"X", "delete"})
		}
	}
	return append(out, hint{"/", "search"}, hint{"b w i d", "filter"}, hint{"o", "new"}, hint{"?", "shortcuts"})
}

func (m *Model) hintLines() []line {
	var parts []line
	for i, h := range m.hints() {
		if i == 0 && m.leader && m.find == nil {
			parts = append(parts, line{{text: " " + h.key + " ", fg: m.p.field, bg: m.p.text, bold: true}})
			continue
		}
		parts = append(parts, line{{text: " " + h.key + " ", fg: m.p.text, bg: m.p.field}, {text: " " + h.text, fg: m.p.grey}})
	}
	if m.over.Link.Down {
		parts = append(parts, line{{text: " ^r ", fg: m.p.text, bg: m.p.field}, {text: " reconnect", fg: m.p.grey}})
	}
	return flow(parts, m.width()-m.inset())
}

func (m *Model) inset() int {
	if !m.reviewReady() || m.find != nil || m.help || m.w < 40 {
		return 0
	}
	return m.review.frame().x - margin
}

func flow(parts []line, width int) []line {
	var out []line
	var now line
	for _, one := range parts {
		if len(now) > 0 && now.width()+3+one.width() > width {
			out, now = append(out, now), nil
		}
		if len(now) > 0 {
			now = append(now, span{text: "   "})
		}
		now = append(now, one...)
	}
	return append(out, now)
}

func (m *Model) block() (out []string, cursor *tea.Cursor) {
	w := max(1, m.width()-m.inset())
	add := func(l line) { out = append(out, l.render(w, nil)) }
	if l := m.over.Link; l.Failed && m.ask == nil {
		for _, one := range wrap(line{{text: clean(l.Text), fg: m.p.red}}, min(w, textWidth), 0) {
			add(one)
		}
		tail := cleanLines(l.Log)
		for _, s := range tail[max(0, len(tail)-6):] {
			add(line{{text: s, fg: m.p.grey}})
		}
	}
	if m.notice != "" && m.ask == nil {
		for _, one := range wrap(line{{text: m.notice, fg: m.p.red}}, min(w, textWidth), 0) {
			add(one)
		}
	}
	switch {
	case m.ask != nil:
		parts := []line{{{text: m.ask.text, fg: m.p.text, bold: true}, {text: " y/n", fg: m.p.grey}}}
		for _, s := range m.ask.warnings {
			parts = append(parts, line{{text: s, fg: m.p.peach}})
		}
		for _, l := range flow(parts, w) {
			for _, one := range wrap(l, w, 0) {
				add(one)
			}
		}
	case m.field != nil && !m.field.inline:
		add(line{{text: m.field.label, fg: m.p.green}})
		m.field.area.SetWidth(w)
		m.field.area.SetHeight(2)
		cursor = m.field.area.Cursor()
		if cursor != nil {
			cursor.Y += len(out)
		}
		out = append(out, area(m.field.area.View(), w, 2, m.p.field)...)
	}
	if len(out) > 0 {
		out = append(out, "")
	}
	return out, cursor
}

func area(view string, width, height int, bg color.Color) []string {
	lines := strings.Split(view, "\n")
	var out []string
	for i := range height {
		s := ""
		if i < len(lines) {
			s = lines[i]
		}
		out = append(out, fill(s, width, bg))
	}
	return out
}

func (m *Model) contentHeight() int {
	block, _ := m.block()
	for range 3 {
		m.contentRows = max(0, m.h-1-len(m.header())-m.bottom(len(block)))
	}
	return m.contentRows
}

func (m *Model) bottom(block int) int { return 1 + block + len(m.hintLines()) + 2 }

func (m *Model) View() tea.View {
	content, cursor := m.draw()
	v := tea.NewView(content)
	v.AltScreen, v.Cursor = true, cursor
	v.WindowTitle = "flow"
	return v
}

func (m *Model) draw() (string, *tea.Cursor) {
	m.build()
	w := m.width()
	block, cursor := m.block()
	head := m.header()
	height := m.contentHeight()
	content, inner := m.content(height)
	if m.find != nil {
		content, inner, cursor = m.finderView(append(slices.Clone(head), content...), height+len(head)), nil, nil
		height, head = height+len(head), nil
	}
	if len(content) > height {
		content = content[:height]
	}
	for len(content) < height {
		content = append(content, "")
	}
	head = append([]string{""}, head...)
	out := append(head, content...)
	out = append(out, "")
	if inner != nil {
		inner.Y += len(head)
		cursor = inner
	} else if cursor != nil {
		cursor.X += m.inset()
		cursor.Y += len(out)
	}
	inset := strings.Repeat(" ", m.inset())
	for _, s := range block {
		if s != "" {
			s = inset + s
		}
		out = append(out, s)
	}
	for _, l := range m.hintLines() {
		out = append(out, inset+l.render(max(1, w-m.inset()), nil))
	}
	out = append(out, "")
	left := strings.Repeat(" ", margin)
	for i, s := range out {
		if s != "" {
			out[i] = left + s
		}
	}
	out[0] = m.topBar()
	out = append(out, m.bottomBar())
	if drop := len(out) - m.h; drop > 0 {
		out = out[min(drop, len(out)):]
		if cursor != nil {
			cursor.Y -= drop
		}
	}
	if cursor != nil {
		cursor.X = min(cursor.X+margin, max(0, m.w-1))
		if cursor.Y < 0 || cursor.Y >= m.h {
			cursor = nil
		}
	}
	return strings.Join(out, "\n"), cursor
}

func (m *Model) header() []string {
	if m.reviewReady() && !m.help {
		return nil
	}
	w := m.width()
	title, sub, third := line(nil), line(nil), line(nil)
	on := m.screen()
	switch {
	case m.help:
		title = line{{text: "Shortcuts", fg: m.p.text, bold: true}}
	case on == screenNew:
		title = line{{text: "New task", fg: m.p.text, bold: true}}
	case on != screenList:
		it, _ := m.item(m.open)
		title = line{{text: it.Name, fg: m.p.text, bold: true}}
		sub = m.where(it, m.w >= 60)
		if on == screenCode {
			if c := m.data.code; c != nil {
				title = both(title, line{{text: fmt.Sprintf("+%d", c.added), fg: m.p.green}, {text: " "},
					{text: fmt.Sprintf("−%d", c.cut), fg: m.p.red}}, w)
			}
			third = m.checks(it.State)
		}
	}
	if on == screenList && !m.help {
		if !m.filter.typing && m.filter.query == "" {
			return []string{""}
		}
		return []string{"", m.searchLine(m.filter, len(m.slugs), w, m.filter.typing).render(w, nil), ""}
	}
	return []string{"", title.render(w, nil), sub.render(w, nil), third.render(w, nil)}
}

func (m *Model) checks(st api.State) line {
	var out line
	for _, c := range []struct {
		name string
		v    api.Verdict
	}{{"tests", st.LastTests}, {"review", st.LastReview}} {
		if c.v == "" {
			continue
		}
		if len(out) > 0 {
			out = append(out, span{text: "  "})
		}
		if c.v == api.Pass {
			out = append(out, span{text: "✓ " + c.name, fg: m.p.green})
		} else {
			out = append(out, span{text: "✗ " + c.name, fg: m.p.red})
		}
	}
	return out
}

func (m *Model) content(height int) ([]string, *tea.Cursor) {
	w := m.width()
	draw := func(lines []line) []string {
		var out []string
		for _, l := range lines {
			out = append(out, l.render(w, nil))
		}
		return out
	}
	if m.help {
		return draw(m.helpLines()), nil
	}
	it, _ := m.item(m.open)
	switch m.screen() {
	case screenNew:
		return m.newTask(height)
	case screenProgress:
		return draw(m.progress(it, height)), nil
	case screenStuck:
		return draw(m.stuck(it)), nil
	case screenPlan:
		if m.data.problem != "" {
			return draw(m.problem()), nil
		}
		if !m.data.loaded {
			return nil, nil
		}
		return m.planContent(height)
	case screenCode:
		return m.code(height), nil
	}
	if !m.loaded {
		return nil, nil
	}
	if height < 1 {
		return nil, nil
	}
	if len(m.slugs) == 0 {
		text := "No tasks yet"
		if len(m.order) > 0 {
			text = "No tasks match"
		}
		return draw([]line{{{text: text, fg: m.p.grey}}}), nil
	}
	return m.list.view(height, w, m.p.cursor), nil
}

func (m *Model) problem() []line {
	return wrap(line{{text: clean(m.data.problem), fg: m.p.red}}, min(m.width(), textWidth), 0)
}

func (m *Model) newTask(height int) ([]string, *tea.Cursor) {
	w := m.width()
	picks, at := m.picks(w)
	limit := max(1, height-9)
	if m.onRepos {
		limit = max(1, height/2)
	}
	if len(picks) > limit {
		top := max(0, min(at-limit/2, len(picks)-limit))
		picks = picks[top : top+limit]
	}
	room := max(1, height-1-len(picks))
	need := 1
	for _, s := range strings.Split(m.draft.Value(), "\n") {
		need += len(wrap(line{{text: s}}, w, 0))
	}
	rowsUsed := min(max(8, need), room)
	m.draft.SetWidth(w)
	m.draft.SetHeight(rowsUsed)
	out := area(m.draft.View(), w, rowsUsed, m.p.field)
	out = append(out, "")
	for _, l := range picks {
		out = append(out, l.render(w, nil))
	}
	if m.onRepos {
		return out, nil
	}
	return out, m.draft.Cursor()
}

func (m *Model) picks(width int) (out []line, at int) {
	if len(m.over.Repos) == 0 {
		text := "No repositories yet. Log in with: flow login github"
		if m.asking {
			text = "Asking GitHub for your repositories"
		}
		return []line{{{text: text, fg: m.p.grey}}}, 0
	}
	if m.onRepos {
		out = append(out, line{{text: "Filter ", fg: m.p.grey}, {text: m.pick, fg: m.p.text}})
	}
	var parts []line
	remote, hidden := false, 0
	finish := func() {
		if len(parts) > 0 {
			out = append(out, flow(parts, width)...)
		}
		parts = nil
	}
	for i, r := range m.repos() {
		sign, c, text := "○ ", m.p.off, m.p.text
		picked := slices.Index(m.picked, r.ID)
		switch {
		case r.Refusal != "":
			sign, text = "✗ ", m.p.off
		case picked == 0:
			sign, c = "◆ ", m.p.turquoise
		case picked > 0:
			sign, c = "● ", m.p.turquoise
		}
		if r.Access != api.Local && !m.onRepos && picked < 0 {
			hidden++
			continue
		}
		if r.Access != api.Local && !remote {
			remote = true
			finish()
			out = append(out, line{{text: "Only on GitHub", fg: m.p.grey}})
		}
		one := line{{text: sign, fg: c}, {text: clean(r.Label), fg: text}}
		if m.onRepos && i == m.pickAt {
			for j := range one {
				one[j].bg = m.p.cursor
			}
			at = len(out) + len(flow(append(slices.Clone(parts), one), width)) - 1
		}
		parts = append(parts, one)
	}
	finish()
	if hidden > 0 {
		out = append(out, line{{text: fmt.Sprintf("%d more on GitHub, tab to choose", hidden), fg: m.p.grey}})
	}
	return out, at
}

func (m *Model) progress(it api.Item, height int) []line {
	st := it.State
	if it.Making != "" || it.State.Removing || it.Ending {
		text, c := m.status(it)
		return []line{{m.mark(it), {text: " " + text, fg: c}}}
	}
	at := max(0, slices.Index(api.Stages, st.Stage()))
	var out []line
	for i, s := range api.Stages {
		mark, name, time, c := span{text: "○", fg: m.p.off}, string(s), "", m.p.off
		if secs, ok := st.StageTimes[s]; ok && i < at {
			time = minutes(secondsOf(secs))
		}
		switch {
		case i < at:
			mark, c = span{text: "✓", fg: m.p.green}, m.p.text
		case i == at && st.Run.Queued:
			time = "queued"
		case i == at:
			mark, name, c = m.mark(it), m.stage(st), m.p.text
			time = minutes(m.now().Sub(since(st)))
			if s == api.StageCode && it.All > 0 {
				time += fmt.Sprintf("  %d/%d", it.Done, it.All)
			}
		}
		out = append(out, append(line{mark, {text: " "}}, append(pad(line{{text: name, fg: c}}, 8), span{text: time, fg: m.p.grey})...))
	}
	if m.log {
		out = append(out, nil)
		lines := cleanLines(m.logText)
		room := max(0, height-len(out))
		for _, s := range lines[max(0, len(lines)-room):] {
			out = append(out, line{{text: s, fg: m.p.grey}})
		}
	}
	return out
}

func secondsOf(n int) time.Duration { return time.Duration(n) * time.Second }

func (m *Model) stuck(it api.Item) []line {
	b := api.Block{Reason: api.Interrupted}
	if it.State.Blocked != nil {
		b = *it.State.Blocked
	}
	text, command := reason(b, it.State.MaxLoops, m.now())
	if it.State.Phase == api.Idle {
		text, command = "This task was reset. Only its files in the sandbox are left, delete it with X on the list.", ""
	}
	if m.dead(it) {
		text = "The flow process that did this work was killed."
	}
	limit := 6
	if b.Reason == api.AgentPaused {
		limit = max(limit, m.contentHeight()-2)
	}
	var lines []line
	for _, s := range cleanLines(text) {
		lines = append(lines, wrap(line{{text: s, fg: m.p.text}}, min(m.width()-2, 80), 0)...)
	}
	if len(lines) > limit {
		lines = append(lines[:limit-1], line{{text: "… flow status shows the rest", fg: m.p.grey}})
	}
	for i := range lines {
		mark := span{text: "  "}
		if i == 0 {
			mark = m.mark(it)
			mark.text += " "
		}
		lines[i] = append(line{mark}, lines[i]...)
	}
	if command != "" {
		lines = append(lines, nil, line{{text: "  " + command, fg: m.p.blue}})
	}
	return lines
}

func reason(b api.Block, loops int, now time.Time) (text, command string) {
	switch b.Reason {
	case api.MaxLoops:
		return "Tests or review still fail after " + plural(loops, "round") + " of fixes.", ""
	case api.Stopped:
		return "You stopped this task.", ""
	case api.Interrupted:
		return "The work was interrupted.", ""
	case api.UsageLimit:
		if b.RetryAfter.IsZero() {
			return "The subscription limit is used up.", ""
		}
		return "The subscription limit is used up, it renews at " + when(b.RetryAfter, now) + ".", ""
	case api.AuthError:
		return "Claude did not accept the login.", "flow login"
	case api.EnvError:
		command = "flow doctor"
	case api.AgentPaused:
		return strings.TrimSpace(b.Message), ""
	case api.PlanInvalid:
		return "The plan does not pass the checks, also after a correction. " + sentence(clean(b.Message)), ""
	case api.OpenSpecFailed:
		return "The code is ready, but OpenSpec did not archive the change. " + sentence(clean(b.Message)), ""
	}
	text = clean(b.Message)
	if text == "" {
		text = strings.ReplaceAll(string(b.Reason), "_", " ")
	}
	return sentence(text), command
}

func sentence(text string) string {
	r := []rune(text)
	if len(r) == 0 {
		return ""
	}
	text = strings.ToUpper(string(r[0])) + string(r[1:])
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	return text
}

func (m *Model) code(height int) []string {
	w := m.width()
	if m.data.problem != "" {
		out := []string{""}
		for _, l := range m.problem() {
			out = append(out, l.render(w, nil))
		}
		return out
	}
	c := m.data.code
	if c == nil {
		return nil
	}
	if len(c.files) == 0 {
		return []string{"", line{{text: "No changes", fg: m.p.grey}}.render(w, nil)}
	}
	f := c.files[m.file]
	room := max(0, height-1)
	name := line{{text: clean(f.name), fg: m.p.text, bold: true}}
	if m.w < 90 {
		if repo := c.repo(f); repo != "" {
			name = append(line{{text: clean(repo) + "  ", fg: m.p.turquoise}}, name...)
		}
		if f.critical {
			name = append(line{{text: "! ", fg: m.p.peach}}, name...)
		}
		return append([]string{"", name.render(w, nil)}, m.body.view(room-1, w, m.p.cursor)...)
	}
	right := append([]string{name.render(m.diffWidth(), nil)}, m.body.view(room-1, m.diffWidth(), m.p.cursor)...)
	left := m.files(room)
	out := []string{""}
	for i := range min(room, max(len(left), len(right))) {
		a, b := strings.Repeat(" ", filesWidth), ""
		if i < len(left) {
			a = left[i]
		}
		if i < len(right) {
			b = right[i]
		}
		out = append(out, a+"  "+b)
	}
	return out
}

func (m *Model) files(height int) []string {
	c := m.data.code
	var list rows
	repo := -1
	for i, f := range c.files {
		if f.repo != repo && len(c.repos) > 1 {
			head := row{lines: []line{{{text: clean(c.repos[f.repo].Name), fg: m.p.turquoise}}}}
			if repo >= 0 {
				head.lines = append([]line{nil}, head.lines...)
			}
			list.list = append(list.list, head)
		}
		repo = f.repo
		n := 0
		for _, note := range m.data.notes {
			if c.shows(i, note) {
				n++
			}
		}
		mark := span{text: "  "}
		if f.critical {
			mark = span{text: "! ", fg: m.p.peach}
		}
		count := line(nil)
		if n > 0 {
			count = line{{text: fmt.Sprint(n), fg: m.p.peach}}
		}
		if i == m.file {
			list.cur = len(list.list)
		}
		list.list = append(list.list, row{pick: true, lines: []line{
			both(line{mark, {text: clean(path.Base(f.name)), fg: m.p.text}}, count, filesWidth)}})
	}
	return list.view(height, filesWidth, m.p.cursor)
}

func (m *Model) barLeft() line {
	if m.over.Link.Down && !m.over.Link.Failed {
		return line{{text: clean(m.over.Link.Text) + ", trying again", fg: m.p.red}}
	}
	if m.msg.text != "" && m.now().Before(m.msg.until) {
		return line{{text: m.msg.text, fg: m.msg.color}}
	}
	if n := m.draftCount(); n > 0 && m.reviewReady() {
		return line{{text: plural(n, "comment"), fg: m.p.peach}}
	}
	text, id := "", m.open
	switch m.screen() {
	case screenNew:
		if names := m.names(); len(names) > 0 {
			text = "New task in " + strings.Join(names, ", ")
		}
	case screenList:
		id = m.sel
	}
	if it, ok := m.item(id); ok && !m.making {
		text = it.Path
	}
	return line{{text: clean(text), fg: m.p.grey}}
}

func (m *Model) topBar() string {
	n := map[api.Group]int{}
	for _, it := range m.over.Items {
		n[it.Group]++
	}
	active := api.Group("")
	if m.find != nil {
		active = m.find.group
	} else if m.screen() == screenList {
		active = m.filter.group
	}
	colors := map[api.Group]color.Color{api.GroupBlocked: m.p.peach, api.GroupWorking: m.p.blue, api.GroupIdle: m.p.grey, api.GroupDone: m.p.green}
	var right line
	for i, s := range states {
		text, c := fmt.Sprintf("%s %d", s.group, n[s.group]), colors[s.group]
		if m.w < 50 {
			text = fmt.Sprintf("%s %d", s.sign, n[s.group])
		}
		if n[s.group] == 0 {
			c = m.p.grey
		}
		one := span{text: " " + text + " ", fg: c}
		if s.group == active {
			one = span{text: one.text, fg: m.p.field, bg: m.p.text, bold: true}
		}
		if i > 0 {
			right = append(right, span{text: " "})
		}
		right = append(right, one)
	}
	return m.edge(line{{text: "flow", fg: m.p.purple, bold: true}}, right)
}

func (m *Model) edge(left, right line) string {
	side := span{text: strings.Repeat(" ", margin)}
	l := append(append(line{side}, both(left, right, m.width())...), side)
	return l.render(max(1, m.w), m.p.field)
}

func when(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	if at.Year() != now.Year() || at.YearDay() != now.YearDay() {
		return at.Format("Jan 2, 15:04")
	}
	return at.Format("15:04")
}

func (m *Model) limits() (out []line) {
	known := m.over.Limits.Current(m.now())
	if known == nil || m.over.Link.Down {
		return nil
	}
	size := 10
	if m.w < 80 {
		size = 5
	}
	for _, one := range []struct {
		name string
		l    *api.Limit
	}{{"5h", known.FiveHours}, {"7d", known.SevenDays}} {
		if one.l == nil {
			continue
		}
		c, text := m.p.grey, fmt.Sprintf("%d%%", one.l.Percent)
		if one.l.Percent >= 80 {
			c = m.p.peach
			if !one.l.ResetsAt.IsZero() {
				text += " " + when(one.l.ResetsAt, m.now())
			}
		}
		if one.l.Percent >= 100 {
			c = m.p.red
		}
		full := max(1, min(size, (one.l.Percent*size+50)/100))
		out = append(out, line{{text: one.name + " ", fg: c}, {text: strings.Repeat("━", full), fg: c},
			{text: strings.Repeat("━", size-full), fg: m.p.off}, {text: " " + text, fg: c}})
	}
	return out
}

func (m *Model) bottomBar() string {
	var right line
	add := func(l ...span) {
		if len(right) > 0 {
			right = append(right, span{text: "  "})
		}
		right = append(right, l...)
	}
	on := m.screen()
	c := m.data.code
	switch {
	case m.find != nil:
		if list := m.found(); len(list) > 0 {
			add(span{text: fmt.Sprintf("%d/%d", slices.Index(list, m.find.sel)+1, len(list)), fg: m.p.grey})
		}
	case m.help:
	case on == screenList && len(m.slugs) > 0:
		add(span{text: fmt.Sprintf("%d/%d", slices.Index(m.slugs, m.sel)+1, len(m.slugs)), fg: m.p.grey})
	case on == screenCode && c != nil && len(c.files) > 0:
		add(span{text: fmt.Sprintf("%d/%d", m.file+1, len(c.files)), fg: m.p.turquoise})
		if r := m.body.current(); r != nil {
			add(span{text: fmt.Sprintf("%d:%d", m.body.cur+1, len(m.body.list)), fg: m.p.grey})
		}
	}
	left := m.barLeft()
	for _, l := range m.limits() {
		if m.w >= 60 || left.width()+right.width()+l.width()+4 <= m.width() {
			add(l...)
		}
	}
	return m.edge(left, right)
}

func (m *Model) helpLines() []line {
	left := []hint{
		{"j k", "down, up"}, {"gg G", "first, last"}, {"^j ^k", "half a page, also ^d ^u"}, {"l enter", "open"},
		{"h esc", "back"}, {"o", "new task"}, {"/", "search tasks"}, {"b w i d", "blocked, working, idle, done"},
		{"a", "all tasks"}, {"space ×2", "find a task"}, {"space d", "dashboard"}, {"q", "back, close the window"},
	}
	right := []hint{
		{"h l", "previous, next page of a plan"}, {"^h ^l tab", "left side, right side"}, {"^e ^y", "scroll by a line"},
		{"a", "approve plan, accept code"}, {"s", "send back with comments"}, {"i", "add or change comment"},
		{"dd", "delete comment"}, {"J K", "next, previous file"}, {"r", "resume, retry"}, {"x", "stop"},
		{"X", "delete the task"}, {"L", "log"}, {"?", "shortcuts"},
	}
	one := func(h hint) line {
		return append(pad(line{{text: h.key, fg: m.p.text, bold: true}}, 10), span{text: h.text, fg: m.p.grey})
	}
	slug := "<task>"
	if it, ok := m.item(m.open); ok && it.State.Slug != "" {
		slug = it.State.Slug
	}
	commands := []line{nil, {{text: "In a terminal", fg: m.p.purple, bold: true}}}
	for _, s := range []string{"flow shell --task " + slug, "flow login", "flow repo add <owner/name>", "flow files set --repo <name> <path>"} {
		commands = append(commands, line{{text: s, fg: m.p.blue}})
	}
	var out []line
	if m.w < 80 {
		for _, h := range append(left, right...) {
			out = append(out, one(h))
		}
		return append(out, commands...)
	}
	for i := range max(len(left), len(right)) {
		l := pad(nil, 42)
		if i < len(left) {
			l = pad(one(left[i]), 42)
		}
		if i < len(right) {
			l = append(l, one(right[i])...)
		}
		out = append(out, l)
	}
	return append(out, commands...)
}
