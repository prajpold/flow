package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

const minMajor, minMinor = 0, 55

type Result struct {
	Name string
	Err  error
}

var settings = []string{"ssh.agentForwardingEnabled", "claude.chrome", "claude.remoteControl"}

func (c CLI) Checks(ctx context.Context) []Result { return c.checks(ctx, "") }

func (c CLI) checks(ctx context.Context, name string) []Result {
	list := []Result{{"sbx version", c.checkVersion(ctx)}}
	if list[0].Err != nil {
		return list
	}
	list = append(list, Result{"Docker login", c.checkLogin(ctx)})
	for _, key := range settings {
		list = append(list, Result{key + " is off", c.checkSetting(ctx, key)})
	}
	return append(list,
		Result{"network policy", c.checkPolicy(ctx, name)},
		Result{"no GitHub secrets in sbx", c.checkGitHub(ctx, name)},
		Result{"no Anthropic API key in sbx", c.checkAnthropic(ctx, name)},
	)
}

func (b Box) Checks(ctx context.Context) []Result {
	return append(b.CLI.checks(ctx, b.Name),
		Result{"no host directories in the sandbox", b.checkMounts(ctx)},
		Result{"connectors of the Claude account are blocked", b.checkConnectors(ctx)},
	)
}

func (b Box) Check(ctx context.Context) error { return firstError(ctx, b.Checks(ctx)) }

func (b Box) checkConnectors(ctx context.Context) error {
	for _, host := range connectors {
		allowed, err := b.CLI.probe(ctx, b.Name, host+":443")
		if err != nil {
			return err
		}
		if allowed {
			return fmt.Errorf("the agent could use the connectors of your Claude account, run: sbx policy deny network --sandbox %s %s", b.Name, host)
		}
	}
	return nil
}

func (c CLI) Check(ctx context.Context) error { return firstError(ctx, c.Checks(ctx)) }

func firstError(ctx context.Context, list []Result) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, r := range list {
		if errors.Is(r.Err, engine.ErrSandbox) {
			return fmt.Errorf("isolation check failed: %s: %w", r.Name, r.Err)
		}
		if r.Err != nil {
			return fmt.Errorf("%w: isolation check failed: %s: %w", engine.ErrSandbox, r.Name, r.Err)
		}
	}
	return nil
}

func (c CLI) checkVersion(ctx context.Context) error {
	text, major, minor, err := c.version(ctx)
	if err != nil {
		return err
	}
	if major < minMajor || major == minMajor && minor < minMinor {
		return fmt.Errorf("sbx %d.%d or newer is needed, found %s, run: brew upgrade docker/tap/sbx", minMajor, minMinor, text)
	}
	return nil
}

func (c CLI) checkLogin(ctx context.Context) error {
	in, err := c.loggedIn(ctx)
	if err == nil && !in {
		err = errors.New("sbx is not logged in to Docker, run: sbx login")
	}
	return err
}

func (c CLI) checkSetting(ctx context.Context, key string) error {
	value, err := c.setting(ctx, key)
	if err == nil && value != "false" {
		err = fmt.Errorf("the value is %.40q, run: sbx settings set %s false && sbx daemon restart", value, key)
	}
	return err
}

func (c CLI) checkPolicy(ctx context.Context, name string) error {
	const fix = "the network policy allows every address, run: sbx policy init balanced"
	hosts, err := c.allowed(ctx, name)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(hosts, everything) {
		return errors.New(fix)
	}
	allowed, err := c.probe(ctx, name, probeHost)
	if err == nil && allowed {
		err = errors.New(fix)
	}
	return err
}

func everything(rule string) bool {
	rule = strings.TrimSpace(rule)
	if host, port, ok := strings.Cut(rule, ":"); ok && port != "" && !strings.Contains(port, ":") {
		rule = host
	}
	switch rule {
	case "*", "**", "**.*", "*.*", "0.0.0.0/0", "::/0", "[::/0]":
		return true
	}
	return false
}

func (c CLI) scopes(name string) [][]string {
	scopes := [][]string{{"--global"}}
	if name != "" {
		scopes = append(scopes, []string{"--sandbox", name})
	}
	return scopes
}

func (c CLI) checkGitHub(ctx context.Context, name string) error {
	for _, scope := range c.scopes(name) {
		names, err := c.secretNames(ctx, "github", scope...)
		if err != nil {
			return err
		}
		if names != "" {
			return errors.New("the agent could use your GitHub account, remove the secret shown by: sbx secret ls --service github")
		}
	}
	return nil
}

func (c CLI) ClaudeLogin(ctx context.Context) error {
	login, err := c.onlyLogin(ctx, "--global")
	if err == nil && !login {
		err = errors.New("Claude is not logged in, run: flow login")
	}
	return err
}

func (c CLI) checkAnthropic(ctx context.Context, name string) error {
	for _, scope := range c.scopes(name) {
		names, err := c.secretNames(ctx, "anthropic", scope...)
		if err != nil {
			return err
		}
		if names == "" {
			continue
		}
		login, err := c.onlyLogin(ctx, scope...)
		if err != nil {
			return err
		}
		if !login {
			return errors.New("Claude would use a paid API key instead of the subscription, remove the secret shown by: sbx secret ls --service anthropic")
		}
	}
	return nil
}

func (b Box) checkMounts(ctx context.Context) error {
	info, err := b.CLI.inspect(ctx, b.Name)
	if err != nil {
		return err
	}
	found := ""
	walk(info, func(key, value string) {
		if host := hostPath(value); found == "" && mountKey(key) && host != "" && !b.inside(host) {
			if _, err := os.Lstat(host); err == nil {
				found = host
			}
		}
	})
	if found != "" {
		return fmt.Errorf("sandbox %s can reach %s on this computer, make it again with: flow sandbox reset", b.Name, found)
	}
	fields, _ := info.(map[string]any)
	for _, key := range []string{"host_mounts", "runtime_mounts"} {
		if list, ok := fields[key].([]any); !ok {
			return fmt.Errorf("sbx inspect did not tell %s of sandbox %s", key, b.Name)
		} else if len(list) != 0 {
			return fmt.Errorf("sandbox %s has %s, make it again with: flow sandbox reset", b.Name, key)
		}
	}
	return nil
}

func mountKey(key string) bool {
	key = strings.ToLower(key)
	last := key[strings.LastIndexByte(key, '.')+1:]
	for _, part := range []string{"target", "dest", "sandbox", "container", "guest", "mount_path", "mountpath", "mountpoint"} {
		if strings.Contains(last, part) {
			return false
		}
	}
	for _, part := range []string{"workspace", "mount", "bind", "source", "volume", "working", "host_path", "hostpath"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

func hostPath(value string) string {
	value, _, _ = strings.Cut(value, ":")
	if rest, ok := strings.CutPrefix(value, "~"); ok {
		value = filepath.Join(os.Getenv("HOME"), rest)
	}
	if !path.IsAbs(value) {
		return ""
	}
	return path.Clean(value)
}

func (b Box) inside(dir string) bool {
	return dir == b.HomeDir() || strings.HasPrefix(dir, b.HomeDir()+"/")
}

func walk(v any, visit func(key, value string)) { walkKey("", v, visit) }

func walkKey(key string, v any, visit func(key, value string)) {
	switch v := v.(type) {
	case string:
		visit(key, v)
	case []any:
		for _, item := range v {
			walkKey(key, item, visit)
		}
	case map[string]any:
		for name, item := range v {
			walkKey(key+"."+name, item, visit)
		}
	}
}
