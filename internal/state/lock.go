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

const (
	probeRetries = 20
	probeDelay   = 5 * time.Millisecond
)

type LockedError struct{ PID int }

func (e *LockedError) Error() string {
	if e.PID == os.Getpid() {
		return "flow is already working on this task"
	}
	if e.PID == 0 {
		return "another flow process is already working on this task"
	}
	return fmt.Sprintf("another flow process is already working on this task (PID %d)", e.PID)
}

type Lock struct{ f *os.File }

func (s Store) Lock(name string) (*Lock, error) {
	dir := filepath.Join(s.Root, "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
	for i := 0; i < probeRetries && errors.Is(err, syscall.EWOULDBLOCK); i++ {
		time.Sleep(probeDelay)
		err = flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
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

func WaitLock(ctx context.Context, path string) (*Lock, error) {
	return waitLock(ctx, path, syscall.LOCK_EX)
}

func waitLock(ctx context.Context, path string, how int) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := flock(f, how|syscall.LOCK_NB)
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

func (s Store) LockRepo(ctx context.Context, repoID string) (*Lock, error) {
	return WaitLock(ctx, filepath.Join(s.Root, "locks", "repo-"+repoID+".lock"))
}

func (l *Lock) Release() {
	l.f.Truncate(0)
	l.f.Close()
}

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

func (s Store) LockDaemon(ctx context.Context) (*Lock, error) {
	return WaitLock(ctx, filepath.Join(s.Root, "daemon.lock"))
}

func (s Store) stopMark() string { return filepath.Join(s.Root, "daemon.stopped") }

func (s Store) MarkDaemonStopped() error {
	return os.WriteFile(s.stopMark(), []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0o600)
}

func (s Store) DaemonStopped() time.Time {
	data, _ := os.ReadFile(s.stopMark())
	at, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(0, at)
}
