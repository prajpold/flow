package sock

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func short(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "flow-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "data")
}

func TestOnlyTheOwnerReachesTheSocket(t *testing.T) {
	dir := short(t)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for path, mode := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, Name): 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v", path, info.Mode(), err)
		}
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := l.Accept()
		accepted <- c
	}()
	c, err := Dial(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if other := <-accepted; other == nil {
		t.Fatal("the owner was refused")
	}
	if allowed(os.Getuid()+1, nil) == nil || allowed(0, errors.New("unknown")) == nil || allowed(os.Getuid(), nil) != nil {
		t.Fatal("the user on the other side is not checked")
	}
}

func TestSocketPathIsNotReplacedBlindly(t *testing.T) {
	dir := short(t)
	if err := Dir(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, Name)
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(dir); err == nil {
		t.Fatal("a file was replaced with a socket")
	}
	os.Remove(path)
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	old.Close()
	l, err := Listen(dir)
	if err != nil {
		t.Fatal("a socket left by a killed daemon blocks the next one:", err)
	}
	l.Close()
	link := short(t)
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(link); err == nil {
		t.Fatal("a symlink was accepted as the directory")
	}
}
