package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/prajpold/flow/internal/config"
)

var ErrNoSecret = errors.New("no Claude token, run: flow login")

type Provider interface {
	Preflight(ctx context.Context, workspace string) error
	Secret(ctx context.Context) (string, error)
	Env() Env
	CheckAPIKeySource(source string) error
}

type Env struct {
	SecretVar     string
	Set           map[string]string
	Unset         []string
	UnsetPrefixes []string
}

type SecretStore interface {
	Load(ctx context.Context) (string, error)
}

func New(mode string, store SecretStore) (Provider, error) {
	switch mode {
	case config.Subscription:
		return &subscription{store: store}, nil
	}
	return nil, fmt.Errorf("unsupported auth_mode %q", mode)
}
