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
	"strconv"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/tools"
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
	Setup     Duration `json:"setup"`
	Plan      Duration `json:"plan"`
	Implement Duration `json:"implement"`
	Tests     Duration `json:"tests"`
	Review    Duration `json:"review"`
	Fix       Duration `json:"fix"`
}

type Sandbox struct {
	Memory     string `json:"memory"`
	CPUs       int    `json:"cpus"`
	Disk       string `json:"disk"`
	DockerDisk string `json:"docker_disk"`
}

type User struct {
	AuthMode          string   `json:"auth_mode"`
	MaxParallelAgents int      `json:"max_parallel_agents"`
	MaxParallelTasks  int      `json:"max_parallel_tasks"`
	MaxTracksPerTask  int      `json:"max_tracks_per_task"`
	Sandbox           Sandbox  `json:"sandbox"`
	ClaudeExtraArgs   []string `json:"claude_extra_args"`
	Timeouts          Timeouts `json:"timeouts"`
}

func DefaultUser() User {
	min := func(n int) Duration { return Duration(time.Duration(n) * time.Minute) }
	return User{
		AuthMode:          Subscription,
		MaxParallelAgents: 2,
		MaxTracksPerTask:  4,
		Sandbox:           Sandbox{Memory: "8g", CPUs: 6, Disk: "30g", DockerDisk: "15g"},
		Timeouts: Timeouts{
			Setup: min(15), Plan: min(30), Implement: min(60),
			Tests: min(20), Review: min(20), Fix: min(30),
		},
	}
}

var (
	memory = regexp.MustCompile(`^[1-9][0-9]*[mg]$`)
	disk   = regexp.MustCompile(`^[1-9][0-9]*g$`)
)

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

const (
	MaxTracks = 12
	unset     = -1 << 31
)

func CheckTracks(name string, n int) error {
	if n < 1 || n > MaxTracks {
		return fmt.Errorf("%s must be from 1 to %d, got %d", name, MaxTracks, n)
	}
	return nil
}

func ParseUser(data []byte) (User, error) {
	u := DefaultUser()
	agents := u.MaxParallelAgents
	u.MaxParallelAgents, u.MaxParallelTasks = unset, unset
	if err := decodeStrict(data, &u); err != nil {
		return User{}, err
	}
	name := "max_parallel_agents"
	switch {
	case u.MaxParallelAgents != unset && u.MaxParallelTasks != unset:
		return User{}, errors.New("max_parallel_tasks is the old name of max_parallel_agents, use only the new one")
	case u.MaxParallelTasks != unset:
		name, agents = "max_parallel_tasks", u.MaxParallelTasks
	case u.MaxParallelAgents != unset:
		agents = u.MaxParallelAgents
	}
	u.MaxParallelAgents, u.MaxParallelTasks = agents, 0
	if u.AuthMode != Subscription {
		return User{}, fmt.Errorf("auth_mode %q is not supported, the only value is %q", u.AuthMode, Subscription)
	}
	for _, arg := range u.ClaudeExtraArgs {
		if name, _, _ := strings.Cut(arg, "="); reservedArgs[name] {
			return User{}, fmt.Errorf("claude_extra_args must not contain %s, flow sets this option", name)
		}
	}
	if u.MaxParallelAgents < 1 {
		return User{}, fmt.Errorf("%s must be at least 1, got %d", name, u.MaxParallelAgents)
	}
	if err := CheckTracks("max_tracks_per_task", u.MaxTracksPerTask); err != nil {
		return User{}, err
	}
	if !memory.MatchString(u.Sandbox.Memory) {
		return User{}, fmt.Errorf("sandbox.memory must be a size, for example \"8g\", got %q", u.Sandbox.Memory)
	}
	if !disk.MatchString(u.Sandbox.Disk) || !disk.MatchString(u.Sandbox.DockerDisk) {
		return User{}, errors.New("sandbox.disk and sandbox.docker_disk must be sizes, for example \"30g\"")
	}
	if u.Sandbox.CPUs < 1 {
		return User{}, fmt.Errorf("sandbox.cpus must be at least 1, got %d", u.Sandbox.CPUs)
	}
	t := u.Timeouts
	for name, d := range map[string]Duration{
		"setup": t.Setup, "plan": t.Plan, "implement": t.Implement,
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
	"--mcp-config": true, "--strict-mcp-config": true, "--setting-sources": true, "--plugin-dir": true,
}

type Repo struct {
	TestCmd              string            `json:"test_cmd"`
	MaxLoops             int               `json:"max_loops"`
	BaseBranch           string            `json:"base_branch,omitempty"`
	Tools                map[string]string `json:"tools,omitempty"`
	SetupCmd             string            `json:"setup_cmd,omitempty"`
	AllowHosts           []string          `json:"allow_hosts,omitempty"`
	FixedPorts           []int             `json:"fixed_ports,omitempty"`
	CopyFiles            []string          `json:"copy_files,omitempty"`
	CriticalPathPatterns []string          `json:"critical_path_patterns"`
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
		if err := CheckCopyFile(f); err != nil {
			return Repo{}, fmt.Errorf("copy_files: %w", err)
		}
	}
	for _, h := range r.AllowHosts {
		if err := checkHost(h); err != nil {
			return Repo{}, fmt.Errorf("allow_hosts: %w", err)
		}
	}
	seen := map[int]bool{}
	for _, port := range r.FixedPorts {
		if port < 1 || port > 65535 || seen[port] {
			return Repo{}, fmt.Errorf("fixed_ports: bad or repeated port %d", port)
		}
		seen[port] = true
	}
	if err := tools.Validate(r.Tools); err != nil {
		return Repo{}, fmt.Errorf("tools: %w", err)
	}
	return r, nil
}

func CheckCopyFile(name string) error {
	clean := filepath.Clean(name)
	if !filepath.IsLocal(name) || clean == "." || strings.EqualFold(clean, ".git") || strings.HasPrefix(strings.ToLower(clean), ".git/") || strings.ContainsAny(name, "\x00\n\r") {
		return fmt.Errorf("%q is not a path of a file inside the repository", name)
	}
	return nil
}

var (
	hostName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	hostPort = regexp.MustCompile(`^[1-9][0-9]{0,4}$`)
)

func checkHost(address string) error {
	host, port, _ := strings.Cut(address, ":")
	number, _ := strconv.Atoi(port)
	if !hostName.MatchString(host) || !hostPort.MatchString(port) || number > 65535 ||
		strings.HasSuffix("."+host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("%q is not allowed, use a full public name with a port, for example \"repo.example.com:443\"", address)
	}
	return nil
}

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
