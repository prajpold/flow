package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/sock"
)

const (
	helloWithin = 5 * time.Second
	startWithin = 10 * time.Second
	pause       = 50 * time.Millisecond
	backWithin  = 5 * time.Second
	silence     = 30 * time.Second
	maxLine     = 64 << 20
)

type Client struct {
	Home     string
	Build    string
	Protocol int
	Program  string
	Args     []string
	Env      []string

	once   sync.Once
	http   *http.Client
	mu     sync.Mutex
	starts []time.Time
}

type noDaemon struct{ err error }

func (e *noDaemon) Error() string { return "the flow daemon is not running: " + e.err.Error() }
func (e *noDaemon) Unwrap() error { return e.err }

type broken struct{ err error }

func (e *broken) Error() string {
	return "the connection to the flow daemon broke: " + e.err.Error()
}
func (e *broken) Unwrap() error { return e.err }

func Build() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil))[:16], nil
}

func (c *Client) protocol() int {
	if c.Protocol == 0 {
		return api.Protocol
	}
	return c.Protocol
}

func (c *Client) client() *http.Client {
	c.once.Do(func() {
		p := &http.Protocols{}
		p.SetUnencryptedHTTP2(true)
		c.http = &http.Client{Transport: &http.Transport{
			Protocols: p,
			HTTP2:     &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 10 * time.Second},
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				conn, err := sock.Dial(ctx, api.DataDir(c.Home))
				if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
					return nil, &noDaemon{err}
				}
				return conn, err
			},
		}}
	})
	return c.http
}

func (c *Client) send(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, "http://flow"+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	r.GetBody = nil
	resp, err := c.client().Do(r)
	if err != nil {
		var gone *noDaemon
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.As(err, &gone):
			return nil, gone
		}
		return nil, &broken{err}
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	e := &api.Error{}
	if json.NewDecoder(io.LimitReader(resp.Body, maxLine)).Decode(e) != nil || e.Code == "" {
		return nil, &broken{errors.New("the answer is not readable: " + resp.Status)}
	}
	return nil, e
}

func (c *Client) ask(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.send(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &broken{err}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (c *Client) Hello(ctx context.Context) (h api.Hello, err error) {
	limited, cancel := context.WithTimeout(ctx, helloWithin)
	defer cancel()
	err = c.ask(limited, http.MethodGet, "/hello", nil, &h)
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("the flow daemon did not answer within %s", helloWithin)
	}
	return h, err
}

func Running(err error) bool {
	var gone *noDaemon
	return !errors.As(err, &gone)
}

func (c *Client) Stop(ctx context.Context, ifIdle bool) error {
	return c.ask(ctx, http.MethodPost, "/stop", api.StopRequest{IfIdle: ifIdle}, nil)
}

func (c *Client) Connect(ctx context.Context) (note string, err error) {
	h, err := c.ensure(ctx)
	if err != nil {
		return "", err
	}
	if h.Protocol <= c.protocol() && (h.Protocol != c.protocol() || h.Build != c.Build) && h.Idle() {
		err := c.Stop(ctx, true)
		if err != nil && api.CodeOf(err) != api.CodeBusy && api.CodeOf(err) != api.CodeClosing && Running(err) {
			return "", err
		}
		if h, err = c.ensure(ctx); err != nil {
			return "", err
		}
	}
	return c.fits(h)
}

func (c *Client) fits(h api.Hello) (note string, err error) {
	switch {
	case h.Protocol > c.protocol():
		return "", &api.Error{Code: api.CodeProtocol, Message: "the running flow daemon is newer than this flow, update this flow"}
	case h.Protocol < c.protocol():
		return "", &api.Error{Code: api.CodeProtocol, Message: "the running flow daemon is older than this flow and is still in use, wait until it is idle or stop it with: flow daemon stop"}
	case h.Build != c.Build:
		return "the flow daemon runs another build and is replaced when it is idle", nil
	}
	return "", nil
}

func (c *Client) ensure(ctx context.Context) (api.Hello, error) {
	until := time.Now().Add(startWithin)
	var ended <-chan error
	for {
		h, err := c.Hello(ctx)
		if err == nil {
			return h, nil
		}
		var cut *broken
		closing := api.CodeOf(err) == api.CodeClosing || errors.As(err, &cut)
		if ctx.Err() != nil || Running(err) && !closing {
			return h, err
		}
		if !Running(err) && ended == nil {
			if ended, err = c.spawn(); err != nil {
				return h, err
			}
		}
		if time.Now().After(until) {
			if closing {
				return h, &api.Error{Code: api.CodeClosing, Message: "the flow daemon is closing, try again in a moment"}
			}
			return h, c.failed("the flow daemon did not start in time")
		}
		select {
		case <-ctx.Done():
			return h, ctx.Err()
		case err := <-ended:
			if err != nil {
				return h, c.failed("the flow daemon did not start")
			}
			ended = nil
		case <-time.After(pause):
		}
	}
}

func (c *Client) Call(ctx context.Context, name string, args, out any) error {
	if args == nil {
		args = struct{}{}
	}
	path := api.Prefix + "/call/" + name
	err := c.ask(ctx, http.MethodPost, path, args, out)
	if !c.again(ctx, err) {
		return err
	}
	if err := c.back(ctx); err != nil {
		return err
	}
	return c.ask(ctx, http.MethodPost, path, args, out)
}

func (c *Client) again(ctx context.Context, err error) bool {
	var cut *broken
	return err != nil && ctx.Err() == nil && (!Running(err) || errors.As(err, &cut) || api.CodeOf(err) == api.CodeClosing)
}

func (c *Client) back(ctx context.Context) error {
	h, err := c.ensure(ctx)
	if err == nil {
		_, err = c.fits(h)
	}
	return err
}

func lost(kind api.Kind) error {
	return &api.Error{Code: api.CodeLost, Message: fmt.Sprintf(
		"the connection to the flow daemon was lost during %q and it is not known how it ended; it was not repeated, check the task first", strings.ReplaceAll(string(kind), "-", " "))}
}

func (c *Client) Run(ctx context.Context, kind api.Kind, args any, on func(api.Event)) (json.RawMessage, error) {
	return c.RunAs(ctx, rand.Text(), kind, args, on)
}

func (c *Client) RunAs(ctx context.Context, id string, kind api.Kind, args any, on func(api.Event)) (json.RawMessage, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	start := api.Start{ID: id, Kind: kind, Args: raw}
	path := api.Prefix + "/ops"
	post := func() error {
		sure, cancel := context.WithTimeout(context.WithoutCancel(ctx), startWithin)
		defer cancel()
		return c.ask(sure, http.MethodPost, path, start, nil)
	}
	err = post()
	if err != nil && ctx.Err() == nil && (!Running(err) || api.CodeOf(err) == api.CodeClosing) {
		if err := c.back(ctx); err != nil {
			return nil, err
		}
		err = post()
	}
	var cut *broken
	if err != nil && !errors.As(err, &cut) {
		return nil, err
	}
	next, until := 0, time.Now().Add(backWithin)
	for {
		seen := next
		done, err := c.follow(ctx, start.ID, &next, on)
		switch {
		case done != nil && done.Error != nil:
			return done.Result, done.Error
		case done != nil:
			return done.Result, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case !Running(err) || api.CodeOf(err) == api.CodeNoSuchWork:
			return nil, lost(kind)
		}
		if next > seen {
			until = time.Now().Add(backWithin)
		}
		if time.Now().After(until) {
			return nil, lost(kind)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pause):
		}
	}
}

func (c *Client) follow(ctx context.Context, id string, next *int, on func(api.Event)) (done *api.Event, err error) {
	path := fmt.Sprintf("%s/ops/%s?from=%d", api.Prefix, id, *next)
	if on == nil {
		path += "&quiet=1"
	}
	err = stream(ctx, c, path, func(e api.Event) bool {
		if e.N < *next {
			return true
		}
		*next = e.N + 1
		if e.Done {
			done = &e
			return false
		}
		if on != nil {
			on(e)
		}
		return true
	})
	return done, err
}

func stream[T any](ctx context.Context, c *Client, path string, on func(T) bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := c.send(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	quiet := time.AfterFunc(silence, cancel)
	defer quiet.Stop()
	in := json.NewDecoder(resp.Body)
	for {
		var v T
		if err := in.Decode(&v); err != nil {
			return &broken{err}
		}
		quiet.Reset(silence)
		if !on(v) {
			return nil
		}
	}
}
