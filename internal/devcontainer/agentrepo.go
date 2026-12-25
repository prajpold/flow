package devcontainer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
)

type AgentRepo struct {
	Box *Container
	I   int
}

func (r AgentRepo) git() gitx.Repo { return r.Box.Repos[r.I].Git }

const maxBundle = 4 << 30

const prepareScript = `
set -eu
branch=$1 head=$2
in=$(mktemp)
trap 'rm -f "$in"' EXIT
cat >"$in"
find "$gd/" -mindepth 1 -maxdepth 1 -exec rm -rf {} +
export GIT_DIR="$gd" GIT_WORK_TREE="$PWD"
g init -q --template= >/dev/null 2>&1 || fail "git init failed in the container"
g config --unset core.worktree || true
g config user.name "$3"
g config user.email "$4"
g config commit.gpgsign false
g config tag.gpgsign false
mkdir -p "$gd/info"
printf '%s\n' "$5" >"$gd/info/exclude"
g symbolic-ref HEAD refs/heads/flow-empty
g fetch -q --no-tags --no-write-fetch-head "$in" "refs/heads/$branch:refs/heads/$branch"
[ "$(g rev-parse "refs/heads/$branch")" = "$head" ] || fail "branch $branch changed during preparation"
g symbolic-ref HEAD "refs/heads/$branch"
g read-tree "$head"
g update-index -q --refresh >/dev/null || true
`

func (r AgentRepo) Prepare(ctx context.Context, branch, head string) error {
	name, email, err := r.git().Identity(ctx)
	if err != nil {
		return err
	}
	excludes, err := r.git().Excludes(ctx)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "flow-bundle-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	f, err := os.Create(filepath.Join(tmp, "in.bundle"))
	if err != nil {
		return err
	}
	defer f.Close()
	if err := r.git().WriteBundle(ctx, branch, f); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return r.Box.script(ctx, r.I, f, io.Discard, prepareScript, branch, head, name, email, excludes)
}

const unlock = `rm -f "$gd/index.lock" "$gd/HEAD.lock"
`

const leftoversScript = unlock + `
g add -A || fail "git add failed in the container"
if g ls-files -s | grep -q '^160000 '; then
	g reset -q
	fail "the agent left a nested Git repository in the project, remove it or add it to .gitignore"
fi
g diff --cached --quiet --ignore-submodules=all && exit 0
g commit -q --no-verify -m "$1" || fail "git commit failed in the container"
`

func (r AgentRepo) CommitLeftovers(ctx context.Context, message string) error {
	return r.Box.script(ctx, r.I, nil, io.Discard, leftoversScript, message)
}

const bundleScript = unlock + `
export GIT_NO_REPLACE_OBJECTS=1
b=refs/heads/$1
tip=$(g rev-parse -q --verify "$b^{commit}") || tip=$2
if [ "$(g symbolic-ref -q HEAD)" != "$b" ] && h=$(g rev-parse -q --verify "HEAD^{commit}") && ! g merge-base --is-ancestor "$h" "$tip"; then
	g merge-base --is-ancestor "$tip" "$h" || fail "the agent left commits on another branch that do not descend from the task branch"
	g update-ref "$b" "$h" && g symbolic-ref HEAD "$b" || fail "could not move the commits to the task branch"
	tip=$h
fi
n=$(g rev-list --count "$2..$tip" --) || fail "the agent repository does not have commit $2"
if [ "$n" = 0 ]; then echo flow:empty; exit 0; fi
echo flow:bundle
exec git bundle create --quiet - "$b" "^$2"
`

func (r AgentRepo) Import(ctx context.Context, branch, since string) (string, error) {
	tmp, err := os.MkdirTemp("", "flow-bundle-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, "out.bundle")
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	out := &split{rest: &limited{w: f, left: maxBundle}}
	if err := r.Box.script(ctx, r.I, nil, out, bundleScript, branch, since); err != nil {
		return "", err
	}
	switch string(out.line) {
	case "flow:empty":
		return since, nil
	case "flow:bundle":
	default:
		return "", fmt.Errorf("%w: unexpected response instead of a bundle: %.80q", engine.ErrContainer, out.line)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return r.git().ImportBundle(ctx, branch, path)
}

type split struct {
	line []byte
	done bool
	rest io.Writer
}

func (s *split) Write(p []byte) (int, error) {
	n := len(p)
	if !s.done {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			i = len(p)
		} else {
			s.done = true
		}
		if len(s.line)+i > bufio.MaxScanTokenSize {
			return 0, errors.New("first line too long")
		}
		s.line = append(s.line, p[:i]...)
		p = p[min(i+1, len(p)):]
	}
	if len(p) > 0 {
		if _, err := s.rest.Write(p); err != nil {
			return 0, err
		}
	}
	return n, nil
}

type limited struct {
	w    io.Writer
	left int64
}

func (l *limited) Write(p []byte) (int, error) {
	if l.left -= int64(len(p)); l.left < 0 {
		return 0, errors.New("the agent bundle is too large")
	}
	return l.w.Write(p)
}
