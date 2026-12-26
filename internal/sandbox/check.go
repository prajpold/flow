package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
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

func (b Box) Check(ctx context.Context) error {
	return firstError(ctx, append(b.CLI.checks(ctx, b.Name), Result{"no host directories in the sandbox", b.checkMounts(ctx)}))
}

func (c CLI) Check(ctx context.Context) error { return firstError(ctx, c.Checks(ctx)) }

func firstError(ctx context.Context, list []Result) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, r := range list {
		if errors.Is(r.Err, engine.ErrContainer) {
			return fmt.Errorf("isolation check failed: %s: %w", r.Name, r.Err)
		}
		if r.Err != nil {
			return fmt.Errorf("%w: isolation check failed: %s: %w", engine.ErrContainer, r.Name, r.Err)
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
	out, err := c.loggedOut(ctx)
	if out {
		return errors.New("sbx is not logged in to Docker, run: sbx login")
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
	rules, err := c.allowRules(ctx, name)
	if err != nil {
		return err
	}
	open := false
	walk(rules, func(_, value string) { open = open || everything(value) })
	if open {
		return errors.New(fix)
	}
	answer, err := c.probePolicy(ctx, name)
	if err != nil {
		return err
	}
	allowed, denied := decision(answer)
	switch {
	case allowed:
		return errors.New(fix)
	case !denied:
		return errors.New("cannot read the answer of sbx policy check network")
	}
	return nil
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

func decision(v any) (allowed, denied bool) {
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			a, d := decision(item)
			allowed, denied = allowed || a, denied || d
		}
	case map[string]any:
		for key, item := range v {
			switch strings.ToLower(key) {
			case "allowed", "decision", "effect", "result", "verdict", "status":
				switch text := strings.ToLower(fmt.Sprint(item)); text {
				case "true", "allow", "allowed":
					allowed = true
				case "false", "deny", "denied", "default-deny":
					denied = true
				}
			}
			a, d := decision(item)
			allowed, denied = allowed || a, denied || d
		}
	}
	return allowed, denied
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

func (c CLI) checkAnthropic(ctx context.Context, name string) error {
	for _, scope := range c.scopes(name) {
		names, err := c.secretNames(ctx, "anthropic", scope...)
		if err != nil {
			return err
		}
		if names == "" {
			continue
		}
		list, err := c.secrets(ctx, "anthropic", scope...)
		if err != nil {
			return err
		}
		if !onlyOAuth(list) {
			return errors.New("Claude would use a paid API key instead of the subscription, remove the secret shown by: sbx secret ls --service anthropic")
		}
	}
	return nil
}

func onlyOAuth(v any) bool {
	list, ok := v.([]any)
	if m, isMap := v.(map[string]any); isMap && len(m) == 1 {
		for _, inner := range m {
			list, ok = inner.([]any)
		}
	}
	if !ok || len(list) == 0 {
		return false
	}
	for _, item := range list {
		oauth := false
		walk(item, func(_, value string) { oauth = oauth || strings.EqualFold(value, "oauth") })
		if !oauth {
			return false
		}
	}
	return true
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
		return fmt.Errorf("sandbox %s can reach %s on this computer, remove it with: sbx rm %s", b.Name, found, b.Name)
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
	return dir == b.home() || strings.HasPrefix(dir, b.home()+"/")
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
