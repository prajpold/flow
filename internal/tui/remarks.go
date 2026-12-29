package tui

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/api"
)

type shownRemark struct {
	api.Remark
	before string
	at     spot
	placed bool
}

type remarkRef spot

func (c *codeView) remarks() (all []shownRemark) {
	for _, repo := range c.repos {
		for _, r := range repo.Remarks {
			one := shownRemark{Remark: r}
			one.at, one.before, one.placed = c.remarkSpot(r)
			all = append(all, one)
		}
	}
	slices.SortStableFunc(all, func(a, b shownRemark) int { return heavy(a.Remark) - heavy(b.Remark) })
	return all
}

func heavy(r api.Remark) int {
	if r.Severity == api.Blocking {
		return 0
	}
	return 1
}

func (c *codeView) remarkSpot(r api.Remark) (at spot, before string, ok bool) {
	i := slices.IndexFunc(c.files, func(f diffFile) bool { return r.File == f.name && r.Repo == c.repos[f.repo].Name })
	if r.File == "" || i < 0 {
		return spot{}, "", false
	}
	at = c.whole(i)
	if r.Line <= 0 {
		return at, "", true
	}
	quote, shown, moved := clean(r.Quote), false, []spot{}
	for _, l := range c.files[i].lines {
		if !l.code() || l.kind == '-' {
			continue
		}
		one := c.spot(i, l)
		if one.line == r.Line {
			shown = true
			if r.Quote == "" || one.quote == quote {
				return one, "", true
			}
		}
		if strings.TrimSpace(quote) != "" && one.quote == quote {
			moved = append(moved, one)
		}
		if at.line == 0 || one.line <= r.Line {
			at = one
		}
	}
	switch {
	case shown && len(moved) == 1:
		return moved[0], "", true
	case shown:
		return at, "outdated: " + strings.TrimSpace(quote), true
	}
	return at, fmt.Sprintf("line %d: %s", r.Line, strings.TrimSpace(quote)), true
}

func (x *codePages) remarkStrips(at spot, from, width int) (out []strip) {
	for _, r := range x.remarks {
		if !r.placed || r.at != at {
			continue
		}
		text := r.Text
		if r.before != "" {
			text = r.before + "\n" + text
		}
		out = append(out, x.remarkStrip(r.Remark, text, from, width)...)
	}
	return out
}

func (x *codePages) remarkStrip(r api.Remark, text string, from, width int) []strip {
	tag, c := "review", x.p.grey
	if r.Severity == api.Blocking {
		tag, c = "review, blocking", x.p.red
	}
	return noteStrips(text, tag, x.p.blue, c, from, width)
}

func (x *codePages) remarksIn(f diffFile) (n int) {
	for _, r := range x.remarks {
		if r.placed && r.at.line > 0 && r.at.file == f.name && r.at.repo == x.c.repo(f) {
			n++
		}
	}
	return n
}

func (x *codePages) allRemarks(width int) (out []part) {
	for i, r := range x.remarks {
		if i == 0 {
			out = append(out, part{gap: 2, rows: strips([]line{{{text: "Automatic review", fg: x.p.purple}}})})
		}
		label := line{{text: "The whole change", fg: x.p.turquoise}}
		if r.File != "" {
			name := path.Base(r.File)
			if r.Line > 0 {
				name += ":" + strconv.Itoa(r.Line)
			}
			label = line{{text: clean(name), fg: x.p.turquoise}}
			if quote := strings.TrimSpace(clean(r.Quote)); quote != "" {
				label = append(label, span{text: "  " + quote, fg: x.p.text})
			}
			if !r.placed {
				label = append(label, span{text: "  not in the changes", fg: x.p.peach})
			}
		}
		one := part{id: "remark\x00" + strconv.Itoa(i), gap: min(i, 1), rows: strips(wrap(label, width, 0)), notes: x.remarkStrip(r.Remark, r.Text, 0, width)}
		if r.placed {
			one.ref, one.pick = remarkRef(r.at), true
		}
		out = append(out, one)
	}
	return out
}

func (m *Model) goToRemark() bool {
	at, ok := pointed[remarkRef](&m.review)
	if ok {
		m.review.seek(at.repo+"\x00"+at.file, spot(at))
	}
	return ok
}

func (m *Model) onRemark() bool {
	_, ok := pointed[remarkRef](&m.review)
	return ok
}
