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

// subscription loguje rocznym tokenem z claude setup-token.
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
	// Token jest pierwszą linią stdin, więc nie może zawierać końca linii.
	if strings.ContainsAny(token, "\r\n\x00") {
		return "", errors.New("zapisany token Claude'a ma zły format, uruchom ponownie: flow login")
	}
	return token, nil
}

func (s *subscription) Env() Env {
	return Env{
		SecretVar: tokenVar,
		// Claude Code pomija wtedy dane logowania z plików ustawień.
		Set: map[string]string{"CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST": "1"},
		Unset: []string{
			"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_PROFILE",
		},
		UnsetPrefixes: []string{"CLAUDE_CODE_USE_"},
	}
}

func (s *subscription) CheckAPIKeySource(source string) error {
	if source != "none" {
		return fmt.Errorf("Claude użył innego logowania niż subskrypcja (apiKeySource: %q)", source)
	}
	return nil
}

func (s *subscription) Preflight(ctx context.Context, workspace string) error {
	if _, err := s.Secret(ctx); err != nil {
		return err
	}
	// os.Root nie pozwala wyjść dowiązaniem poza workspace.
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

// checkSettings szuka apiKeyHelper. Plik mógł przygotować agent, więc wszystko,
// czego nie da się pewnie odczytać, jest błędem.
func checkSettings(root *os.Root, name string) error {
	// O_NONBLOCK chroni przed zawieszeniem na potoku nazwanym.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("nie można sprawdzić %s: %w", name, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSettings {
		return fmt.Errorf("%s nie jest zwykłym plikiem ustawień", name)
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
		return fmt.Errorf("nie można sprawdzić %s: %w", name, err)
	}
	if _, ok := settings["apiKeyHelper"]; ok {
		return fmt.Errorf("%s zawiera apiKeyHelper, który blokuje logowanie subskrypcją", name)
	}
	return nil
}

// FileStore trzyma token w pliku z prawami 0600 (Linux). Keychain na macOS
// dojdzie razem z flow login.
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
		return "", fmt.Errorf("plik %s mogą czytać inni użytkownicy, ustaw: chmod 600", s.Path)
	}
	data, err := os.ReadFile(s.Path)
	return string(data), err
}
