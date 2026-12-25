package auth

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// KeychainService to nazwa wpisu w Keychain.
const KeychainService = "flow-claude-token"

// TokenStore to magazyn, do którego zapisuje flow login.
type TokenStore interface {
	SecretStore
	Save(ctx context.Context, token string) error
}

// HostStore wybiera magazyn dla systemu: Keychain na macOS, plik na Linuksie.
func HostStore(configDir string) TokenStore {
	if runtime.GOOS == "darwin" {
		return Keychain{}
	}
	return FileStore{Path: filepath.Join(configDir, "claude-token")}
}

// EnvOverride podaje nazwę zmiennej, która ma pierwszeństwo przed zapisanym
// tokenem, i mówi, czy jest ustawiona.
func EnvOverride() (name string, set bool) {
	return tokenVar, strings.TrimSpace(os.Getenv(tokenVar)) != ""
}

// maxToken mieści się z zapasem w limicie linii security -i.
const maxToken = 1500

// CleanToken sprawdza token wklejony przez użytkownika. Błąd nigdy nie
// zawiera jego treści.
func CleanToken(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", errors.New("nie podano tokenu")
	case len(s) > maxToken:
		return "", errors.New("to za długie na token z claude setup-token")
	case strings.HasPrefix(s, "sk-ant-api"):
		return "", errors.New("to klucz API, a flow korzysta z subskrypcji; token utworzy komenda: claude setup-token")
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return "", errors.New("token zawiera spacje albo niedozwolone znaki, wklej go w jednej linii")
		}
	}
	return s, nil
}

// Save zapisuje token atomowo z prawami 0600.
func (s FileStore) Save(_ context.Context, token string) (err error) {
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// CreateTemp tworzy plik z prawami 0600.
	f, err := os.CreateTemp(dir, ".claude-token.tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	if _, err = f.WriteString(token + "\n"); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.Path)
}

// Keychain trzyma token w Keychain macOS przez systemowe narzędzie security.
type Keychain struct {
	// Command zastępuje /usr/bin/security w testach.
	Command string
	// File wskazuje inny plik Keychain niż domyślny.
	File string
}

const (
	keychainAccount  = "flow"
	keychainNotFound = 44 // errSecItemNotFound
)

func (k Keychain) command(ctx context.Context, args ...string) *exec.Cmd {
	name := k.Command
	if name == "" {
		name = "/usr/bin/security"
	}
	return exec.CommandContext(ctx, name, args...)
}

func (k Keychain) Load(ctx context.Context) (string, error) {
	args := []string{"find-generic-password", "-a", keychainAccount, "-s", KeychainService, "-w"}
	if k.File != "" {
		args = append(args, k.File)
	}
	cmd := k.command(ctx, args...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.As(err, &exit) && exit.ExitCode() == keychainNotFound:
		return "", ErrNoSecret
	case err != nil:
		return "", fmt.Errorf("odczyt z Keychain: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// Save podaje token przez stdin (security -i), bo argumenty procesu widzą
// inne programy.
func (k Keychain) Save(ctx context.Context, token string) error {
	line := fmt.Sprintf("add-generic-password -U -a %s -s %s -X %s",
		keychainAccount, KeychainService, hex.EncodeToString([]byte(token)))
	if k.File != "" {
		line += fmt.Sprintf(" %q", k.File)
	}
	cmd := k.command(ctx, "-i")
	cmd.Stdin = strings.NewReader(line + "\n")
	// Wyjścia security nie dołączamy do błędu, bo mogłoby powtórzyć token.
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("zapis w Keychain: %w", err)
	}
	// security -i nie zawsze zgłasza błąd kodem wyjścia.
	saved, err := k.Load(ctx)
	if err != nil {
		return fmt.Errorf("zapis w Keychain się nie udał: %w", err)
	}
	if saved != token {
		return errors.New("zapis w Keychain się nie udał: odczytany token jest inny")
	}
	return nil
}
