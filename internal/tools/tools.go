package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	miseVersion    = "2026.12.17"
	installTimeout = 5 * time.Minute
	envTimeout     = time.Minute
	maxEnv         = 256 << 10
)

type Box interface {
	Exec(ctx context.Context, runID, script string, args []string, in io.Reader, out, errOut io.Writer) (exitCode int, err error)
	Script(ctx context.Context, in io.Reader, out io.Writer, script string, args ...string) error
}

type Installer struct {
	Box     Box
	Home    string
	Log     io.Writer
	Timeout time.Duration
}

var (
	toolName    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	toolVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func Validate(tools map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(tools)) {
		if !toolName.MatchString(name) {
			return fmt.Errorf("bad tool name %q", name)
		}
		if version := tools[name]; !toolVersion.MatchString(version) || version == "system" {
			return fmt.Errorf("bad version %q of %s, use for example \"22\"", version, name)
		}
	}
	return nil
}

func list(tools map[string]string) ([]string, error) {
	if err := Validate(tools); err != nil {
		return nil, err
	}
	var specs []string
	for _, name := range slices.Sorted(maps.Keys(tools)) {
		specs = append(specs, name+"@"+tools[name])
	}
	return specs, nil
}

var miseHosts = []string{
	"github.com:443", "api.github.com:443", "objects.githubusercontent.com:443", "release-assets.githubusercontent.com:443",
	"mise-versions.jdx.dev:443",
}

var toolHosts = map[string][]string{
	"node":   {"nodejs.org:443"},
	"java":   {"mise-java.jdx.dev:443", "download.java.net:443", "download.oracle.com:443", "api.adoptium.net:443", "cdn.azul.com:443", "corretto.aws:443"},
	"go":     {"go.dev:443", "dl.google.com:443"},
	"ruby":   {"cache.ruby-lang.org:443"},
	"gradle": {"services.gradle.org:443", "downloads.gradle.org:443"},
	"maven":  {"archive.apache.org:443", "dlcdn.apache.org:443"},
}

func Hosts(tools map[string]string) []string {
	if len(tools) == 0 {
		return nil
	}
	hosts := slices.Clone(miseHosts)
	for _, name := range slices.Sorted(maps.Keys(tools)) {
		hosts = append(hosts, toolHosts[name]...)
	}
	return hosts
}

const miseEnv = `
r=$HOME/.flow/mise
mkdir -p "$r/config" && cd "$r/config" || exit 1
export MISE_DATA_DIR="$r/data" MISE_CACHE_DIR="$r/cache" MISE_STATE_DIR="$r/state" MISE_CONFIG_DIR="$r/config" MISE_YES=1
export MISE_GLOBAL_CONFIG_FILE="$r/config/none.toml" MISE_SYSTEM_CONFIG_FILE="$r/config/none.toml"
`

const setupScript = miseEnv + `
[ ! -x "$r/mise" ] || exit 0
case $(uname -m) in
x86_64) arch=x64 sum=ac8c8d3859655706a4c3961d36371f81f6fed945150c87162c17050894783db8 ;;
aarch64|arm64) arch=arm64 sum=c1a0fa92aa8002c79511d26115eefe2663451b315323ba7107631e388d30f9ec ;;
*) echo "no mise for this processor" >&2; exit 1 ;;
esac
curl -fsSL --retry 2 -o "$r/mise.part" "https://github.com/jdx/mise/releases/download/v$1/mise-v$1-linux-$arch" || exit 1
echo "$sum  $r/mise.part" | sha256sum -c - >/dev/null || { echo "mise has a wrong checksum" >&2; exit 1; }
chmod 755 "$r/mise.part" && mv "$r/mise.part" "$r/mise"
`

const installScript = miseEnv + `
exec "$r/mise" install "$1" </dev/null
`

const envScript = miseEnv + `
export MISE_OFFLINE=1 MISE_AUTO_INSTALL=0
exec "$r/mise" env --json "$@" </dev/null
`

func (i Installer) Install(ctx context.Context, tools map[string]string) error {
	specs, err := list(tools)
	if err != nil || len(specs) == 0 {
		return err
	}
	if err := i.twice(ctx, "mise", setupScript, miseVersion); err != nil {
		return err
	}
	for _, spec := range specs {
		if err := i.twice(ctx, spec, installScript, spec); err != nil {
			return err
		}
	}
	return nil
}

func (i Installer) Run(ctx context.Context, name, script string, args ...string) error {
	return i.twice(ctx, name, script, args...)
}

func (i Installer) twice(ctx context.Context, name, script string, args ...string) error {
	log := &tail{max: 4 << 10}
	out := io.Writer(log)
	if i.Log != nil {
		out = io.MultiWriter(log, i.Log)
	}
	err := i.install(ctx, out, script, args)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(out, "flow: %v, trying again\n", err)
		err = i.install(ctx, out, script, args)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("installing %s: %w\n%s", name, err, log)
	}
	return nil
}

func (i Installer) install(ctx context.Context, out io.Writer, script string, args []string) error {
	limit := i.Timeout
	if limit == 0 {
		limit = installTimeout
	}
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	code, err := i.Box.Exec(limited, rand.Text(), "exec 2>&1\n"+script, args, nil, out, out)
	switch {
	case limited.Err() != nil && ctx.Err() == nil:
		return fmt.Errorf("no result within %s", limit)
	case err != nil:
		return err
	case code != 0:
		return fmt.Errorf("exit code %d", code)
	}
	return nil
}

func (i Installer) Env(ctx context.Context, tools map[string]string) ([]string, error) {
	specs, err := list(tools)
	if err != nil || len(specs) == 0 {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, envTimeout)
	defer cancel()
	out := &tail{max: maxEnv}
	if err := i.Box.Script(ctx, nil, out, envScript, specs...); err != nil {
		return nil, fmt.Errorf("mise env: %w", err)
	}
	return parseEnv(out.data, i.Home+"/.flow/mise/data/installs/")
}

func parseEnv(data []byte, root string) ([]string, error) {
	var vars map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(data), &vars); err != nil {
		return nil, fmt.Errorf("mise env returned a wrong result: %w", err)
	}
	installed := false
	var dirs []string
	for _, dir := range filepath.SplitList(vars["PATH"]) {
		if dir == filepath.Clean(dir) && filepath.IsAbs(dir) {
			installed = installed || strings.HasPrefix(dir, root)
			dirs = append(dirs, dir)
		}
	}
	if !installed {
		return nil, errors.New("the tools are not installed")
	}
	env := []string{"PATH=" + strings.Join(dirs, ":")}
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		value := vars[name]
		if envName.MatchString(name) && !strings.ContainsRune(value, 0) && !reserved(name) {
			env = append(env, name+"="+value)
		}
	}
	return env, nil
}

func reserved(name string) bool {
	switch name {
	case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "LANG", "IFS", "ENV", "BASH_ENV":
		return true
	}
	for _, prefix := range []string{"ANTHROPIC_", "CLAUDE_", "FLOW_", "MISE_", "__MISE_", "GIT_", "GH_", "GITHUB_", "LD_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

type tail struct {
	max  int
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if extra := len(t.data) - t.max; extra > 0 {
		t.data = append(t.data[:0], t.data[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(strings.ToValidUTF8(string(t.data), "")) }
