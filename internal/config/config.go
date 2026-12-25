// Package config wczytuje konfigurację użytkownika i repozytorium.
//
// Konfiguracja użytkownika leży poza workspace i tylko z niej pochodzą komendy
// uruchamiane na hoście. Konfigurację repozytorium może zmienić agent, więc
// dopuszcza ona jedynie cztery klucze.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"
)

// Subscription to jedyny sposób logowania w v1.
const Subscription = "subscription"

type Duration time.Duration

func (d *Duration) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return errors.New(`limit czasu musi być tekstem, na przykład "20m"`)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("zły limit czasu %q, przykład poprawnego: \"20m\"", s)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

type Timeouts struct {
	Up        Duration `json:"up"`
	Plan      Duration `json:"plan"`
	Implement Duration `json:"implement"`
	Tests     Duration `json:"tests"`
	Review    Duration `json:"review"`
	Fix       Duration `json:"fix"`
}

type User struct {
	EditorCmd            []string `json:"editor_cmd"`
	ReviewCmd            []string `json:"review_cmd"`
	AuthMode             string   `json:"auth_mode"`
	ClaudeExtraArgs      []string `json:"claude_extra_args"`
	AllowUnsafeContainer bool     `json:"allow_unsafe_container"`
	Timeouts             Timeouts `json:"timeouts"`
}

func DefaultUser() User {
	min := func(n int) Duration { return Duration(time.Duration(n) * time.Minute) }
	return User{
		EditorCmd: []string{"nvim"},
		ReviewCmd: []string{"tuicr", "--stdout", "{scope}"},
		AuthMode:  Subscription,
		Timeouts: Timeouts{
			Up: min(15), Plan: min(15), Implement: min(60),
			Tests: min(20), Review: min(20), Fix: min(30),
		},
	}
}

// LoadUser wczytuje plik użytkownika. Brak pliku oznacza wartości domyślne.
func LoadUser(path string) (User, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultUser(), nil
	}
	if err != nil {
		return User{}, err
	}
	u, err := ParseUser(data)
	if err != nil {
		return User{}, fmt.Errorf("%s: %w", path, err)
	}
	return u, nil
}

func ParseUser(data []byte) (User, error) {
	u := DefaultUser()
	if err := decodeStrict(data, &u); err != nil {
		return User{}, err
	}
	if len(u.EditorCmd) == 0 || u.EditorCmd[0] == "" {
		return User{}, errors.New("editor_cmd nie może być puste")
	}
	if len(u.ReviewCmd) == 0 || u.ReviewCmd[0] == "" {
		return User{}, errors.New("review_cmd nie może być puste")
	}
	if u.AuthMode != Subscription {
		return User{}, fmt.Errorf("auth_mode %q nie jest obsługiwane, jedyna wartość to %q", u.AuthMode, Subscription)
	}
	for _, arg := range u.ClaudeExtraArgs {
		if name, _, _ := strings.Cut(arg, "="); reservedArgs[name] {
			return User{}, fmt.Errorf("claude_extra_args nie może zawierać %s, tę opcję ustawia flow", name)
		}
	}
	t := u.Timeouts
	for name, d := range map[string]Duration{
		"up": t.Up, "plan": t.Plan, "implement": t.Implement,
		"tests": t.Tests, "review": t.Review, "fix": t.Fix,
	} {
		if d <= 0 {
			return User{}, fmt.Errorf("timeouts.%s musi być większe od zera", name)
		}
	}
	return u, nil
}

// reservedArgs to flagi, które zmieniłyby uprawnienia, format wyjścia albo
// sposób logowania. --settings mogłoby wskazać apiKeyHelper.
var reservedArgs = map[string]bool{
	"--bare": true, "-p": true, "--print": true, "--settings": true,
	"--output-format": true, "--input-format": true, "--json-schema": true, "--verbose": true,
	"--permission-mode": true, "--permission-prompts": true, "--permission-prompt-tool": true,
	"--dangerously-skip-permissions": true, "--allow-dangerously-skip-permissions": true,
	"--tools": true, "--allowedTools": true, "--allowed-tools": true,
	"--disallowedTools": true, "--disallowed-tools": true, "--add-dir": true,
}

type Repo struct {
	TestCmd              string   `json:"test_cmd"`
	MaxLoops             int      `json:"max_loops"`
	BaseBranch           string   `json:"base_branch,omitempty"`
	CriticalPathPatterns []string `json:"critical_path_patterns"`
}

// ParseRepo sprawdza .flow/config.json i uzupełnia wartości domyślne.
func ParseRepo(data []byte) (Repo, error) {
	r := Repo{
		MaxLoops: 2,
		CriticalPathPatterns: []string{
			"**/migration/**", "**/migrations/**", "**/db/**",
			"**/domain/**", "**/billing/**", "**/auth/**",
		},
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := decodeStrict(data, &r); err != nil {
			return Repo{}, fmt.Errorf(".flow/config.json: %w", err)
		}
	}
	if strings.TrimSpace(r.TestCmd) == "" {
		return Repo{}, errors.New(`brak test_cmd w .flow/config.json, przykład: {"test_cmd": "./gradlew test"}`)
	}
	if r.MaxLoops < 1 || r.MaxLoops > 10 {
		return Repo{}, fmt.Errorf("max_loops musi być od 1 do 10, a jest %d", r.MaxLoops)
	}
	for _, p := range r.CriticalPathPatterns {
		if err := checkPattern(p); err != nil {
			return Repo{}, fmt.Errorf("zły wzorzec w critical_path_patterns: %q", p)
		}
	}
	return r, nil
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("dodatkowa treść po końcu JSON")
	}
	return nil
}
