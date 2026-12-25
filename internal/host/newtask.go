package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/trust"
)

type NewTask struct {
	Dirs        []string
	Branch      string
	Description string
}

type Created struct {
	*engine.Engine
	Warnings []string

	sources  []source
	path     string
	existing bool
}

type source struct {
	repo   gitx.Repo
	state  state.Repo
	cfg    config.Repo
	commit string
	files  trust.Snapshot
	path   string
	added  bool
}

func (h Host) PlannedDir(r repos.Repo, description string) (string, error) {
	user, err := h.Config()
	if err != nil {
		return "", err
	}
	root := user.WorktreeRoot
	if rest, ok := strings.CutPrefix(root, "~/"); ok {
		root = filepath.Join(h.Home, rest)
	}
	if strings.TrimSpace(description) == "" {
		return root, nil
	}
	return filepath.Join(root, state.Slug(r.ID, branchName(description)), r.Name), nil
}

func usage(format string, args ...any) error {
	return &engine.UsageError{Message: fmt.Sprintf(format, args...)}
}

func (h Host) NewTask(ctx context.Context, n NewTask) (*Created, error) {
	if strings.TrimSpace(n.Description) == "" {
		return nil, usage("give a task description: flow plan \"<description>\"")
	}
	user, err := h.Config()
	if err != nil {
		return nil, err
	}
	root := user.WorktreeRoot
	if rest, ok := strings.CutPrefix(root, "~/"); ok {
		root = filepath.Join(h.Home, rest)
	}
	if root, err = realPath(root); err != nil {
		return nil, err
	}
	c := &Created{}
	if len(n.Dirs) == 0 {
		n.Dirs = []string{""}
	}
	for _, dir := range n.Dirs {
		s, warnings, err := h.source(ctx, dir, len(c.sources) == 0)
		if err != nil {
			return nil, err
		}
		for _, other := range c.sources {
			if other.state.ID == s.state.ID {
				return nil, usage("repository %s is given twice", s.state.Name)
			}
		}
		c.sources, c.Warnings = append(c.sources, s), append(c.Warnings, warnings...)
	}
	uniqueNames(c.sources)
	var files []trust.Source
	for _, s := range c.sources {
		files = append(files, trust.Source{Name: s.state.Name, Files: s.files})
	}
	_, warnings, err := trust.Features(files)
	if err != nil {
		return nil, usage("%v", err)
	}
	c.Warnings = append(c.Warnings, warnings...)
	branch, err := h.pickBranch(ctx, c.sources, n, root)
	if err != nil {
		return nil, err
	}
	slug := state.Slug(c.sources[0].state.ID, branch)
	c.path = filepath.Join(root, slug)
	if c.Engine, err = h.Task(slug); err != nil {
		return nil, err
	}
	_, err = os.Stat(c.Store.Task(slug).Dir)
	c.existing = err == nil
	c.New.Branch = branch
	for i := range c.sources {
		if err := c.add(ctx, i, branch); err != nil {
			return nil, errors.Join(err, c.Discard(ctx))
		}
		c.New.Repos = append(c.New.Repos, c.sources[i].state)
	}
	return c, nil
}

func realPath(path string) (string, error) {
	rest := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(real, rest), nil
		}
		if !errors.Is(err, os.ErrNotExist) || dir == filepath.Dir(dir) {
			return "", err
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

func (h Host) source(ctx context.Context, dir string, main bool) (s source, warnings []string, err error) {
	repo, err := find(ctx, dir)
	if err != nil {
		return s, nil, err
	}
	s.repo, s.state = repo, describe(repo)
	s.state.Main, s.state.Created = main, true
	named := func(err error) error {
		var u *engine.UsageError
		if errors.As(err, &u) {
			return usage("%s: %s", s.state.Name, u.Message)
		}
		return fmt.Errorf("%s: %w", s.state.Name, err)
	}
	base, err := repo.DefaultBranch(ctx)
	if err != nil {
		return s, nil, named(err)
	}
	if base == "" {
		data, _ := os.ReadFile(filepath.Join(repo.Root, ".flow", "config.json"))
		cfg, _ := config.ParseRepo(data)
		if base = cfg.BaseBranch; base == "" {
			return s, nil, named(usage("the main branch is unknown, add base_branch to .flow/config.json"))
		}
	}
	if err := h.readBase(ctx, &s, base); err != nil {
		return s, nil, named(err)
	}
	if s.cfg.BaseBranch != "" && s.cfg.BaseBranch != base {
		base = s.cfg.BaseBranch
		if err := h.readBase(ctx, &s, base); err != nil {
			return s, nil, named(err)
		}
	}
	behind, err := repo.BehindOrigin(ctx, base)
	if err != nil {
		return s, nil, named(err)
	}
	if behind {
		warnings = append(warnings, fmt.Sprintf("%s: local %s is behind origin according to the last git fetch, the task starts from the local one", s.state.Name, base))
	}
	return s, warnings, nil
}

func (h Host) readBase(ctx context.Context, s *source, base string) (err error) {
	if s.commit, err = s.repo.Resolve(ctx, base); err != nil {
		return usage("%v", err)
	}
	tree, err := s.repo.Tree(ctx, s.commit)
	if err != nil {
		return err
	}
	for _, mode := range tree {
		if mode == gitx.ModeGitlink {
			return usage("repositories with submodules are not supported")
		}
	}
	files, err := trust.Commit(ctx, s.repo, s.commit)
	if errors.Is(err, trust.ErrEmpty) {
		return usage("branch %s has no flow configuration; add .flow/config.json, commit it to %s, then run flow trust in a directory with %s checked out", base, base, base)
	}
	if err != nil {
		return usage("branch %s: %v", base, err)
	}
	s.files = files
	store := h.Trust(s.state)
	hash, err := store.Verify(files)
	if errors.Is(err, engine.ErrUntrusted) {
		return usage("the configuration on branch %s is not approved; commit it to %s, then run flow trust in a directory with %s checked out", base, base, base)
	}
	if err != nil {
		return err
	}
	data, err := store.RepoConfig(ctx, hash)
	if err != nil {
		return err
	}
	if s.cfg, err = config.ParseRepo(data); err != nil {
		return usage("branch %s: %v", base, err)
	}
	return nil
}

func uniqueNames(list []source) {
	seen := map[string]bool{}
	for i := range list {
		r := &list[i].state
		if seen[strings.ToLower(r.Name)] {
			r.Name += "-" + r.ID[len(r.ID)-6:]
		}
		seen[strings.ToLower(r.Name)] = true
	}
}

const maxBranch = 40

var latin = strings.NewReplacer(
	"\u0105", "a", "\u0107", "c", "\u0119", "e", "\u0142", "l", "\u0144", "n",
	"\u00f3", "o", "\u015b", "s", "\u017a", "z", "\u017c", "z",
)

func branchName(description string) string {
	text := latin.Replace(strings.ToLower(description))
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
	if name == "" {
		return "task"
	}
	return name[:min(len(name), maxBranch)]
}

func (h Host) pickBranch(ctx context.Context, list []source, n NewTask, root string) (string, error) {
	name := n.Branch
	if name == "" {
		name = branchName(n.Description)
	}
	if ok, err := gitx.ValidBranch(ctx, name); err != nil {
		return "", err
	} else if !ok {
		return "", usage("%q is not a valid branch name", name)
	}
	for i := 1; ; i++ {
		branch := name
		if i > 1 {
			branch = fmt.Sprintf("%s-%d", name, i)
		}
		taken, err := h.taken(ctx, list, branch, root)
		if err != nil {
			return "", err
		}
		if !taken {
			return branch, nil
		}
	}
}

func (h Host) taken(ctx context.Context, list []source, branch, root string) (bool, error) {
	for _, s := range list {
		if taken, err := s.repo.BranchTaken(ctx, branch); err != nil || taken {
			return taken, err
		}
	}
	slug := state.Slug(list[0].state.ID, branch)
	if _, err := os.Lstat(filepath.Join(root, slug)); !errors.Is(err, os.ErrNotExist) {
		return err == nil, err
	}
	st, err := h.Store().Task(slug).Load()
	return len(st.Repos) > 0, err
}

func (c *Created) add(ctx context.Context, i int, branch string) error {
	s := &c.sources[i]
	lock, err := c.Store.LockRepo(ctx, s.state.ID)
	if err != nil {
		return err
	}
	defer lock.Release()
	s.path = filepath.Join(c.path, s.state.Name)
	worktree, err := s.repo.AddWorktree(ctx, s.path, branch, s.commit)
	if err != nil {
		return fmt.Errorf("%s: %w", s.state.Name, err)
	}
	s.added = true
	s.state.Worktree, s.state.GitDir = worktree.Root, worktree.GitDir
	for _, name := range s.cfg.CopyFiles {
		warning, err := copyFile(ctx, worktree, s.repo.MainDir(), filepath.Clean(name))
		if err != nil {
			return usage("%s: copy_files: %v", s.state.Name, err)
		}
		if warning != "" {
			c.Warnings = append(c.Warnings, s.state.Name+": copy_files: "+warning)
		}
	}
	return nil
}

func copyFile(ctx context.Context, worktree gitx.Repo, from, name string) (warning string, err error) {
	ignored, err := worktree.Ignored(ctx, name)
	if err != nil {
		return "", err
	}
	if !ignored {
		return "", fmt.Errorf("%s is not ignored by Git", name)
	}
	src, err := os.OpenRoot(from)
	if err != nil {
		return "", err
	}
	defer src.Close()
	var info os.FileInfo
	parts := strings.Split(name, "/")
	for i := range parts {
		path := strings.Join(parts[:i+1], "/")
		if info, err = src.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return name + " does not exist in " + from + ", skipped", nil
		} else if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s is a symbolic link", path)
		}
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	in, err := src.Open(name)
	if err != nil {
		return "", err
	}
	defer in.Close()
	dst, err := os.OpenRoot(worktree.Root)
	if err != nil {
		return "", err
	}
	defer dst.Close()
	if err := dst.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return "", err
	}
	out, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, in)
	return "", errors.Join(err, out.Close())
}

func (c *Created) Discard(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	st, err := c.Store.Task(c.Slug).Load()
	if err != nil || st.Phase != state.Idle || !slices.ContainsFunc(c.sources, func(s source) bool { return s.added }) {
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
			err = s.repo.DropWorktree(ctx, s.path, c.New.Branch, s.commit)
			lock.Release()
		}
		errs = append(errs, err)
	}
	_ = os.Remove(c.path)
	if !c.existing {
		errs = append(errs, os.RemoveAll(c.Store.Task(c.Slug).Dir))
	}
	return errors.Join(errs...)
}
