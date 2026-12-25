package gitx

import (
	"context"
	"strings"

	"github.com/prajpold/flow/internal/engine"
)

// diffArgs: bez zewnętrznych programów i niezależnie od ustawień użytkownika.
var diffArgs = []string{
	"-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false", "-c", "diff.orderFile=/dev/null",
	"diff", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all",
}

// Diff porównuje dwa drzewa lub commity. Niepusty prefix poprzedza ścieżki
// w treści diffa, żeby było widać, z którego repozytorium pochodzą.
func (r Repo) Diff(ctx context.Context, from, to, prefix string) (engine.Diff, error) {
	run := func(args ...string) (string, error) {
		return r.run(ctx, append(append(append([]string{}, diffArgs...), append([]string{"--no-color"}, args...)...), from, to, "--")...)
	}
	var d engine.Diff
	var err error
	var text []string
	if prefix != "" {
		text = []string{"--src-prefix=a/" + prefix + "/", "--dst-prefix=b/" + prefix + "/"}
	}
	if d.Text, err = run(text...); err != nil {
		return engine.Diff{}, err
	}
	if d.Stat, err = run("--stat=120"); err != nil {
		return engine.Diff{}, err
	}
	// Bez wykrywania zmian nazw: stara ścieżka też może być krytyczna.
	names, err := run("--name-only", "-z", "--no-renames")
	if err != nil {
		return engine.Diff{}, err
	}
	if names != "" {
		d.Files = strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	}
	return d, nil
}

// ShowArgs to argumenty dla diffa pokazywanego człowiekowi: zmiany od commita
// base do plików w katalogu.
func ShowArgs(base string) []string { return append(append([]string{}, diffArgs...), base, "--") }
