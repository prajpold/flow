package tui

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"image/color"

	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
)

const (
	margin     = 2
	planWidth  = 116
	textWidth  = 92
	filesWidth = 32
	nameWidth  = 33
)

var frames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (m *Model) width() int { return max(1, m.w-2*margin) }

func (m *Model) status(it Item) (string, color.Color) {
	st := it.State
	switch {
	case m.running(it) && st.Run.Queued:
		return "queued", m.p.off
	case st.Phase == state.Idle && !m.running(it):
		return "to clean", m.p.grey
	case m.running(it):
		return m.stage(st) + " " + minutes(m.now().Sub(since(st))), m.p.blue
	case m.dead(it), st.Phase == state.Blocked:
		return "stuck", m.p.red
	case st.Phase == state.PlanReview:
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
	}
	if st.Main().PushedCommit != "" && st.Phase == state.Done {
		return "pushed", m.p.grey
	}
	return "review code", m.p.peach
}

func (m *Model) stage(st state.State) string {
	if st.Phase == state.Idle {
		return "setup"
	}
	if st.Phase == state.AutoReview && st.Step == state.StepFix {
		return "fixes"
	}
	return string(st.Stage())
}

func since(st state.State) time.Time {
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

func (m *Model) mark(it Item) span {
	switch {
	case m.running(it) && it.State.Run.Queued:
		return span{text: "○", fg: m.p.off}
	case m.running(it):
		return span{text: frames[m.spin%len(frames)], fg: m.p.blue}
	case m.dead(it), it.State.Phase == state.Blocked:
		return span{text: "✗", fg: m.p.red}
	case it.State.Phase == state.Idle:
		return span{text: "○", fg: m.p.off}
	case it.State.Merged():
		return span{text: "✓", fg: m.p.green}
	}
	return span{text: "●", fg: m.p.peach}
}

func (m *Model) bar(it Item) line {
	at := slices.Index(state.Stages, it.State.Stage())
	if it.State.Phase == state.Idle {
		at = -1
	} else if at < 0 {
		at = len(state.Stages)
	}
	if m.running(it) && it.State.Run.Queued {
		at--
	}
	var out line
	for i := range state.Stages {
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

func (m *Model) where(it Item, all bool) line {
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
	titles := []string{"Waiting for you", "In progress", "Done"}
	var out []row
	last := group(-1)
	for _, slug := range m.slugs {
		it, _ := m.item(slug)
		if g := m.group(it); g != last {
			title := row{lines: []line{{{text: titles[g], fg: m.p.grey}}}}
			if last >= 0 {
				title.lines = append([]line{nil}, title.lines...)
			}
			out = append(out, title)
			last = g
		}
		text, c := m.status(it)
		r := row{pick: true, quote: slug}
		name := line{{text: it.Name, fg: m.p.text}}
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
	case screenPlan, screenDrafts, screenCode:
		id := fmt.Sprint(m.screen(), m.w, m.file, m.noteRev, m.dataSeq, m.data.loaded, m.data.slug)
		if id == m.bodyKey {
			return
		}
		m.bodyKey = id
		var list []row
		width := min(m.width(), planWidth)
		if on := m.screen(); on != screenCode {
			if !m.data.loaded {
				return
			}
			m.steps.set(planBlocks(m.data.plan, width, m.wide(), m.shown, m.p))
			if on == screenDrafts {
				m.drafts.set(draftBlocks(m.data.plan.View, width, m.p))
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
		return []hint{{"L", "log"}, {"x", "interrupt"}, {"h", "back"}}
	case screenStuck:
		var out []hint
		if m.can(it, state.ActResume) || m.can(it, state.ActResetLoops) {
			out = append(out, hint{"r", "retry"})
		}
		if m.canHint(it) {
			out = append(out, hint{"i", "hint"})
		}
		if it.State.Phase != state.Idle {
			out = append(out, hint{"l", "code"})
		}
		return append(out, hint{"h", "back"})
	case screenPlan, screenDrafts:
		return m.planHints(it)
	case screenCode:
		var out []hint
		if n := len(m.data.notes); n > 0 {
			send.text += fmt.Sprintf(" (%d)", n)
		}
		if m.canAccept(it) {
			out = append(out, hint{"a", "accept"})
		}
		if m.can(it, state.ActRework) {
			out = append(out, send, hint{"i", "comment"})
		}
		return append(out, hint{"J K", "file"}, hint{"h", "back"})
	}
	return []hint{{"o", "new"}, {"l", "open"}, {"?", "shortcuts"}}
}

func (m *Model) hintLines() []line {
	var parts []line
	for _, h := range m.hints() {
		parts = append(parts, line{{text: " " + h.key + " ", fg: m.p.text, bg: m.p.field}, {text: " " + h.text, fg: m.p.grey}})
	}
	return flow(parts, m.width())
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
	w := m.width()
	add := func(l line) { out = append(out, l.render(w, nil)) }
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
			cursor.Y++
		}
		out = append(out, area(m.field.area.View(), w, 2, m.p.field)...)
	case m.notice != "":
		for _, one := range wrap(line{{text: m.notice, fg: m.p.red}}, min(w, textWidth), 0) {
			add(one)
		}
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
	return max(0, m.h-3-m.bottom(len(block)))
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
	if len(content) > height {
		content = content[:height]
	}
	for len(content) < height {
		content = append(content, "")
	}
	out := append(head, content...)
	out = append(out, "")
	if inner != nil {
		inner.Y += len(head)
		cursor = inner
	} else if cursor != nil {
		cursor.Y += len(out)
	}
	out = append(out, block...)
	for _, l := range m.hintLines() {
		out = append(out, l.render(w, nil))
	}
	out = append(out, "")
	left := strings.Repeat(" ", margin)
	for i, s := range out {
		if s != "" {
			out[i] = left + s
		}
	}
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
	w := m.width()
	title, sub, third := line{{text: "flow", fg: m.p.purple, bold: true}}, line(nil), line(nil)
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
	return []string{title.render(w, nil), sub.render(w, nil), third.render(w, nil)}
}

func (m *Model) checks(st state.State) line {
	var out line
	for _, c := range []struct {
		name string
		v    state.Verdict
	}{{"tests", st.LastTests}, {"review", st.LastReview}} {
		if c.v == "" {
			continue
		}
		if len(out) > 0 {
			out = append(out, span{text: "  "})
		}
		if c.v == state.Pass {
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
	case screenPlan, screenDrafts:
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
		out = append(out, line{{text: "Filter ", fg: m.p.grey}, {text: m.filter, fg: m.p.text}})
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
		if r.Access != repos.Local && !m.onRepos && picked < 0 {
			hidden++
			continue
		}
		if r.Access != repos.Local && !remote {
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

func (m *Model) progress(it Item, height int) []line {
	st := it.State
	at := max(0, slices.Index(state.Stages, st.Stage()))
	var out []line
	for i, s := range state.Stages {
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
			if s == state.StageCode && it.All > 0 {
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

func (m *Model) stuck(it Item) []line {
	b := state.Block{Reason: state.Interrupted}
	if it.State.Blocked != nil {
		b = *it.State.Blocked
	}
	text, command := reason(b, it.State.MaxLoops, m.now())
	if it.State.Phase == state.Idle {
		text, command = "This task was reset or its setup was interrupted. Only its files in the sandbox are left.", "flow clean --task "+it.State.Slug
	}
	if m.dead(it) {
		text = "The flow process that did this work was killed."
	}
	limit := 6
	if b.Reason == state.AgentPaused {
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
			mark = span{text: "✗ ", fg: m.p.red}
		}
		lines[i] = append(line{mark}, lines[i]...)
	}
	if command != "" {
		lines = append(lines, nil, line{{text: "  " + command, fg: m.p.blue}})
	}
	return lines
}

func reason(b state.Block, loops int, now time.Time) (text, command string) {
	switch b.Reason {
	case state.MaxLoops:
		return "Tests or review still fail after " + plural(loops, "round") + " of fixes.", ""
	case state.Interrupted:
		return "The work was interrupted.", ""
	case state.UsageLimit:
		if b.RetryAfter.IsZero() {
			return "The subscription limit is used up.", ""
		}
		at := b.RetryAfter.Local()
		layout := "15:04"
		if y, d := at.Year(), at.YearDay(); y != now.Local().Year() || d != now.Local().YearDay() {
			layout = "Jan 2, 15:04"
		}
		return "The subscription limit is used up, it renews at " + at.Format(layout) + ".", ""
	case state.AuthError:
		return "Claude did not accept the login.", "flow login"
	case state.EnvError:
		command = "flow doctor"
	case state.AgentPaused:
		return strings.TrimSpace(b.Message), ""
	case state.PlanInvalid:
		return "The plan does not pass the checks, also after a correction. " + sentence(clean(b.Message)), ""
	case state.OpenSpecFailed:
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
	if m.quitting && len(m.jobs) > 0 {
		return line{{text: "Saving the state", fg: m.p.grey}}
	}
	for _, j := range m.jobs {
		if j.progress != nil && j.progress.Load() != nil {
			return line{{text: j.name + ": " + clean(*j.progress.Load()), fg: m.p.grey}}
		}
	}
	if m.msg.text != "" && m.now().Before(m.msg.until) {
		return line{{text: m.msg.text, fg: m.msg.color}}
	}
	text := ""
	switch on := m.screen(); on {
	case screenNew:
		if names := m.names(); len(names) > 0 {
			text = "New task in " + strings.Join(names, ", ")
		}
	case screenList:
		text = m.sel
	default:
		if it, ok := m.item(m.open); ok {
			text = "flow shell --task " + it.State.Slug
			if !it.State.Allows(state.ActShell) || m.running(it) {
				text = it.State.Slug
			}
		}
	}
	return line{{text: clean(text), fg: m.p.grey}}
}

func (m *Model) bottomBar() string {
	n := map[group]int{}
	queued := 0
	for _, it := range m.over.Items {
		if m.running(it) && it.State.Run.Queued {
			queued++
			continue
		}
		n[m.group(it)]++
	}
	var right line
	add := func(l ...span) {
		if len(right) > 0 {
			right = append(right, span{text: "  "})
		}
		right = append(right, l...)
	}
	on := m.screen()
	if c := m.data.code; on == screenCode && c != nil && len(c.files) > 0 && !m.help {
		add(span{text: fmt.Sprintf("%d/%d", m.file+1, len(c.files)), fg: m.p.turquoise})
		if r := m.body.current(); r != nil {
			add(span{text: fmt.Sprintf("%d:%d", m.body.cur+1, len(m.body.list)), fg: m.p.grey})
		}
	}
	if m.data.loaded && !m.help && (on == screenPlan || on == screenDrafts) {
		if at, all := m.steps.position(); on == screenPlan && all > 0 {
			add(span{text: fmt.Sprintf("%d/%d", at, all), fg: m.p.grey})
		}
		if n := m.draftCount(); n > 0 {
			add(span{text: plural(n, "draft"), fg: m.p.peach})
		}
	}
	if it, ok := m.item(m.open); ok && m.w >= 84 && it.State.PortBase != 0 {
		c := m.p.off
		if m.running(it) && !it.State.Run.Queued {
			c = m.p.green
		}
		add(span{text: "sandbox ", fg: m.p.grey}, span{text: "●", fg: c})
	}
	if m.w < 70 {
		add(span{text: fmt.Sprintf("! %d", n[waiting]), fg: m.p.peach})
		add(span{text: fmt.Sprintf("~ %d", n[working]), fg: m.p.blue})
		add(span{text: fmt.Sprintf("✓ %d", n[finished]), fg: m.p.green})
	} else {
		add(span{text: fmt.Sprintf("waiting %d", n[waiting]), fg: m.p.peach})
		add(span{text: fmt.Sprintf("running %d", n[working]), fg: m.p.blue})
		if queued > 0 {
			add(span{text: fmt.Sprintf("queued %d", queued), fg: m.p.grey})
		}
		add(span{text: fmt.Sprintf("done %d", n[finished]), fg: m.p.green})
	}
	l := both(m.barLeft(), right, m.width())
	l = append(append(line{{text: strings.Repeat(" ", margin)}}, l...), span{text: strings.Repeat(" ", margin)})
	return l.render(max(1, m.w), m.p.field)
}

func (m *Model) helpLines() []line {
	left := []hint{
		{"j k", "down, up"}, {"gg G", "first, last"}, {"^d ^u", "half a page"}, {"l enter", "open"},
		{"h esc", "back"}, {"o", "new task"}, {"q", "back or quit"}, {"L", "log"}, {"?", "shortcuts"},
	}
	right := []hint{
		{"a", "approve plan, accept code"}, {"i enter", "add or change comment"}, {"dd", "delete comment"},
		{"e", "show or hide code"}, {"E", "show or hide all code"}, {"s", "comment drafts, send back"}, {"J K", "next, previous file"}, {"r", "retry"}, {"x", "interrupt"},
	}
	one := func(h hint) line {
		return append(pad(line{{text: h.key, fg: m.p.text, bold: true}}, 10), span{text: h.text, fg: m.p.grey})
	}
	var out []line
	if m.w < 80 {
		for _, h := range append(left, right...) {
			out = append(out, one(h))
		}
		return out
	}
	for i := range left {
		out = append(out, append(pad(one(left[i]), 36), one(right[i])...))
	}
	return out
}
