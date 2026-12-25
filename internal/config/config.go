package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const Subscription = "subscription"

type Duration time.Duration

func (d *Duration) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return errors.New(`a timeout must be a string, for example "20m"`)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("bad timeout %q, a correct example: \"20m\"", s)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

type Timeouts struct {
	Up        Duration `json:"up"`
	Plan      Duration `json:"plan"`
	Implement Duration `json:"implement"`
	Tests     Duration `json:"tests"`
	Review    Duration `json:"review"`
	Fix       Duration `json:"fix"`
}

type User struct {
	EditorCmd            []string `json:"editor_cmd"`
	ReviewCmd            []string `json:"review_cmd"`
	AuthMode             string   `json:"auth_mode"`
	ClaudeExtraArgs      []string `json:"claude_extra_args"`
	AllowUnsafeContainer bool     `json:"allow_unsafe_container"`
	WorktreeRoot         string   `json:"worktree_root"`
	MaxParallelTasks     int      `json:"max_parallel_tasks"`
	Timeouts             Timeouts `json:"timeouts"`
}

func DefaultUser() User {
	min := func(n int) Duration { return Duration(time.Duration(n) * time.Minute) }
	return User{
		EditorCmd: []string{"nvim"},
		ReviewCmd: []string{"tuicr", "--stdout", "{scope}"},
		AuthMode:  Subscription,

		WorktreeRoot:     "~/worktrees",
		MaxParallelTasks: 2,
		Timeouts: Timeouts{
			Up: min(15), Plan: min(15), Implement: min(60),
			Tests: min(20), Review: min(20), Fix: min(30),
		},
	}
}

func LoadUser(path string) (User, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultUser(), nil
	}
	if err != nil {
		return User{}, err
	}
	u, err := ParseUser(data)
	if err != nil {
		return User{}, fmt.Errorf("%s: %w", path, err)
	}
	return u, nil
}

func ParseUser(data []byte) (User, error) {
	u := DefaultUser()
	if err := decodeStrict(data, &u); err != nil {
		return User{}, err
	}
	if len(u.EditorCmd) == 0 || u.EditorCmd[0] == "" {
		return User{}, errors.New("editor_cmd must not be empty")
	}
	if len(u.ReviewCmd) == 0 || u.ReviewCmd[0] == "" {
		return User{}, errors.New("review_cmd must not be empty")
	}
	if u.AuthMode != Subscription {
		return User{}, fmt.Errorf("auth_mode %q is not supported, the only value is %q", u.AuthMode, Subscription)
	}
	for _, arg := range u.ClaudeExtraArgs {
		if name, _, _ := strings.Cut(arg, "="); reservedArgs[name] {
			return User{}, fmt.Errorf("claude_extra_args must not contain %s, flow sets this option", name)
		}
	}
	if !filepath.IsAbs(u.WorktreeRoot) && !strings.HasPrefix(u.WorktreeRoot, "~/") {
		return User{}, fmt.Errorf("worktree_root must be an absolute path or start with ~/, got %q", u.WorktreeRoot)
	}
	if u.MaxParallelTasks < 1 {
		return User{}, fmt.Errorf("max_parallel_tasks must be at least 1, got %d", u.MaxParallelTasks)
	}
	t := u.Timeouts
	for name, d := range map[string]Duration{
		"up": t.Up, "plan": t.Plan, "implement": t.Implement,
		"tests": t.Tests, "review": t.Review, "fix": t.Fix,
	} {
		if d <= 0 {
			return User{}, fmt.Errorf("timeouts.%s must be greater than zero", name)
		}
	}
	return u, nil
}

var reservedArgs = map[string]bool{
	"--bare": true, "-p": true, "--print": true, "--settings": true,
	"--output-format": true, "--input-format": true, "--json-schema": true, "--verbose": true,
	"--permission-mode": true, "--permission-prompts": true, "--permission-prompt-tool": true,
	"--dangerously-skip-permissions": true, "--allow-dangerously-skip-permissions": true,
	"--tools": true, "--allowedTools": true, "--allowed-tools": true,
	"--disallowedTools": true, "--disallowed-tools": true, "--add-dir": true,
}

type Repo struct {
	TestCmd              string   `json:"test_cmd"`
	MaxLoops             int      `json:"max_loops"`
	BaseBranch           string   `json:"base_branch,omitempty"`
	CriticalPathPatterns []string `json:"critical_path_patterns"`
	CopyFiles            []string `json:"copy_files,omitempty"`

	ContainerFeatures map[string]any `json:"container_features,omitempty"`
}

func ParseRepo(data []byte) (Repo, error) {
	r := Repo{
		MaxLoops: 2,
		CriticalPathPatterns: []string{
			"**/migration/**", "**/migrations/**", "**/db/**",
			"**/domain/**", "**/billing/**", "**/auth/**",
		},
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := decodeStrict(data, &r); err != nil {
			return Repo{}, fmt.Errorf(".flow/config.json: %w", err)
		}
	}
	if strings.TrimSpace(r.TestCmd) == "" {
		return Repo{}, errors.New(`no test_cmd in .flow/config.json, example: {"test_cmd": "./gradlew test"}`)
	}
	if r.MaxLoops < 1 || r.MaxLoops > 10 {
		return Repo{}, fmt.Errorf("max_loops must be from 1 to 10, got %d", r.MaxLoops)
	}
	for _, p := range r.CriticalPathPatterns {
		if err := checkPattern(p); err != nil {
			return Repo{}, fmt.Errorf("bad pattern in critical_path_patterns: %q", p)
		}
	}
	for _, f := range r.CopyFiles {
		if !filepath.IsLocal(f) || filepath.Clean(f) == "." || strings.HasPrefix(filepath.Clean(f)+"/", ".git/") {
			return Repo{}, fmt.Errorf("copy_files must contain paths of files inside the repository, got %q", f)
		}
	}
	for name := range r.ContainerFeatures {
		if !RegistryFeature(name) {
			return Repo{}, fmt.Errorf("container_features accepts only Features from a registry, for example ghcr.io/devcontainers/features/node:1, got %q", name)
		}
	}
	return r, nil
}

var registryFeature = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+(:[0-9]+)?(/[a-z0-9._-]+)+(:[A-Za-z0-9._-]+|@sha256:[0-9a-f]{64})?$`)

func RegistryFeature(name string) bool { return registryFeature.MatchString(name) }

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("extra content after the end of JSON")
	}
	return nil
}
