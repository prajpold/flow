package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/box"
)

const (
	root     = "/opt/flow-tools"
	basePath = "/usr/local/bin:/usr/bin:/bin"

	installTimeout = 5 * time.Minute
	envTimeout     = time.Minute
	lockPoll       = 200 * time.Millisecond
	maxEnv         = 256 << 10
)

type Installer struct {
	User interface {
		Script(ctx context.Context, in io.Reader, out io.Writer, script string, args ...string) error
		KillAll(ctx context.Context) error
	}
	Lock    string
	Log     io.Writer
	Timeout time.Duration
}

func New(lock string, log io.Writer) Installer {
	return Installer{User: box.Installer(), Lock: lock, Log: log, Timeout: installTimeout}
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

const miseEnv = `
umask 022
mkdir -p tmp || fail "cannot write to $HOME"
export MISE_DATA_DIR="$HOME/data" MISE_CACHE_DIR="$HOME/cache" MISE_STATE_DIR="$HOME/state" MISE_CONFIG_DIR="$HOME/config" MISE_YES=1
`

const installScript = miseEnv + `
rm -rf tmp/* config
exec mise install "$@" </dev/null 2>&1
`

const envScript = miseEnv + `
export MISE_OFFLINE=1 MISE_AUTO_INSTALL=0
exec mise env --json "$@" </dev/null
`

func (i Installer) Install(ctx context.Context, tools map[string]string) error {
	specs, err := list(tools)
	if err != nil || len(specs) == 0 {
		return err
	}
	unlock, err := lockFile(ctx, i.Lock)
	if err != nil {
		return err
	}
	defer unlock()
	for _, spec := range specs {
		log := &tail{max: 4 << 10}
		out := io.Writer(log)
		if i.Log != nil {
			out = io.MultiWriter(log, i.Log)
		}
		if err = i.install(ctx, out, spec); err != nil && ctx.Err() == nil {
			fmt.Fprintf(out, "flow: %v, trying again\n", err)
			err = i.install(ctx, out, spec)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("installing %s: %w\n%s", spec, err, log)
		}
	}
	return nil
}

func (i Installer) install(ctx context.Context, out io.Writer, spec string) error {
	limited, cancel := context.WithTimeout(ctx, i.Timeout)
	defer cancel()
	err := i.User.Script(limited, nil, out, installScript, spec)
	if limited.Err() != nil && ctx.Err() == nil {
		err = fmt.Errorf("no result within %s", i.Timeout)
	}
	return errors.Join(err, i.User.KillAll(ctx))
}

func (i Installer) Env(ctx context.Context, tools map[string]string) ([]string, error) {
	specs, err := list(tools)
	if err != nil || len(specs) == 0 {
		return nil, err
	}
	unlock, err := lockFile(ctx, i.Lock)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, envTimeout)
	defer cancel()
	out := &tail{max: maxEnv}
	if err := i.User.Script(ctx, nil, out, envScript, specs...); err != nil {
		return nil, fmt.Errorf("mise env: %w", err)
	}
	return parseEnv(out.data)
}

func parseEnv(data []byte) ([]string, error) {
	var vars map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(data), &vars); err != nil {
		return nil, fmt.Errorf("mise env returned a wrong result: %w", err)
	}
	var dirs []string
	for _, dir := range filepath.SplitList(vars["PATH"]) {
		if dir == filepath.Clean(dir) && strings.HasPrefix(dir, root+"/data/installs/") {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		return nil, errors.New("the tools are not installed")
	}
	env := []string{"PATH=" + strings.Join(dirs, ":") + ":" + basePath}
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

func lockFile(ctx context.Context, path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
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
