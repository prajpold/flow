package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/prajpold/flow/internal/state"
)

// cancelFile prosi proces, który pracuje nad zadaniem, o przerwanie. Sygnał by
// nie wystarczył, bo jeden proces może prowadzić kilka zadań.
const cancelFile = "cancel"

const cancelPoll = 200 * time.Millisecond

// Cancel przerywa pracę nad zadaniem, także w innym procesie. Resztą zajmuje
// się tamten proces.
func (e *Engine) Cancel() error {
	_, held, err := e.Store.LockOwner(e.Slug)
	if err != nil {
		return err
	}
	if !held {
		return usage("nad tym zadaniem nic nie pracuje")
	}
	return e.Store.Task(e.Slug).Write(cancelFile, nil)
}

// watchCancel anuluje context, gdy pojawi się prośba z Cancel.
func watchCancel(ctx context.Context, task state.Task) (context.Context, func(), error) {
	path := task.Path(cancelFile)
	// Prośba do procesu, który już skończył.
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ctx, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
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
					cancel()
				}
			}
		}
	}()
	return ctx, func() {
		close(stop)
		<-done
		cancel()
	}, nil
}
