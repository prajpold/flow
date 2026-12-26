package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

const (
	sandboxFile = "sandbox.json"
	claudeHome  = "claude-home.tar"

	firstPort    = 20000
	lastPort     = 30000
	PortsPerTask = 100
)

type Sandbox struct {
	Name          string              `json:"name"`
	Memory        string              `json:"memory"`
	CPUs          int                 `json:"cpus"`
	Disk          string              `json:"disk"`
	DockerDisk    string              `json:"docker_disk"`
	Ready         bool                `json:"ready"`
	ClaudeVersion string              `json:"claude_version,omitempty"`
	AllowHosts    map[string][]string `json:"allow_hosts"`
}

func (s Store) root() Task { return Task{Dir: s.Root} }

func (s Store) Sandbox() (sb Sandbox, known bool, err error) {
	data, err := os.ReadFile(s.root().Path(sandboxFile))
	if errors.Is(err, fs.ErrNotExist) {
		return sb, false, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &sb)
	}
	if err == nil && sb.Name == "" {
		err = errors.New("no name")
	}
	if err != nil {
		return sb, false, fmt.Errorf("corrupted file %s: %w", s.root().Path(sandboxFile), err)
	}
	return sb, true, nil
}

func (s Store) SaveSandbox(sb Sandbox) error {
	data, err := json.MarshalIndent(sb, "", "  ")
	if err != nil {
		return err
	}
	return s.root().Write(sandboxFile, append(data, '\n'))
}

func (s Store) ClaudeHome() ([]byte, error) { return os.ReadFile(s.root().Path(claudeHome)) }

func (s Store) SaveClaudeHome(data []byte) error { return s.root().Write(claudeHome, data) }

func (s Store) UseSandbox(ctx context.Context) (*Lock, error) {
	return waitLock(ctx, filepath.Join(s.Root, "sandbox.lock"), syscall.LOCK_SH)
}

func (s Store) OwnSandbox() (*Lock, error) {
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return nil, err
	}
	return tryLock(filepath.Join(s.Root, "sandbox.lock"))
}

func (s Store) LockSetup(ctx context.Context) (*Lock, error) {
	return WaitLock(ctx, filepath.Join(s.Root, "locks", "setup.lock"))
}

func (s Store) ReservePorts(ctx context.Context, save func(base int) error) error {
	lock, err := WaitLock(ctx, filepath.Join(s.Root, "locks", "ports.lock"))
	if err != nil {
		return err
	}
	defer lock.Release()
	slugs, err := s.Slugs()
	if err != nil {
		return err
	}
	used := map[int]bool{}
	for _, slug := range slugs {
		if st, err := s.Task(slug).Load(); err == nil {
			used[st.PortBase] = true
		}
	}
	for base := firstPort; base < lastPort; base += PortsPerTask {
		if !used[base] {
			return save(base)
		}
	}
	return errors.New("all ports are taken by tasks, remove finished ones with: flow clean")
}
