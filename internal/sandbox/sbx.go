package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/termtext"
)

const (
	Setup = "brew trust docker/tap && brew install docker/tap/sbx"

	shortCommand = time.Minute
	stopTimeout  = 2 * time.Minute
	pipeWait     = 3 * time.Second
	maxAnswer    = 8 << 20
	probeHost    = "flow-policy-probe.example.net:443"
)

var connectors = []string{"mcp-proxy.anthropic.com", "bridge.claudeusercontent.com"}

type CLI struct {
	Program string
	env     []string
}

type Info struct{ Name, Status string }

func (i Info) Stopped() bool {
	switch strings.ToLower(i.Status) {
	case "stopped", "exited", "created":
		return true
	}
	return false
}

func (c CLI) command(ctx context.Context, args ...string) *exec.Cmd {
	program := c.Program
	if program == "" {
		program = "sbx"
	}
	cmd := exec.CommandContext(ctx, program, append([]string{"--no-input"}, args...)...)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !hidden(name) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, c.env...)
	cmd.WaitDelay = pipeWait
	return cmd
}

func hidden(name string) bool {
	switch name {
	case "SSH_AUTH_SOCK", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN":
		return true
	}
	return strings.HasPrefix(name, "ANTHROPIC_")
}

func (c CLI) run(ctx context.Context, limit time.Duration, log io.Writer, args ...string) ([]byte, error) {
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := c.command(limited, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	var out bytes.Buffer
	errOut := &tail{max: 8 << 10}
	cmd.Stdout, cmd.Stderr = &capped{w: &out, left: maxAnswer}, errOut
	if log != nil {
		cmd.Stdout, cmd.Stderr = log, io.MultiWriter(errOut, log)
	}
	err := cmd.Run()
	name := "sbx " + strings.Join(args[:min(len(args), 2)], " ")
	switch {
	case err == nil:
		return out.Bytes(), nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("%w: Docker Sandboxes is not installed, run: %s", engine.ErrSandbox, Setup)
	case limited.Err() != nil:
		return nil, fmt.Errorf("%w: %s gave no result within %s", engine.ErrSandbox, name, limit)
	}
	return out.Bytes(), fmt.Errorf("%w: %s: %w: %s", engine.ErrSandbox, name, err, explain(termtext.Strip(errOut.String())))
}

func explain(message string) string {
	if strings.Contains(message, "no such sandbox") {
		message += "; build it again with its tasks: flow sandbox reset"
	}
	return message
}

func (c CLI) answer(ctx context.Context, args ...string) (any, error) {
	data, err := c.run(ctx, shortCommand, nil, args...)
	if err != nil {
		return nil, err
	}
	var v any
	if json.Unmarshal(data, &v) != nil {
		return nil, unexpected(args)
	}
	return v, nil
}

func unexpected(args []string) error {
	return fmt.Errorf("%w: unexpected answer of sbx %s", engine.ErrSandbox, strings.Join(args, " "))
}

var semver = regexp.MustCompile(`(?:^|[^0-9.])(([0-9]+)\.([0-9]+)\.[0-9]+)`)

func (c CLI) version(ctx context.Context) (text string, major, minor int, err error) {
	data, err := c.run(ctx, shortCommand, nil, "version", "--json")
	if err != nil {
		return "", 0, 0, err
	}
	m := semver.FindSubmatch(data)
	if m == nil {
		return "", 0, 0, fmt.Errorf("%w: sbx version gave no version number", engine.ErrSandbox)
	}
	major, _ = strconv.Atoi(string(m[2]))
	minor, _ = strconv.Atoi(string(m[3]))
	return string(m[1]), major, minor, nil
}

func (c CLI) loggedIn(ctx context.Context) (bool, error) {
	args := []string{"diagnose", "--json"}
	data, err := c.run(ctx, shortCommand, nil, args...)
	if len(data) == 0 && err != nil {
		return false, err
	}
	var report struct {
		Checks []struct{ ID, Status string }
	}
	if json.Unmarshal(data, &report) == nil {
		for _, check := range report.Checks {
			if check.ID == "authentication" {
				return check.Status == "pass", nil
			}
		}
	}
	return false, unexpected(args)
}

func (c CLI) setting(ctx context.Context, key string) (string, error) {
	data, err := c.run(ctx, shortCommand, nil, "settings", "get", key)
	return strings.TrimSpace(string(data)), err
}

func (c CLI) allowed(ctx context.Context, name string) ([]string, error) {
	args := append([]string{"policy", "ls"}, append(optional(name), "--type", "network", "--decision", "allow", "--json")...)
	data, err := c.run(ctx, shortCommand, nil, args...)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Rules *[]struct{ Resources []string }
	}
	if json.Unmarshal(data, &answer) != nil || answer.Rules == nil {
		return nil, unexpected(args)
	}
	var hosts []string
	for _, rule := range *answer.Rules {
		if len(rule.Resources) == 0 {
			return nil, unexpected(args)
		}
		hosts = append(hosts, rule.Resources...)
	}
	return hosts, nil
}

func (c CLI) probe(ctx context.Context, name, address string) (allowed bool, err error) {
	args := []string{"policy", "check", "network", "--json"}
	if name != "" {
		args = append(args, "--sandbox", name)
	}
	args = append(args, address)
	data, err := c.run(ctx, shortCommand, nil, args...)
	if len(data) == 0 && err != nil {
		return false, err
	}
	var answer struct{ Allowed *bool }
	if json.Unmarshal(data, &answer) != nil || answer.Allowed == nil {
		return false, unexpected(args)
	}
	return *answer.Allowed, nil
}

func (c CLI) secretNames(ctx context.Context, service string, scope ...string) (string, error) {
	data, err := c.run(ctx, shortCommand, nil, append([]string{"secret", "ls", "--service", service, "--quiet"}, scope...)...)
	return strings.TrimSpace(string(data)), err
}

func (c CLI) onlyLogin(ctx context.Context, scope ...string) (bool, error) {
	args := append([]string{"secret", "ls", "--service", "anthropic", "--json"}, scope...)
	data, err := c.run(ctx, shortCommand, nil, args...)
	if err != nil {
		return false, err
	}
	var answer struct {
		Secrets *[]struct{ Type, Name, Secret string }
	}
	if json.Unmarshal(data, &answer) != nil || answer.Secrets == nil {
		return false, unexpected(args)
	}
	for _, s := range *answer.Secrets {
		if s.Type != "service" || s.Name != "anthropic" || s.Secret != "(oauth configured)" {
			return false, nil
		}
	}
	return len(*answer.Secrets) > 0, nil
}

func (c CLI) inspect(ctx context.Context, name string) (any, error) {
	return c.answer(ctx, "inspect", name, "--json")
}

func (c CLI) List(ctx context.Context) ([]Info, error) {
	args := []string{"ls", "--json"}
	data, err := c.run(ctx, shortCommand, nil, args...)
	if err != nil {
		return nil, err
	}
	var list []Info
	if json.Unmarshal(data, &list) != nil {
		return nil, unexpected(args)
	}
	for _, i := range list {
		if i.Name == "" || i.Status == "" {
			return nil, fmt.Errorf("%w: sbx ls did not give the name and status of every sandbox", engine.ErrSandbox)
		}
	}
	return list, nil
}

func (c CLI) find(ctx context.Context, name string) (info Info, found bool, err error) {
	list, err := c.List(ctx)
	for _, i := range list {
		if i.Name == name {
			return i, true, err
		}
	}
	return Info{}, false, err
}

func (c CLI) create(ctx context.Context, log io.Writer, name string, l Limits) error {
	if log == nil {
		log = io.Discard
	}
	c.env = []string{"DOCKER_SANDBOXES_ROOT_SIZE=" + l.Disk, "DOCKER_SANDBOXES_DOCKER_SIZE=" + l.DockerDisk}
	args := []string{"create", "--name", name, "--memory", l.Memory, "--cpus", strconv.Itoa(l.CPUs), "--skills", "off", "--static-mcp", "none"}
	for _, host := range connectors {
		args = append(args, "--deny-network", host)
	}
	_, err := c.run(ctx, l.Timeout, log, append(args, "claude")...)
	return err
}

func (c CLI) allow(ctx context.Context, name string, hosts []string) error {
	if len(hosts) == 0 {
		return nil
	}
	_, err := c.run(ctx, shortCommand, nil, "policy", "allow", "network", "--sandbox", name, strings.Join(hosts, ","))
	return err
}

func (c CLI) disallow(ctx context.Context, name, host string) error {
	_, err := c.run(ctx, shortCommand, nil, "policy", "rm", "network", "--sandbox", name, "--resource", host, "--force")
	return err
}

func (c CLI) stop(ctx context.Context, name string) error {
	info, found, err := c.find(ctx, name)
	if err != nil || !found || info.Stopped() {
		return err
	}
	_, stopErr := c.run(ctx, stopTimeout, nil, "stop", name)
	info, found, err = c.find(ctx, name)
	if err == nil && found && !info.Stopped() {
		err = fmt.Errorf("%w: sandbox %s is still %s", engine.ErrSandbox, name, info.Status)
	}
	if err != nil {
		return errors.Join(stopErr, err)
	}
	return nil
}

func (c CLI) remove(ctx context.Context, name string) error {
	if _, found, err := c.find(ctx, name); err != nil || !found {
		return err
	}
	_, removeErr := c.run(ctx, stopTimeout, nil, "rm", "--force", name)
	_, found, err := c.find(ctx, name)
	if err == nil && found {
		err = fmt.Errorf("%w: sandbox %s was not removed", engine.ErrSandbox, name)
	}
	if err != nil {
		return errors.Join(removeErr, err)
	}
	return nil
}

func (c CLI) exec(ctx context.Context, name, dir string, env []string, tty bool, argv []string) *exec.Cmd {
	mode := "-i"
	if tty {
		mode = "-it"
	}
	args := []string{"exec", mode, "--no-progress", "-w", dir}
	for _, kv := range append([]string{"DISABLE_AUTOUPDATER=1", "ENABLE_CLAUDEAI_MCP_SERVERS=false",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_DISABLE_CRON=1"}, env...) {
		args = append(args, "-e", kv)
	}
	args = append(args, name, "--", "/usr/bin/env", "-u", "GH_TOKEN", "-u", "GITHUB_TOKEN")
	return c.command(ctx, append(args, argv...)...)
}

func (c CLI) publish(ctx context.Context, name string, port int) (address string, err error) {
	if _, err := c.run(ctx, shortCommand, nil, "port", "publish", name, strconv.Itoa(port)); err != nil {
		return "", err
	}
	args := []string{"port", "ls", name, "--json"}
	data, err := c.run(ctx, shortCommand, nil, args...)
	if err != nil {
		return "", err
	}
	var list []struct {
		IP      string `json:"host_ip"`
		Host    int    `json:"host_port"`
		Sandbox int    `json:"sandbox_port"`
	}
	if json.Unmarshal(data, &list) != nil {
		return "", unexpected(args)
	}
	for _, p := range list {
		if p.Sandbox == port && p.Host > 0 && p.IP == "127.0.0.1" {
			return fmt.Sprintf("127.0.0.1:%d", p.Host), nil
		}
	}
	return "", fmt.Errorf("%w: port %d was not published on 127.0.0.1", engine.ErrSandbox, port)
}

func (c CLI) unpublish(ctx context.Context, name string, port int) error {
	_, err := c.run(ctx, shortCommand, nil, "port", "unpublish", name, strconv.Itoa(port))
	return err
}

func optional(name string) []string {
	if name == "" {
		return nil
	}
	return []string{name}
}
