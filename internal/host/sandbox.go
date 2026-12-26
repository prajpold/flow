package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/sandbox"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/tools"
)

const (
	loginTask = "login"
	ownHosts  = "flow"
)

func (h Host) sandboxName() string {
	if h.Sandbox != "" {
		return h.Sandbox
	}
	return "flow"
}

func (h Host) box(task string, port int) sandbox.Box {
	b := sandbox.Box{CLI: h.Sbx, Name: h.sandboxName(), Task: task, Port: port}
	if h.BoxHome != nil {
		b.Home = h.BoxHome(b.Name)
	}
	return b
}

func limits(u config.User) sandbox.Limits {
	s := u.Sandbox
	return sandbox.Limits{Memory: s.Memory, CPUs: s.CPUs, Disk: s.Disk, DockerDisk: s.DockerDisk, Timeout: time.Duration(u.Timeouts.Setup)}
}

func (h Host) Use(ctx context.Context) (leave func() error, err error) {
	lock, err := h.Store().UseSandbox(ctx)
	if err != nil {
		return nil, err
	}
	return func() error {
		lock.Release()
		own, err := h.Store().OwnSandbox()
		if err != nil || own == nil {
			return err
		}
		defer own.Release()
		if _, known, err := h.Store().Sandbox(); err != nil || !known {
			return err
		}
		return h.box("", 0).Stop(context.WithoutCancel(ctx))
	}, nil
}

func (h Host) Setup(ctx context.Context) (release func(), err error) {
	lock, err := h.Store().LockSetup(ctx)
	if err != nil {
		return nil, err
	}
	return lock.Release, nil
}

func (h Host) known(ctx context.Context) (info state.Sandbox, found bool, err error) {
	b := h.box("", 0)
	info, known, err := h.Store().Sandbox()
	if err != nil {
		return info, false, err
	}
	if known && info.Name != b.Name {
		return info, false, fmt.Errorf("flow uses the sandbox %s, not %s", info.Name, b.Name)
	}
	if found, err = b.Exists(ctx); err != nil {
		return info, false, err
	}
	if found && !known {
		return info, false, usage("there is already a sandbox named %s that flow did not create; flow does not touch it, remove it yourself with: sbx rm %s", b.Name, b.Name)
	}
	return info, found, nil
}

func (h Host) ensure(ctx context.Context, user config.User, slug string, log io.Writer) (state.Sandbox, error) {
	info, found, err := h.known(ctx)
	if err != nil || found && info.Ready {
		return info, err
	}
	if info.Ready {
		open, err := h.open()
		if err != nil {
			return info, err
		}
		for _, st := range open {
			if st.Slug != slug {
				return info, usage("the sandbox %s is gone, build it again with its tasks: flow sandbox reset", info.Name)
			}
		}
	}
	return h.create(ctx, user, log)
}

func (h Host) create(ctx context.Context, user config.User, log io.Writer) (info state.Sandbox, err error) {
	b, s := h.box("", 0), user.Sandbox
	info = state.Sandbox{Name: b.Name, Memory: s.Memory, CPUs: s.CPUs, Disk: s.Disk, DockerDisk: s.DockerDisk, AllowHosts: map[string][]string{}}
	if err := h.Store().SaveSandbox(info); err != nil {
		return info, err
	}
	if err := b.Delete(ctx); err != nil {
		return info, err
	}
	fmt.Fprintf(log, "Creating sandbox %s\n", b.Name)
	if err := b.Create(ctx, limits(user), log); err != nil {
		return info, err
	}
	if err := b.Check(ctx); err != nil {
		return info, err
	}
	if info.ClaudeVersion, err = b.ClaudeVersion(ctx); err != nil {
		return info, err
	}
	fmt.Fprintf(log, "Claude Code %s\n", info.ClaudeVersion)
	home, err := b.SaveClaudeHome(ctx)
	if err != nil {
		return info, err
	}
	if err := h.Store().SaveClaudeHome(home); err != nil {
		return info, err
	}
	info.Ready = true
	return info, h.Store().SaveSandbox(info)
}

func (h Host) allow(ctx context.Context, info state.Sandbox, repos []state.Repo, cfg []config.Repo) error {
	allowed := map[string]bool{}
	for _, hosts := range info.AllowHosts {
		for _, host := range hosts {
			allowed[host] = true
		}
	}
	var fresh []string
	need := func(id string, hosts []string) {
		for _, host := range hosts {
			if !slices.Contains(info.AllowHosts[id], host) {
				info.AllowHosts[id] = append(info.AllowHosts[id], host)
			}
			if !allowed[host] {
				allowed[host], fresh = true, append(fresh, host)
			}
		}
	}
	need(ownHosts, sandbox.OpenSpecHosts())
	for i, c := range cfg {
		need(repos[i].ID, append(slices.Clone(c.AllowHosts), tools.Hosts(c.Tools)...))
	}
	slices.Sort(fresh)
	if err := h.box("", 0).Allow(ctx, fresh); err != nil {
		return err
	}
	return h.Store().SaveSandbox(info)
}

func (h Host) forget(ctx context.Context, repoID string) (err error) {
	leave, err := h.Use(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, leave()) }()
	release, err := h.Setup(ctx)
	if err != nil {
		return err
	}
	defer release()
	if _, known, err := h.Store().Sandbox(); err != nil || !known {
		return err
	}
	info, found, err := h.known(ctx)
	if err != nil || !found || !info.Ready {
		return err
	}
	if err := h.box("", 0).RemoveRepo(ctx, repoID); err != nil {
		return err
	}
	old := info.AllowHosts[repoID]
	delete(info.AllowHosts, repoID)
	for _, host := range old {
		if !slices.ContainsFunc(slices.Collect(maps.Values(info.AllowHosts)), func(l []string) bool { return slices.Contains(l, host) }) {
			if err := h.box("", 0).Disallow(ctx, host); err != nil {
				return err
			}
		}
	}
	return h.Store().SaveSandbox(info)
}

func (h Host) open() (out []state.State, err error) {
	states, err := h.Store().States()
	for _, st := range states {
		if st.PortBase != 0 {
			out = append(out, st)
		}
	}
	return out, err
}

type SandboxStatus struct {
	Info    state.Sandbox
	Found   bool
	State   string
	Changed bool
	Free    uint64
	Tasks   []state.State
	Working []string
}

func (h Host) SandboxStatus(ctx context.Context) (s SandboxStatus, err error) {
	user, err := h.Config()
	if err != nil {
		return s, err
	}
	if s.Info, s.Found, err = h.known(ctx); err != nil {
		return s, err
	}
	if s.Tasks, err = h.open(); err != nil {
		return s, err
	}
	if s.Working, err = h.working(); err != nil || !s.Found {
		return s, err
	}
	i, u := s.Info, user.Sandbox
	s.Changed = i.Memory != u.Memory || i.CPUs != u.CPUs || i.Disk != u.Disk || i.DockerDisk != u.DockerDisk
	list, err := h.Sbx.List(ctx)
	if err != nil {
		return s, err
	}
	for _, box := range list {
		if box.Name != s.Info.Name {
			continue
		}
		s.State = box.Status
		if !box.Stopped() {
			s.Free, err = h.box("", 0).Free(ctx)
		}
	}
	return s, err
}

func (h Host) working() (out []string, err error) {
	open, err := h.open()
	if err != nil {
		return nil, err
	}
	for _, st := range open {
		_, held, err := h.Store().LockOwner(st.Slug)
		if err != nil {
			return nil, err
		}
		if held {
			out = append(out, st.Slug)
		}
	}
	return out, nil
}

func (h Host) own() (*state.Lock, error) {
	lock, err := h.Store().OwnSandbox()
	if err != nil || lock != nil {
		return lock, err
	}
	names, err := h.working()
	if err != nil {
		return nil, err
	}
	who := "flow login or flow repo remove"
	if len(names) > 0 {
		who = strings.Join(names, ", ")
	}
	return nil, usage("the sandbox is in use by: %s; interrupt a task with flow cancel --task <slug>", who)
}

func (h Host) StopSandbox(ctx context.Context) error {
	lock, err := h.own()
	if err != nil {
		return err
	}
	defer lock.Release()
	if _, _, err := h.known(ctx); err != nil {
		return err
	}
	return h.box("", 0).Stop(ctx)
}

func (h Host) ResetSandbox(ctx context.Context, force bool, log io.Writer) (err error) {
	user, err := h.Config()
	if err != nil {
		return err
	}
	own, err := h.own()
	if err != nil {
		return err
	}
	defer own.Release()
	release, err := h.Setup(ctx)
	if err != nil {
		return err
	}
	defer release()
	info, found, err := h.known(ctx)
	if err != nil {
		return err
	}
	open, err := h.open()
	if err != nil {
		return err
	}
	for _, st := range open {
		lock, err := h.Store().Lock(st.Slug)
		if err != nil {
			return fmt.Errorf("%s: %w", st.Slug, err)
		}
		defer lock.Release()
	}
	if err := h.Sbx.Check(ctx); err != nil {
		return err
	}
	all := tasks{Host: h, user: user}
	if found && !force {
		if lost := all.unsaved(ctx, info, open); len(lost) > 0 {
			return usage("work that is only in the sandbox would be lost:\n  %s\nSave it with flow verify or flow resume, or drop it with: flow sandbox reset --force", strings.Join(lost, "\n  "))
		}
	}
	defer func() { err = errors.Join(err, h.box("", 0).Stop(ctx)) }()
	if _, err := h.create(ctx, user, log); err != nil {
		return err
	}
	var failed []error
	for _, st := range open {
		if ctx.Err() != nil {
			return errors.Join(append(failed, ctx.Err())...)
		}
		fmt.Fprintf(log, "\nRebuilding task %s\n", st.Slug)
		if err := all.rebuild(ctx, st, log); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", st.Slug, err))
		}
	}
	return errors.Join(failed...)
}

func (h tasks) unsaved(ctx context.Context, info state.Sandbox, open []state.State) (lost []string) {
	for _, st := range open {
		if st.Abandoned || st.ClaudeVersion == "" && st.Phase == state.Idle && st.Round == 1 {
			continue
		}
		for i, clone := range h.task(st).clones {
			r := st.Repos[i]
			w, err := clone.State(ctx, r.ImportedCommit)
			what := ""
			switch {
			case err != nil:
				what = fmt.Sprintf("cannot be checked: %v", err)
			case len(w.Changes) > 0:
				what = "uncommitted changes in " + strings.Join(w.Changes[:min(len(w.Changes), 5)], ", ")
			case w.Head != r.ImportedCommit || !w.OnBranch:
				what = "commits that flow did not import"
			}
			if what != "" {
				lost = append(lost, fmt.Sprintf("%s, %s: %s", st.Slug, r.Name, what))
			}
		}
	}
	return lost
}

func (h tasks) rebuild(ctx context.Context, st state.State, log io.Writer) error {
	b := h.task(st)
	cfg := make([]config.Repo, len(st.Repos))
	if st.Unfinished() {
		for i, r := range st.Repos {
			data, err := b.task.Read(state.ConfigPath(r.ID))
			if err != nil {
				return err
			}
			if cfg[i], err = config.ParseRepo([]byte(data)); err != nil {
				return err
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(h.user.Timeouts.Setup))
	defer cancel()
	info, _, err := h.known(ctx)
	if err != nil {
		return err
	}
	return errors.Join(b.fill(ctx, info, cfg, log), b.End(ctx))
}
