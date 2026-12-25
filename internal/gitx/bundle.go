package gitx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/prajpold/flow/internal/state"
)

// WriteBundle wypisuje branch z całą historią, ale bez innych refów.
func (r Repo) WriteBundle(ctx context.Context, branch string, out io.Writer) error {
	shallow, err := r.line(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if shallow == "true" {
		return errors.New("repozytorium jest płytkim klonem, pobierz resztę historii: git fetch --unshallow")
	}
	return pipe(ctx, r.Command(ctx, "bundle", "create", "--quiet", "-", "refs/heads/"+branch), out)
}

// ImportBundle przenosi na branch commity z paczki, którą przygotował agent.
// Przy błędzie branch się nie zmienia. Nazwa brancha pochodzi z hosta, nigdy
// z paczki.
func (r Repo) ImportBundle(ctx context.Context, branch, file string) (head string, err error) {
	ref, tmp := "refs/heads/"+branch, "refs/flow/import/"+state.WorkspaceID(r.Root)
	current, err := r.Resolve(ctx, branch)
	if err != nil {
		return "", err
	}
	defer func() {
		_, delErr := r.run(context.WithoutCancel(ctx), "update-ref", "-d", tmp)
		if err == nil && delErr != nil {
			head, err = "", delErr
		}
	}()
	_, err = r.run(ctx, "-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true",
		"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		"--no-auto-maintenance", "--no-prune", "--refmap=", "--end-of-options", file, "+"+ref+":"+tmp)
	if err != nil {
		return "", fmt.Errorf("Git odrzucił paczkę agenta: %w", err)
	}
	next, err := r.commit(ctx, tmp)
	if err != nil {
		return "", err
	}
	// Przeniesione wcześniej, na przykład gdy flow padł tuż przed zapisem stanu.
	if done, err := r.IsAncestor(ctx, next, current); err != nil || done {
		return next, err
	}
	if ok, err := r.IsAncestor(ctx, current, next); err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("rozbieżna historia: commit agenta %s nie wychodzi z %s", next, current)
	}
	if err := r.noNewSubmodules(ctx, current, next); err != nil {
		return "", err
	}
	if err := r.advance(ctx, branch, current, next); err != nil {
		return "", err
	}
	return next, nil
}

// noNewSubmodules sprawdza każdy commit, a nie tylko ostatni.
func (r Repo) noNewSubmodules(ctx context.Context, from, to string) error {
	out, err := r.run(ctx, "log", "--format=", "--raw", "-m", "--no-renames", "--no-abbrev",
		"--no-ext-diff", "--no-textconv", "--no-color", "--no-show-signature", "--ignore-submodules=none", from+".."+to, "--")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		// :<stary tryb> <nowy tryb> <stary obiekt> <nowy obiekt> <zmiana>\t<plik>
		if f := strings.Fields(line); len(f) > 1 && strings.HasPrefix(line, ":") && f[1] == gitlink {
			return errors.New("agent dodał submoduł, a flow ich nie obsługuje")
		}
	}
	return nil
}

// advance przesuwa branch i indeks. Pliki w workspace już są nowe, bo zmienił
// je agent. Zaczętej zmiany nie przerywa, a gdy indeksu nie da się zapisać,
// cofa branch.
func (r Repo) advance(ctx context.Context, branch, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	ref := "refs/heads/" + branch
	if _, err := r.run(ctx, "update-ref", "-m", "flow: commity agenta", ref, to, from); err != nil {
		return err
	}
	open, err := r.Branch(ctx)
	if err == nil && open == branch {
		_, err = r.run(ctx, "read-tree", to)
	}
	if err != nil {
		_, undo := r.run(ctx, "update-ref", "-m", "flow: cofnięte", ref, from, to)
		return errors.Join(err, undo)
	}
	if open == branch {
		// Kod 1 oznacza tylko, że jakiś plik różni się od commita.
		if _, err := r.run(ctx, "update-index", "-q", "--refresh"); err != nil && exitCode(err) != 1 {
			return err
		}
	}
	return nil
}
