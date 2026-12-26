package host

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/prajpold/flow/internal/config"
)

const maxFile = 1 << 20

func (h Host) filesDir(repoID string) string {
	return filepath.Join(ConfigDir(h.Home), "files", repoID)
}

func (h Host) SetFile(repoID, name string, content io.Reader) error {
	if err := config.CheckCopyFile(name); err != nil {
		return usage("%v", err)
	}
	data, err := io.ReadAll(io.LimitReader(content, maxFile+1))
	if err != nil {
		return err
	}
	if len(data) > maxFile {
		return usage("%s is larger than %d KB", name, maxFile>>10)
	}
	dir := h.filesDir(repoID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	name = filepath.Clean(name)
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	part := name + ".flow-part"
	if err := root.WriteFile(part, data, 0o600); err != nil {
		return err
	}
	if err := root.Rename(part, name); err != nil {
		return errors.Join(err, root.Remove(part))
	}
	return nil
}

func (h Host) readFile(repoID, name string) ([]byte, error) {
	root, err := os.OpenRoot(h.filesDir(repoID))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	parts := strings.Split(name, "/")
	for i := range parts {
		path := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(path)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symbolic link", path)
		}
		if i == len(parts)-1 && (!info.Mode().IsRegular() || info.Size() > maxFile) {
			return nil, fmt.Errorf("%s is not a small regular file", path)
		}
	}
	return root.ReadFile(name)
}

func (h Host) Files(repoID string) ([]string, error) {
	var out []string
	dir := h.filesDir(repoID)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, path)
		out = append(out, name)
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return out, err
}

func (h Host) RemoveFile(repoID, name string) error {
	if err := config.CheckCopyFile(name); err != nil {
		return usage("%v", err)
	}
	root, err := os.OpenRoot(h.filesDir(repoID))
	if err == nil {
		defer root.Close()
		err = root.Remove(filepath.Clean(name))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return usage("flow has no saved file %s", name)
	}
	return err
}
