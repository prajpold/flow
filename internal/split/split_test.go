package split

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func step(n int, repo, track, files string, needs ...int) Step {
	s := Step{ID: fmt.Sprintf("step-%d", n), Repo: repo, Track: track, Files: strings.Fields(files)}
	for _, one := range needs {
		s.Needs = append(s.Needs, fmt.Sprintf("step-%d", one))
	}
	return s
}

func need(name string, n int) Requirement {
	return Requirement{Repo: "api", Capability: "login", Name: name, Step: fmt.Sprintf("step-%d", n)}
}

func show(s Split) string {
	var out []string
	for _, t := range s.Tracks {
		one := t.Name + "@" + strings.Join(t.Repos, "+") + ":" + strings.ReplaceAll(strings.Join(t.Steps, ","), "step-", "")
		if len(t.Waits) > 0 {
			one += "<" + strings.Join(t.Waits, ",")
		}
		out = append(out, one)
	}
	return strings.Join(append(out, s.Single), " ")
}

func joins(s Split) string {
	var out []string
	for _, j := range s.Joined {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s+%s %s %s", j.Into, j.From, j.Reason, strings.Join(j.Shared, ","))))
	}
	return strings.Join(out, "; ")
}

func parts(s Split) string {
	var out []string
	for _, p := range s.Parts {
		out = append(out, strings.ReplaceAll(strings.Join(p, ","), "step-", ""))
	}
	return strings.Join(out, " | ")
}

func example() ([]Step, []Requirement) {
	return []Step{
		step(1, "api", "contract", "openapi.yaml"),
		step(2, "api", "contract", "db/lockout.sql", 1),
		step(3, "api", "lockout", "src/login.ts", 2),
		step(4, "api", "admin-unlock", "src/admin/routes.ts src/admin/unlock.ts", 2),
		step(5, "api", "audit", "src/admin/routes.ts", 1),
		step(6, "web", "login-message", "src/pages/Login.tsx", 1),
		step(7, "web", "login-message", "src/components/Countdown.tsx", 6),
	}, []Requirement{need("Account lockout", 3), need("Admin unlock", 4)}
}

func TestExample(t *testing.T) {
	steps, reqs := example()
	byFile := "admin-unlock+audit file src/admin/routes.ts"
	for _, one := range []struct {
		limit        int
		want, joined string
	}{
		{8, "contract@api:1,2 lockout@api:3<contract admin-unlock@api:4,5<contract login-message@web:6,7<contract ", byFile},
		{4, "contract@api:1,2 lockout@api:3<contract admin-unlock@api:4,5<contract login-message@web:6,7<contract ", byFile},
		{3, "contract@api:1,2 lockout@api:3,4,5<contract login-message@web:6,7<contract ", byFile + "; lockout+admin-unlock limit"},
		{2, "all@api+web:1,2,3,4,5,6,7 " + NotParallel, byFile + "; lockout+admin-unlock limit; contract+lockout limit"},
		{1, "all@api+web:1,2,3,4,5,6,7 " + LimitOne, ""},
	} {
		got := Of(steps, reqs, one.limit)
		if show(got) != one.want || joins(got) != one.joined || parts(got) != "1,2,3,4,5,6,7" || got.Limit != one.limit {
			t.Errorf("limit %d: %s\n%s\n%s", one.limit, show(got), joins(got), parts(got))
		}
	}
}

func TestRules(t *testing.T) {
	apart := []Step{step(1, "api", "a", "1"), step(2, "api", "b", "2"), step(3, "api", "c", "3"), step(4, "api", "d", "4"), step(5, "api", "e", "5")}
	with := func(changes ...Step) []Step {
		out := slices.Clone(apart)
		for _, s := range changes {
			i := slices.IndexFunc(out, func(x Step) bool { return x.ID == s.ID })
			out[i] = s
		}
		return out
	}
	for _, one := range []struct {
		name                string
		steps               []Step
		reqs                []Requirement
		limit               int
		want, joined, parts string
	}{
		{"nothing in common", apart, nil, 5, "a@api:1 b@api:2 c@api:3 d@api:4 e@api:5 ", "", "1 | 2 | 3 | 4 | 5"},
		{"1 the same track", with(step(3, "api", "a", "3")), nil, 5, "a@api:1,3 b@api:2 d@api:4 e@api:5 ", "", "1,3 | 2 | 4 | 5"},
		{"1 the same track in two repositories", with(step(3, "Web App", "a", "1")), nil, 5, "a@api:1 b@api:2 a-web-app@Web App:3 d@api:4 e@api:5 ", "", "1 | 2 | 3 | 4 | 5"},
		{"1 a name that is taken", with(step(3, "web", "a", "3"), step(4, "api", "a-web", "4")), nil, 5, "a@api:1 b@api:2 a-web-2@web:3 a-web@api:4 e@api:5 ", "", "1 | 2 | 3 | 4 | 5"},
		{"2 one requirement", apart, []Requirement{need("Lock", 2), need("Lock", 4), need("Other", 5), need("Lock", 9)}, 5, "a@api:1 b@api:2,4 c@api:3 e@api:5 ", "b+d requirement Lock", "1 | 2,4 | 3 | 5"},
		{"3 two tracks need each other", with(step(1, "api", "a", "1", 2), step(2, "api", "b", "2", 1)), nil, 5, "a@api:1,2 c@api:3 d@api:4 e@api:5 ", "a+b cycle", "1,2 | 3 | 4 | 5"},
		{"3 a longer cycle", with(step(1, "api", "a", "1", 2), step(2, "api", "b", "2", 3), step(3, "api", "c", "3", 1)), nil, 5, "a@api:1,2,3 d@api:4 e@api:5 ", "a+b cycle; a+c cycle", "1,2,3 | 4 | 5"},
		{"4 one file", with(step(4, "api", "d", "4 2 1")), nil, 5, "a@api:1,2,4 c@api:3 e@api:5 ", "a+d file 1; a+b file 2", "1,2,4 | 3 | 5"},
		{"4 one file in tracks that wait", with(step(4, "api", "d", "2", 3), step(3, "api", "c", "3", 2)), nil, 5, "a@api:1 b@api:2 c@api:3<b d@api:4<c e@api:5 ", "", "1 | 2,3,4 | 5"},
		{"4 the same name in two repositories", with(step(4, "web", "d", "2")), nil, 5, "a@api:1 b@api:2 c@api:3 d@web:4 e@api:5 ", "", "1 | 2 | 3 | 4 | 5"},
		{"5 the smallest pair first", with(step(2, "api", "a", "2")), nil, 3, "a@api:1,2 c@api:3,4 e@api:5 ", "c+d limit", "1,2 | 3,4 | 5"},
		{"5 a pair nobody waits for", with(step(4, "api", "d", "4", 1), step(5, "api", "e", "5", 1)), nil, 4, "a@api:1 b@api:2,3 d@api:4<a e@api:5<a ", "b+c limit", "1,4,5 | 2,3"},
		{"5 back to the other rules", []Step{step(1, "api", "a", ""), step(2, "api", "b", "", 3), step(3, "api", "c", "", 1), step(4, "api", "c", ""), step(5, "api", "c", ""), step(6, "web", "d", "")}, nil, 3, "a@api:1,2,3,4,5 d@web:6 ", "a+b limit; a+c cycle", "1,2,3,4,5 | 6"},
		{"6 the order of needs", with(step(1, "api", "a", "1", 5), step(5, "api", "e", "5", 3)), nil, 5, "b@api:2 c@api:3 d@api:4 e@api:5<c a@api:1<e ", "", "1,3,5 | 2 | 4"},
		{"no tracks", with(step(2, "api", "", "2")), nil, 5, "all@api:1,2,3,4,5 " + NoTracks, "", ""},
		{"small", apart[:4], nil, 5, "all@api:1,2,3,4 " + Small, "", "1 | 2 | 3 | 4"},
		{"limit of one", with(step(4, "api", "d", "4", 1), step(5, "api", "e", "2")), []Requirement{need("Lock", 2), need("Lock", 3)}, 1, "all@api:1,2,3,4,5 " + LimitOne, "", "1,4 | 2,3,5"},
		{"more repositories than the limit", with(step(1, "web", "a", "1"), step(2, "lib", "b", "2")), nil, 2, "all@web+lib+api:1,2,3,4,5 " + ManyRepos, "", "1 | 2 | 3 | 4 | 5"},
		{"repositories need each other", with(step(1, "web", "a", "1", 2), step(2, "api", "b", "2", 1)), nil, 5, "all@web+api:1,2,3,4,5 " + RepoCycle, "", "1,2 | 3 | 4 | 5"},
		{"one track", with(step(1, "api", "a", ""), step(2, "api", "a", ""), step(3, "api", "a", ""), step(4, "api", "a", ""), step(5, "api", "a", "")), nil, 5, "all@api:1,2,3,4,5 " + OneGroup, "", "1,2,3,4,5"},
		{"one after another", with(step(2, "api", "b", "", 1), step(3, "api", "c", "", 2), step(4, "api", "d", "", 3), step(5, "api", "e", "", 4)), nil, 5, "all@api:1,2,3,4,5 " + NotParallel, "", "1,2,3,4,5"},
		{"the limit cannot be met", []Step{step(1, "api", "a", ""), step(2, "web", "b", "", 1), step(3, "api", "c", "", 2), step(4, "web", "d", "", 3), step(5, "web", "d", "")}, nil, 2, "all@api+web:1,2,3,4,5 " + OverLimit, "", "1,2,3,4,5"},
	} {
		got := Of(one.steps, one.reqs, one.limit)
		if one.want != "" && show(got) != one.want || one.joined != "" && joins(got) != one.joined || one.parts != "" && parts(got) != one.parts {
			t.Errorf("%s: %s\n%s\n%s", one.name, show(got), joins(got), parts(got))
		}
	}
}

func TestLongNames(t *testing.T) {
	long := strings.Repeat("a", 40)
	repos := []string{"api", "a very long name of a repository", "a very long name of a repo", "web"}
	var steps []Step
	for i, repo := range repos {
		steps = append(steps, step(2*i+1, repo, long, ""), step(2*i+2, repo, long, ""))
	}
	got := Of(steps, nil, 4)
	names := map[string]bool{}
	for _, one := range got.Tracks {
		if names[one.Name] = true; len(one.Name) > 40 || strings.HasSuffix(one.Name, "-") {
			t.Error(one.Name)
		}
	}
	if len(names) != 4 || got.Tracks[0].Name != long {
		t.Fatalf("%+v", got.Tracks)
	}
}

func random(r *rand.Rand) ([]Step, []Requirement, int) {
	repos := []string{"api", "web", "lib"}[:1+r.IntN(3)]
	n := 1 + r.IntN(30)
	var steps []Step
	var reqs []Requirement
	for i := range n {
		s := step(i+1, repos[r.IntN(len(repos))], string(rune('a'+r.IntN(6))), "")
		for range r.IntN(3) {
			s.Files = append(s.Files, fmt.Sprint(r.IntN(60)))
		}
		for range max(0, r.IntN(5)-2) {
			to := r.IntN(n)
			if r.IntN(8) > 0 {
				to = r.IntN(i + 1)
			}
			if to != i {
				s.Needs = append(s.Needs, fmt.Sprintf("step-%d", to+1))
			}
		}
		steps = append(steps, s)
		if r.IntN(3) == 0 {
			reqs = append(reqs, Requirement{Repo: s.Repo, Capability: "c", Name: fmt.Sprint(r.IntN(40)), Step: s.ID})
		}
	}
	return steps, reqs, 1 + r.IntN(8)
}

func TestRandomPlans(t *testing.T) {
	r := rand.New(rand.NewPCG(8, 8))
	kinds := map[string]int{}
	for range 4000 {
		steps, reqs, limit := random(r)
		got := Of(steps, reqs, limit)
		kinds[got.Single]++
		if problem := wrong(steps, reqs, limit, got); problem != "" {
			t.Fatalf("%s\nlimit %d\n%+v\n%+v\n%+v", problem, limit, steps, reqs, got)
		}
	}
	for _, kind := range []string{"", Small, LimitOne, ManyRepos, RepoCycle, OverLimit, OneGroup, NotParallel} {
		if kinds[kind] < 3 {
			t.Errorf("only %d plans with %q: %v", kinds[kind], kind, kinds)
		}
	}
}

func wrong(steps []Step, reqs []Requirement, limit int, got Split) string {
	if !reflect.DeepEqual(got, Of(steps, reqs, limit)) {
		return "the second split is different"
	}
	track, names := map[string]int{}, map[string]int{}
	for i, one := range got.Tracks {
		if _, twice := names[one.Name]; twice {
			return "two tracks have one name"
		}
		names[one.Name] = i
		for _, id := range one.Steps {
			if _, twice := track[id]; twice {
				return id + " is in two tracks"
			}
			track[id] = i
		}
	}
	if len(track) != len(steps) || len(got.Tracks) > limit {
		return "steps are missing or there are too many tracks"
	}
	if got.Single != "" && len(got.Tracks) != 1 || got.Single == "" && len(got.Tracks) < 2 {
		return "the number of tracks and the reason do not match"
	}
	before := make([]map[int]bool, len(got.Tracks))
	for i, one := range got.Tracks {
		before[i] = map[int]bool{}
		for _, name := range one.Waits {
			at, known := names[name]
			if !known || at >= i {
				return "a track waits for a later one"
			}
			before[i][at] = true
			for b := range before[at] {
				before[i][b] = true
			}
		}
	}
	part := map[string]int{}
	for i, list := range got.Parts {
		for _, id := range list {
			part[id] = i
		}
	}
	files, wanted := map[string][]int{}, map[string]int{}
	for _, s := range steps {
		i := track[s.ID]
		if got.Single == "" && !slices.Equal(got.Tracks[i].Repos, []string{s.Repo}) {
			return "a track has two repositories"
		}
		for _, id := range s.Needs {
			if track[id] != i && !slices.Contains(got.Tracks[i].Waits, got.Tracks[track[id]].Name) {
				return "a track does not wait for what it needs"
			}
			if part[id] != part[s.ID] {
				return "a part needs another one"
			}
		}
		for _, f := range s.Files {
			files[s.Repo+"/"+f] = append(files[s.Repo+"/"+f], i)
		}
	}
	for _, list := range files {
		for _, a := range list {
			for _, b := range list {
				if a != b && !before[a][b] && !before[b][a] {
					return "tracks that can work at the same time share a file"
				}
			}
		}
	}
	for _, q := range reqs {
		k := q.Repo + "/" + q.Name
		if at, known := wanted[k]; known && at != track[q.Step] {
			return "two tracks share a requirement"
		}
		wanted[k] = track[q.Step]
	}
	if got.Single != "" {
		return ""
	}
	for a := range got.Tracks {
		for b := range a {
			if !before[a][b] {
				return ""
			}
		}
	}
	return "no two tracks can work at the same time"
}
