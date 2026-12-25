package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
)

type statusJSON struct {
	State   state.State    `json:"state"`
	Running bool           `json:"running"`
	Allowed []state.Action `json:"allowed"`
}

func (a *app) status(ctx context.Context, asJSON bool) error {
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	if !asJSON {
		return a.showState(ctx, e)
	}
	st, running, err := e.Status(ctx)
	if err != nil {
		return err
	}
	// Pusta tablica zamiast null.
	out := statusJSON{State: st, Running: running, Allowed: []state.Action{}}
	if !running {
		out.Allowed = append(out.Allowed, st.Allowed()...)
	}
	return a.writeJSON(out)
}

func (a *app) writeJSON(v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := a.Stdout.Write(escapeControls(b.Bytes()))
	return err
}

// statusAll pokazuje zadania ze wszystkich repozytoriów. Nie potrzebuje
// bieżącego repozytorium.
func (a *app) statusAll(asJSON bool) error {
	if a.repo.Changed {
		return &engine.UsageError{Message: "--all i --repo wykluczają się"}
	}
	all, err := a.Repos.Collect(time.Now())
	if err != nil {
		return err
	}
	if asJSON {
		return a.writeJSON(all)
	}
	fmt.Fprint(a.out, describeAll(all))
	return nil
}

func describeAll(all repos.Overview) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if len(all.Repos) == 0 {
		line("flow nie zna jeszcze żadnego repozytorium. Doda je: flow trust")
	}
	if !all.LimitUntil.IsZero() {
		line("Limit subskrypcji jest wyczerpany, wspólnie dla wszystkich zadań. Spróbuj ponownie po: %s\n", localTime(all.LimitUntil))
	}
	for i, r := range all.Repos {
		if i > 0 {
			line("")
		}
		line("%s (%s)", r.Label, r.Path)
		if !r.Available {
			line("  Niedostępne: katalog repozytorium zniknął. Stan zadań został.")
		}
		if len(r.Tasks) == 0 {
			line("  Brak zadań.")
		}
		for _, t := range r.Tasks {
			line("  %s %s", t.State.Label(), t.State.Branch)
			if folder := t.State.Main().Worktree; folder != r.Path {
				line("    Katalog: %s", folder)
			}
			if len(t.State.Repos) > 1 {
				line("    Repozytoria: %s", repoNames(t.State))
			}
			switch {
			case !r.Available:
			case t.WorkspaceMissing:
				line("    Katalog zadania zniknął.")
			case t.Running:
				line("    Praca trwa.")
			case t.State.Phase.Working():
				line("    Poprzedni proces flow został zabity. Dalej: flow resume")
			default:
				if n := next(t.State); n != "" {
					line("    Dalej: %s", n)
				}
			}
		}
	}
	for _, err := range all.Errors {
		line("\nBłąd: %s", err)
	}
	return b.String()
}

func repoNames(st state.State) string {
	var out []string
	for _, r := range st.Repos {
		out = append(out, r.Name)
	}
	return strings.Join(out, ", ")
}

func localTime(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

// escapeControls zapisuje jako \uXXXX znaki sterujące, które encoding/json
// zostawia bez zmian (C1 i znaki kierunku pisma). Dane się nie zmieniają.
func escapeControls(data []byte) []byte {
	var b bytes.Buffer
	for _, r := range string(data) {
		if r != '\n' && r <= 0xffff && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.Bytes()
}

func (a *app) showState(ctx context.Context, e *engine.Engine) error {
	st, running, err := e.Status(ctx)
	if err != nil {
		return err
	}
	fmt.Fprint(a.out, describe(st, running))
	return nil
}

// describe opisuje stan dla człowieka.
func describe(st state.State, running bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if st.Branch == "" {
		line("%s", st.Label())
		line("HEAD nie wskazuje na branch, przełącz się na branch zadania.")
		return b.String()
	}
	line("%s %s", st.Label(), st.Branch)
	if st.Phase == state.AutoReview && st.Step != "" {
		line("Krok: %s, runda %d", st.Step, st.Round)
	}
	if st.Phase == state.Blocked {
		line("Powód: %s", st.Blocked.Message)
		if t := st.Blocked.RetryAfter; !t.IsZero() {
			line("Spróbuj ponownie po: %s", localTime(t))
		}
	}
	for _, r := range st.Repos {
		switch {
		case len(st.Repos) == 1 && r.MergeCommit != "":
			line("Połączone: %s", short(r.MergeCommit))
		case len(st.Repos) == 1:
		case r.MergeCommit != "":
			line("%s: %s, połączone %s", r.Name, r.Worktree, short(r.MergeCommit))
		default:
			line("%s: %s", r.Name, r.Worktree)
		}
	}
	switch {
	case running:
		line("Praca trwa. Przerwie ją: flow cancel")
	case st.Phase.Working():
		// Następna komenda silnika posprząta i przejdzie w BLOCKED.
		line("Poprzedni proces flow został zabity. Dalej: flow resume")
	default:
		if n := next(st); n != "" {
			line("Dalej: %s", n)
		}
	}
	return b.String()
}

// next podpowiada jedną komendę. Dozwolone są zawsze tylko te z st.Allowed.
func next(st state.State) string {
	allowed := st.Allowed()
	if len(allowed) == 0 {
		return ""
	}
	a := allowed[0]
	if slices.Contains(allowed, state.ActResume) {
		a = state.ActResume
	}
	cmd := "flow " + string(a)
	if a == state.ActPlan {
		cmd += ` "<opis>"`
	}
	if st.Blocked != nil && a == state.ActResume {
		switch st.Blocked.Reason {
		case state.AuthError:
			return "flow login, a potem " + cmd
		case state.TrustChanged:
			return "flow trust, a potem " + cmd
		}
	}
	return cmd
}
