package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
)

const (
	lowDisk = 10 << 30
	noDisk  = 3 << 30
)

type NewTask struct {
	Repos       []string
	Branch      string
	Description string
	MaxTracks   int
	Progress    func(text string)
}

type Created struct {
	*engine.Engine
	Warnings []string

	sources []source
	leave   func() error
}

type source struct {
	git   gitx.Repo
	state state.Repo
	cfg   config.Repo
	added bool
}

func (h Host) NewTask(ctx context.Context, n NewTask) (_ *Created, err error) {
	if strings.TrimSpace(n.Description) == "" {
		return nil, usage("give a task description: flow plan \"<description>\"")
	}
	if n.Progress == nil {
		n.Progress = func(string) {}
	}
	if _, _, err := gitx.Identity(ctx); err != nil {
		return nil, usage("%v", err)
	}
	if n.MaxTracks != 0 {
		if err := config.CheckTracks("--max-tracks", n.MaxTracks); err != nil {
			return nil, usage("%v", err)
		}
	}
	if n.Branch != "" {
		if err := validBranch(ctx, n.Branch); err != nil {
			return nil, err
		}
	}
	c := &Created{}
	defer func() {
		if err != nil {
			err = errors.Join(err, c.release())
		}
	}()
	free, err := h.free()
	if err != nil {
		return nil, err
	}
	if free < noDisk {
		return nil, fmt.Errorf("only %d GB of disk space is free, flow needs at least %d GB", free>>30, uint64(noDisk)>>30)
	}
	if free < lowDisk {
		c.Warnings = append(c.Warnings, fmt.Sprintf("only %d GB of disk space is free", free>>30))
	}
	entries, err := h.choose(ctx, n.Repos)
	if err != nil {
		return nil, err
	}
	n.Progress("Checking the isolation of the sandbox")
	if err := h.Sbx.Check(ctx); err != nil {
		return nil, fmt.Errorf("%w; for details run: flow doctor", err)
	}
	for i, e := range entries {
		if e.Access == repos.GitHubOnly {
			n.Progress("Cloning " + e.Repository.FullName())
		} else {
			n.Progress("Fetching " + e.Repository.FullName())
		}
		s, err := h.source(ctx, e)
		if err != nil {
			return nil, err
		}
		s.state.Main = i == 0
		c.sources = append(c.sources, s)
	}
	uniqueNames(c.sources)
	n.Progress("Choosing a title")
	name, err := c.name(ctx, h, n.Description)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		c.Warnings = append(c.Warnings, fmt.Sprintf("the title comes from the description, because Claude did not name the task: %v", err))
	}
	if n.Branch == "" {
		n.Branch = branchName(name.Branch, n.Description)
	}
	branch, err := h.pickBranch(ctx, c.sources, n.Branch)
	if err != nil {
		return nil, err
	}
	slug := state.Slug(c.sources[0].state.ID, branch)
	if c.Engine, err = h.Task(slug); err != nil {
		return nil, err
	}
	c.New = state.State{Branch: branch, Title: name.Title, MaxTracks: n.MaxTracks}
	for i := range c.sources {
		s := &c.sources[i]
		if err := h.locked(ctx, s.state.ID, func() error {
			return s.git.CreateBranch(ctx, branch, s.state.BaseCommit)
		}); err != nil {
			return nil, errors.Join(fmt.Errorf("%s: %w", s.state.Name, err), c.Discard(ctx))
		}
		s.added = true
		c.New.Repos, c.NewConfigs = append(c.New.Repos, s.state), append(c.NewConfigs, s.cfg)
	}
	return c, nil
}

func (h Host) locked(ctx context.Context, repoID string, fn func() error) error {
	lock, err := h.Store().LockRepo(ctx, repoID)
	if err != nil {
		return err
	}
	defer lock.Release()
	return fn()
}

func (h Host) choose(ctx context.Context, names []string) (out []repos.Entry, err error) {
	if len(names) == 0 {
		known, err := h.Catalog().Load()
		if err != nil {
			return nil, err
		}
		var labels []string
		for _, e := range known.Entries() {
			if e.Access != repos.GitHubOnly {
				out, labels = append(out, e), append(labels, "  "+e.Repository.FullName())
			}
		}
		switch len(out) {
		case 0:
			return nil, usage("choose a repository: flow plan \"<description>\" --repo <owner/name>, for a list run: flow repo list")
		case 1:
		default:
			return nil, usage("there are several repositories, choose with --repo:\n%s", strings.Join(labels, "\n"))
		}
	}
	for _, name := range names {
		e, err := h.Repo(ctx, name)
		if err != nil {
			return nil, err
		}
		for _, other := range out {
			if other.ID == e.ID {
				return nil, usage("repository %s is given twice", e.Repository.FullName())
			}
		}
		out = append(out, e)
	}
	for _, e := range out {
		if e.Refusal != "" {
			return nil, usage("%s: %s", e.Repository.FullName(), e.Refusal)
		}
	}
	return out, nil
}

func (h Host) Repo(ctx context.Context, name string) (repos.Entry, error) {
	c := h.Catalog()
	e, err := c.Find(ctx, name)
	if errors.Is(err, repos.ErrUnknown) && !strings.Contains(name, "/") {
		known, loadErr := c.Load()
		if loadErr != nil {
			return e, loadErr
		}
		if known.Stale(c.Now()) {
			if _, err := c.Refresh(ctx); err != nil {
				return e, err
			}
			e, err = c.Find(ctx, name)
		}
	}
	var several *repos.AmbiguousError
	if errors.Is(err, repos.ErrUnknown) || errors.As(err, &several) {
		return e, usage("%v", err)
	}
	return e, err
}

func (h Host) source(ctx context.Context, e repos.Entry) (s source, err error) {
	git, defaultBranch, err := h.Catalog().Ensure(ctx, e)
	if err != nil {
		return s, err
	}
	base, err := repos.ReadBase(ctx, git, defaultBranch)
	if err != nil {
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		return s, usage("%s: %v", e.Repository.FullName(), err)
	}
	s.git, s.cfg = git, base.Config
	s.cfg.BaseBranch = base.Branch
	s.state = state.Repo{
		ID: e.ID, Name: e.Repository.Name, URL: e.Repository.CloneURL,
		BaseBranch: base.Branch, BaseCommit: base.Commit, ImportedCommit: base.Commit,
	}
	return s, nil
}

func uniqueNames(list []source) {
	seen := map[string]bool{}
	for i := range list {
		r := &list[i].state
		if seen[strings.ToLower(r.Name)] {
			r.Name += "-" + r.ID[len(r.ID)-6:]
		}
		seen[strings.ToLower(r.Name)] = true
		r.Dir = r.Name
	}
}

const maxBranch = 40

var latin = strings.NewReplacer(
	"\u0105", "a", "\u0107", "c", "\u0119", "e", "\u0142", "l", "\u0144", "n",
	"\u00f3", "o", "\u015b", "s", "\u017a", "z", "\u017c", "z",
)

func branchName(texts ...string) string {
	for _, text := range texts {
		if name := branchWords(text); name != "" {
			return name
		}
	}
	return "task"
}

func branchWords(text string) string {
	text = latin.Replace(strings.ToLower(text))
	words := strings.FieldsFunc(text, func(r rune) bool {
		return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	name := ""
	for _, w := range words[:min(len(words), 5)] {
		if name != "" && len(name)+1+len(w) > maxBranch {
			break
		}
		name = strings.TrimPrefix(name+"-"+w, "-")
	}
	return name[:min(len(name), maxBranch)]
}

func validBranch(ctx context.Context, name string) error {
	ok, err := gitx.ValidBranch(ctx, name)
	if err == nil && !ok {
		err = usage("%q is not a valid branch name", name)
	}
	return err
}

func (h Host) pickBranch(ctx context.Context, list []source, name string) (string, error) {
	if err := validBranch(ctx, name); err != nil {
		return "", err
	}
	for i := 1; ; i++ {
		branch := name
		if i > 1 {
			branch = fmt.Sprintf("%s-%d", name, i)
		}
		taken, err := h.taken(ctx, list, branch)
		if err != nil {
			return "", err
		}
		if !taken {
			return branch, nil
		}
	}
}

func (h Host) taken(ctx context.Context, list []source, branch string) (bool, error) {
	for _, s := range list {
		if taken, err := s.git.BranchTaken(ctx, branch); err != nil || taken {
			return taken, err
		}
	}
	_, err := os.Lstat(h.Store().Task(state.Slug(list[0].state.ID, branch)).Dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (c *Created) release() error {
	leave := c.leave
	c.leave = nil
	if leave == nil {
		return nil
	}
	return leave()
}

func (c *Created) Discard(ctx context.Context) (err error) {
	defer func() { err = errors.Join(err, c.release()) }()
	ctx = context.WithoutCancel(ctx)
	st, err := c.Store.Task(c.Slug).Load()
	if err != nil || st.PortBase != 0 {
		return err
	}
	var errs []error
	for i := range c.sources {
		s := &c.sources[i]
		if !s.added {
			continue
		}
		lock, err := c.Store.LockRepo(ctx, s.state.ID)
		if err == nil {
			err = s.git.DeleteBranch(ctx, c.New.Branch, s.state.BaseCommit)
			lock.Release()
		}
		s.added = err != nil
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (h Host) AddRepo(ctx context.Context, name string) (e repos.Entry, err error) {
	if e, err = h.Repo(ctx, name); err != nil {
		return e, err
	}
	if e.Refusal != "" {
		return e, usage("%s: %s", e.Repository.FullName(), e.Refusal)
	}
	_, _, err = h.Catalog().Ensure(ctx, e)
	return e, err
}

func (h Host) RemovableRepo(ctx context.Context, name string) (e repos.Entry, err error) {
	if e, err = h.Repo(ctx, name); err != nil {
		return e, err
	}
	if e.Access == repos.GitHubOnly {
		return e, usage("flow has no local copy of %s", e.Repository.FullName())
	}
	states, err := h.Store().States()
	if err != nil {
		return e, err
	}
	for _, st := range states {
		for _, r := range st.Repos {
			if r.ID == e.ID && (st.Unfinished() || st.PortBase != 0) {
				return e, usage("task %s uses %s, finish it with flow merge or flow reset, then run flow clean --task %s", st.Slug, e.Repository.FullName(), st.Slug)
			}
		}
	}
	return e, nil
}

func (h Host) RemoveRepo(ctx context.Context, name string) error {
	e, err := h.RemovableRepo(ctx, name)
	if err != nil {
		return err
	}
	if err := h.Catalog().Remove(ctx, e); err != nil {
		return err
	}
	return errors.Join(os.RemoveAll(h.filesDir(e.ID)), h.forget(ctx, e.ID))
}

var _ repos.GitHub = github.Client{}
