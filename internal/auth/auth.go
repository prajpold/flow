// Package auth ukrywa sposób logowania Claude'a za interfejsem Provider.
//
// v1 ma jedną implementację: subskrypcję. Klucz API wymagałby nowej
// implementacji i nowej wartości auth_mode, bez zmian w silniku. Żadna
// implementacja nie może sama przełączyć się na inny sposób logowania.
package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/prajpold/flow/internal/config"
)

// ErrNoSecret oznacza, że użytkownik się jeszcze nie zalogował.
var ErrNoSecret = errors.New("brak tokenu Claude'a, uruchom: flow login")

type Provider interface {
	// Preflight sprawdza przed fazą, czy logowanie jest możliwe i czy projekt
	// nie podmienia go na inne.
	Preflight(ctx context.Context, workspace string) error
	// Secret zwraca sekret. Trafia on do kontenera tylko przez stdin.
	Secret(ctx context.Context) (string, error)
	// Env opisuje środowisko procesu claude w kontenerze.
	Env() Env
	// CheckAPIKeySource ocenia pole apiKeySource ze zdarzenia system/init.
	CheckAPIKeySource(source string) error
}

// Env opisuje zmiany środowiska. Sekretu tu nie ma, jest tylko nazwa zmiennej,
// do której wczytuje go skrypt startowy w kontenerze.
type Env struct {
	SecretVar     string
	Set           map[string]string
	Unset         []string
	UnsetPrefixes []string
}

// SecretStore to miejsce zapisu sekretu na hoście. Gdy go nie ma, Load
// zwraca ErrNoSecret.
type SecretStore interface {
	Load(ctx context.Context) (string, error)
}

// New zwraca dostawcę dla auth_mode z konfiguracji użytkownika.
func New(mode string, store SecretStore) (Provider, error) {
	switch mode {
	case config.Subscription:
		return &subscription{store: store}, nil
	}
	return nil, fmt.Errorf("nieobsługiwane auth_mode %q", mode)
}
