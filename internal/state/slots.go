package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const slotPoll = 200 * time.Millisecond

func (s Store) Slot(ctx context.Context, limit int, wait func() error) (*Lock, error) {
	dir := filepath.Join(s.Root, "slots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for first := true; ; first = false {
		for i := range limit {
			lock, err := trySlot(filepath.Join(dir, fmt.Sprintf("%d.lock", i)))
			if err != nil || lock != nil {
				return lock, err
			}
		}
		if first {
			if err := wait(); err != nil {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(slotPoll):
		}
	}
}

func trySlot(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return &Lock{f: f}, nil
}
