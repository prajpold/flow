package client

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

const settingsFile = "client.json"

type Window struct {
	c     *Client
	once  sync.Once
	retry chan struct{}
	fresh chan struct{}

	mu  sync.Mutex
	now api.Overview
}

func NewWindow(c *Client) *Window {
	return &Window{c: c, retry: make(chan struct{}, 1), fresh: make(chan struct{}, 1)}
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (w *Window) Next(ctx context.Context) (api.Overview, error) {
	w.once.Do(func() {
		go w.c.Watch(ctx, w.retry, func(now api.Overview) {
			w.mu.Lock()
			w.now = now
			w.mu.Unlock()
			signal(w.fresh)
		})
	})
	select {
	case <-ctx.Done():
		return api.Overview{}, ctx.Err()
	case <-w.fresh:
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now, nil
}

func (w *Window) Reconnect() { signal(w.retry) }

func (w *Window) RefreshRepos(ctx context.Context) error {
	var known api.RepoAnswer
	if err := w.c.Call(ctx, api.CallRepos, api.RepoQuery{}, &known); err != nil {
		return err
	}
	if known.Problem != "" {
		return errors.New(known.Problem)
	}
	return nil
}

func (w *Window) Create(ctx context.Context, id string, n api.NewTask, made func(slug string, warnings []string)) error {
	_, err := w.c.RunAs(ctx, id, api.KindCreate, n, func(e api.Event) {
		if e.Task != "" {
			made(e.Task, e.Warnings)
		}
	})
	return err
}

func (w *Window) Act(ctx context.Context, a api.Act) error {
	_, err := w.c.Run(ctx, api.KindAct, a, nil)
	return err
}

func (w *Window) Delete(ctx context.Context, r api.DeleteRequest) error {
	_, err := w.c.Run(ctx, api.KindDelete, r, nil)
	return err
}

func (w *Window) Cancel(ctx context.Context, id string) error {
	return w.c.Call(ctx, api.CallCancel, api.Target{Task: id}, nil)
}

func ask[T any](ctx context.Context, w *Window, name string, args any) (out T, err error) {
	err = w.c.Call(ctx, name, args, &out)
	return out, err
}

func (w *Window) Plan(ctx context.Context, slug string) (api.PlanData, error) {
	return ask[api.PlanData](ctx, w, api.CallPlan, api.Target{Task: slug})
}

func (w *Window) Draft(ctx context.Context, slug string, c plan.Comment) (plan.Comments, error) {
	return ask[plan.Comments](ctx, w, api.CallDraft, api.SaveDraft{Task: slug, Comment: c})
}

func (w *Window) Notes(ctx context.Context, slug string) ([]api.Note, error) {
	return ask[[]api.Note](ctx, w, api.CallNotes, api.Target{Task: slug})
}

func (w *Window) SentNotes(ctx context.Context, slug string) (api.SentNotes, error) {
	return ask[api.SentNotes](ctx, w, api.CallSentNotes, api.Target{Task: slug})
}

func (w *Window) SaveNote(ctx context.Context, slug string, n api.Note) ([]api.Note, error) {
	return ask[[]api.Note](ctx, w, api.CallSaveNote, api.SaveNote{Task: slug, Note: n})
}

func (w *Window) Reviews(ctx context.Context, slug string) (api.Reviews, error) {
	return ask[api.Reviews](ctx, w, api.CallReviews, api.Target{Task: slug})
}

func (w *Window) SaveReview(ctx context.Context, slug string, c api.ReviewChange) (api.Reviews, error) {
	return ask[api.Reviews](ctx, w, api.CallSaveReview, api.SaveReview{Task: slug, Change: c})
}

func (w *Window) Code(ctx context.Context, slug string) ([]api.RepoCode, error) {
	return ask[[]api.RepoCode](ctx, w, api.CallCode, api.Target{Task: slug})
}

func (w *Window) Log(ctx context.Context, r api.LogRequest) (api.LogText, error) {
	return ask[api.LogText](ctx, w, api.CallLog, r)
}

func (w *Window) Preview(ctx context.Context, slug string) (info api.MergeInfo, err error) {
	raw, err := w.c.Run(ctx, api.KindAcceptPreview, api.Target{Task: slug}, nil)
	if err != nil {
		return info, err
	}
	return info, json.Unmarshal(raw, &info)
}

func (w *Window) Merge(ctx context.Context, slug string, info api.MergeInfo) (done []api.Merged, err error) {
	raw, err := w.c.Run(ctx, api.KindAccept, api.MergeRequest{Task: slug, Info: info}, nil)
	if err != nil {
		return nil, err
	}
	return done, json.Unmarshal(raw, &done)
}

type settings struct {
	Repos []string `json:"repos"`
}

func (w *Window) LastRepos() []string {
	data, err := os.ReadFile(filepath.Join(api.ConfigDir(w.c.Home), settingsFile))
	if err != nil {
		return nil
	}
	var s settings
	if json.Unmarshal(data, &s) != nil {
		return nil
	}
	return s.Repos
}

func (w *Window) SaveLastRepos(ids []string) error {
	data, err := json.Marshal(settings{Repos: ids})
	if err != nil {
		return err
	}
	dir := api.ConfigDir(w.c.Home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	part, err := os.CreateTemp(dir, settingsFile+".*")
	if err != nil {
		return err
	}
	_, err = part.Write(append(data, '\n'))
	if err = errors.Join(err, part.Close()); err == nil {
		err = os.Rename(part.Name(), filepath.Join(dir, settingsFile))
	}
	if err != nil {
		if gone := os.Remove(part.Name()); !errors.Is(gone, fs.ErrNotExist) {
			err = errors.Join(err, gone)
		}
	}
	return err
}
