package tui

import (
	"cmp"
	"image/color"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/prajpold/flow/internal/api"
)

const (
	twoColumns  = 112
	planColumn  = 42
	leftGutter  = 5
	sideGutter  = 2
	soloGutter  = 3
	soloWidth   = 72
	stackWidth  = 84
	frameWidth  = 124
	noteTail    = 3
	betweenSide = 6
)

var logo = []string{
	"███████╗██╗      ██████╗ ██╗    ██╗",
	"██╔════╝██║     ██╔═══██╗██║    ██║",
	"█████╗  ██║     ██║   ██║██║ █╗ ██║",
	"██╔══╝  ██║     ██║   ██║██║███╗██║",
	"██║     ███████╗╚██████╔╝╚███╔███╔╝",
	"╚═╝     ╚══════╝ ╚═════╝  ╚══╝╚══╝ ",
}

type frame struct {
	cols      int
	wide      bool
	x, left   int
	x2, right int
}

func newFrame(cols, column int) frame {
	f := frame{cols: cols, wide: cols >= twoColumns}
	if f.wide {
		all := min(frameWidth, cols-6)
		start := (cols - all) / 2
		f.x, f.left = start+6, column
		f.x2 = f.x + column + betweenSide
		f.right = start + all - f.x2
		return f
	}
	f.left = max(1, min(stackWidth, cols-12))
	f.x = max((cols-f.left)/2, leftGutter+margin)
	f.x2, f.right = f.x, f.left
	return f
}

func newSolo(cols, width int) frame {
	f := frame{cols: cols, left: max(1, min(width, cols-10))}
	f.x = max((cols-f.left)/2, soloGutter+margin)
	return f
}

type page struct {
	id    string
	title string
	sub   string
	solo  int
	left  []part
	side  func(id string) []part
	live  func(now glance) []part
	about string
	parts map[string]string
	code  bool
	holds []string
}

func (p page) key() string { return p.id + "\x00" + p.title + "\x00" + p.sub }

type unseenPage struct {
	id      string
	label   string
	changed bool
}

type review struct {
	pages   []page
	at      int
	right   bool
	left    column
	side    column
	of      string
	synced  string
	cols    int
	rows    int
	column  int
	seen    map[string]api.Seen
	landed  bool
	hidden  []page
	full    bool
	version string
	track   string
	lived   string
	p       palette
}

func (r *review) page() page {
	if r.at < 0 || r.at >= len(r.pages) {
		return page{}
	}
	return r.pages[r.at]
}

func (r *review) last() bool { return r.at == len(r.pages)-1 }

func (r *review) set(pages []page) {
	now := r.page().id
	r.pages, r.hidden = nil, nil
	for _, p := range pages {
		if !r.full && r.old(p) {
			r.hidden = append(r.hidden, p)
		} else {
			r.pages = append(r.pages, p)
		}
	}
	if at := r.index(now); at >= 0 && now != "" {
		r.at = at
	}
	r.at = max(0, min(r.at, len(r.pages)-1))
	r.show()
}

func (r *review) frame() frame {
	if n := r.page().solo; n > 0 {
		return newSolo(r.cols, n)
	}
	return newFrame(r.cols, r.column)
}

func (r *review) show() {
	now, f := r.page(), r.frame()
	r.left.width, r.left.gutter = f.left, leftGutter
	if now.solo > 0 {
		r.left.gutter = soloGutter
	}
	if now.live != nil {
		r.relive()
	} else {
		r.left.set(now.left)
	}
	r.side.width, r.side.gutter, r.side.fill = f.right, sideGutter, true
	if r.here() == r.of {
		r.load()
	}
	r.point()
}

func (r *review) relive() {
	r.lived = r.left.id()
	if x := r.left.current(); x != nil {
		if track, ok := x.ref.(trackRef); ok {
			r.track = string(track)
		}
	}
	r.left.set(r.page().live(glance{r.unseen(), len(r.hidden), r.track}))
}

func (r *review) point() {
	if r.page().live != nil && r.left.id() != r.lived {
		r.relive()
		r.left.reveal(false)
	}
	if r.here() != r.of {
		fresh := r.of == ""
		r.load()
		r.side.reset()
		if fresh && r.page().code {
			r.right, r.synced = r.side.picks() > 0, r.left.id()
		}
	}
	if !r.page().code {
		return
	}
	if r.right {
		if x := r.side.current(); x != nil {
			r.left.find(x.of)
		}
	} else if r.left.id() != r.synced {
		r.side.show(r.left.id())
	}
	r.synced = r.left.id()
}

func (r *review) here() string {
	if r.page().code {
		return r.page().key()
	}
	return r.page().key() + "\x00" + r.left.id()
}

func (r *review) load() {
	var parts []part
	if side := r.page().side; side != nil {
		parts = side(r.left.id())
	}
	r.of = r.here()
	r.side.set(parts)
	r.right = (r.right || r.page().code && r.left.picks() == 0) && r.side.picks() > 0
}

func (r *review) open(at int) {
	if at < 0 || at >= len(r.pages) || at == r.at {
		return
	}
	r.at, r.right, r.of = at, false, ""
	r.left = column{}
	r.show()
	r.left.reset()
	r.point()
}

func (r *review) find(id string) bool {
	for i, p := range r.pages {
		if p.solo == 0 && slices.ContainsFunc(p.left, func(x part) bool { return x.pick && x.id == id }) {
			r.open(i)
			r.left.find(id)
			r.left.reveal(true)
			r.point()
			return true
		}
	}
	return false
}

func (r *review) jump(id string, ref any) bool {
	if !r.find(id) {
		return false
	}
	if x := r.left.current(); x != nil && x.ref != ref && r.side.aim(ref) {
		r.focus(true)
	}
	return true
}

func (r *review) seek(id string, ref any) (found, aimed bool) {
	for i, p := range r.pages {
		if !slices.Contains(p.holds, id) {
			continue
		}
		r.open(i)
		r.left.find(id)
		r.left.reveal(true)
		aimed = r.side.aim(ref)
		if x := r.left.current(); x != nil && x.ref == ref {
			aimed = true
		}
		r.right = aimed && r.side.aim(ref) || r.left.picks() == 0
		if r.right {
			r.side.reveal(true)
		}
		r.point()
		return true, aimed
	}
	return false, false
}

func (r *review) state(p page) (seen, changed bool) {
	one, known := r.seen[p.id]
	if !known || p.parts == nil {
		return false, false
	}
	seen = one.Shows(p.parts)
	return seen, !seen
}

func (r *review) unseen() (out []unseenPage) {
	for _, p := range r.pages {
		if seen, changed := r.state(p); p.parts != nil && !seen {
			out = append(out, unseenPage{p.id, strings.TrimSpace(p.title + "  " + cmp.Or(p.about, p.sub)), changed})
		}
	}
	return out
}

func (r *review) count() (seen, all int) {
	for _, p := range r.every() {
		if p.parts != nil {
			all++
		}
	}
	return all - len(r.unseen()), all
}

func (r *review) index(id string) int {
	return slices.IndexFunc(r.pages, func(p page) bool { return p.id == id })
}

func (r *review) next() {
	to := len(r.pages) - 1
	for i, one := range r.unseen() {
		at := r.index(one.id)
		if i == 0 || at > r.at {
			to = at
		}
		if at > r.at {
			break
		}
	}
	r.open(to)
}

func (r *review) place() api.Place {
	return api.Place{Page: r.page().id, Left: r.left.id(), Side: r.side.id(), Right: r.right}
}

func (r *review) restore(to api.Place) {
	at := r.index(to.Page)
	if at < 0 {
		return
	}
	r.open(at)
	r.left.find(to.Left)
	r.point()
	if r.page().side == nil {
		r.landed = true
		return
	}
	if !r.side.find(to.Side) && r.page().code {
		r.side.show(fileOf(to.Side))
	}
	r.right = (to.Right || r.left.picks() == 0) && r.side.picks() > 0
	r.synced = r.left.id()
	r.point()
	r.landed = true
}

func (r *review) active() *column {
	if r.right {
		return &r.side
	}
	return &r.left
}

func (r *review) focus(right bool) {
	r.right = (right || r.left.picks() == 0) && r.side.picks() > 0
	if r.right {
		r.side.reveal(true)
	}
}

func (r *review) key(k, double string) bool {
	c := r.active()
	if r.page().code && (double == "]c" || double == "[c") {
		k = double
	}
	switch k {
	case "l", "right":
		r.open(r.at + 1)
	case "h", "left":
		r.open(r.at - 1)
	case "j", "down":
		c.move(1)
	case "k", "up":
		c.move(-1)
	case "ctrl+j", "ctrl+d", "pgdown":
		c.half(1)
	case "ctrl+k", "ctrl+u", "pgup":
		c.half(-1)
	case "ctrl+e":
		c.scroll(1)
	case "ctrl+y":
		c.scroll(-1)
	case "ctrl+l":
		r.focus(true)
	case "ctrl+h", "backspace":
		r.focus(false)
	case "tab":
		r.focus(!r.right)
	case "enter":
		if r.page().solo > 0 {
			return false
		}
		r.focus(true)
	case "esc":
		if !r.right || r.left.picks() == 0 {
			return false
		}
		r.focus(false)
	case "]c", "[c":
		if !r.right {
			r.focus(true)
		} else {
			c.jump(map[string]int{"]c": 1, "[c": -1}[k])
		}
	case "G", "end":
		r.open(len(r.pages) - 1)
	case "home":
		r.open(0)
	case "g":
		if double == "gg" {
			r.open(0)
		}
	default:
		return false
	}
	r.point()
	return true
}

type areas struct {
	compact    bool
	top, split int
}

func (r *review) areas(height int) areas {
	f, solo := r.frame(), r.page().solo > 0
	a := areas{compact: r.rows < 28 || !f.wide && r.rows < 34, top: 9}
	switch {
	case a.compact:
		a.top = 4
	case solo:
		a.top = 7
	}
	a.split = height
	if !f.wide && !solo {
		share := 50
		if f.cols < 60 {
			share = 42
		}
		a.split = a.top + (max(0, height-a.top)*share+99)/100
		if r.page().side == nil && len(r.left.all()) > a.split-a.top {
			a.split = height
		}
		if r.page().code {
			a.split = a.top + min(len(r.left.all()), max(0, height-a.top)*2/5)
		}
	}
	return a
}

func (r *review) fit(height int) areas {
	a, f := r.areas(height), r.frame()
	r.left.height = max(0, a.split-a.top)
	r.side.height = r.left.height
	if !f.wide {
		r.side.height = max(0, height-a.split-2)
	}
	return a
}

func (r *review) head(name string, a areas) []string {
	w := r.cols - 2*margin
	center := func(l line) string {
		l = l.cut(w)
		return append(line{{text: strings.Repeat(" ", max(0, (w-l.width())/2))}}, l...).render(w, nil)
	}
	now := r.page()
	gap := 3
	if r.cols < len(r.pages)*3+4 {
		gap = 2
	}
	var dots line
	done, changed := r.state(now)
	if len(r.pages)*2 > w {
		dots = line{{text: strconv.Itoa(r.at+1) + "/" + strconv.Itoa(len(r.pages)), fg: r.p.blue}}
		if done {
			dots = append(dots, span{text: " ✓", fg: r.p.blue})
		}
	}
	for i, p := range r.pages {
		if len(r.pages)*2 > w {
			break
		}
		seen, changed := r.state(p)
		dot := span{text: "○", fg: r.p.off}
		switch {
		case seen && i == r.at:
			dot = span{text: "✓", fg: r.p.blue}
		case seen:
			dot = span{text: "✓", fg: r.p.grey}
		case i == r.at:
			dot = span{text: "●", fg: r.p.blue}
		case changed:
			dot = span{text: "~", fg: r.p.peach, bold: true}
		}
		if i > 0 {
			dots = append(dots, span{text: strings.Repeat(" ", gap-1)})
		}
		dots = append(dots, dot)
	}
	task := line{{text: name, fg: r.p.grey}}
	title := line{{text: now.title, fg: r.p.purple, bold: true}}
	sub := line{{text: now.sub, fg: r.p.turquoise}}
	if changed {
		if now.sub != "" {
			sub = append(sub, span{text: "  "})
		}
		text := "changed since you saw it"
		if !r.full && now.code {
			text = "only the changes since you saw it"
		}
		sub = append(sub, span{text: text, fg: r.p.peach})
	}
	if a.compact {
		if sub.width() > 0 {
			title = append(append(title, span{text: "  "}), sub...)
		}
		return []string{center(task), center(dots), center(title), ""}
	}
	out := []string{"", center(task), "", center(dots), "", center(title), center(sub), "", ""}
	return out[:a.top]
}

func (r *review) bar(width int, active bool) string {
	if active {
		return line{{text: strings.Repeat("━", width), fg: r.p.blue}}.render(width, nil)
	}
	return line{{text: strings.Repeat("─", width), fg: r.p.off}}.render(width, nil)
}

func (r *review) view(height int, name string, field *textarea.Model) ([]string, *tea.Cursor) {
	a, f := r.fit(height), r.frame()
	if r.landed {
		r.left.reveal(true)
		r.side.reveal(true)
		r.landed = false
	}
	left, side := r.left, r.side
	var cursor *tea.Cursor
	left.reveal(false)
	if field != nil && r.active().current() != nil {
		c, x, y := &left, f.x, a.top
		if r.right {
			c, x = &side, f.x2
			if !f.wide {
				y = a.split + 2
			}
		}
		if cursor = r.edit(c, field); cursor != nil {
			cursor.X += x - margin
			cursor.Y += y - c.top
		}
	}
	defer func(parts []part) {
		r.side.parts, r.side.top = parts, side.top
	}(r.side.parts)
	r.left.top, r.side = left.top, side
	out := r.head(name, a)
	before := strings.Repeat(" ", max(0, f.x-margin-left.gutter))
	points := left.view(!r.right, r.p)
	switch {
	case r.page().solo > 0:
		for _, s := range points {
			if wide, ok := strings.CutPrefix(s, "\x00"); ok {
				out = append(out, strings.Repeat(" ", max(0, (r.cols-2*margin-ansi.StringWidth(wide))/2))+wide)
				continue
			}
			out = append(out, before+s)
		}
	case f.wide:
		out = r.beside(out, a, f, before, points, height)
	default:
		out = r.below(out, a, f, before, points, height)
	}
	for i := range out {
		out[i] = ansi.Truncate(out[i], max(1, f.cols-2*margin), "")
	}
	return out[:min(len(out), height)], cursor
}

func (r *review) beside(out []string, a areas, f frame, before string, points []string, height int) []string {
	wall := "  " + line{{text: "│", fg: r.p.off}}.render(1, nil) + " "
	blank := strings.Repeat(" ", f.left+leftGutter)
	side := r.shown(f, height-a.top+1)
	top := a.top - 2
	if a.compact {
		top = a.top - 1
	}
	out[top] = before + strings.Repeat(" ", leftGutter-2) + r.bar(f.left+2, !r.right) + wall + r.bar(f.right+2, r.right)
	if !a.compact {
		out[a.top-1] = before + blank + wall + side[0]
	}
	for i := range max(0, height-a.top) {
		l := blank
		if i < len(points) {
			l = points[i]
		}
		out = append(out, before+l+wall+side[i+1])
	}
	return out
}

func (r *review) below(out []string, a areas, f frame, before string, points []string, height int) []string {
	bar := func(active bool) string {
		return before + strings.Repeat(" ", leftGutter-2) + r.bar(f.left+2, active)
	}
	if a.split > a.top {
		out[a.top-1] = bar(!r.right)
	}
	if !a.compact {
		out[a.top-2], out[a.top-1] = out[a.top-1], ""
	}
	for i := range max(0, a.split-a.top) {
		l := ""
		if i < len(points) {
			l = before + points[i]
		}
		out = append(out, l)
	}
	if a.split == height {
		return out
	}
	out = append(out, bar(r.right))
	for _, s := range r.shown(f, height-a.split-1) {
		out = append(out, before+strings.Repeat(" ", leftGutter-2)+s)
	}
	return out
}

func (r *review) shown(f frame, height int) []string {
	height = max(1, height)
	out := make([]string, height)
	if len(r.side.parts) > 0 {
		copy(out[1:], r.side.view(r.right, r.p))
		return out
	}
	width := f.right + sideGutter
	if height < len(logo) || width < ansi.StringWidth(logo[0]) {
		return out
	}
	top := (height - len(logo)) / 2
	for i, s := range logo {
		l := line{{text: strings.Repeat(" ", (width-ansi.StringWidth(s))/2)}, {text: s, fg: r.p.purple}}
		out[top+i] = l.render(width, nil)
	}
	return out
}

func rowsOf(text string, width int) (n int) {
	for _, s := range strings.Split(text, "\n") {
		n += len(wrap(line{{text: s + " "}}, max(1, width), 0))
	}
	return n
}

func (r *review) edit(c *column, field *textarea.Model) *tea.Cursor {
	at := &c.parts[c.cur]
	const from = 2
	width := max(1, c.width-from-at.inset)
	need := rowsOf(field.Value(), width)
	field.SetWidth(width)
	field.SetHeight(need)
	c.parts = slices.Clone(c.parts)
	at = &c.parts[c.cur]
	at.draft = nil
	mark := line{{text: "│ ", fg: r.p.peach, bg: r.p.field}}.render(from, nil)
	for _, s := range area(field.View(), width, need, r.p.field) {
		at.draft = append(at.draft, strip{raw: mark + s, from: at.inset})
	}
	if next := c.cur + 1; next < len(c.parts) && c.parts[next].gap == 0 {
		c.parts[next].gap = 1
	}
	rows := c.all()
	_, last := c.span(rows)
	last -= len(at.below)
	focus, h := last, c.room(len(rows))
	cursor := field.Cursor()
	if cursor != nil {
		cursor.X += from + at.inset
		cursor.Y += last - need + 1
		focus = cursor.Y
	}
	c.reveal(false)
	c.top = c.clamp(max(c.top, last+1-h), focus+1-h, focus, len(rows))
	return cursor
}

func (r *review) moves(point, side, back string) (out []hint) {
	if len(r.pages) > 1 {
		out = append(out, hint{"h l", "page"})
	}
	c := r.active()
	if r.right {
		point = "line"
	}
	if c.picks() > 1 {
		out = append(out, hint{"j k", point})
	}
	if c.overflows() {
		out = append(out, hint{"^j ^k", "scroll"})
	}
	if r.right {
		if r.page().code {
			out = append(out, hint{"[c ]c", "change"})
		}
		if r.left.picks() > 0 {
			out = append(out, hint{"^h", back})
		}
		return out
	}
	if r.side.picks() > 0 {
		out = append(out, hint{"^l", side})
	}
	return out
}

func noteStrips(text, tag string, fg, dim color.Color, from, width int) (out []strip) {
	width = max(noteTail+1, width-from)
	for _, s := range cleanLines(text) {
		for _, l := range wrap(line{{text: s, fg: fg}}, max(1, width-noteTail-len(tag)-min(1, len(tag))), 0) {
			l = append(line{{text: "│ ", fg: fg}}, l...)
			if len(out) == 0 && tag != "" {
				l = both(l, line{{text: tag, fg: dim}}, width)
			}
			out = append(out, strip{line: l, from: from})
		}
	}
	return out
}

const codeLead = 6

func codeStrips(l line, number string, lead, width int) (out []strip) {
	const more = 4
	for i, one := range breakCode(l, max(4, width-lead), max(4, width-lead-more)) {
		s := strip{line: one, from: lead}
		if i == 0 {
			s.number = span{text: number}
		} else {
			s.from += more
		}
		out = append(out, s)
	}
	return out
}
