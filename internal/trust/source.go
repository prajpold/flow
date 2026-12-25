package trust

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/prajpold/flow/internal/gitx"
)

type dirSource struct{ root *os.Root }

func kindOf(mode fs.FileMode) kind {
	switch {
	case mode.IsRegular():
		return kindFile
	case mode.IsDir():
		return kindDir
	case mode&fs.ModeSymlink != 0:
		return kindLink
	}
	return kindOther
}

func (s dirSource) lstat(name string) (kind, error) {
	info, err := s.root.Lstat(name)
	if err != nil {
		return kindOther, err
	}
	return kindOf(info.Mode()), nil
}

func (s dirSource) read(name string, limit int) (File, error) {
	f, err := s.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return File{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() {
		return File{}, fmt.Errorf("%s is not a regular file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)))
	return File{Exec: info.Mode()&0o111 != 0, Data: data}, err
}

func (s dirSource) list(name string) ([]string, error) {
	d, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	entries, err := d.ReadDir(maxFiles + 1)
	if err != nil && err != io.EOF {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out, nil
}

type commitSource struct {
	ctx    context.Context
	repo   gitx.Repo
	commit string
	tree   map[string]string
}

func Commit(ctx context.Context, repo gitx.Repo, commit string) (Snapshot, error) {
	tree, err := repo.Tree(ctx, commit)
	if err != nil {
		return nil, err
	}
	return gather(commitSource{ctx, repo, commit, tree})
}

func (s commitSource) lstat(name string) (kind, error) {
	if mode, ok := s.tree[name]; ok {
		switch mode {
		case gitx.ModeFile, gitx.ModeExec:
			return kindFile, nil
		case gitx.ModeSymlink:
			return kindLink, nil
		}
		return kindOther, nil
	}
	for path := range s.tree {
		if strings.HasPrefix(path, name+"/") {
			return kindDir, nil
		}
	}
	return kindOther, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
}

func (s commitSource) read(name string, _ int) (File, error) {
	data, err := s.repo.File(s.ctx, s.commit, name)
	return File{Exec: s.tree[name] == gitx.ModeExec, Data: data}, err
}

func (s commitSource) list(name string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for path := range s.tree {
		rest, ok := strings.CutPrefix(path, name+"/")
		if !ok {
			continue
		}
		first, _, _ := strings.Cut(rest, "/")
		if !seen[first] {
			seen[first] = true
			out = append(out, first)
		}
	}
	slices.Sort(out)
	return out, nil
}
