package client

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/sock"
)

const (
	LogFile    = "daemon.log"
	logLimit   = 1 << 20
	tailBytes  = 4 << 10
	tailLines  = 12
	maxStarts  = 3
	startsSpan = time.Minute
)

type Failure struct {
	Message string
	Log     string
}

func (f *Failure) Error() string {
	if f.Log == "" {
		return f.Message
	}
	return f.Message + ", the end of its log:\n" + f.Log
}

func (c *Client) LogPath() string { return filepath.Join(api.DataDir(c.Home), LogFile) }

func (c *Client) failed(message string) error { return &Failure{message, c.logTail()} }

func (c *Client) logTail() string {
	f, err := os.Open(c.LogPath())
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	from := max(0, info.Size()-tailBytes)
	data := make([]byte, info.Size()-from)
	n, _ := f.ReadAt(data, from)
	lines := strings.Split(strings.TrimSpace(strings.ToValidUTF8(string(data[:n]), "")), "\n")
	return strings.Join(lines[max(0, len(lines)-tailLines):], "\n")
}

func (c *Client) Retry() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.starts = nil
}

func (c *Client) allowStart() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.starts = slices.DeleteFunc(c.starts, func(t time.Time) bool { return time.Since(t) > startsSpan })
	if len(c.starts) >= maxStarts {
		return false
	}
	c.starts = append(c.starts, time.Now())
	return true
}

func (c *Client) spawn() (<-chan error, error) {
	if os.Geteuid() == 0 {
		return nil, errors.New("flow does not run as root")
	}
	if !c.allowStart() {
		return nil, c.failed("the flow daemon keeps stopping and is not started again")
	}
	if err := sock.Dir(api.DataDir(c.Home)); err != nil {
		return nil, err
	}
	log, err := c.openLog()
	if err != nil {
		return nil, err
	}
	defer log.Close()
	args := c.Args
	if args == nil {
		args = []string{"daemon", "run"}
	}
	cmd := exec.Command(c.Program, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = c.Home, log, log
	cmd.Env = slices.DeleteFunc(append(os.Environ(), c.Env...), func(v string) bool { return strings.HasPrefix(v, "SSH_AUTH_SOCK=") })
	cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", api.SpawnedEnv, time.Now().UnixNano()))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	return ended, nil
}

func (c *Client) openLog() (*os.File, error) {
	path := c.LogPath()
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case info.Size() > logLimit:
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
