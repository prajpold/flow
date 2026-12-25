// Package trust pilnuje plików, które decydują o tym, co dzieje się na hoście
// i w kontenerze. Agent może je zmienić w workspace, ale zmiana działa dopiero
// po zatwierdzeniu przez człowieka (flow trust).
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

// Store trzyma zatwierdzone wersje plików repozytorium. Każda treść ma osobny
// katalog, więc nowy worktree z tą samą treścią nie wymaga nowej zgody.
type Store struct {
	Dir       string // repos/<repo-id>/trust
	Workspace string
}

const approvedFile = "approved.json"

type approved struct {
	Fingerprint string   `json:"fingerprint"`
	Files       Snapshot `json:"files"`
}

// Fingerprint to SHA-256 nazw, praw wykonywania i treści plików.
func (s Snapshot) Fingerprint() string {
	h := sha256.New()
	part := func(b []byte) {
		// Długość przed treścią, żeby granice plików były jednoznaczne.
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

// Files czyta pliki z workspace.
func (s Store) Files() (Snapshot, error) { return collect(s.Workspace) }

// Approved zwraca zatwierdzoną kopię o tym odcisku albo nil, gdy jej nie ma.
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
		return nil, fmt.Errorf("uszkodzony plik %s: %w", path, err)
	}
	if a.Files.Fingerprint() != hash {
		return nil, fmt.Errorf("uszkodzony plik %s: odcisk nie pasuje do treści", path)
	}
	return a.Files, nil
}

// Latest zwraca ostatnio zatwierdzoną kopię albo nil. Służy tylko do pokazania
// różnic człowiekowi.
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

// Approve zapisuje dokładnie to, co człowiek obejrzał, a nie to, co jest
// teraz w workspace.
func (s Store) Approve(files Snapshot) (hash string, err error) {
	hash = files.Fingerprint()
	data, err := json.Marshal(approved{Fingerprint: hash, Files: files})
	if err != nil {
		return "", err
	}
	return hash, state.Task{Dir: filepath.Join(s.Dir, hash)}.Write(approvedFile, data)
}

// Current zwraca odcisk plików z workspace, jeśli jest zatwierdzony.
func (s Store) Current(context.Context) (string, error) {
	now, err := s.Files()
	if err != nil {
		return "", fmt.Errorf("%w (%v)", engine.ErrUntrusted, err)
	}
	hash := now.Fingerprint()
	ok, err := s.Approved(hash)
	if err != nil {
		return "", err
	}
	if ok == nil {
		return "", engine.ErrUntrusted
	}
	return hash, nil
}

// Check wymaga dokładnie tego odcisku. Inaczej agent mógłby przywrócić starszą,
// luźniejszą wersję, którą człowiek kiedyś zatwierdził.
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

// Diff pokazuje zmiany między dwiema wersjami. from może być nil.
func Diff(ctx context.Context, from, to Snapshot) (string, error) {
	dir, err := os.MkdirTemp("", "flow-trust-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	for name, files := range map[string]Snapshot{"zatwierdzone": from, "nowe": to} {
		if err := files.write(filepath.Join(dir, name)); err != nil {
			return "", err
		}
	}
	cmd := gitx.Command(ctx, "-c", "core.quotePath=false", "diff", "--no-index", "--no-ext-diff", "--no-textconv",
		"--no-color", "--no-renames", "--", "zatwierdzone", "nowe")
	cmd.Dir = dir
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	// Kod 1 oznacza, że są różnice.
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
			return fmt.Errorf("zła ścieżka %q", name)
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

// HostAccess wypisuje ustawienia, które sięgają hosta. Człowiek widzi je
// osobno, żeby nie zginęły w długim diffie.
func (s Snapshot) HostAccess() ([]string, error) {
	name, data := s.Devcontainer()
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
			continue // nie Compose
		}
		for service, fields := range f.Services {
			for _, key := range []string{"volumes", "privileged", "cap_add", "security_opt", "devices", "network_mode", "pid"} {
				if v, ok := fields[key]; ok {
					show(fmt.Sprintf("%s, usługa %s, %s", file, service, key), v)
				}
			}
		}
	}
	return out, nil
}

// HasInitializeCommand: ta komenda działa na hoście przy każdym starcie.
func (s Snapshot) HasInitializeCommand() bool {
	_, data := s.Devcontainer()
	cfg, _ := ParseJSONC(data)
	_, ok := cfg["initializeCommand"]
	return ok
}
