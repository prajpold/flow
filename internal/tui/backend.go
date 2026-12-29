package tui

import (
	"context"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
)

type Backend interface {
	Next(ctx context.Context) (api.Overview, error)
	Reconnect()
	RefreshRepos(ctx context.Context) error
	Create(ctx context.Context, id string, n api.NewTask, made func(slug string, warnings []string)) error
	Act(ctx context.Context, a api.Act) error
	Delete(ctx context.Context, r api.DeleteRequest) error
	Cancel(ctx context.Context, id string) error
	Plan(ctx context.Context, slug string) (api.PlanData, error)
	Draft(ctx context.Context, slug string, c plan.Comment) (plan.Comments, error)
	Notes(ctx context.Context, slug string) ([]api.Note, error)
	SaveNote(ctx context.Context, slug string, n api.Note) ([]api.Note, error)
	SentNotes(ctx context.Context, slug string) (api.SentNotes, error)
	Reviews(ctx context.Context, slug string) (api.Reviews, error)
	SaveReview(ctx context.Context, slug string, c api.ReviewChange) (api.Reviews, error)
	Code(ctx context.Context, slug string) ([]api.RepoCode, error)
	Preview(ctx context.Context, slug string) (api.MergeInfo, error)
	Merge(ctx context.Context, slug string, info api.MergeInfo) ([]api.Merged, error)
	Log(ctx context.Context, r api.LogRequest) (api.LogText, error)
	LastRepos() []string
	SaveLastRepos(ids []string) error
}
