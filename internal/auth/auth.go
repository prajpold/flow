package auth

import (
	"fmt"

	"github.com/prajpold/flow/internal/config"
)

type Provider interface {
	LoginProgram() (program []string, instruction string)
	CheckSettings(name string, data []byte) error
	CheckAPIKeySource(source string) error
}

func New(mode string) (Provider, error) {
	switch mode {
	case config.Subscription:
		return subscription{}, nil
	}
	return nil, fmt.Errorf("unsupported auth_mode %q", mode)
}
