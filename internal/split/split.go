package split

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	MinSteps = 5
	maxName  = 40
	All      = "all"

	ByRequirement = "requirement"
	ByCycle       = "cycle"
	ByFile        = "file"
	ByLimit       = "limit"

	Older       = "older"
	NoTracks    = "no_tracks"
	Small       = "small"
	LimitOne    = "limit_one"
	ManyRepos   = "many_repos"
	RepoCycle   = "repo_cycle"
	OverLimit   = "over_limit"
	OneGroup    = "one_group"
	NotParallel = "not_parallel"
)

type Step struct {
	ID    string
	Repo  string
	Track string
	Files []string
	Needs []string
}

type Requirement struct {
	Repo       string
	Capability string
	Name       string
	Step       string
}

type Split struct {
	Limit  int        `json:"limit"`
	Tracks []Track    `json:"tracks"`
	Single string     `json:"single"`
	Joined []Join     `json:"joined"`
	Parts  [][]string `json:"parts"`
}

type Track struct {
	Name  string   `json:"name"`
	Repos []string `json:"repos"`
	Steps []string `json:"steps"`
	Waits []string `json:"waits"`
}

type Join struct {
	Into   string   `json:"into"`
	From   string   `json:"from"`
	Reason string   `json:"reason"`
	Shared []string `json:"shared"`
}

type work struct {
	steps  []Step
	reqs   []Requirement
	at     map[string]int
	names  []string
	group  []int
	joined []Join
}

func Of(steps []Step, reqs []Requirement, limit int) Split {
	w := &work{steps: steps, reqs: reqs, at: map[string]int{}}
	for i, s := range steps {
		w.at[s.ID] = i
	}
	w.start()
	out := Split{Limit: limit}
	out.Single = w.divide(limit)
	out.Joined = append([]Join{}, w.joined...)
	if out.Single != "" {
		one := Track{Name: All, Repos: w.repos(), Steps: []string{}, Waits: []string{}}
		for _, s := range steps {
			one.Steps = append(one.Steps, s.ID)
		}
		out.Tracks = []Track{one}
		w.start()
		out.Parts = w.parts(true)
		return out
	}
	needs, _ := w.reach()
	for _, g := range w.order(needs) {
		one := Track{Name: w.names[g], Repos: []string{w.repo(g)}, Steps: w.members(g), Waits: []string{}}
		for _, before := range out.Tracks {
			if needs[g][slices.Index(w.names, before.Name)] {
				one.Waits = append(one.Waits, before.Name)
			}
		}
		out.Tracks = append(out.Tracks, one)
	}
	out.Parts = w.parts(false)
	return out
}

func (w *work) divide(limit int) string {
	switch {
	case slices.ContainsFunc(w.steps, func(s Step) bool { return s.Track == "" }):
		return NoTracks
	case len(w.steps) < MinSteps:
		return Small
	case limit <= 1:
		return LimitOne
	case len(w.repos()) > limit:
		return ManyRepos
	case !w.settle():
		return RepoCycle
	}
	for len(w.groups()) > limit {
		if !w.shrink() {
			return OverLimit
		}
	}
	list := w.groups()
	if len(list) == 1 {
		return OneGroup
	}
	_, reach := w.reach()
	for i, a := range list {
		for _, b := range list[i+1:] {
			if !reach[a][b] && !reach[b][a] {
				return ""
			}
		}
	}
	return NotParallel
}

func (w *work) start() {
	type key struct{ repo, track string }
	known, taken := map[key]int{}, map[string]bool{}
	w.group, w.names, w.joined = nil, nil, nil
	var keys []key
	for _, s := range w.steps {
		k := key{s.Repo, s.Track}
		if _, ok := known[k]; !ok {
			known[k] = len(keys)
			keys = append(keys, k)
			taken[k.track] = true
		}
		w.group = append(w.group, known[k])
	}
	for _, k := range keys {
		name := k.track
		if slices.Contains(w.names, name) {
			end := "-" + cut(slug(k.repo), maxName/2-1)
			name = cut(k.track, maxName-len(end)) + end
			for n := 2; taken[name]; n++ {
				more := end + "-" + strconv.Itoa(n)
				name = cut(k.track, maxName-len(more)) + more
			}
			taken[name] = true
		}
		w.names = append(w.names, name)
	}
}

func cut(s string, most int) string {
	if len(s) > most {
		s = s[:most]
	}
	return strings.TrimRight(s, "-")
}

var notInName = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return cmp.Or(strings.Trim(notInName.ReplaceAllString(strings.ToLower(s), "-"), "-"), "repo")
}

func (w *work) repos() []string {
	out := []string{}
	for _, s := range w.steps {
		if !slices.Contains(out, s.Repo) {
			out = append(out, s.Repo)
		}
	}
	return out
}

func (w *work) groups() []int { return slices.Compact(slices.Sorted(slices.Values(w.group))) }

func (w *work) repo(g int) string { return w.steps[slices.Index(w.group, g)].Repo }

func (w *work) members(g int) (out []string) {
	for i, s := range w.steps {
		if w.group[i] == g {
			out = append(out, s.ID)
		}
	}
	return out
}

func (w *work) join(a, b int, reason string, shared ...string) {
	a, b = min(a, b), max(a, b)
	for i := range w.group {
		if w.group[i] == b {
			w.group[i] = a
		}
	}
	w.joined = append(w.joined, Join{Into: w.names[a], From: w.names[b], Reason: reason, Shared: append([]string{}, shared...)})
}

func (w *work) reach() (needs, reach map[int]map[int]bool) {
	needs, reach = map[int]map[int]bool{}, map[int]map[int]bool{}
	for _, g := range w.groups() {
		needs[g], reach[g] = map[int]bool{}, map[int]bool{}
	}
	for i, s := range w.steps {
		for _, id := range s.Needs {
			if at, ok := w.at[id]; ok && w.group[at] != w.group[i] {
				needs[w.group[i]][w.group[at]] = true
			}
		}
	}
	for g := range needs {
		left := []int{g}
		for len(left) > 0 {
			next := left[len(left)-1]
			left = left[:len(left)-1]
			for to := range needs[next] {
				if !reach[g][to] {
					reach[g][to] = true
					left = append(left, to)
				}
			}
		}
	}
	return needs, reach
}

func (w *work) settle() bool {
	for {
		if w.joinRequirements() {
			continue
		}
		_, reach := w.reach()
		joined, ok := w.joinCycles(reach)
		if !ok {
			return false
		}
		if !joined && !w.joinFiles(reach) {
			return true
		}
	}
}

func (w *work) joinRequirements() bool {
	type key struct{ repo, capability, name string }
	seen := map[key]int{}
	for _, r := range w.reqs {
		at, ok := w.at[r.Step]
		if !ok {
			continue
		}
		k, g := key{r.Repo, r.Capability, r.Name}, w.group[at]
		if before, known := seen[k]; known && before != g {
			w.join(before, g, ByRequirement, r.Name)
			return true
		}
		seen[k] = g
	}
	return false
}

func (w *work) joinCycles(reach map[int]map[int]bool) (joined, ok bool) {
	var pairs [][2]int
	for a, b := range w.pairs() {
		if reach[a][b] && reach[b][a] {
			if w.repo(a) != w.repo(b) {
				return false, false
			}
			pairs = append(pairs, [2]int{a, b})
		}
	}
	if len(pairs) == 0 {
		return false, true
	}
	w.join(pairs[0][0], pairs[0][1], ByCycle)
	return true, true
}

func (w *work) joinFiles(reach map[int]map[int]bool) bool {
	files := map[int]map[string]bool{}
	for i, s := range w.steps {
		if files[w.group[i]] == nil {
			files[w.group[i]] = map[string]bool{}
		}
		for _, f := range s.Files {
			files[w.group[i]][f] = true
		}
	}
	for a, b := range w.pairs() {
		if w.repo(a) != w.repo(b) || reach[a][b] || reach[b][a] {
			continue
		}
		var shared []string
		for f := range files[a] {
			if files[b][f] {
				shared = append(shared, f)
			}
		}
		if len(shared) > 0 {
			slices.Sort(shared)
			w.join(a, b, ByFile, shared...)
			return true
		}
	}
	return false
}

func (w *work) pairs() func(yield func(a, b int) bool) {
	list := w.groups()
	return func(yield func(a, b int) bool) {
		for i, a := range list {
			for _, b := range list[i+1:] {
				if !yield(a, b) {
					return
				}
			}
		}
	}
}

func (w *work) shrink() bool {
	type pair struct{ a, b, steps, waiting int }
	needs, _ := w.reach()
	size := map[int]int{}
	for _, g := range w.group {
		size[g]++
	}
	var pairs []pair
	for a, b := range w.pairs() {
		if w.repo(a) != w.repo(b) {
			continue
		}
		one := pair{a: a, b: b, steps: size[a] + size[b]}
		for g, before := range needs {
			if g != a && g != b && (before[a] || before[b]) {
				one.waiting++
			}
		}
		pairs = append(pairs, one)
	}
	slices.SortFunc(pairs, func(x, y pair) int {
		return cmp.Or(x.steps-y.steps, x.waiting-y.waiting, x.a-y.a, x.b-y.b)
	})
	group, joined := slices.Clone(w.group), slices.Clone(w.joined)
	for _, p := range pairs {
		w.join(p.a, p.b, ByLimit)
		if w.settle() {
			return true
		}
		w.group, w.joined = slices.Clone(group), slices.Clone(joined)
	}
	return false
}

func (w *work) order(needs map[int]map[int]bool) (out []int) {
	left := w.groups()
	for len(left) > 0 {
		next := slices.IndexFunc(left, func(g int) bool {
			for before := range needs[g] {
				if !slices.Contains(out, before) {
					return false
				}
			}
			return true
		})
		out = append(out, left[next])
		left = slices.Delete(left, next, next+1)
	}
	return out
}

func (w *work) parts(related bool) [][]string {
	part := slices.Clone(w.group)
	tie := func(a, b int) {
		a, b = part[a], part[b]
		for i := range part {
			if part[i] == max(a, b) {
				part[i] = min(a, b)
			}
		}
	}
	for i, s := range w.steps {
		for _, id := range s.Needs {
			if at, ok := w.at[id]; ok {
				tie(i, at)
			}
		}
	}
	if related {
		first := map[[4]string]int{}
		same := func(i int, key [4]string) {
			if at, ok := first[key]; ok {
				tie(i, at)
			} else {
				first[key] = i
			}
		}
		for i, s := range w.steps {
			for _, f := range s.Files {
				same(i, [4]string{ByFile, s.Repo, f})
			}
		}
		for _, r := range w.reqs {
			if at, ok := w.at[r.Step]; ok {
				same(at, [4]string{ByRequirement, r.Repo, r.Capability, r.Name})
			}
		}
	}
	out := [][]string{}
	index := map[int]int{}
	for i, s := range w.steps {
		if _, ok := index[part[i]]; !ok {
			index[part[i]] = len(out)
			out = append(out, nil)
		}
		out[index[part[i]]] = append(out[index[part[i]]], s.ID)
	}
	return out
}
