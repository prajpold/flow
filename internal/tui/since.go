package tui

import (
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/api"
)

type shownFile struct {
	i     int
	file  *diffFile
	since bool
	moved bool
}

func (r *review) partial(p page) (api.Seen, bool) {
	one, known := r.seen[p.id]
	if !known || p.parts == nil {
		return api.Seen{}, false
	}
	was, ok := one.Before(r.version)
	return was, ok && !was.Shows(p.parts)
}

func (r *review) old(p page) bool {
	one, known := r.seen[p.id]
	return known && p.parts != nil && one.Version() != r.version && one.Shows(p.parts)
}

func (r *review) every() []page { return append(slices.Clone(r.hidden), r.pages...) }

func (r *review) folds() bool {
	return slices.ContainsFunc(r.every(), func(p page) bool {
		_, changed := r.partial(p)
		return changed || r.old(p)
	})
}

func (x *codePages) shown(g codeGroup, parts map[string]string) (out []shownFile, gone []string) {
	was, changed := x.r.partial(page{id: g.id, parts: parts})
	for _, i := range g.files {
		f, id := &x.c.files[i], x.c.fileID(i)
		one := shownFile{i: i, file: f}
		if !changed || x.r.full {
			out = append(out, one)
			continue
		}
		if was.Parts[id] == f.digest {
			continue
		}
		if at := slices.IndexFunc(was.Commits, func(c api.Commit) bool { return c.Repo == x.c.repos[f.repo].Name }); at >= 0 && was.Parts[id] != "" {
			view, known := x.c.since[was.Commits[at]]
			one.moved = known && view.full
			if k := slices.IndexFunc(view.files, func(o diffFile) bool { return o.name == f.name }); k >= 0 {
				one.file, one.since = &view.files[k], true
			}
		}
		out = append(out, one)
	}
	if changed && !x.r.full {
		for id := range was.Parts {
			if !slices.ContainsFunc(x.c.files, func(f diffFile) bool { return x.c.repo(f)+"\x00"+f.name == id }) {
				gone = append(gone, strings.TrimPrefix(strings.ReplaceAll(id, "\x00", "/"), "/"))
			}
		}
		slices.Sort(gone)
	}
	return out, gone
}

func (x *codePages) outside(f shownFile) (n int) {
	if !f.since {
		return 0
	}
	in := map[spot]bool{}
	for _, l := range f.file.lines {
		if l.code() && l.kind != '-' {
			in[x.c.spot(f.i, l)] = true
		}
	}
	whole := x.c.whole(f.i)
	other := func(at spot) bool {
		return at.line > 0 && at.repo == whole.repo && at.file == whole.file && !in[at]
	}
	for at, list := range x.at {
		if other(at) {
			n += len(list)
		}
	}
	for _, s := range x.sent {
		if s.placed && other(s.at) {
			n++
		}
	}
	for _, r := range x.remarks {
		if r.placed && other(r.at) {
			n++
		}
	}
	for _, u := range x.loose {
		if at, _ := x.c.anchorOf(u); other(at) {
			n++
		}
	}
	return n
}

func (m *Model) rebuild() {
	if m.screen() == screenPlan {
		m.buildPlan()
	} else {
		m.buildCode()
	}
}

func (m *Model) fold() {
	r := &m.review
	if !r.folds() {
		return
	}
	at := m.place()
	r.full = !r.full
	m.rebuild()
	r.of = ""
	if r.index(at.Page) >= 0 {
		r.at = -1
		r.restore(at)
	} else {
		r.at = -1
		r.open(0)
	}
}

func (m *Model) seek(id string, ref any) bool {
	r := &m.review
	found, aimed := r.seek(id, ref)
	if !aimed && !r.full && r.folds() {
		r.full = true
		m.rebuild()
		found, _ = r.seek(id, ref)
	}
	return found
}

func (m *Model) foldHint() []hint {
	r := &m.review
	switch {
	case !r.folds():
		return nil
	case r.full:
		return []hint{{"f", "only changes"}}
	}
	return []hint{{"f", "show all"}}
}

func (m *Model) tagChanged(pages []page) {
	r := &m.review
	width := newFrame(m.w, planColumn).left
	for i := range pages {
		was, changed := r.partial(pages[i])
		if !changed {
			continue
		}
		for j := range pages[i].left {
			x := &pages[i].left[j]
			now, known := pages[i].parts[x.id]
			old, had := was.Parts[x.id]
			if !known || now == old || len(x.rows) == 0 {
				continue
			}
			tag := "changed"
			if !had {
				tag = "new"
			}
			x.rows = append(slices.Clone(x.rows), strip{line: line{{text: tag + " since you saw it", fg: m.p.peach}}.cut(width)})
		}
		gone := 0
		for id := range was.Parts {
			if _, kept := pages[i].parts[id]; !kept {
				gone++
			}
		}
		if gone > 0 {
			text := plural(gone, "point") + " removed since you saw it"
			pages[i].left = append(pages[i].left, part{gap: 1, rows: strips(wrap(line{{text: text, fg: m.p.peach}}, width, 0))})
		}
	}
}
