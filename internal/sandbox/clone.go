package sandbox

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
	"github.com/prajpold/flow/internal/termtext"
)

type Source interface {
	Identity(ctx context.Context) (name, email string, err error)
	Bundle(ctx context.Context, out io.Writer, revs ...string) error
	ImportBundle(ctx context.Context, branch, file string) (head string, err error)
}

type Clone struct {
	Box    Box
	Dir    string
	Repo   string
	Branch string
	Git    Source
	Tmp    string
}

const (
	maxBundle  = 2 << 30
	maxChanges = 1 << 20
)

const inClone = `
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.excludesFile=/dev/null -c commit.gpgsign=false "$@"; }
dir=$1 repo=$2 b=refs/heads/$3 branch=$3; shift 3
`

const enterClone = inClone + `
cd "$dir" 2>/dev/null || fail "the project directory $dir is missing, run: flow sandbox reset"
replaced() { fail "the agent replaced the repository in $dir"; }
[ -f .git ] && [ ! -L .git ] || replaced
gd=$(sed -n 's/^gitdir: //p' .git)
case $gd in "$repo"/worktrees/*) ;; *) replaced ;; esac
case ${gd#"$repo"/worktrees/} in ''|.|..|*/*) replaced ;; esac
[ -d "$gd" ] && [ ! -L "$gd" ] && [ "$(cat "$gd/gitdir")" = "$dir/.git" ] && [ "$(cat "$gd/commondir")" = ../.. ] || replaced
export GIT_DIR="$gd" GIT_WORK_TREE="$dir" GIT_NO_REPLACE_OBJECTS=1
rm -f "$gd/index.lock" "$gd/HEAD.lock" "$gd/info/sparse-checkout" "$repo/info/exclude" "$repo/info/attributes" "$repo/info/grafts"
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
head=$1 base=$2
[ ! -e "$dir" ] || fail "$dir already exists"
mkdir -p "$(dirname "$dir")" || fail "cannot create $dir"
if [ ! -d "$repo" ]; then
	rm -rf "$repo.part"
	g init -q --bare --template= "$repo.part" && mv "$repo.part" "$repo" || fail "cannot create $repo"
fi
export GIT_DIR="$repo"
g config user.name "$3" && g config user.email "$4" && g config commit.gpgsign false && g config tag.gpgsign false &&
	g config gc.auto 0 || fail "cannot configure $repo"
g worktree prune
g fetch -q --no-tags --no-write-fetch-head "$in" "+$b:$b" "+refs/remotes/origin/$base:refs/remotes/origin/$base" || fail "git fetch failed in $repo"
[ "$(g rev-parse "$b")" = "$head" ] || fail "branch $branch changed during preparation"
g worktree add -q "$dir" "$branch" || fail "git worktree add failed in $repo"
`

func (c Clone) args(more ...string) []string {
	return append([]string{c.Dir, c.Repo, c.Branch}, more...)
}

func (c Clone) Create(ctx context.Context, head, base string) error {
	name, email, err := c.Git.Identity(ctx)
	if err != nil {
		return err
	}
	return c.send(ctx, base, []string{"refs/heads/" + c.Branch}, createScript, head, base, name, email)
}

const updateBaseScript = enterClone + receive + `
g fetch -q --no-tags --no-write-fetch-head "$in" "+refs/remotes/origin/$1:refs/remotes/origin/$1" || fail "git fetch failed in $repo"
`

func (c Clone) UpdateBase(ctx context.Context, base string) error {
	return c.send(ctx, base, nil, updateBaseScript, base)
}

func (c Clone) send(ctx context.Context, base string, revs []string, script string, args ...string) error {
	ref := "refs/remotes/origin/" + base
	var have bytes.Buffer
	err := c.Box.Script(ctx, nil, &capped{w: &have, left: 4 << 10}, inClone+`g --git-dir="$repo" rev-parse -q --verify "$1^{commit}" 2>/dev/null || true`, c.args(ref)...)
	if err != nil {
		return err
	}
	f, err := c.temp()
	if err != nil {
		return err
	}
	defer drop(f)
	revs = append(revs, ref)
	err = errors.New("the sandbox does not have the repository")
	if known := strings.TrimSpace(have.String()); validCommit(known) {
		err = c.Git.Bundle(ctx, f, append(revs, "^"+known+"~1")...)
	}
	if err != nil {
		if err := errors.Join(f.Truncate(0), rewind(f)); err != nil {
			return err
		}
		if err := c.Git.Bundle(ctx, f, revs...); err != nil {
			return err
		}
	}
	if err := rewind(f); err != nil {
		return err
	}
	return c.Box.Script(ctx, f, io.Discard, script, c.args(args...)...)
}

func rewind(f *os.File) error {
	_, err := f.Seek(0, io.SeekStart)
	return err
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
	return c.Box.Script(ctx, content, io.Discard, writeFileScript, c.args(name)...)
}

const stateScript = enterClone + `
tip=$(g rev-parse -q --verify "$b^{commit}") || { echo none; exit 0; }
echo "$tip"
g symbolic-ref -q HEAD || echo detached
g log -10 --format='%h %s' "$1..$tip" -- || fail "the repository in $dir does not have commit $1"
printf '\0'
g -c core.fileMode=true status --porcelain --untracked-files=all --ignore-submodules=none --no-renames
`

func (c Clone) State(ctx context.Context, since string) (w engine.Work, err error) {
	var out bytes.Buffer
	if err := c.Box.Script(ctx, nil, &capped{w: &out, left: maxChanges}, stateScript, c.args(since)...); err != nil {
		return w, err
	}
	if out.String() == "none\n" {
		return w, nil
	}
	branch, status, _ := strings.Cut(out.String(), "\x00")
	lines := strings.Split(strings.TrimSuffix(branch, "\n"), "\n")
	if len(lines) < 2 || !validCommit(lines[0]) {
		return w, fmt.Errorf("%w: unexpected response %.80q", engine.ErrSandbox, lines[0])
	}
	w = engine.Work{Head: lines[0], OnBranch: lines[1] == "refs/heads/"+c.Branch}
	for _, line := range lines[2:] {
		w.Commits = append(w.Commits, termtext.Strip(line))
	}
	for _, line := range strings.Split(status, "\n") {
		if len(line) > 3 {
			w.Changes = append(w.Changes, line[3:])
		}
	}
	return w, nil
}

func validCommit(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

const leftoversScript = enterClone + `
[ -z "$(g ls-files -u)" ] || fail "a merge in $dir has unresolved conflicts"
g add -A || fail "git add failed in $dir"
if g ls-files -s | grep -q '^160000 '; then
	g reset -q
	fail "the agent left a nested Git repository in the project, remove it or add it to .gitignore"
fi
g diff --cached --quiet --ignore-submodules=all && exit 0
g commit -q --no-verify -m "$1" || fail "git commit failed in $dir"
`

func (c Clone) CommitLeftovers(ctx context.Context, message string) error {
	return c.Box.Script(ctx, nil, io.Discard, leftoversScript, c.args(message)...)
}

const bundleScript = enterClone + `
tip=$(g rev-parse -q --verify "$b^{commit}") || tip=$1
if [ "$(g symbolic-ref -q HEAD)" != "$b" ] && h=$(g rev-parse -q --verify "HEAD^{commit}"); then
	if ! g merge-base --is-ancestor "$h" "$tip"; then
		g merge-base --is-ancestor "$tip" "$h" || fail "the agent left commits on another branch that do not descend from the task branch"
		g update-ref "$b" "$h" || fail "could not move the commits to the task branch"
		tip=$h
	fi
	[ "$h" != "$tip" ] || g symbolic-ref HEAD "$b" || fail "could not return to the task branch"
fi
n=$(g rev-list --count "$1..$tip" --) || fail "the agent repository does not have commit $1"
if [ "$n" = 0 ]; then echo flow:empty; exit 0; fi
echo flow:bundle
exec git bundle create --quiet - "$b" "^$1"
`

func (c Clone) Import(ctx context.Context, since string) (string, error) {
	f, err := c.temp()
	if err != nil {
		return "", err
	}
	defer drop(f)
	out := &split{rest: &capped{w: f, left: maxBundle}}
	if err := c.Box.Script(ctx, nil, out, bundleScript, c.args(since)...); err != nil {
		return "", err
	}
	switch string(out.line) {
	case "flow:empty":
		return since, nil
	case "flow:bundle":
		return c.Git.ImportBundle(ctx, c.Branch, f.Name())
	}
	return "", fmt.Errorf("%w: unexpected response instead of a bundle: %.80q", engine.ErrSandbox, out.line)
}

const forgetScript = inClone + `
sudo -n rm -rf "$dir" || fail "cannot remove $dir"
[ -d "$repo" ] || exit 0
g --git-dir="$repo" worktree prune && g --git-dir="$repo" update-ref -d "$b" || fail "cannot remove branch $branch in the sandbox"
`

func (c Clone) Remove(ctx context.Context) error {
	return c.Box.Script(ctx, nil, io.Discard, forgetScript, c.args()...)
}

func (b Box) RemoveRepo(ctx context.Context, id string) error {
	return b.Script(ctx, nil, io.Discard, `sudo -n rm -rf "$1"`, b.Repo(id))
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
