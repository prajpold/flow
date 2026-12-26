package repos

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/state"
)

const (
	indexFile      = "repos.json"
	catalogVersion = 2
	refreshAfter   = 10 * time.Minute
)

type Access string

const (
	Local      Access = "local"
	GitHubOnly Access = "GitHub only"
	NoAccess   Access = "no access"
)

type GitHub interface {
	Repositories(ctx context.Context) ([]github.Repository, error)
	Repository(ctx context.Context, fullName string) (github.Repository, error)
}

type Catalog struct {
	Store  state.Store
	GitHub GitHub
	Helper string
	Now    func() time.Time
}

type Clone struct {
	ID         string            `json:"repo_id"`
	Repository github.Repository `json:"repository"`
	AddedAt    time.Time         `json:"added_at"`
}

type Known struct {
	Clones    []Clone             `json:"clones"`
	GitHub    []github.Repository `json:"github"`
	FetchedAt time.Time           `json:"fetched_at,omitzero"`
}

type catalogFile struct {
	SchemaVersion int `json:"schema_version"`
	Known
}

type Entry struct {
	ID         string            `json:"repo_id"`
	Repository github.Repository `json:"repository"`
	Label      string            `json:"label"`
	Access     Access            `json:"access"`
	Refusal    string            `json:"refusal,omitempty"`
}

type AmbiguousError struct {
	Name    string
	Matches []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("several repositories are called %s, choose one: %s", e.Name, strings.Join(e.Matches, ", "))
}

var ErrUnknown = errors.New("no such repository among the local ones or on your GitHub account")

func repoID(r github.Repository) string { return state.RepoID(r.Name, strconv.FormatInt(r.ID, 10)) }

func (c Catalog) Load() (Known, error) {
	path := filepath.Join(c.Store.Root, indexFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Known{}, nil
	}
	if err != nil {
		return Known{}, err
	}
	var f catalogFile
	if err := json.Unmarshal(data, &f); err != nil {
		return Known{}, fmt.Errorf("corrupted file %s: %w", path, err)
	}
	if f.SchemaVersion != catalogVersion {
		return Known{}, fmt.Errorf("file %s has version %d, but this flow supports %d", path, f.SchemaVersion, catalogVersion)
	}
	for _, r := range f.Clones {
		if r.ID == "" || r.ID != filepath.Base(r.ID) || strings.HasPrefix(r.ID, ".") || r.Repository.ID <= 0 {
			return Known{}, fmt.Errorf("corrupted file %s: bad entry %q", path, r.ID)
		}
	}
	return f.Known, nil
}

func (c Catalog) update(ctx context.Context, change func(*Known)) (Known, error) {
	lock, err := state.WaitLock(ctx, filepath.Join(c.Store.Root, "locks", "repos.lock"))
	if err != nil {
		return Known{}, err
	}
	defer lock.Release()
	k, err := c.Load()
	if err != nil {
		return Known{}, err
	}
	change(&k)
	data, err := json.MarshalIndent(catalogFile{SchemaVersion: catalogVersion, Known: k}, "", "  ")
	if err != nil {
		return Known{}, err
	}
	return k, state.Task{Dir: c.Store.Root}.Write(indexFile, append(data, '\n'))
}

func (c Catalog) Refresh(ctx context.Context) (Known, error) {
	started := c.Now()
	list, err := c.GitHub.Repositories(ctx)
	if err != nil {
		return Known{}, err
	}
	return c.update(ctx, func(k *Known) {
		if k.FetchedAt.After(started) && !k.FetchedAt.After(c.Now()) {
			return
		}
		k.GitHub, k.FetchedAt = list, started
		for i := range k.Clones {
			if r, ok := k.onGitHub(k.Clones[i].Repository.ID); ok {
				k.Clones[i].Repository = r
			}
		}
	})
}

func (k Known) Stale(now time.Time) bool {
	return k.FetchedAt.IsZero() || k.FetchedAt.After(now) || now.Sub(k.FetchedAt) >= refreshAfter
}

func (k Known) onGitHub(id int64) (github.Repository, bool) {
	i := slices.IndexFunc(k.GitHub, func(r github.Repository) bool { return r.ID == id })
	if i < 0 {
		return github.Repository{}, false
	}
	return k.GitHub[i], true
}

func (k Known) clone(id int64) (Clone, bool) {
	i := slices.IndexFunc(k.Clones, func(c Clone) bool { return c.Repository.ID == id })
	if i < 0 {
		return Clone{}, false
	}
	return k.Clones[i], true
}

func (k Known) Entries() []Entry {
	list := []Entry{}
	for _, c := range k.Clones {
		e := entry(c.ID, c.Repository, Local)
		if _, ok := k.onGitHub(c.Repository.ID); !ok && k.FetchedAt.After(c.AddedAt) {
			e.Access, e.Refusal = NoAccess, "your GitHub account does not see this repository"
		}
		list = append(list, e)
	}
	for _, r := range k.GitHub {
		if _, ok := k.clone(r.ID); !ok {
			list = append(list, entry(repoID(r), r, GitHubOnly))
		}
	}
	slices.SortStableFunc(list, func(a, b Entry) int {
		return cmp.Or(
			cmp.Compare(group(a), group(b)),
			cmp.Compare(strings.ToLower(a.Repository.Name), strings.ToLower(b.Repository.Name)),
			cmp.Compare(strings.ToLower(a.Repository.Owner), strings.ToLower(b.Repository.Owner)),
		)
	})
	names := map[string]int{}
	for _, e := range list {
		names[strings.ToLower(e.Repository.Name)]++
	}
	for i := range list {
		if names[strings.ToLower(list[i].Repository.Name)] > 1 {
			list[i].Label = list[i].Repository.FullName()
		}
	}
	return list
}

func group(e Entry) int {
	if e.Access == GitHubOnly {
		return 1
	}
	return 0
}

func entry(id string, r github.Repository, access Access) Entry {
	e := Entry{ID: id, Repository: r, Label: r.Name, Access: access}
	switch {
	case r.Archived:
		e.Refusal = "the repository is archived"
	case !r.CanPush:
		e.Refusal = "your GitHub account cannot push to this repository"
	}
	return e
}

func (c Catalog) Find(ctx context.Context, name string) (Entry, error) {
	k, err := c.Load()
	if err != nil {
		return Entry{}, err
	}
	var found []Entry
	for _, e := range k.Entries() {
		if strings.EqualFold(e.Repository.FullName(), name) || strings.EqualFold(e.Repository.Name, name) {
			found = append(found, e)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		err := &AmbiguousError{Name: name}
		for _, e := range found {
			err.Matches = append(err.Matches, e.Repository.FullName())
		}
		return Entry{}, err
	case !strings.Contains(name, "/"):
		return Entry{}, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	r, err := c.GitHub.Repository(ctx, name)
	if errors.Is(err, github.ErrNotFound) {
		return Entry{}, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	if err != nil {
		return Entry{}, err
	}
	if old, ok := k.clone(r.ID); ok {
		return entry(old.ID, r, Local), nil
	}
	return entry(repoID(r), r, GitHubOnly), nil
}

func (c Catalog) Git(e Entry) gitx.Repo {
	return gitx.Bare(c.Store.RepoGit(e.ID), gitx.Remote{URL: e.Repository.CloneURL, Helper: c.Helper})
}

func (c Catalog) Ensure(ctx context.Context, e Entry) (git gitx.Repo, defaultBranch string, err error) {
	if e.Refusal != "" {
		return gitx.Repo{}, "", fmt.Errorf("%s: %s", e.Repository.FullName(), e.Refusal)
	}
	lock, err := c.Store.LockRepo(ctx, e.ID)
	if err != nil {
		return gitx.Repo{}, "", err
	}
	defer lock.Release()
	git = c.Git(e)
	if _, statErr := os.Stat(git.Dir); errors.Is(statErr, fs.ErrNotExist) {
		defaultBranch, err = c.clone(ctx, e, git)
	} else if err = statErr; err == nil {
		defaultBranch, err = git.Fetch(ctx)
	}
	if err != nil {
		return gitx.Repo{}, "", fmt.Errorf("%s: %w", e.Repository.FullName(), err)
	}
	_, err = c.update(ctx, func(k *Known) {
		if _, ok := k.clone(e.Repository.ID); !ok {
			k.Clones = append(k.Clones, Clone{ID: e.ID, Repository: e.Repository, AddedAt: c.Now()})
		}
	})
	return git, defaultBranch, err
}

func (c Catalog) clone(ctx context.Context, e Entry, git gitx.Repo) (defaultBranch string, err error) {
	parent := filepath.Dir(c.Store.RepoDir(e.ID))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	tmp := filepath.Join(parent, ".clone-"+e.ID)
	if err := os.RemoveAll(tmp); err != nil {
		return "", err
	}
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if _, defaultBranch, err = gitx.Clone(ctx, filepath.Join(tmp, filepath.Base(git.Dir)), git.Remote); err != nil {
		return "", err
	}
	return defaultBranch, os.Rename(tmp, c.Store.RepoDir(e.ID))
}

func (c Catalog) Remove(ctx context.Context, e Entry) error {
	lock, err := c.Store.LockRepo(ctx, e.ID)
	if err != nil {
		return err
	}
	defer lock.Release()
	trash := filepath.Join(filepath.Dir(c.Store.RepoDir(e.ID)), ".removed-"+e.ID)
	if err := os.RemoveAll(trash); err != nil {
		return err
	}
	defer os.RemoveAll(trash)
	if err := os.Rename(c.Store.RepoDir(e.ID), trash); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, err = c.update(ctx, func(k *Known) {
		k.Clones = slices.DeleteFunc(k.Clones, func(old Clone) bool { return old.ID == e.ID })
	})
	return err
}
