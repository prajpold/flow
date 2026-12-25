package tui

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/state"
)

type diffLine struct {
	kind     byte
	old, new int
	text     string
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
	lines    []diffLine
}

type codeView struct {
	repos      []engine.RepoCode
	files      []diffFile
	added, cut int
}

const maxHighlight = 4000

var hunk = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func newCode(list []engine.RepoCode) *codeView {
	c := &codeView{repos: list}
	for i, r := range list {
		files := parseDiff(r.Diff)
		for j := range files {
			f := &files[j]
			f.repo = i
			f.critical = slices.Contains(r.Critical, f.name) || slices.Contains(r.Critical, f.from)
			for _, l := range f.lines {
				switch l.kind {
				case '+':
					c.added++
				case '-':
					c.cut++
				}
			}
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
	}
	return c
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

func (c *codeView) owns(i int, n state.Note) bool {
	return n.File == c.files[i].name && n.Repo == c.repo(c.files[i])
}

func (c *codeView) shows(i int, n state.Note) bool {
	if n.File == "" {
		return false
	}
	if c.owns(i, n) {
		return true
	}
	for j := range c.files {
		if c.owns(j, n) {
			return false
		}
	}
	return i == 0
}

func diffRows(c *codeView, at int, notes []state.Note, width int, p palette) []row {
	f := c.files[at]
	same := func(l diffLine, n state.Note) bool {
		return n.Old == (l.kind == '-') && n.Line == l.number() && clean(l.text) == n.Quote
	}
	marks := attach(notes, len(f.lines), func(n state.Note) (int, bool) {
		if !c.owns(at, n) {
			return 0, false
		}
		near := 0
		for i, l := range f.lines {
			if !strings.ContainsRune(" +-", rune(l.kind)) {
				continue
			}
			if same(l, n) {
				return i, true
			}
			if l.number() <= n.Line {
				near = i
			}
		}
		return near, false
	}, func(n state.Note) bool { return c.shows(at, n) })
	paint := highlight(f, p)
	var out []row
	for i, l := range f.lines {
		r := row{line: l.number(), old: l.kind == '-', quote: clean(l.text), notes: marks[i]}
		switch l.kind {
		case '@', 'i', '\\':
			r.pick = len(marks[i]) > 0
			r.lines = wrap(line{{text: clean(l.text), fg: p.grey}}, width, 0)
		default:
			r.pick = true
			sign := span{text: string(l.kind) + " "}
			switch l.kind {
			case '+':
				r.bg, sign.fg = p.added, p.green
			case '-':
				r.bg, sign.fg = p.removed, p.red
			}
			r.lines = wrap(append(line{sign}, paint[i]...), width, 2)
		}
		out = append(out, r)
		out = append(out, noteRows(notes, marks[i], func(n state.Note) bool { return !c.owns(at, n) || !same(l, n) }, width, p)...)
	}
	return out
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
