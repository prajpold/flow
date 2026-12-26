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
	probeHost    = "flow-policy-probe.example.net"
)

type CLI struct{ Program string }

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
		return nil, fmt.Errorf("%w: Docker Sandboxes is not installed, run: %s", engine.ErrContainer, Setup)
	case limited.Err() != nil:
		return nil, fmt.Errorf("%w: %s gave no result within %s", engine.ErrContainer, name, limit)
	}
	return out.Bytes(), fmt.Errorf("%w: %s: %w: %s", engine.ErrContainer, name, err, termtext.Strip(errOut.String()))
}

func (c CLI) answer(ctx context.Context, args ...string) (any, error) {
	data, err := c.run(ctx, shortCommand, nil, args...)
	if err != nil {
		return nil, err
	}
	return decode(data, args)
}

func decode(data []byte, args []string) (any, error) {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("%w: unexpected answer of sbx %s", engine.ErrContainer, strings.Join(args, " "))
	}
	return v, nil
}

var semver = regexp.MustCompile(`(?:^|[^0-9.])(([0-9]+)\.([0-9]+)\.[0-9]+)`)

func (c CLI) version(ctx context.Context) (text string, major, minor int, err error) {
	data, err := c.run(ctx, shortCommand, nil, "version", "--json")
	if err != nil {
		return "", 0, 0, err
	}
	m := semver.FindSubmatch(data)
	if m == nil {
		return "", 0, 0, fmt.Errorf("%w: sbx version gave no version number", engine.ErrContainer)
	}
	major, _ = strconv.Atoi(string(m[2]))
	minor, _ = strconv.Atoi(string(m[3]))
	return string(m[1]), major, minor, nil
}

func (c CLI) loggedOut(ctx context.Context) (bool, error) {
	args := []string{"diagnose", "--json"}
	data, err := c.run(ctx, shortCommand, nil, args...)
	if len(data) == 0 && err != nil {
		return false, err
	}
	var report struct {
		Checks []struct{ ID, Status string }
	}
	if json.Unmarshal(data, &report) != nil {
		_, err := decode(nil, args)
		return false, err
	}
	for _, check := range report.Checks {
		id, status := strings.ToLower(check.ID), strings.ToLower(check.Status)
		if (strings.Contains(id, "auth") || strings.Contains(id, "login")) && (strings.HasPrefix(status, "fail") || status == "error") {
			return true, nil
		}
	}
	return false, nil
}

func (c CLI) setting(ctx context.Context, key string) (string, error) {
	data, err := c.run(ctx, shortCommand, nil, "settings", "get", key)
	return strings.TrimSpace(string(data)), err
}

func (c CLI) allowRules(ctx context.Context, name string) (any, error) {
	return c.answer(ctx, append([]string{"policy", "ls"}, append(optional(name), "--type", "network", "--decision", "allow", "--json")...)...)
}

func (c CLI) probePolicy(ctx context.Context, name string) (any, error) {
	args := []string{"policy", "check", "network", "--json"}
	if name != "" {
		args = append(args, "--sandbox", name)
	}
	args = append(args, probeHost)
	data, err := c.run(ctx, shortCommand, nil, args...)
	v, bad := decode(data, args)
	if bad != nil && err != nil {
		return nil, err
	}
	return v, bad
}

func (c CLI) secretNames(ctx context.Context, service string, scope ...string) (string, error) {
	data, err := c.run(ctx, shortCommand, nil, append([]string{"secret", "ls", "--service", service, "--quiet"}, scope...)...)
	return strings.TrimSpace(string(data)), err
}

func (c CLI) secrets(ctx context.Context, service string, scope ...string) (any, error) {
	return c.answer(ctx, append([]string{"secret", "ls", "--service", service, "--json"}, scope...)...)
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
		_, err := decode(nil, args)
		return nil, err
	}
	for _, i := range list {
		if i.Name == "" || i.Status == "" {
			return nil, fmt.Errorf("%w: sbx ls did not give the name and status of every sandbox", engine.ErrContainer)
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

func (c CLI) create(ctx context.Context, limit time.Duration, log io.Writer, name, memory string, cpus int) error {
	if log == nil {
		log = io.Discard
	}
	_, err := c.run(ctx, limit, log, "create", "--name", name, "--memory", memory, "--cpus", strconv.Itoa(cpus),
		"--skills", "off", "--static-mcp", "none", "claude")
	return err
}

func (c CLI) allow(ctx context.Context, name string, hosts []string) error {
	if len(hosts) == 0 {
		return nil
	}
	_, err := c.run(ctx, shortCommand, nil, "policy", "allow", "network", "--sandbox", name, strings.Join(hosts, ","))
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
		err = fmt.Errorf("%w: sandbox %s is still %s", engine.ErrContainer, name, info.Status)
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
		err = fmt.Errorf("%w: sandbox %s was not removed", engine.ErrContainer, name)
	}
	if err != nil {
		return errors.Join(removeErr, err)
	}
	return nil
}

func (c CLI) exec(ctx context.Context, name, dir, task string, tty bool, argv []string) *exec.Cmd {
	mode := "-i"
	if tty {
		mode = "-it"
	}
	args := []string{"exec", mode, "--no-progress", "-w", dir, "-e", "FLOW_TASK=" + task, "-e", "DISABLE_AUTOUPDATER=1", name, "--"}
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
		_, err := decode(nil, args)
		return "", err
	}
	for _, p := range list {
		if p.Sandbox == port && p.Host > 0 && p.IP == "127.0.0.1" {
			return fmt.Sprintf("127.0.0.1:%d", p.Host), nil
		}
	}
	return "", fmt.Errorf("%w: port %d was not published on 127.0.0.1", engine.ErrContainer, port)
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
