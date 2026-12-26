package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/tools"
)

const (
	openspecWait = 3 * time.Minute
	maxResult    = 4 << 20
)

var openspecNode = map[string]string{"node": openspec.NodeVersion}

func OpenSpecHosts() []string { return append(tools.Hosts(openspecNode), "registry.npmjs.org:443") }

const installOpenSpec = `
d=$HOME/.flow/tools/openspec
[ "$(cat "$d/version" 2>/dev/null)" != "$1 $2" ] || exit 0
r=$HOME/.flow/mise
node=$(MISE_DATA_DIR="$r/data" MISE_CONFIG_DIR="$r/config" MISE_GLOBAL_CONFIG_FILE="$r/config/none.toml" MISE_SYSTEM_CONFIG_FILE="$r/config/none.toml" "$r/mise" -C "$r/config" where node@"$2") || exit 1
rm -rf "$d" && mkdir -p "$d/bin" && cd "$d" || exit 1
PATH=$node/bin:$PATH
export PATH OPENSPEC_TELEMETRY=0 npm_config_cache="$TMPDIR/npm"
npm install --prefix "$d" --ignore-scripts --no-audit --no-fund --no-save "@fission-ai/openspec@$1" </dev/null || exit 1
cat >"$d/bin/openspec" <<END
#!/bin/sh
export OPENSPEC_TELEMETRY=0 NO_COLOR=1 HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9 http_proxy=http://127.0.0.1:9 https_proxy=http://127.0.0.1:9
unset NODE_OPTIONS NODE_PATH
PATH="$node/bin:\$PATH"
export PATH
exec "$node/bin/node" "$d/node_modules/@fission-ai/openspec/bin/openspec.js" "\$@"
END
chmod 755 "$d/bin/openspec" && [ "$("$d/bin/openspec" --version 2>/dev/null)" = "$1" ] || { echo "OpenSpec $1 does not start" >&2; exit 1; }
rm -rf "$TMPDIR/npm"
echo "$1 $2" >"$d/version"
`

func (b Box) InstallOpenSpec(ctx context.Context, log io.Writer) error {
	var version bytes.Buffer
	if err := b.Script(ctx, nil, &capped{w: &version, left: 256}, `cat "$HOME/.flow/tools/openspec/version" 2>/dev/null || true`); err != nil {
		return err
	}
	if strings.TrimSpace(version.String()) == openspec.Version+" "+openspec.NodeVersion {
		return nil
	}
	fmt.Fprintf(log, "Installing OpenSpec %s\n", openspec.Version)
	install := tools.Installer{Box: b, Home: b.HomeDir(), Log: log}
	if err := install.Install(ctx, openspecNode); err != nil {
		return err
	}
	return install.Run(ctx, "OpenSpec", installOpenSpec, openspec.Version, openspec.NodeVersion)
}

const useOpenSpec = `
openspec=$HOME/.flow/tools/openspec/bin/openspec
[ -x "$openspec" ] || fail "OpenSpec is missing in the sandbox, run: flow sandbox reset"
`

const checkPlanScript = useOpenSpec + `
d=$t/plan-check
rm -rf "$d" && mkdir -p "$d" && cd "$d" && tar -xf - || fail "cannot prepare the check of the plan"
"$openspec" validate "$1" --strict --json </dev/null
printf '\0'
"$openspec" archive "$1" --yes --json </dev/null
cd "$HOME" && rm -rf "$d"
exit 0
`

func pack(files map[string]string) (io.Reader, error) {
	out := &bytes.Buffer{}
	err := packTo(out, files)
	_, _ = out.Write(make([]byte, 1024))
	return out, err
}

func packTo(out io.Writer, files map[string]string) error {
	w := tar.NewWriter(out)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			return err
		}
		if _, err := io.WriteString(w, files[name]); err != nil {
			return err
		}
	}
	return w.Flush()
}

func (b Box) CheckChange(ctx context.Context, change string, files map[string]string) ([]string, error) {
	in, err := pack(files)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, openspecWait)
	defer cancel()
	var out bytes.Buffer
	if err := b.Script(ctx, in, &capped{w: &out, left: maxResult}, checkPlanScript, change); err != nil {
		return nil, err
	}
	validate, archive, _ := bytes.Cut(out.Bytes(), []byte{0})
	problems, err := openspec.Problems(validate, archive)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", engine.ErrSandbox, err)
	}
	return problems, nil
}

const guideScript = useOpenSpec + `
d=$t/plan-check
rm -rf "$d" && mkdir -p "$d" && cd "$d" && tar -xf - && mkdir -p openspec || fail "cannot prepare the instructions for the plan"
"$openspec" new change "$1" --json </dev/null >"$d/out" || { cat "$d/out" >&2; fail "OpenSpec cannot start the change $1"; }
change=$1
shift
for name in "$@"; do
	"$openspec" instructions "$name" --change "$change" --json </dev/null
	printf '\0'
done
cd "$HOME" && rm -rf "$d"
`

func (b Box) Guides(ctx context.Context, change string, files map[string]string) ([]openspec.Guide, error) {
	in, err := pack(files)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, openspecWait)
	defer cancel()
	var out bytes.Buffer
	if err := b.Script(ctx, in, &capped{w: &out, left: maxResult}, guideScript, append([]string{change}, openspec.Artifacts...)...); err != nil {
		return nil, err
	}
	guides, err := openspec.Guides(bytes.Split(out.Bytes(), []byte{0}))
	if err != nil {
		err = fmt.Errorf("%w: %v", engine.ErrSandbox, err)
	}
	return guides, err
}

const skillsScript = useOpenSpec + `
d=$t/skills
rm -rf "$d" && mkdir -p "$d/home" "$d/project" && cd "$d/project" || fail "cannot prepare the OpenSpec skills"
export HOME="$d/home" XDG_CONFIG_HOME="$d/home/.config" XDG_DATA_HOME="$d/home/.local"
{
	"$openspec" config set profile custom && "$openspec" config set workflows '["apply","verify"]' &&
		"$openspec" init --tools claude --scope project --profile custom .
} </dev/null >"$d/log" 2>&1 || { tail -c 1000 "$d/log" >&2; fail "OpenSpec cannot create its skills"; }
for name in "$@"; do
	cat ".claude/skills/$name/SKILL.md" || fail "OpenSpec did not create the skill $name"
	printf '\0'
done
rm -rf "$d"
`

func (b Box) OpenSpecSkills(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, openspecWait)
	defer cancel()
	names := []string{openspec.ApplySkill, openspec.VerifySkill}
	var out bytes.Buffer
	if err := b.Script(ctx, nil, &capped{w: &out, left: maxResult}, skillsScript, names...); err != nil {
		return nil, err
	}
	parts := strings.Split(out.String(), "\x00")
	skills := map[string]string{}
	for i, name := range names {
		if i >= len(parts) {
			return nil, fmt.Errorf("%w: OpenSpec did not create the skill %s", engine.ErrSandbox, name)
		}
		text, err := openspec.Skill(name, parts[i])
		if err != nil {
			return nil, fmt.Errorf("%w: %v", engine.ErrSandbox, err)
		}
		skills[name] = text
	}
	return skills, nil
}

func (b Box) WithSkills(home []byte, skills map[string]string) ([]byte, error) {
	files := map[string]string{}
	for name, text := range skills {
		files["skills/"+name+"/SKILL.md"] = text
	}
	var out bytes.Buffer
	if err := packTo(&out, files); err != nil {
		return nil, err
	}
	return append(out.Bytes(), home...), nil
}

const enterChange = `
for p in openspec openspec/changes openspec/changes/archive openspec/specs; do
	[ ! -L "$p" ] || fail "$p in $dir is a symbolic link"
done
`

const writeChangeScript = enterClone + enterChange + `
rm -rf -- "$1" && mkdir -p -- "$1" && tar -xf - -C "$1" || fail "cannot write $1 in $dir"
g add -A -f -- "$1" || fail "git add failed in $dir"
g diff --cached --quiet --ignore-submodules=all -- "$1" && exit 0
g commit -q --no-verify -m "$2" -- "$1" || fail "git commit failed in $dir"
`

func (c Clone) WriteFiles(ctx context.Context, dir string, files map[string]string, message string) error {
	in, err := pack(files)
	if err != nil {
		return err
	}
	return c.Box.Script(ctx, in, io.Discard, writeChangeScript, c.args(dir, message)...)
}

const archiveScript = enterClone + enterChange + useOpenSpec + `
[ -z "$(g status --porcelain --untracked-files=all)" ] || fail "uncommitted changes in $dir"
if "$openspec" archive "$1" --yes --json </dev/null; then
	g add -A -f -- openspec && g commit -q --no-verify -m "$2" && exit 0
fi
g reset -q --hard HEAD && g clean -fdq -- openspec || fail "cannot undo the failed archiving in $dir"
`

func (c Clone) ArchiveChange(ctx context.Context, change, message string) (problem string, err error) {
	ctx, cancel := context.WithTimeout(ctx, openspecWait)
	defer cancel()
	var out bytes.Buffer
	if err := c.Box.Script(ctx, nil, &capped{w: &out, left: maxResult}, archiveScript, c.args(change, message)...); err != nil {
		return "", err
	}
	if _, problem, err = openspec.Archived(out.Bytes()); err != nil {
		return err.Error(), nil
	}
	return problem, nil
}

const readFileScript = enterClone + `
[ -f "$1" ] && [ ! -L "$1" ] && head -c 262144 -- "$1" || true
`

func (c Clone) ReadFile(ctx context.Context, name string) (string, error) {
	var out bytes.Buffer
	err := c.Box.Script(ctx, nil, &capped{w: &out, left: 1 << 20}, readFileScript, c.args(name)...)
	return out.String(), err
}
