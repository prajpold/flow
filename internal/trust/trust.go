package trust

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/state"
)

type Store struct {
	Dir       string
	Workspace string
	Main      bool
}

var ErrNoContainer = errors.New("no container configuration, add .devcontainer/devcontainer.json")

const approvedFile = "approved.json"

type approved struct {
	Fingerprint string   `json:"fingerprint"`
	Files       Snapshot `json:"files"`
}

func (s Snapshot) Fingerprint() string {
	h := sha256.New()
	part := func(b []byte) {
		_ = binary.Write(h, binary.BigEndian, uint64(len(b)))
		h.Write(b)
	}
	for _, name := range s.names() {
		f := s[name]
		part([]byte(name))
		part(fmt.Append(nil, f.Exec))
		part(f.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s Store) Files() (Snapshot, error) { return collect(s.Workspace) }

func (s Store) Verify(files Snapshot) (hash string, err error) {
	if name, _ := files.Devcontainer(); s.Main && name == "" {
		return "", fmt.Errorf("%w (%v)", engine.ErrUntrusted, ErrNoContainer)
	}
	hash = files.Fingerprint()
	ok, err := s.Approved(hash)
	if err != nil {
		return "", err
	}
	if ok == nil {
		return "", engine.ErrUntrusted
	}
	return hash, nil
}

func (s Store) Approved(hash string) (Snapshot, error) {
	if hash == "" || strings.Trim(hash, "0123456789abcdef") != "" {
		return nil, nil
	}
	path := filepath.Join(s.Dir, hash, approvedFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var a approved
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, fmt.Errorf("corrupted file %s: %w", path, err)
	}
	if a.Files.Fingerprint() != hash {
		return nil, fmt.Errorf("corrupted file %s: the fingerprint does not match the content", path)
	}
	return a.Files, nil
}

func (s Store) Latest() (Snapshot, error) {
	files, err := filepath.Glob(filepath.Join(s.Dir, "*", approvedFile))
	if err != nil {
		return nil, err
	}
	var hash string
	var newest time.Time
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			return nil, err
		}
		if info.ModTime().After(newest) {
			newest, hash = info.ModTime(), filepath.Base(filepath.Dir(f))
		}
	}
	return s.Approved(hash)
}

func (s Store) Approve(files Snapshot) (hash string, err error) {
	hash = files.Fingerprint()
	data, err := json.Marshal(approved{Fingerprint: hash, Files: files})
	if err != nil {
		return "", err
	}
	return hash, state.Task{Dir: filepath.Join(s.Dir, hash)}.Write(approvedFile, data)
}

func (s Store) Current(context.Context) (string, error) {
	now, err := s.Files()
	if err != nil {
		return "", fmt.Errorf("%w (%v)", engine.ErrUntrusted, err)
	}
	return s.Verify(now)
}

func (s Store) Check(ctx context.Context, hash string) error {
	now, err := s.Current(ctx)
	if err == nil && now != hash {
		return engine.ErrUntrusted
	}
	return err
}

func (s Store) RepoConfig(_ context.Context, hash string) ([]byte, error) {
	files, err := s.Approved(hash)
	if err != nil {
		return nil, err
	}
	if files == nil {
		return nil, engine.ErrUntrusted
	}
	return files[repoConfig].Data, nil
}

func Diff(ctx context.Context, from, to Snapshot) (string, error) {
	dir, err := os.MkdirTemp("", "flow-trust-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	for name, files := range map[string]Snapshot{"approved": from, "new": to} {
		if err := files.write(filepath.Join(dir, name)); err != nil {
			return "", err
		}
	}
	cmd := gitx.Command(ctx, "-c", "core.quotePath=false", "diff", "--no-index", "--no-ext-diff", "--no-textconv",
		"--no-color", "--no-renames", "--", "approved", "new")
	cmd.Dir = dir
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1) {
		return "", fmt.Errorf("git diff: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

func (s Snapshot) write(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for name, f := range s {
		if !filepath.IsLocal(name) {
			return fmt.Errorf("bad path %q", name)
		}
		path, mode := filepath.Join(dir, name), fs.FileMode(0o600)
		if f.Exec {
			mode = 0o700
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, f.Data, mode); err != nil {
			return err
		}
	}
	return nil
}

func (s Snapshot) HostAccess() ([]string, error) {
	name, data := s.Devcontainer()
	if name == "" {
		return nil, nil
	}
	cfg, err := ParseJSONC(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var out []string
	show := func(label string, v any) {
		text, _ := json.Marshal(v)
		out = append(out, label+": "+string(text))
	}
	for _, key := range []string{"initializeCommand", "mounts", "workspaceMount", "runArgs", "privileged", "capAdd", "securityOpt"} {
		if v, ok := cfg[key]; ok {
			show(key, v)
		}
	}
	for _, file := range s.names() {
		if ext := filepath.Ext(file); ext != ".yml" && ext != ".yaml" {
			continue
		}
		var f struct {
			Services map[string]map[string]any `yaml:"services"`
		}
		if yaml.Unmarshal(s[file].Data, &f) != nil {
			continue
		}
		for service, fields := range f.Services {
			for _, key := range []string{"volumes", "privileged", "cap_add", "security_opt", "devices", "network_mode", "pid"} {
				if v, ok := fields[key]; ok {
					show(fmt.Sprintf("%s, service %s, %s", file, service, key), v)
				}
			}
		}
	}
	return out, nil
}

func (s Snapshot) SharedResources() []string {
	_, data := s.Devcontainer()
	cfg, _ := ParseJSONC(data)
	var out []string
	if v, ok := cfg["appPort"]; ok {
		text, _ := json.Marshal(v)
		out = append(out, "appPort: "+string(text))
	}
	args := stringsOf(cfg["runArgs"])
	for i, arg := range args {
		name, value, joined := strings.Cut(arg, "=")
		if !strings.HasPrefix(arg, "--") && strings.HasPrefix(arg, "-p") && len(arg) > 2 {
			name, value, joined = "-p", arg[2:], true
		}
		if !joined && i+1 < len(args) {
			value = args[i+1]
		}
		switch name {
		case "--name":
			out = append(out, "--name "+value)
		case "-p", "--publish":
			ports := strings.Split(strings.TrimSuffix(value, "/tcp"), ":")
			if len(ports) > 1 && ports[len(ports)-2] != "" && ports[len(ports)-2] != "0" {
				out = append(out, "--publish "+value)
			}
		}
	}
	return out
}

func (s Snapshot) HasInitializeCommand() bool {
	_, data := s.Devcontainer()
	cfg, _ := ParseJSONC(data)
	_, ok := cfg["initializeCommand"]
	return ok
}
