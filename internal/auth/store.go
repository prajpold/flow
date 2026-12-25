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

const KeychainService = "flow-claude-token"

type TokenStore interface {
	SecretStore
	Save(ctx context.Context, token string) error
}

func HostStore(configDir string) TokenStore {
	if runtime.GOOS == "darwin" {
		return Keychain{}
	}
	return FileStore{Path: filepath.Join(configDir, "claude-token")}
}

func EnvOverride() (name string, set bool) {
	return tokenVar, strings.TrimSpace(os.Getenv(tokenVar)) != ""
}

const maxToken = 1500

func CleanToken(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", errors.New("no token given")
	case len(s) > maxToken:
		return "", errors.New("too long for a token from claude setup-token")
	case strings.HasPrefix(s, "sk-ant-api"):
		return "", errors.New("this is an API key, but flow uses the subscription; create a token with: claude setup-token")
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return "", errors.New("the token contains spaces or forbidden characters, paste it as one line")
		}
	}
	return s, nil
}

func (s FileStore) Save(_ context.Context, token string) (err error) {
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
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

type Keychain struct {
	Command string
	File    string
}

const (
	keychainAccount  = "flow"
	keychainNotFound = 44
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
		return "", fmt.Errorf("reading from Keychain: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func (k Keychain) Save(ctx context.Context, token string) error {
	line := fmt.Sprintf("add-generic-password -U -a %s -s %s -X %s",
		keychainAccount, KeychainService, hex.EncodeToString([]byte(token)))
	if k.File != "" {
		line += fmt.Sprintf(" %q", k.File)
	}
	cmd := k.command(ctx, "-i")
	cmd.Stdin = strings.NewReader(line + "\n")
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("saving to Keychain: %w", err)
	}
	saved, err := k.Load(ctx)
	if err != nil {
		return fmt.Errorf("saving to Keychain failed: %w", err)
	}
	if saved != token {
		return errors.New("saving to Keychain failed: the token read back is different")
	}
	return nil
}
