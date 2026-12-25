package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/state"
)

const (
	indexFile     = "repos.json"
	schemaVersion = 1
)

type Index struct{ Root string }

type Repo struct {
	ID   string `json:"repo_id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

type file struct {
	SchemaVersion int    `json:"schema_version"`
	Repos         []Repo `json:"repos"`
}

func Of(r gitx.Repo) Repo {
	path := r.Common
	if filepath.Base(path) == ".git" {
		path = filepath.Dir(path)
	}
	return Repo{ID: r.ID(), Name: strings.TrimSuffix(filepath.Base(path), ".git"), Path: path}
}

func (x Index) Load() ([]Repo, error) {
	path := filepath.Join(x.Root, indexFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("corrupted file %s: %w", path, err)
	}
	if f.SchemaVersion != schemaVersion {
		return nil, fmt.Errorf("file %s has version %d, but this flow supports %d", path, f.SchemaVersion, schemaVersion)
	}
	for _, r := range f.Repos {
		if r.ID == "" || r.ID != filepath.Base(r.ID) || strings.HasPrefix(r.ID, ".") || !filepath.IsAbs(r.Path) {
			return nil, fmt.Errorf("corrupted file %s: bad entry %q", path, r.ID)
		}
	}
	return f.Repos, nil
}

func (x Index) Add(ctx context.Context, r Repo) error {
	lock, err := state.WaitLock(ctx, filepath.Join(x.Root, indexFile+".lock"))
	if err != nil {
		return err
	}
	defer lock.Release()
	list, err := x.Load()
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(list, func(old Repo) bool { return old.ID == r.ID }); i < 0 {
		list = append(list, r)
	} else if list[i] == r {
		return nil
	} else {
		list[i] = r
	}
	data, err := json.MarshalIndent(file{SchemaVersion: schemaVersion, Repos: list}, "", "  ")
	if err != nil {
		return err
	}
	return state.Task{Dir: x.Root}.Write(indexFile, append(data, '\n'))
}

type Overview struct {
	LimitUntil time.Time `json:"usage_limit_until,omitzero"`
	Repos      []Status  `json:"repos"`
	Errors     []string  `json:"errors"`
}

type Status struct {
	Repo
	Label     string `json:"label"`
	Available bool   `json:"available"`
	Tasks     []Task `json:"tasks"`
}

type Task struct {
	State            state.State    `json:"state"`
	Running          bool           `json:"running"`
	WorkspaceMissing bool           `json:"workspace_missing"`
	Allowed          []state.Action `json:"allowed"`
}

func (x Index) Collect(now time.Time) (Overview, error) {
	list, err := x.Load()
	if err != nil {
		return Overview{}, err
	}
	all := Overview{Repos: make([]Status, 0, len(list)), Errors: []string{}}
	store := state.Store{Root: x.Root}
	slugs, err := store.Slugs()
	if err != nil {
		return Overview{}, err
	}
	tasks := map[string][]Task{}
	for _, slug := range slugs {
		t, err := load(store, slug)
		if err != nil {
			all.Errors = append(all.Errors, err.Error())
			continue
		}
		st := t.State
		if st.Phase == state.Idle {
			continue
		}
		if b := st.Blocked; b != nil && b.Reason == state.UsageLimit && b.RetryAfter.After(now) && b.RetryAfter.After(all.LimitUntil) {
			all.LimitUntil = b.RetryAfter
		}
		main := Of(gitx.Repo{Common: st.Main().CommonDir})
		if len(tasks[main.ID]) == 0 && !slices.ContainsFunc(list, func(r Repo) bool { return r.ID == main.ID }) {
			list = append(list, main)
		}
		tasks[main.ID] = append(tasks[main.ID], t)
	}
	labels := labels(list)
	for i, r := range list {
		s := Status{Repo: r, Label: labels[i], Available: available(r.Path), Tasks: append([]Task{}, tasks[r.ID]...)}
		slices.SortStableFunc(s.Tasks, func(a, b Task) int { return b.State.UpdatedAt.Compare(a.State.UpdatedAt) })
		all.Repos = append(all.Repos, s)
	}
	return all, nil
}

func load(store state.Store, slug string) (Task, error) {
	st, err := store.Task(slug).Load()
	if err != nil {
		return Task{}, err
	}
	t := Task{State: st, Allowed: []state.Action{}}
	t.WorkspaceMissing = slices.ContainsFunc(st.Repos, func(r state.Repo) bool { return !isDir(r.Worktree) })
	if _, t.Running, err = store.LockOwner(slug); err != nil {
		return Task{}, err
	}
	if !t.Running {
		t.Allowed = append(t.Allowed, st.Allowed()...)
	}
	return t, nil
}

func available(path string) bool {
	if !isDir(path) {
		return false
	}
	for _, name := range []string{".git", "HEAD"} {
		if _, err := os.Stat(filepath.Join(path, name)); err == nil {
			return true
		}
	}
	return false
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func labels(list []Repo) []string {
	out := make([]string, len(list))
	for i, r := range list {
		out[i] = r.Name
	}
	for depth := 1; ; depth++ {
		count := map[string]int{}
		for _, l := range out {
			count[l]++
		}
		changed := false
		for i, r := range list {
			if count[out[i]] < 2 {
				continue
			}
			parts := strings.Split(strings.Trim(filepath.Dir(r.Path), "/"), "/")
			longer := r.Name
			if from := max(0, len(parts)-depth); parts[from] != "" {
				longer = strings.Join(parts[from:], "/") + "/" + r.Name
			}
			changed = changed || longer != out[i]
			out[i] = longer
		}
		if !changed {
			return out
		}
	}
}
