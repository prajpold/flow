package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/prajpold/flow/internal/state"
)

const cancelFile = "cancel"

var ErrStopped = errors.New("stopped by a human")

const cancelPoll = 200 * time.Millisecond

func (e *Engine) Cancel() error {
	_, held, err := e.Store.LockOwner(e.Slug)
	if err != nil {
		return err
	}
	if !held {
		return usage("nothing is working on this task")
	}
	return e.Store.Task(e.Slug).Write(cancelFile, nil)
}

func watchCancel(ctx context.Context, task state.Task) (context.Context, func(), error) {
	path := task.Path(cancelFile)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ctx, nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(cancelPoll)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if os.Remove(path) == nil {
					cancel(ErrStopped)
				}
			}
		}
	}()
	return ctx, func() {
		close(stop)
		<-done
		cancel(nil)
	}, nil
}
