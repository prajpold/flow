package state

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// LockedError oznacza, że nad zadaniem albo w jego katalogu pracuje inny proces
// flow.
type LockedError struct{ PID int }

func (e *LockedError) Error() string {
	if e.PID == 0 {
		return "nad tym zadaniem albo w jego katalogu działa już inny proces flow"
	}
	return fmt.Sprintf("nad tym zadaniem albo w jego katalogu działa już inny proces flow (PID %d)", e.PID)
}

// Lock to flock na pliku. System zwalnia go sam po śmierci procesu,
// a deskryptor nie przechodzi do procesów potomnych.
type Lock struct{ f *os.File }

// WorktreeLock to nazwa blokady katalogu roboczego. Sama blokada zadania nie
// wystarcza, bo w jednym katalogu mogą być zadania na różnych branchach.
func WorktreeLock(path string) string { return "worktree-" + WorkspaceID(path) }

// Lock bierze blokadę o tej nazwie (slug zadania albo WorktreeLock) albo od
// razu zwraca *LockedError.
func (s Store) Lock(name string) (*Lock, error) {
	dir := filepath.Join(s.Root, "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		defer f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &LockedError{PID: readPID(f)}
		}
		return nil, err
	}
	pid := []byte(strconv.Itoa(os.Getpid()) + "\n")
	if err := errors.Join(f.Truncate(0), writeAt(f, pid)); err != nil {
		f.Close()
		return nil, err
	}
	return &Lock{f: f}, nil
}

// WaitLock czeka na blokadę podanego pliku. Służy do krótkich operacji na
// danych wspólnych dla wielu procesów.
func WaitLock(ctx context.Context, path string) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &Lock{f: f}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// LockRepo chroni krótkie operacje na całym repozytorium: dodanie i usunięcie
// worktree oraz merge.
func (s Store) LockRepo(ctx context.Context, repoID string) (*Lock, error) {
	return WaitLock(ctx, filepath.Join(s.RepoDir(repoID), "repo.lock"))
}

// Release zwalnia blokadę. Plik zostaje: jego usunięcie pozwoliłoby dwóm
// procesom zablokować dwa różne pliki o tej samej nazwie.
func (l *Lock) Release() {
	l.f.Truncate(0)
	l.f.Close()
}

// LockOwner sprawdza, czy blokada jest zajęta, i podaje PID właściciela.
func (s Store) LockOwner(name string) (pid int, held bool, err error) {
	f, err := os.Open(filepath.Join(s.Root, "locks", name+".lock"))
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	err = flock(f, syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return readPID(f), true, nil
	}
	return 0, false, err
}

func flock(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if err != syscall.EINTR {
			return err
		}
	}
}

func writeAt(f *os.File, data []byte) error {
	_, err := f.WriteAt(data, 0)
	return err
}

func readPID(f *os.File) int {
	data, _ := io.ReadAll(io.NewSectionReader(f, 0, 32))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}
