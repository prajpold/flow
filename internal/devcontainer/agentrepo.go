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

// AgentRepo przenosi commity paczkami (git bundle) przez stdin i stdout. Host
// nie uruchamia Gita w repozytorium agenta i nic z niego nie czyta.
type AgentRepo struct {
	Box *Container
	// I to numer repozytorium w Box.Repos.
	I int
}

func (r AgentRepo) git() gitx.Repo { return r.Box.Repos[r.I].Git }

// maxBundle chroni dysk hosta przed paczką bez końca.
const maxBundle = 4 << 30

// prepareScript zakłada repozytorium od nowa. Opróżnia zawartość katalogu,
// bo sam katalog jest zamontowany.
const prepareScript = `
set -eu
branch=$1 head=$2
in=$(mktemp)
trap 'rm -f "$in"' EXIT
cat >"$in"
find "$gd/" -mindepth 1 -maxdepth 1 -exec rm -rf {} +
export GIT_DIR="$gd" GIT_WORK_TREE="$PWD"
g init -q --template= >/dev/null 2>&1 || fail "git init w kontenerze się nie udał"
g config --unset core.worktree || true
g config user.name "$3"
g config user.email "$4"
g config commit.gpgsign false
g config tag.gpgsign false
mkdir -p "$gd/info"
printf '%s\n' "$5" >"$gd/info/exclude"
g symbolic-ref HEAD refs/heads/flow-empty
g fetch -q --no-tags --no-write-fetch-head "$in" "refs/heads/$branch:refs/heads/$branch"
[ "$(g rev-parse "refs/heads/$branch")" = "$head" ] || fail "branch $branch zmienił się w trakcie przygotowania"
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
	// Przez plik, żeby błąd na hoście nie skasował repozytorium agenta.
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

// unlock usuwa blokadę po agencie zabitym w trakcie pracy Gita.
const unlock = `rm -f "$gd/index.lock" "$gd/HEAD.lock"
`

const leftoversScript = unlock + `
g add -A || fail "git add w kontenerze się nie udał"
if g ls-files -s | grep -q '^160000 '; then
	g reset -q
	fail "agent zostawił w projekcie zagnieżdżone repozytorium Gita, usuń je albo dodaj do .gitignore"
fi
g diff --cached --quiet --ignore-submodules=all && exit 0
g commit -q --no-verify -m "$1" || fail "git commit w kontenerze się nie udał"
`

func (r AgentRepo) CommitLeftovers(ctx context.Context, message string) error {
	return r.Box.script(ctx, r.I, nil, io.Discard, leftoversScript, message)
}

// bundleScript wypisuje linię nagłówka, a po niej paczkę. Gdy agent pracował
// na innym branchu wychodzącym z zadania, jego commity trafiają na branch
// zadania, żeby nie zginęły przy następnym Prepare.
const bundleScript = unlock + `
export GIT_NO_REPLACE_OBJECTS=1
b=refs/heads/$1
tip=$(g rev-parse -q --verify "$b^{commit}") || tip=$2
if [ "$(g symbolic-ref -q HEAD)" != "$b" ] && h=$(g rev-parse -q --verify "HEAD^{commit}") && ! g merge-base --is-ancestor "$h" "$tip"; then
	g merge-base --is-ancestor "$tip" "$h" || fail "agent zostawił na innym branchu commity, które nie wychodzą z brancha zadania"
	g update-ref "$b" "$h" && g symbolic-ref HEAD "$b" || fail "nie udało się przenieść commitów na branch zadania"
	tip=$h
fi
n=$(g rev-list --count "$2..$tip" --) || fail "w repozytorium agenta nie ma commita $2"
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
		return "", fmt.Errorf("%w: nieoczekiwana odpowiedź zamiast paczki: %.80q", engine.ErrContainer, out.line)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return r.git().ImportBundle(ctx, branch, path)
}

// split oddziela pierwszą linię od reszty strumienia.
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
			return 0, errors.New("za długa pierwsza linia")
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
		return 0, errors.New("paczka agenta jest za duża")
	}
	return l.w.Write(p)
}
