package auth

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanToken(t *testing.T) {
	if got, err := CleanToken(" sk-ant-oat01-abc\n"); got != "sk-ant-oat01-abc" || err != nil {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"", " \n", "a b", "a\nb", "ż", "sk-ant-api03-tajne", strings.Repeat("x", 5000)} {
		_, err := CleanToken(bad)
		if err == nil {
			t.Errorf("przyjęto %q", bad)
		} else if strings.Contains(err.Error(), "tajne") {
			t.Error("błąd zawiera token")
		}
	}
}

func TestFileStoreSave(t *testing.T) {
	s := FileStore{filepath.Join(t.TempDir(), "flow", "claude-token")}
	for _, token := range []string{"pierwszy", "drugi"} {
		if err := s.Save(t.Context(), token); err != nil {
			t.Fatal(err)
		}
		// Load odmawia, gdy prawa są szersze niż 0600.
		if got, err := s.Load(t.Context()); strings.TrimSpace(got) != token || err != nil {
			t.Fatal(got, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Dir(s.Path)); len(entries) != 1 {
		t.Fatal("zostały pliki tymczasowe", entries)
	}
}

// fakeSecurity udaje /usr/bin/security, żeby test nie dotykał Keychain.
func fakeSecurity(t *testing.T) (k Keychain, dir string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/sh
echo "$@" >> "` + dir + `/args"
case "$1" in
-i) cat > "` + dir + `/stdin" ;;
*) [ -f "` + dir + `/found" ] || exit 44; cat "` + dir + `/found" ;;
esac
`
	path := filepath.Join(dir, "security")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return Keychain{Command: path}, dir
}

func TestKeychain(t *testing.T) {
	k, dir := fakeSecurity(t)
	if _, err := k.Load(t.Context()); !errors.Is(err, ErrNoSecret) {
		t.Fatal(err)
	}
	const token = "sk-ant-oat01-tajne"
	// security mogło nic nie zapisać i skończyć się kodem 0.
	if err := k.Save(t.Context(), token); err == nil {
		t.Fatal("niezapisany token uznano za zapisany")
	}
	os.WriteFile(filepath.Join(dir, "found"), []byte(token+"\n"), 0o600)
	if err := k.Save(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	encoded := hex.EncodeToString([]byte(token))
	if strings.Contains(string(args), token) || strings.Contains(string(args), encoded) {
		t.Fatalf("token w argumentach procesu: %s", args)
	}
	stdin, _ := os.ReadFile(filepath.Join(dir, "stdin"))
	if !strings.Contains(string(stdin), "-s flow-claude-token -X "+encoded) {
		t.Fatalf("stdin: %s", stdin)
	}
}
