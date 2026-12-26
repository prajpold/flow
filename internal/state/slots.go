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

func (s Store) Slot(ctx context.Context, limit int, ports []int, wait func() error) (release func(), err error) {
	dir := filepath.Join(s.Root, "slots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for first := true; ; first = false {
		release, err := takeSlot(dir, limit, ports)
		if err != nil || release != nil {
			return release, err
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

func takeSlot(dir string, limit int, ports []int) (release func(), err error) {
	var held []*Lock
	free := func() {
		for _, l := range held {
			l.Release()
		}
	}
	for i := 0; i < limit && len(held) == 0; i++ {
		lock, err := tryLock(filepath.Join(dir, fmt.Sprintf("%d.lock", i)))
		if err != nil {
			return nil, err
		}
		if lock != nil {
			held = append(held, lock)
		}
	}
	if len(held) == 0 {
		return nil, nil
	}
	for _, port := range ports {
		lock, err := tryLock(filepath.Join(dir, fmt.Sprintf("port-%d.lock", port)))
		if err != nil || lock == nil {
			free()
			return nil, err
		}
		held = append(held, lock)
	}
	return free, nil
}

func tryLock(path string) (*Lock, error) {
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
