package client

import (
	"context"
	"errors"
	"time"

	"github.com/prajpold/flow/internal/api"
)

const retryPause = 300 * time.Millisecond

func (c *Client) Watch(ctx context.Context, retry <-chan struct{}, show func(api.Overview)) error {
	var now api.Overview
	first := true
	for ctx.Err() == nil {
		note, err := c.link(ctx, first)
		if err == nil {
			first = false
			err = stream(ctx, c, api.Prefix+"/changes", func(change api.Change) bool {
				if change.Empty() {
					return true
				}
				now = api.Overview{View: now.View.Apply(change), Link: api.Link{Note: note}, Known: true}
				show(now)
				return true
			})
		}
		if ctx.Err() != nil {
			break
		}
		now.Link = api.Link{Down: true, Text: "no connection to the flow daemon"}
		if c.temporary(err) {
			show(now)
			select {
			case <-ctx.Done():
			case <-retry:
			case <-time.After(retryPause):
			}
			continue
		}
		now.Link.Failed, now.Link.Text = true, err.Error()
		var failure *Failure
		if errors.As(err, &failure) {
			now.Link.Text, now.Link.Log = failure.Message, failure.Log
		}
		show(now)
		select {
		case <-ctx.Done():
		case <-retry:
			c.Retry()
		}
	}
	return ctx.Err()
}

func (c *Client) link(ctx context.Context, first bool) (string, error) {
	if first {
		return c.Connect(ctx)
	}
	h, err := c.ensure(ctx)
	if err != nil {
		return "", err
	}
	return c.fits(h)
}

func (c *Client) temporary(err error) bool {
	var cut *broken
	var failure *Failure
	if errors.As(err, &failure) {
		return c.mayStart()
	}
	return !Running(err) || errors.As(err, &cut) || api.CodeOf(err) == api.CodeClosing
}

func (c *Client) mayStart() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.starts) < maxStarts
}
