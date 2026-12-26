package daemon

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/sock"
)

const (
	idleFor  = 10 * time.Minute
	lockFor  = 5 * time.Second
	agentEnv = "SSH_AUTH_SOCK"
)

var pid = os.Getpid()

var ErrRunning = errors.New("another flow daemon is already running")

func (s *Server) Run(ctx context.Context) error {
	if os.Geteuid() == 0 {
		return errors.New("the flow daemon does not run as root")
	}
	if err := os.Unsetenv(agentEnv); err != nil {
		return err
	}
	signal.Ignore(syscall.SIGHUP)
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
	defer cancel()
	dir := host.DataDir(s.Host.Home)
	if err := sock.Dir(dir); err != nil {
		return err
	}
	limited, stop := context.WithTimeout(ctx, lockFor)
	defer stop()
	lock, err := s.Host.Store().LockDaemon(limited)
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrRunning
	}
	if err != nil {
		return err
	}
	defer lock.Release()
	l, err := sock.Listen(dir)
	if err != nil {
		return err
	}
	if s.IdleFor == 0 {
		s.IdleFor = idleFor
	}
	if s.Log == nil {
		s.Log = os.Stderr
	}
	return s.Serve(ctx, l)
}
