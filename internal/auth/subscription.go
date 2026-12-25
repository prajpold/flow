package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

const tokenVar = "CLAUDE_CODE_OAUTH_TOKEN"

type subscription struct{ store SecretStore }

func (s *subscription) Secret(ctx context.Context) (string, error) {
	token := strings.TrimSpace(os.Getenv(tokenVar))
	if token == "" {
		var err error
		if token, err = s.store.Load(ctx); err != nil {
			return "", err
		}
		token = strings.TrimSpace(token)
	}
	if token == "" {
		return "", ErrNoSecret
	}
	if strings.ContainsAny(token, "\r\n\x00") {
		return "", errors.New("the saved Claude token has a wrong format, run again: flow login")
	}
	return token, nil
}

func (s *subscription) Env() Env {
	return Env{
		SecretVar: tokenVar,
		Set:       map[string]string{"CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST": "1"},
		Unset: []string{
			"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_PROFILE",
		},
		UnsetPrefixes: []string{"CLAUDE_CODE_USE_"},
	}
}

func (s *subscription) CheckAPIKeySource(source string) error {
	if source != "none" {
		return fmt.Errorf("Claude used a login other than the subscription (apiKeySource: %q)", source)
	}
	return nil
}

func (s *subscription) Preflight(ctx context.Context, workspace string) error {
	if _, err := s.Secret(ctx); err != nil {
		return err
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{".claude/settings.json", ".claude/settings.local.json"} {
		if err := checkSettings(root, name); err != nil {
			return err
		}
	}
	return nil
}

const maxSettings = 1 << 20

func checkSettings(root *os.Root, name string) error {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot check %s: %w", name, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSettings {
		return fmt.Errorf("%s is not a regular settings file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSettings))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(data, &settings); err != nil {
		return fmt.Errorf("cannot check %s: %w", name, err)
	}
	if _, ok := settings["apiKeyHelper"]; ok {
		return fmt.Errorf("%s contains apiKeyHelper, which blocks the subscription login", name)
	}
	return nil
}

type FileStore struct{ Path string }

func (s FileStore) Load(context.Context) (string, error) {
	info, err := os.Stat(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNoSecret
	}
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("other users can read %s, run: chmod 600", s.Path)
	}
	data, err := os.ReadFile(s.Path)
	return string(data), err
}
