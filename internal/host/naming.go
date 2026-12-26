package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/claude"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/termtext"
)

const (
	namingTimeout = 90 * time.Second
	maxTitle      = 60
)

func (c *Created) name(ctx context.Context, h Host, description string) (name claude.Name, err error) {
	limited, cancel := context.WithTimeout(ctx, namingTimeout)
	defer cancel()
	if _, found, err := h.Store().Sandbox(); err != nil || !found {
		return name, err
	}
	if c.leave, err = h.Use(limited); err != nil {
		return name, late(ctx, limited, err)
	}
	info, found, err := h.known(limited)
	if err != nil || !found || !info.Ready {
		return name, late(ctx, limited, err)
	}
	name, err = h.askName(limited, description)
	name.Title = cleanTitle(name.Title)
	if err == nil && name.Title == "" {
		err = engine.ErrNoOutput
	}
	if err != nil {
		return claude.Name{}, late(ctx, limited, err)
	}
	return name, nil
}

func late(ctx, limited context.Context, err error) error {
	if err != nil && ctx.Err() == nil && limited.Err() != nil {
		return fmt.Errorf("Claude did not answer within %s", namingTimeout)
	}
	return err
}

func (h Host) askName(ctx context.Context, description string) (name claude.Name, err error) {
	user, err := h.Config()
	if err != nil {
		return name, err
	}
	provider, err := auth.New(user.AuthMode)
	if err != nil {
		return name, err
	}
	id := make([]byte, 6)
	rand.Read(id)
	b := h.box("naming-"+hex.EncodeToString(id), 0)
	if err := b.Check(ctx); err != nil {
		return name, err
	}
	defer func() { err = errors.Join(err, b.Remove(ctx)) }()
	agent := &claude.Claude{
		Box: b.With("MAX_THINKING_TOKENS=0"), Auth: provider, Home: h.Store().ClaudeHome,
		Repos: []claude.Repo{{Name: "task", Dir: b.HomeDir() + "/.flow/" + b.Task + "/tmp"}},
	}
	return agent.Name(ctx, engine.Call{RunID: rand.Text(), Log: io.Discard, Raw: io.Discard}, description)
}

func cleanTitle(text string) string {
	text = strings.Join(strings.Fields(termtext.Strip(text)), " ")
	text = strings.TrimSpace(strings.TrimRight(strings.Trim(text, "\"'`"), "."))
	if r := []rune(text); len(r) > maxTitle {
		text = strings.TrimSpace(string(r[:maxTitle-1])) + "…"
	}
	return text
}
