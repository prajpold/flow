package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/sandbox"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/tools"
)

type box struct {
	sandbox.Box
	host   tasks
	st     state.State
	task   state.Task
	clones []sandbox.Clone
	env    toolEnv
	envErr error
}

func (b *box) Check(ctx context.Context) error {
	if b.envErr != nil {
		return b.envErr
	}
	return b.Box.Check(ctx)
}

func (b *box) repo(i int) sandbox.Box {
	if i < len(b.env.Repos) {
		return b.With(b.env.Repos[i].Env...)
	}
	return b.Box
}

func (b *box) RunTests(ctx context.Context, runID string, i int, cmd string, out io.Writer) (int, error) {
	return b.repo(i).RunCommand(ctx, runID, b.clones[i].Dir, cmd, out)
}

func (b *box) Shell(ctx context.Context, ports []int, in, out, errOut *os.File) error {
	return b.With(b.env.Claude...).Shell(ctx, b.clones[0].Dir, ports, in, out, errOut)
}

func (b *box) Prepare(ctx context.Context, cfg []config.Repo, log io.Writer) (version string, err error) {
	step := func(format string, args ...any) { fmt.Fprintf(log, format+"\n", args...) }
	var hosts []string
	for _, c := range cfg {
		hosts = append(append(hosts, c.AllowHosts...), tools.Hosts(c.Tools)...)
	}
	slices.Sort(hosts)
	step("Creating sandbox %s", b.Name)
	if err := b.Create(ctx, b.host.limits(b.host.user), slices.Compact(hosts), log); err != nil {
		return "", err
	}
	if err := b.Check(ctx); err != nil {
		return "", err
	}
	if version, err = b.ClaudeVersion(ctx); err != nil {
		return "", err
	}
	step("Claude Code %s", version)
	home, err := b.SaveClaudeHome(ctx)
	if err != nil {
		return "", err
	}
	if err := b.task.Write(state.ClaudeHomeFile, home); err != nil {
		return "", err
	}
	for i, r := range b.st.Repos {
		step("Sending the code of %s", r.Name)
		if err := b.clones[i].Create(ctx, b.st.Branch, r.ImportedCommit, r.BaseBranch); err != nil {
			return "", err
		}
		for _, name := range cfg[i].CopyFiles {
			warning, err := b.host.copyFile(ctx, b.clones[i], r.ID, filepath.Clean(name))
			if err != nil {
				return "", usage("%s: copy_files: %v", r.Name, err)
			}
			if warning != "" {
				step("Note: %s: copy_files: %s", r.Name, warning)
			}
		}
	}
	if err := b.installTools(ctx, cfg, log); err != nil {
		return "", err
	}
	for i, r := range b.st.Repos {
		if cmd := cfg[i].SetupCmd; cmd != "" {
			step("Running setup_cmd of %s", r.Name)
			if err := b.setup(ctx, i, cmd, log); err != nil {
				return "", fmt.Errorf("%s: %w", r.Name, err)
			}
		}
		head, changes, err := b.clones[i].State(ctx)
		if err != nil {
			return "", err
		}
		if head != r.ImportedCommit || len(changes) > 0 {
			return "", usage("%s: setup_cmd changed files that Git tracks or does not ignore: %s; add them to .gitignore or change setup_cmd", r.Name, strings.Join(changes, ", "))
		}
	}
	return version, nil
}

func (b *box) setup(ctx context.Context, i int, cmd string, log io.Writer) error {
	last := &tail{max: 4 << 10}
	code, err := b.repo(i).RunCommand(ctx, rand.Text(), b.clones[i].Dir, cmd, io.MultiWriter(log, last))
	if err == nil && code != 0 {
		err = fmt.Errorf("setup_cmd %q failed (code %d):\n%s", cmd, code, last)
	}
	return err
}

func (b *box) installTools(ctx context.Context, cfg []config.Repo, log io.Writer) error {
	install := tools.Installer{Box: b.Box, Home: b.Home, Log: log}
	if install.Home == "" {
		install.Home = sandbox.Home
	}
	shared := map[string]string{}
	for _, c := range slices.Backward(cfg) {
		maps.Copy(shared, c.Tools)
	}
	if len(shared) == 0 {
		return nil
	}
	env := toolEnv{}
	for i, c := range cfg {
		if len(c.Tools) > 0 {
			fmt.Fprintf(log, "Installing tools of %s\n", b.st.Repos[i].Name)
		}
		if err := install.Install(ctx, c.Tools); err != nil {
			return err
		}
	}
	for _, c := range cfg {
		vars, err := install.Env(ctx, c.Tools)
		if err != nil {
			return err
		}
		r := repoEnv{Env: vars}
		for name, version := range c.Tools {
			if shared[name] != version {
				r.Hint = hint(vars, install.Home)
			}
		}
		env.Repos = append(env.Repos, r)
	}
	var err error
	if env.Claude, err = install.Env(ctx, shared); err != nil {
		return err
	}
	data, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	b.env = env
	return b.task.Write(state.ToolsFile, append(data, '\n'))
}

func hint(vars []string, home string) string {
	var out []string
	for _, v := range vars {
		name, value, _ := strings.Cut(v, "=")
		if name == "PATH" {
			dirs := slices.DeleteFunc(strings.Split(value, ":"), func(dir string) bool { return !strings.HasPrefix(dir, home+"/.flow/") })
			out = append(out, `PATH="`+strings.Join(dirs, ":")+`:$PATH"`)
			continue
		}
		out = append(out, name+"='"+strings.ReplaceAll(value, "'", `'\''`)+"'")
	}
	return strings.Join(out, " ")
}

func (h Host) copyFile(ctx context.Context, clone sandbox.Clone, repoID, name string) (warning string, err error) {
	data, err := h.readFile(repoID, name)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf("%s is not saved in flow, skipped; save it with flow files set", name), nil
	}
	if err != nil {
		return "", err
	}
	return "", clone.WriteFile(ctx, name, bytes.NewReader(data))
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

var _ engine.Sandbox = (*box)(nil)
