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
	"github.com/prajpold/flow/internal/openspec"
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
	if info, found, err := b.host.known(ctx); err != nil {
		return err
	} else if !found || !info.Ready {
		return fmt.Errorf("%w: the sandbox %s is gone, build it again with its tasks: flow sandbox reset", engine.ErrSandbox, b.Name)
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
	info, err := b.host.ensure(ctx, b.host.user, b.st.Slug, log)
	if err != nil {
		return "", err
	}
	if err := b.Check(ctx); err != nil {
		return "", err
	}
	free, err := b.Free(ctx)
	if err != nil {
		return "", err
	}
	if free < noDisk {
		return "", usage("only %d GB of disk space is free in the sandbox, remove finished tasks with flow clean or build it again with flow sandbox reset", free>>30)
	}
	if free < lowDisk {
		fmt.Fprintf(log, "Note: only %d GB of disk space is free in the sandbox\n", free>>30)
	}
	return info.ClaudeVersion, b.fill(ctx, info, cfg, log)
}

func (b *box) fill(ctx context.Context, info state.Sandbox, cfg []config.Repo, log io.Writer) error {
	step := func(format string, args ...any) { fmt.Fprintf(log, format+"\n", args...) }
	if err := b.host.allow(ctx, info, b.st.Repos, cfg); err != nil {
		return err
	}
	for i, r := range b.st.Repos {
		step("Sending the code of %s", r.Name)
		if err := b.clones[i].Create(ctx, r.ImportedCommit, r.BaseBranch); err != nil {
			return err
		}
		for _, name := range cfg[i].CopyFiles {
			warning, err := b.host.copyFile(ctx, b.clones[i], r.ID, filepath.Clean(name))
			if err != nil {
				return usage("%s: copy_files: %v", r.Name, err)
			}
			if warning != "" {
				step("Note: %s: copy_files: %s", r.Name, warning)
			}
		}
	}
	if err := b.installTools(ctx, cfg, log); err != nil {
		return err
	}
	if err := b.installOpenSpec(ctx, log); err != nil {
		return err
	}
	for i, r := range b.st.Repos {
		if cmd := cfg[i].SetupCmd; cmd != "" {
			step("Running setup_cmd of %s", r.Name)
			if err := b.setup(ctx, i, cmd, log); err != nil {
				return fmt.Errorf("%s: %w", r.Name, err)
			}
		}
		w, err := b.clones[i].State(ctx, r.ImportedCommit)
		if err != nil {
			return err
		}
		if w.Head != r.ImportedCommit || !w.OnBranch || len(w.Changes) > 0 {
			return usage("%s: setup_cmd changed files that Git tracks or does not ignore: %s; add them to .gitignore or change setup_cmd", r.Name, strings.Join(append(w.Commits, w.Changes...), ", "))
		}
	}
	return nil
}

func (b *box) Remove(ctx context.Context) error {
	if _, found, err := b.host.known(ctx); err != nil || !found {
		return err
	}
	if err := b.End(ctx); err != nil {
		return err
	}
	for _, clone := range b.clones {
		if err := clone.Remove(ctx); err != nil {
			return err
		}
	}
	return b.Box.Remove(ctx)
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

func (b *box) installOpenSpec(ctx context.Context, log io.Writer) error {
	if err := b.InstallOpenSpec(ctx, log); err != nil {
		return err
	}
	saved, err := b.host.Store().Skills(openspec.Version)
	if err != nil || saved != nil {
		return err
	}
	skills, err := b.OpenSpecSkills(ctx)
	if err != nil {
		return err
	}
	return b.host.Store().SaveSkills(openspec.Version, skills)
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
