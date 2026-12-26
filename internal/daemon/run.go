package daemon

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/sock"
	"github.com/prajpold/flow/internal/state"
)

const (
	idleFor  = 10 * time.Minute
	lockFor  = 5 * time.Second
	lockTry  = 100 * time.Millisecond
	agentEnv = "SSH_AUTH_SOCK"
)

var pid = os.Getpid()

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
	if s.Log == nil {
		s.Log = os.Stderr
	}
	lock, err := s.alone(ctx, dir)
	if err != nil || lock == nil {
		return err
	}
	defer lock.Release()
	asked, err := strconv.ParseInt(os.Getenv(api.SpawnedEnv), 10, 64)
	stopped := s.Host.Store().DaemonStopped()
	if err == nil && stopped.After(time.Unix(0, asked)) && stopped.Before(time.Now()) {
		s.log("the daemon was stopped after this one was asked for")
		return nil
	}
	l, err := sock.Listen(dir)
	if err != nil {
		return err
	}
	if s.IdleFor == 0 {
		s.IdleFor = idleFor
	}
	return s.Serve(ctx, l)
}

func (s *Server) alone(ctx context.Context, dir string) (*state.Lock, error) {
	for until := time.Now().Add(lockFor); ; {
		limited, stop := context.WithDeadline(ctx, time.Now())
		lock, err := s.Host.Store().LockDaemon(limited)
		stop()
		if err == nil || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			return lock, err
		}
		conn, err := sock.Dial(ctx, dir)
		if err == nil {
			conn.Close()
			s.log("another flow daemon is already running")
			return nil, nil
		}
		if time.Now().After(until) {
			return nil, errors.New("another flow daemon holds its lock but does not answer")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockTry):
		}
	}
}
