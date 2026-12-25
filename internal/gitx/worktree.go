package gitx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	ModeFile    = "100644"
	ModeExec    = "100755"
	ModeSymlink = "120000"
	ModeGitlink = gitlink
)

func (r Repo) bare() Repo { return Repo{Root: r.Common, GitDir: r.Common, Common: r.Common} }

func (r Repo) Gone() bool {
	_, err := os.Stat(r.Root)
	return errors.Is(err, os.ErrNotExist)
}

func (r Repo) MainDir() string {
	if filepath.Base(r.Common) == ".git" {
		return filepath.Dir(r.Common)
	}
	return r.Common
}

func (r Repo) Tree(ctx context.Context, commit string) (map[string]string, error) {
	out, err := r.bare().run(ctx, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	tree := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		if line == "" {
			continue
		}
		info, path, ok := strings.Cut(line, "\t")
		fields := strings.Fields(info)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("unexpected git ls-tree line: %q", line)
		}
		tree[path] = fields[0]
	}
	return tree, nil
}

func (r Repo) File(ctx context.Context, commit, path string) ([]byte, error) {
	out, err := r.run(ctx, "cat-file", "--filters", commit+":"+path)
	return []byte(out), err
}

func ValidBranch(ctx context.Context, name string) (bool, error) {
	_, err := output(ctx, Command(ctx, "check-ref-format", "refs/heads/"+name))
	if exitCode(err) > 0 {
		return false, nil
	}
	return err == nil && !strings.HasPrefix(name, "-"), err
}

func (r Repo) BranchTaken(ctx context.Context, branch string) (bool, error) {
	for _, ref := range []string{"refs/heads/" + branch, "refs/remotes/origin/" + branch} {
		if ok, err := r.bare().refExists(ctx, ref); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func (r Repo) AddWorktree(ctx context.Context, path, branch, commit string) (Repo, error) {
	if ok, err := r.bare().refExists(ctx, "refs/heads/"+branch); err != nil {
		return Repo{}, err
	} else if ok {
		return Repo{}, fmt.Errorf("branch %s already exists", branch)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Repo{}, err
	}
	created, err := Repo{}, error(nil)
	if _, err = r.bare().run(ctx, "worktree", "add", "--quiet", "--no-track", "-b", branch, "--", path, commit); err == nil {
		created, err = Find(ctx, path)
	}
	if err != nil {
		return Repo{}, errors.Join(err, r.DropWorktree(context.WithoutCancel(ctx), path, branch, commit))
	}
	return created, nil
}

func (r Repo) DropWorktree(ctx context.Context, path, branch, commit string) error {
	bare := r.bare()
	if _, err := os.Lstat(path); err == nil {
		if _, err := bare.run(ctx, "worktree", "remove", "--force", "--", path); err != nil {
			return err
		}
	} else if _, err := bare.run(ctx, "worktree", "prune"); err != nil {
		return err
	}
	if ok, err := bare.refExists(ctx, "refs/heads/"+branch); err != nil || !ok {
		return err
	}
	_, err := bare.run(ctx, "update-ref", "-d", "refs/heads/"+branch, commit)
	return err
}

func (r Repo) Ignored(ctx context.Context, path string) (bool, error) {
	_, err := r.run(ctx, "check-ignore", "--quiet", "--", path)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}
