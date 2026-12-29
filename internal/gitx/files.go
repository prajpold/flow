package gitx

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
)

const (
	maxFile  = 2 << 20
	maxFiles = 64 << 20
)

type entry struct{ mode, hash, name string }

func (r Repo) entries(ctx context.Context, commit, path string) ([]entry, error) {
	out, err := r.run(ctx, "--literal-pathspecs", "ls-tree", "-r", "-z", "--full-tree", "--end-of-options", commit, "--", path)
	if err != nil {
		return nil, err
	}
	var list []entry
	for _, line := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		info, name, _ := strings.Cut(line, "\t")
		if f := strings.Fields(info); len(f) == 3 {
			list = append(list, entry{f[0], f[2], name})
		}
	}
	return list, nil
}

func (e entry) regular() bool { return e.mode == ModeFile || e.mode == ModeExec }

func (r Repo) Files(ctx context.Context, commit, dir string) (map[string]string, error) {
	list, err := r.entries(ctx, commit, dir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var names []string
	in := &strings.Builder{}
	for _, e := range list {
		if !strings.HasPrefix(e.name, dir+"/") {
			continue
		}
		if !e.regular() {
			out[e.name] = "\x00" + e.mode
			continue
		}
		names = append(names, e.name)
		in.WriteString(e.hash + "\n")
	}
	if len(names) == 0 {
		return out, nil
	}
	cmd := r.Command(ctx, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(in.String())
	var data bytes.Buffer
	if err := pipe(ctx, cmd, &limited{w: &data, left: maxFiles}); err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	read := bufio.NewReader(&data)
	for _, name := range names {
		var hash, kind string
		var size int
		if _, err := fmt.Fscanf(read, "%s %s %d\n", &hash, &kind, &size); err != nil || size < 0 || size > maxFiles {
			return nil, fmt.Errorf("reading %s: unexpected answer from Git", name)
		}
		text := make([]byte, size+1)
		if _, err := io.ReadFull(read, text); err != nil {
			return nil, err
		}
		out[name] = string(text[:size])
	}
	return out, nil
}

type limited struct {
	w    io.Writer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.left -= len(p); l.left < 0 {
		return 0, fmt.Errorf("the files are too large")
	}
	return l.w.Write(p)
}

func (r Repo) File(ctx context.Context, commit, name string) (content string, found bool, err error) {
	list, err := r.entries(ctx, commit, name)
	if err != nil || len(list) != 1 || list[0].name != name || !list[0].regular() {
		return "", false, err
	}
	var size int
	if text, err := r.line(ctx, "cat-file", "-s", list[0].hash); err != nil {
		return "", false, err
	} else if _, err := fmt.Sscan(text, &size); err != nil || size > maxFile {
		return "", false, err
	}
	content, err = r.run(ctx, "cat-file", "blob", list[0].hash)
	return content, err == nil, err
}

func (r Repo) Exists(ctx context.Context, commit, name string) (bool, error) {
	list, err := r.entries(ctx, commit, name)
	return slices.ContainsFunc(list, func(e entry) bool { return e.name == name }), err
}

func (r Repo) Changed(ctx context.Context, from, to string) ([]string, error) {
	out, err := r.run(ctx, append(append([]string{}, diffArgs...), "--name-only", "-z", "--no-renames", from, to, "--")...)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), nil
}
