package gitx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

var diffArgs = []string{
	"-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false", "-c", "diff.orderFile=/dev/null",
	"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all",
}

func (r Repo) Diff(ctx context.Context, from, to, prefix string) (engine.Diff, error) {
	run := func(args ...string) (string, error) {
		return r.run(ctx, append(append(append([]string{}, diffArgs...), append([]string{"--no-color"}, args...)...), from, to, "--")...)
	}
	var d engine.Diff
	var err error
	var text []string
	if prefix != "" {
		text = []string{"--src-prefix=a/" + prefix + "/", "--dst-prefix=b/" + prefix + "/"}
	}
	if d.Text, err = run(text...); err != nil {
		return engine.Diff{}, err
	}
	if d.Stat, err = run("--stat=120"); err != nil {
		return engine.Diff{}, err
	}
	names, err := run("--name-only", "-z", "--no-renames")
	if err != nil {
		return engine.Diff{}, err
	}
	if names != "" {
		d.Files = strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	}
	return d, nil
}

func (r Repo) Digests(ctx context.Context, from, to string) ([]string, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	raw, diffed := io.Pipe()
	patches, split := io.Pipe()
	n, done := 0, make(chan error, 2)
	go func() {
		err := pipe(ctx, r.Command(ctx, append(append([]string{}, diffArgs...), "--no-color", "--full-index", "-U0", from, to, "--")...), diffed)
		diffed.CloseWithError(err)
		done <- err
	}()
	go func() {
		err := numbered(raw, split, &n)
		raw.CloseWithError(err)
		split.CloseWithError(err)
		done <- err
	}()
	cmd := r.Command(ctx, "patch-id", "--verbatim")
	cmd.Stdin = patches
	text, err := output(ctx, cmd)
	patches.CloseWithError(io.ErrClosedPipe)
	if err = errors.Join(err, <-done, <-done); err != nil {
		return nil, err
	}
	out := make([]string, n)
	for l := range strings.Lines(text) {
		id, commit, _ := strings.Cut(strings.TrimSpace(l), " ")
		if i, err := strconv.Atoi(commit); err == nil && i > 0 && i <= n {
			out[i-1] = id
		}
	}
	return out, nil
}

func numbered(diff io.Reader, to io.Writer, n *int) error {
	in, out := bufio.NewReader(diff), bufio.NewWriter(to)
	fresh := true
	for {
		piece, err := in.ReadSlice('\n')
		if fresh && strings.HasPrefix(string(piece[:min(len(piece), 11)]), "diff --git ") {
			*n++
			fmt.Fprintf(out, "commit %040d\n", *n)
		}
		if _, err := out.Write(piece); err != nil {
			return err
		}
		fresh = err == nil
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return errors.Join(err, out.Flush())
		}
	}
}
