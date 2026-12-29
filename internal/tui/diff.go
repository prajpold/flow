package tui

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/charmbracelet/x/ansi"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

type diffLine struct {
	kind     byte
	old, new int
	text     string
	from, to int
	start    bool
}

func (d diffLine) number() int {
	if d.kind == '-' {
		return d.old
	}
	return d.new
}

type diffFile struct {
	repo     int
	name     string
	from     string
	critical bool
	test     bool
	digest   string
	tag      string
	lines    []diffLine

	added, cut int
	paint      map[int]line
	painted    palette
}

type codeView struct {
	repos      []api.RepoCode
	files      []diffFile
	added, cut int
	since      map[api.Commit]sinceView
}

type sinceView struct {
	full  bool
	files []diffFile
}

const maxHighlight = 4000

var hunk = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func newCode(list []api.RepoCode) *codeView {
	c := &codeView{repos: list, since: map[api.Commit]sinceView{}}
	for i, r := range list {
		files := parseDiff(r.Diff)
		for j := range files {
			f := &files[j]
			f.repo = i
			f.critical = slices.Contains(r.Critical, f.name) || slices.Contains(r.Critical, f.from)
			if len(r.Digests) == len(files) {
				f.digest = r.Digests[j]
			}
			if f.digest == "" {
				f.digest = plan.Version(changesOf(f))
			}
			f.test = slices.Contains(r.Tests, f.name)
			f.finish()
			c.added, c.cut = c.added+f.added, c.cut+f.cut
		}
		slices.SortStableFunc(files, func(a, b diffFile) int {
			switch {
			case a.critical == b.critical:
				return 0
			case a.critical:
				return -1
			}
			return 1
		})
		c.files = append(c.files, files...)
		for _, one := range r.Since {
			view := sinceView{full: one.Full, files: parseDiff(one.Diff)}
			for j := range view.files {
				view.files[j].repo = i
				view.files[j].finish()
			}
			c.since[api.Commit{Repo: r.Name, Commit: one.Commit}] = view
		}
	}
	return c
}

func changesOf(f *diffFile) string {
	var out strings.Builder
	out.WriteString(f.from + "\x00" + f.name)
	for _, l := range f.lines {
		if l.code() || l.kind == 'i' || l.kind == '\\' {
			out.WriteString("\n" + string(l.kind) + l.text)
		}
	}
	return out.String()
}

func parseDiff(text string) []diffFile {
	var out []diffFile
	var f *diffFile
	oldLeft, newLeft, oldAt, newAt := 0, 0, 0, 0
	for s := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		if f != nil && (oldLeft > 0 || newLeft > 0) {
			kind := byte(' ')
			if s != "" {
				kind, s = s[0], s[1:]
			}
			l := diffLine{kind: kind, text: s, old: oldAt, new: newAt}
			switch kind {
			case '+':
				newAt, newLeft = newAt+1, newLeft-1
			case '-':
				oldAt, oldLeft = oldAt+1, oldLeft-1
			case '\\':
				l.text = "\\" + s
			default:
				oldAt, newAt, oldLeft, newLeft = oldAt+1, newAt+1, oldLeft-1, newLeft-1
			}
			f.lines = append(f.lines, l)
			continue
		}
		if rest, ok := strings.CutPrefix(s, "diff --git "); ok {
			out = append(out, diffFile{name: headerName(rest)})
			f = &out[len(out)-1]
			f.from = f.name
			continue
		}
		if f == nil {
			continue
		}
		if m := hunk.FindStringSubmatch(s); m != nil {
			count := func(v string) int {
				if v == "" {
					return 1
				}
				n, _ := strconv.Atoi(v)
				return n
			}
			oldAt, oldLeft, newAt, newLeft = count(m[1]), count(m[2]), count(m[3]), count(m[4])
			f.lines = append(f.lines, diffLine{kind: '@', text: s})
			continue
		}
		key, value := s, ""
		for _, k := range []string{"--- ", "+++ ", "rename from ", "rename to ", "copy from ", "copy to "} {
			if v, ok := strings.CutPrefix(s, k); ok {
				key, value = k, unquote(strings.TrimSuffix(v, "\t"))
			}
		}
		switch key {
		case "--- ":
			if v, ok := strings.CutPrefix(value, "a/"); ok {
				f.from, f.name = v, v
			}
		case "+++ ":
			if v, ok := strings.CutPrefix(value, "b/"); ok {
				f.name = v
			}
		case "rename from ", "copy from ":
			f.from = value
			f.lines = append(f.lines, diffLine{kind: 'i', text: s})
		case "rename to ", "copy to ":
			f.name = value
		default:
			if strings.HasPrefix(s, "\\") || !strings.HasPrefix(s, "index ") && s != "" {
				f.lines = append(f.lines, diffLine{kind: 'i', text: s})
			}
		}
	}
	return out
}

func unquote(s string) string {
	if strings.HasPrefix(s, `"`) {
		if v, err := strconv.Unquote(s); err == nil {
			return v
		}
	}
	return s
}

func headerName(s string) string {
	if strings.HasSuffix(s, `"`) {
		if i := strings.LastIndex(s, ` "b/`); i >= 0 {
			return strings.TrimPrefix(unquote(s[i+1:]), "b/")
		}
	}
	if half := len(s) / 2; len(s)%2 == 1 && s[half] == ' ' {
		return strings.TrimPrefix(s[half+1:], "b/")
	}
	if _, name, ok := strings.Cut(s, " b/"); ok {
		return name
	}
	return s
}

func (c *codeView) repo(f diffFile) string {
	if len(c.repos) < 2 {
		return ""
	}
	return c.repos[f.repo].Name
}

func (f *diffFile) finish() {
	if f.from != f.name {
		f.tag = "renamed from " + f.from
	}
	var lines []diffLine
	for _, l := range f.lines {
		if l.kind == 'i' {
			switch {
			case strings.HasPrefix(l.text, "new file mode"):
				f.tag = "new"
			case strings.HasPrefix(l.text, "deleted file mode"):
				f.tag = "deleted"
			}
			if l.text == "new file mode 100644" || l.text == "deleted file mode 100644" || strings.HasPrefix(l.text, "rename from ") || strings.HasPrefix(l.text, "copy from ") {
				continue
			}
		}
		lines = append(lines, l)
	}
	f.lines = lines
	changed := func(i int) bool { return i >= 0 && i < len(lines) && (lines[i].kind == '+' || lines[i].kind == '-') }
	for i := 0; i < len(lines); i++ {
		if !changed(i) {
			continue
		}
		lines[i].start = true
		var before, after []*diffLine
		for ; changed(i) || i < len(lines) && lines[i].kind == '\\'; i++ {
			switch lines[i].kind {
			case '-':
				if len(after) > 0 {
					pairUp(before, after)
					before, after = nil, nil
				}
				before = append(before, &lines[i])
				f.cut++
			case '+':
				after = append(after, &lines[i])
				f.added++
			}
		}
		pairUp(before, after)
	}
}

func pairUp(before, after []*diffLine) {
	for i := range min(len(before), len(after)) {
		a, b := clean(before[i].text), clean(after[i].text)
		start, end := common(a, b)
		if strings.TrimSpace(a[:start]+a[len(a)-end:]) == "" {
			continue
		}
		before[i].from, before[i].to = start, len(a)-end
		after[i].from, after[i].to = start, len(b)-end
	}
}

func clusters(s string) (out []string) {
	for s != "" {
		g, _ := ansi.FirstGraphemeCluster(s, ansi.GraphemeWidth)
		if g == "" {
			return append(out, s)
		}
		out, s = append(out, g), s[len(g):]
	}
	return out
}

func common(a, b string) (start, end int) {
	x, y := clusters(a), clusters(b)
	for len(x) > 0 && len(y) > 0 && x[0] == y[0] {
		start += len(x[0])
		x, y = x[1:], y[1:]
	}
	for len(x) > 0 && len(y) > 0 && x[len(x)-1] == y[len(y)-1] {
		end += len(x[len(x)-1])
		x, y = x[:len(x)-1], y[:len(y)-1]
	}
	return start, end
}

func (f *diffFile) colors(p palette) map[int]line {
	if f.paint == nil || f.painted != p {
		f.painted = p
		f.paint = highlight(*f, p)
		for j, l := range f.lines {
			if l.to <= l.from {
				continue
			}
			bg := p.addedMore
			if l.kind == '-' {
				bg = p.removedMore
			}
			head, rest := divide(f.paint[j], l.from)
			mid, tail := divide(rest, l.to-l.from)
			for k := range mid {
				mid[k].bg = bg
			}
			f.paint[j] = append(append(append(line{}, head...), mid...), tail...)
		}
	}
	return f.paint
}

func (c *codeView) colorAll(p palette) {
	for i := range c.files {
		c.files[i].colors(p)
	}
	for _, one := range c.since {
		for i := range one.files {
			one.files[i].colors(p)
		}
	}
}

type spot struct {
	repo, file string
	old        bool
	line       int
	quote      string
	note       string
}

func (c *codeView) whole(i int) spot {
	return spot{repo: c.repo(c.files[i]), file: c.files[i].name}
}

func (c *codeView) spot(i int, l diffLine) spot {
	s := c.whole(i)
	s.old, s.line, s.quote = l.kind == '-', l.number(), clean(l.text)
	return s
}

func (d diffLine) code() bool { return d.kind == '+' || d.kind == '-' || d.kind == ' ' }

func (c *codeView) anchor(n api.Note) (at spot, exact bool) {
	if n.File == "" && n.Line == 0 && n.Quote == "" {
		return spot{}, true
	}
	i := slices.IndexFunc(c.files, func(f diffFile) bool { return n.File == f.name && n.Repo == c.repo(f) })
	if n.File == "" || i < 0 {
		return spot{note: n.ID}, false
	}
	at = c.whole(i)
	if n.Line == 0 {
		return at, true
	}
	for _, l := range c.files[i].lines {
		if !l.code() {
			continue
		}
		one := c.spot(i, l)
		if one.old == n.Old && one.line == n.Line && one.quote == n.Quote {
			return one, true
		}
		if at.line == 0 || one.line <= n.Line {
			at = one
		}
	}
	return at, false
}

func highlight(f diffFile, p palette) map[int]line {
	out := map[int]line{}
	for i, l := range f.lines {
		out[i] = line{{text: clean(l.text), fg: p.text}}
	}
	lexer := lexers.Match(path.Base(f.name))
	if lexer == nil || len(f.lines) > maxHighlight {
		return out
	}
	lexer = chroma.Coalesce(lexer)
	paint := func(side string) {
		var at []int
		var text strings.Builder
		flush := func() {
			tokens, err := lexer.Tokenise(nil, text.String())
			text.Reset()
			mine := at
			at = nil
			if err != nil {
				return
			}
			for n, l := range chroma.SplitTokensIntoLines(tokens.Tokens()) {
				if n >= len(mine) {
					return
				}
				var painted line
				for _, t := range l {
					style := p.token(t.Type)
					style.text = strings.TrimRight(t.Value, "\n")
					painted = append(painted, style)
				}
				if painted.plain() == out[mine[n]].plain() {
					out[mine[n]] = painted
				}
			}
		}
		for i, l := range f.lines {
			if l.kind == '@' {
				flush()
			} else if strings.IndexByte(side, l.kind) >= 0 {
				at = append(at, i)
				text.WriteString(clean(l.text) + "\n")
			}
		}
		flush()
	}
	paint(" -")
	paint(" +")
	return out
}

func (l line) plain() string {
	var b strings.Builder
	for _, s := range l {
		b.WriteString(s.text)
	}
	return b.String()
}

func (p palette) token(t chroma.TokenType) span {
	switch {
	case t.InCategory(chroma.Comment):
		return span{fg: p.grey}
	case t.InCategory(chroma.Keyword):
		return span{fg: p.purple}
	case t.InSubCategory(chroma.LiteralString):
		return span{fg: p.green}
	case t.InSubCategory(chroma.LiteralNumber):
		return span{fg: p.peach}
	case t == chroma.NameFunction, t == chroma.NameClass:
		return span{fg: p.blue}
	case t == chroma.NameBuiltin, t == chroma.NameTag, t == chroma.NameAttribute:
		return span{fg: p.turquoise}
	}
	return span{fg: p.text}
}
