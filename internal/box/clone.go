package box

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

type Source interface {
	Identity(ctx context.Context) (name, email string, err error)
	Bundle(ctx context.Context, out io.Writer, revs ...string) error
	ImportBundle(ctx context.Context, branch, file string) (head string, err error)
}

type Clone struct {
	User User
	Dir  string
	Git  Source
	Tmp  string
}

const (
	maxBundle  = 2 << 30
	maxChanges = 1 << 20
)

const inClone = `
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.excludesFile=/dev/null -c commit.gpgsign=false "$@"; }
dir=$1; shift
`

const enterClone = inClone + `
cd "$dir" 2>/dev/null || fail "the project directory $dir is missing"
gd=$dir/.git
[ -d "$gd" ] && [ ! -L "$gd" ] || fail "the agent replaced the repository in $dir"
export GIT_DIR="$gd" GIT_WORK_TREE="$dir" GIT_NO_REPLACE_OBJECTS=1
rm -f "$gd/index.lock" "$gd/HEAD.lock" "$gd/info/exclude" "$gd/info/attributes" "$gd/info/grafts" "$gd/info/sparse-checkout"
if g ls-files -v | grep -q '^[a-zS]'; then
	rm -f "$gd/index"
	g read-tree HEAD || fail "git read-tree failed in $dir"
fi
`

const receive = `
in=$(mktemp)
trap 'rm -f "$in"' EXIT
cat >"$in"
`

const createScript = inClone + receive + `
set -e
branch=$1 head=$2 base=$3
mkdir "$dir" || fail "$dir already exists"
cd "$dir"
g init -q --template= -b flow-empty
g config user.name "$4"
g config user.email "$5"
g config commit.gpgsign false
g config tag.gpgsign false
g config gc.auto 0
g fetch -q --no-tags --no-write-fetch-head "$in" "refs/heads/$branch:refs/heads/$branch" "refs/remotes/origin/$base:refs/remotes/origin/$base" || fail "git fetch failed in $dir"
[ "$(g rev-parse "refs/heads/$branch")" = "$head" ] || fail "branch $branch changed during preparation"
g symbolic-ref HEAD "refs/heads/$branch"
g reset -q --hard || fail "git checkout failed in $dir"
`

func (c Clone) Create(ctx context.Context, branch, head, base string) error {
	name, email, err := c.Git.Identity(ctx)
	if err != nil {
		return err
	}
	return c.send(ctx, []string{"refs/heads/" + branch, "refs/remotes/origin/" + base},
		createScript, c.Dir, branch, head, base, name, email)
}

const updateBaseScript = enterClone + receive + `
g fetch -q --no-tags --no-write-fetch-head "$in" "+refs/remotes/origin/$1:refs/remotes/origin/$1" || fail "git fetch failed in $dir"
`

func (c Clone) UpdateBase(ctx context.Context, base string) error {
	return c.send(ctx, []string{"refs/remotes/origin/" + base}, updateBaseScript, c.Dir, base)
}

func (c Clone) send(ctx context.Context, revs []string, script string, args ...string) error {
	f, err := c.temp()
	if err != nil {
		return err
	}
	defer drop(f)
	if err := c.Git.Bundle(ctx, f, revs...); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return c.User.Script(ctx, f, io.Discard, script, args...)
}

func (c Clone) temp() (*os.File, error) {
	if err := os.MkdirAll(c.Tmp, 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(c.Tmp, "bundle-*")
}

func drop(f *os.File) {
	f.Close()
	os.Remove(f.Name())
}

const writeFileScript = enterClone + `
g check-ignore -q -- "$1" || fail "$1 is not ignored by Git"
p=$(dirname -- "$1")
mkdir -p -- "$p" || fail "cannot create $p"
case "$(cd -- "$p" && pwd -P)/" in
"$(pwd -P)/"*) ;;
*) fail "$1 is outside the project" ;;
esac
[ ! -e "$1" ] && [ ! -L "$1" ] || fail "$1 already exists"
cat >"$1"
`

func (c Clone) WriteFile(ctx context.Context, name string, content io.Reader) error {
	return c.User.Script(ctx, content, io.Discard, writeFileScript, c.Dir, name)
}

const stateScript = enterClone + `
g rev-parse -q --verify 'HEAD^{commit}' || fail "the project in $dir has no commit"
g -c core.fileMode=true status --porcelain --untracked-files=all --ignore-submodules=none --no-renames
`

func (c Clone) State(ctx context.Context) (head string, changes []string, err error) {
	var out bytes.Buffer
	if err := c.User.Script(ctx, nil, &limited{w: &out, left: maxChanges}, stateScript, c.Dir); err != nil {
		return "", nil, err
	}
	head, rest, _ := strings.Cut(out.String(), "\n")
	if !validCommit(head) {
		return "", nil, fmt.Errorf("%w: unexpected response %.80q", engine.ErrContainer, head)
	}
	for _, line := range strings.Split(rest, "\n") {
		if len(line) > 3 {
			changes = append(changes, line[3:])
		}
	}
	return head, changes, nil
}

func validCommit(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

const leftoversScript = enterClone + `
g add -A || fail "git add failed in $dir"
if g ls-files -s | grep -q '^160000 '; then
	g reset -q
	fail "the agent left a nested Git repository in the project, remove it or add it to .gitignore"
fi
g diff --cached --quiet --ignore-submodules=all && exit 0
g commit -q --no-verify -m "$1" || fail "git commit failed in $dir"
`

func (c Clone) CommitLeftovers(ctx context.Context, message string) error {
	return c.User.Script(ctx, nil, io.Discard, leftoversScript, c.Dir, message)
}

const bundleScript = enterClone + `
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

func (c Clone) Import(ctx context.Context, branch, since string) (string, error) {
	f, err := c.temp()
	if err != nil {
		return "", err
	}
	defer drop(f)
	out := &split{rest: &limited{w: f, left: maxBundle}}
	if err := c.User.Script(ctx, nil, out, bundleScript, c.Dir, branch, since); err != nil {
		return "", err
	}
	switch string(out.line) {
	case "flow:empty":
		return since, nil
	case "flow:bundle":
		return c.Git.ImportBundle(ctx, branch, f.Name())
	}
	return "", fmt.Errorf("%w: unexpected response instead of a bundle: %.80q", engine.ErrContainer, out.line)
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
		return 0, errors.New("the agent sent too much data")
	}
	return l.w.Write(p)
}
