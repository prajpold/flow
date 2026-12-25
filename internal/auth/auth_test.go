package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

type memory string

func (m memory) Load(context.Context) (string, error) { return string(m), nil }

func provider(t *testing.T, s SecretStore) Provider {
	t.Helper()
	t.Setenv(tokenVar, "")
	p, err := New("subscription", s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOnlySubscription(t *testing.T) {
	if _, err := New("api_key", memory("x")); err == nil {
		t.Fatal("v1 przyjęło klucz API")
	}
	p := provider(t, memory("x"))
	if p.CheckAPIKeySource("none") != nil || p.CheckAPIKeySource("ANTHROPIC_API_KEY") == nil || p.CheckAPIKeySource("") == nil {
		t.Fatal("zła ocena apiKeySource")
	}
}

func TestSecret(t *testing.T) {
	p := provider(t, memory(" zapisany\n"))
	if got, err := p.Secret(t.Context()); got != "zapisany" || err != nil {
		t.Fatal(got, err)
	}
	t.Setenv(tokenVar, "ze-zmiennej")
	if got, _ := p.Secret(t.Context()); got != "ze-zmiennej" {
		t.Fatal(got)
	}
	if _, err := provider(t, memory("")).Secret(t.Context()); !errors.Is(err, ErrNoSecret) {
		t.Fatal(err)
	}
	if _, err := provider(t, memory("a\nb")).Secret(t.Context()); err == nil {
		t.Fatal("token z końcem linii")
	}
}

func TestFileStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if _, err := (FileStore{path}).Load(t.Context()); !errors.Is(err, ErrNoSecret) {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte("x"), 0o644)
	if _, err := (FileStore{path}).Load(t.Context()); err == nil {
		t.Fatal("przyjęto token czytelny dla innych")
	}
	os.Chmod(path, 0o600)
	if got, err := (FileStore{path}).Load(t.Context()); got != "x" || err != nil {
		t.Fatal(got, err)
	}
}

func TestPreflightSettings(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(outside, []byte(`{}`), 0o600)
	cases := map[string]struct {
		setup func(file string) error
		ok    bool
	}{
		"brak pliku":        {func(string) error { return nil }, true},
		"zwykłe ustawienia": {func(f string) error { return os.WriteFile(f, []byte(`{"model":"opus"}`), 0o600) }, true},
		"apiKeyHelper":      {func(f string) error { return os.WriteFile(f, []byte(`{"apiKeyHelper":"x"}`), 0o600) }, false},
		"zły JSON":          {func(f string) error { return os.WriteFile(f, []byte(`{`), 0o600) }, false},
		"link na zewnątrz":  {func(f string) error { return os.Symlink(outside, f) }, false},
		"potok":             {func(f string) error { return syscall.Mkfifo(f, 0o600) }, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			os.Mkdir(filepath.Join(ws, ".claude"), 0o700)
			if err := c.setup(filepath.Join(ws, ".claude", "settings.local.json")); err != nil {
				t.Fatal(err)
			}
			if err := provider(t, memory("x")).Preflight(t.Context(), ws); (err == nil) != c.ok {
				t.Fatal(err)
			}
		})
	}
}
