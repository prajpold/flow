package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/trust"
)

func (a *app) addCommands(root *cobra.Command) {
	var asJSON, all, forceDone, forceReset bool

	status := command("status [--all] [--json]", "pokazuje stan zadania i następny krok", 0, 0,
		func(ctx context.Context, _ []string) error {
			if all {
				return a.statusAll(asJSON)
			}
			return a.status(ctx, asJSON)
		})
	status.Flags().BoolVar(&all, "all", false, "pokazuje zadania ze wszystkich znanych repozytoriów")
	status.Flags().BoolVar(&asJSON, "json", false, "wypisuje stan jako JSON")

	done := command("done [--force]", "zapisuje Twoją zgodę na kod, bez merge", 0, 0,
		func(ctx context.Context, _ []string) error { return a.done(ctx, forceDone) })
	done.Flags().BoolVar(&forceDone, "force", false, "przyjmuje kod inny niż ten, który przeszedł testy i review")

	reset := command("reset [--force]", "archiwizuje zadanie i wraca do IDLE, kodu nie zmienia", 0, 0,
		func(ctx context.Context, _ []string) error { return a.reset(ctx, forceReset) })
	reset.Flags().BoolVar(&forceReset, "force", false, "porzuca commity agenta, których nie udało się przenieść")

	root.AddCommand(
		command("login", "zapisuje token subskrypcji z claude setup-token", 0, 0, a.login),
		command("trust", "zatwierdza konfigurację projektu i kontenera", 0, 0, a.trust),
		command("up", "podnosi kontener i sprawdza wymagania", 0, 0, a.up),
		command("down", "zatrzymuje kontener", 0, 0, a.down),
		command(`plan "<opis>"`, "zaczyna zadanie: agent przygotowuje plan", 1, 1,
			func(ctx context.Context, args []string) error {
				return a.work(ctx, "plan", func(e *engine.Engine) error { return e.Plan(ctx, args[0]) })
			}),
		command("edit-plan", "otwiera plan w edytorze", 0, 0, a.editPlan),
		command("approve", "przyjmuje plan: implementacja, testy, review i poprawki", 0, 0,
			func(ctx context.Context, _ []string) error {
				return a.work(ctx, "approve", func(e *engine.Engine) error { return e.Approve(ctx) })
			}),
		command("verify", "ponawia testy i review, na przykład po ręcznej poprawce", 0, 0,
			func(ctx context.Context, _ []string) error {
				return a.work(ctx, "verify", func(e *engine.Engine) error { return e.Verify(ctx) })
			}),
		command("review", "otwiera zmiany do Twojego review i zapisuje uwagi", 0, 0, a.review),
		command(`rework ["<uwagi>"]`, "zleca agentowi poprawki według Twoich uwag", 0, 1,
			func(ctx context.Context, args []string) error {
				return a.work(ctx, "rework", func(e *engine.Engine) error { return e.Rework(ctx, strings.Join(args, "")) })
			}),
		done,
		command("merge", "łączy zaakceptowany kod z głównym branchem", 0, 0, a.merge),
		command("resume", "wznawia zatrzymaną pracę", 0, 0,
			func(ctx context.Context, _ []string) error {
				return a.work(ctx, "resume", func(e *engine.Engine) error { return e.Resume(ctx) })
			}),
		command("cancel", "przerywa trwającą pracę, także z innego terminala", 0, 0, a.cancel),
		command("reset-loops", "daje zadaniu nowy limit poprawek", 0, 0, a.resetLoops),
		reset,
		status,
		command("tui", "otwiera interfejs pełnoekranowy", 0, 0, a.notBuilt("tui")),
	)
}

func (a *app) notBuilt(name string) func(context.Context, []string) error {
	return func(context.Context, []string) error {
		return fmt.Errorf("flow %s jeszcze nie działa, dojdzie w następnym etapie", name)
	}
}

// work prowadzi komendę, w której pracuje agent, i pokazuje wynik.
func (a *app) work(ctx context.Context, name string, fn func(*engine.Engine) error) error {
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	e.Output = a.logs
	a.working.Store(true)
	err = fn(e)
	a.working.Store(false)
	var blocked *engine.BlockedError
	if err == nil || errors.As(err, &blocked) {
		// Po Ctrl+C context jest już anulowany, a stan i tak chcemy pokazać.
		err = errors.Join(err, a.finish(context.WithoutCancel(ctx), e))
	}
	return err
}

// finish wypisuje artefakt, o którym teraz decyduje człowiek, i stan.
func (a *app) finish(ctx context.Context, e *engine.Engine) error {
	st, running, err := e.Status(ctx)
	if err != nil {
		return err
	}
	file := map[state.Phase]string{
		state.PlanReview: state.PlanFile, state.HumanReview: state.ReviewFile,
	}[st.Phase]
	if file != "" {
		text, err := e.Store.Task(st.Slug).Read(file)
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "\n%s\n", strings.TrimSpace(text))
	}
	fmt.Fprint(a.out, "\n"+describe(st, running))
	return nil
}

func (a *app) login(ctx context.Context, _ []string) error {
	// Zły auth_mode ma wyjść na jaw przed wklejeniem tokenu.
	if _, err := a.Config(); err != nil {
		return err
	}
	if a.Interactive {
		fmt.Fprint(a.err, "Token subskrypcji tworzy komenda claude setup-token. Uruchom ją tam, gdzie masz Claude Code, może być na innym komputerze.\nWklej token (nie będzie widoczny): ")
	}
	text, err := a.ReadToken(ctx)
	if a.Interactive {
		fmt.Fprintln(a.err)
	}
	if err != nil {
		return err
	}
	token, err := auth.CleanToken(text)
	if err != nil {
		return &engine.UsageError{Message: err.Error()}
	}
	if err := a.Tokens.Save(ctx, token); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Token zapisany.")
	if name, set := auth.EnvOverride(); set {
		fmt.Fprintf(a.out, "Uwaga: zmienna %s jest ustawiona i ma pierwszeństwo przed zapisanym tokenem.\n", name)
	}
	return nil
}

func (a *app) editPlan(ctx context.Context, _ []string) error {
	cfg, err := a.Config()
	if err != nil {
		return err
	}
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	path, err := e.PlanPath(ctx)
	if err != nil {
		return err
	}
	err = a.runChild(ctx, filepath.Dir(path), append(slices.Clone(cfg.EditorCmd), path), a.Stdout)
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("nie ma programu %q, zmień editor_cmd w ~/.config/flow/config.json", cfg.EditorCmd[0])
	}
	if err != nil {
		return err
	}
	// Edytor mógł utworzyć plik od nowa z szerszymi prawami.
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return a.showState(ctx, e)
}

func (a *app) review(ctx context.Context, _ []string) error {
	cfg, err := a.Config()
	if err != nil {
		return err
	}
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	infos, err := e.ReviewPreview(ctx)
	if err != nil {
		return err
	}
	many := len(infos) > 1
	infos = slices.DeleteFunc(infos, func(i engine.ReviewInfo) bool { return many && !i.Changed })
	if len(infos) == 0 {
		fmt.Fprintln(a.out, "Żadne repozytorium nie ma zmian.")
		return nil
	}

	var notes strings.Builder
	for _, info := range infos {
		if many {
			fmt.Fprintf(a.out, "\n%s\n", info.Name)
		}
		a.critical(info.CriticalFiles)
		repo := gitx.Repo{Root: info.Worktree, GitDir: info.GitDir}
		if err := a.warnHooks(ctx, repo); err != nil {
			return err
		}
		var text strings.Builder
		argv := expandReview(cfg.ReviewCmd, info)
		err = a.runChild(ctx, info.Worktree, argv, &text)
		if errors.Is(err, exec.ErrNotFound) {
			fmt.Fprintf(a.out, "Nie ma programu %q, pokazuję git diff.\n", argv[0])
			if err := a.gitDiff(ctx, repo, info.Base); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("%w; uwagi nie zostały zapisane", err)
		}
		if many && strings.TrimSpace(text.String()) != "" {
			fmt.Fprintf(&notes, "## Repozytorium %s\n\n", info.Name)
		}
		notes.WriteString(text.String())
		if many {
			notes.WriteString("\n")
		}
	}
	if errors.Is(err, exec.ErrNotFound) {
		fmt.Fprintln(a.out, "Uwagi podasz przez: flow rework \"<uwagi>\"")
		return nil
	}
	if err := e.SaveHumanReview(ctx, notes.String()); err != nil {
		return err
	}
	if strings.TrimSpace(notes.String()) == "" {
		fmt.Fprintln(a.out, "Bez uwag. Zgodę zapisze: flow done")
		return nil
	}
	fmt.Fprintf(a.out, "%s\n\nUwagi zapisane. Agent poprawi kod po: flow rework\n", strings.TrimSpace(notes.String()))
	return nil
}

// expandReview rozwija {scope} i {base}. Komenda startuje bez powłoki, więc
// {scope} musi zamienić się w osobne argumenty.
func expandReview(cmd []string, info engine.ReviewInfo) []string {
	var out []string
	for _, arg := range cmd {
		if arg == "{scope}" {
			if info.Head != info.Base {
				out = append(out, "-r", info.Base+"..HEAD")
			}
			out = append(out, "-w")
			continue
		}
		out = append(out, strings.ReplaceAll(arg, "{base}", info.Base))
	}
	return out
}

func (a *app) critical(files []string) {
	if len(files) == 0 {
		return
	}
	fmt.Fprintln(a.out, "Zmienione pliki krytyczne:")
	for _, f := range files {
		// %q pokazuje końce linii w nazwie, które udawałyby kolejny plik.
		fmt.Fprintln(a.out, "  "+strings.Trim(fmt.Sprintf("%q", f), `"`))
	}
}

func (a *app) done(ctx context.Context, force bool) error {
	if err := a.needTerminal("done"); err != nil {
		return err
	}
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	if err := e.Check(ctx, state.ActDone); err != nil {
		return err
	}
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	if force {
		fmt.Fprintln(a.out, "Uwaga: --force przyjmuje kod także wtedy, gdy zmienił się po ostatnich testach i review.")
	}
	if err := a.confirm(ctx, fmt.Sprintf("Zaakceptować kod na branchu %s? To jeszcze nie jest merge.", st.Branch)); err != nil {
		return err
	}
	if err := e.Done(ctx, force); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Zgoda zapisana. Dalej możesz:\n  połączyć kod lokalnie:   flow merge\n  albo wysłać branch i otworzyć pull request:\n")
	for _, r := range st.Repos {
		fmt.Fprintf(a.out, "    git%s push -u origin %s\n", in(st, r.Worktree), quote(st.Branch))
	}
	return nil
}

func (a *app) merge(ctx context.Context, _ []string) error {
	if err := a.needTerminal("merge"); err != nil {
		return err
	}
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	info, err := e.MergePreview(ctx)
	if err != nil {
		return err
	}
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	many := len(st.Repos) > 1
	var joins, merged []string
	for _, r := range info.Repos {
		if many {
			fmt.Fprintf(a.out, "\n%s\n", r.Name)
		}
		if r.AlreadyMerged {
			fmt.Fprintf(a.out, "Kod jest już w %s, zapiszę tylko, że jest połączony.\n", r.Base)
			merged = append(merged, r.Base)
			continue
		}
		join := info.Branch + " z " + r.Base
		if many {
			join = r.Name + ": " + join
		}
		joins = append(joins, join)
		fmt.Fprintf(a.out, "Merge: %s -> %s\nCommity: %d\n", info.Branch, r.Base, r.Commits)
		a.critical(r.CriticalFiles)
		if r.BehindOrigin {
			fmt.Fprintf(a.out, "Uwaga: lokalny %s jest za origin według ostatniego git fetch.\n", r.Base)
		}
		if r.BaseMoved {
			fmt.Fprintf(a.out, "Uwaga: %s zmienił się od początku zadania, a połączonego kodu nikt nie testował.\n", r.Base)
		}
	}
	question := "Połączyć " + strings.Join(joins, ", ") + "?"
	if len(joins) == 0 {
		question = "Zapisać zadanie jako połączone?"
	}
	if err := a.confirm(ctx, question); err != nil {
		return err
	}
	done, err := e.Merge(ctx, info)
	for _, m := range done {
		name := m.Base
		if many {
			name = m.Name + ": " + name
		}
		fmt.Fprintf(a.out, "Gotowe, %s wskazuje na %s.\n", name, short(m.Commit))
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Niczego nie wysłałem, zrobi to:")
	for _, r := range st.Repos {
		if r.ToMerge() || r.MergeCommit != "" {
			fmt.Fprintf(a.out, "  git%s push origin %s\n", in(st, r.Worktree), quote(r.BaseBranch))
		}
	}
	return nil
}

// in dodaje katalog do komendy Gita, gdy zadanie ma kilka repozytoriów.
func in(st state.State, dir string) string {
	if len(st.Repos) < 2 {
		return ""
	}
	return " -C " + quote(dir)
}

func (a *app) cancel(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	if err := e.Cancel(); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Wysłałem przerwanie. Wynik pokaże: flow status")
	return nil
}

func (a *app) resetLoops(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	if err := e.ResetLoops(ctx); err != nil {
		return err
	}
	return a.showState(ctx, e)
}

func (a *app) reset(ctx context.Context, force bool) error {
	if force {
		if err := a.needTerminal("reset --force"); err != nil {
			return err
		}
	}
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	if force {
		if err := e.Check(ctx, state.ActReset); err != nil {
			return err
		}
		if err := a.confirm(ctx, "Porzucić zadanie razem z commitami agenta, które nie trafiły na hosta?"); err != nil {
			return err
		}
	}
	if err := e.Reset(ctx, force); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Zadanie zarchiwizowane. Kod na branchu się nie zmienił.")
	return nil
}

func short(commit string) string { return commit[:min(len(commit), 12)] }

// quote przygotowuje nazwę brancha do wklejenia w powłoce. Git pozwala w niej
// na znaki takie jak $ i ;.
func quote(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-", r)
	}
	if strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (a *app) up(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	e.Output = a.logs
	if err := e.Up(ctx); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "\nKontener działa i spełnia wymagania.")
	return nil
}

func (a *app) down(ctx context.Context, _ []string) error {
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	if err := e.Down(ctx); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Kontener zatrzymany.")
	return nil
}

func (a *app) trust(ctx context.Context, _ []string) error {
	if err := a.needTerminal("trust"); err != nil {
		return err
	}
	e, err := a.engine(ctx)
	if err != nil {
		return err
	}
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	for i, r := range a.trustTargets(ctx, st) {
		if i > 0 {
			fmt.Fprintln(a.out)
		}
		if err := a.trustRepo(ctx, e, st, r); err != nil {
			return err
		}
	}
	return nil
}

// trustTargets wybiera repozytorium z podanego katalogu, a spoza katalogów
// zadania wszystkie jego repozytoria.
func (a *app) trustTargets(ctx context.Context, st state.State) []state.Repo {
	dir, err := filepath.Abs(a.repo.Value.String())
	if err != nil {
		return st.Repos
	}
	if repo, err := gitx.Find(ctx, dir); err == nil {
		for _, r := range st.Repos {
			if r.Worktree == repo.Root {
				return []state.Repo{r}
			}
		}
	}
	return st.Repos
}

func (a *app) trustRepo(ctx context.Context, e *engine.Engine, st state.State, r state.Repo) error {
	store := a.Trust(r)
	now, err := store.Files()
	if err != nil {
		return err
	}
	// Zadanie wymaga dokładnie swojego odcisku, więc powrót do wersji
	// zatwierdzonej kiedyś też potrzebuje zgody.
	old, err := store.Approved(r.TrustHash)
	if err != nil {
		return err
	}
	if st.Phase == state.Idle {
		if old, err = store.Approved(now.Fingerprint()); err != nil {
			return err
		}
		if old == nil {
			if old, err = store.Latest(); err != nil {
				return err
			}
		}
	}
	if old != nil && old.Fingerprint() == now.Fingerprint() {
		fmt.Fprintln(a.out, "Konfiguracja jest już zatwierdzona i się nie zmieniła.")
		return a.remember(ctx, r)
	}
	diff, err := trust.Diff(ctx, old, now)
	if err != nil {
		return err
	}
	access, err := now.HostAccess()
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, diff)
	if len(access) > 0 {
		fmt.Fprintln(a.out, "Ustawienia, które sięgają Twojego komputera:")
		for _, line := range access {
			fmt.Fprintln(a.out, "  "+line)
		}
	}
	if now.HasInitializeCommand() {
		fmt.Fprintln(a.out, "Uwaga: initializeCommand działa na Twoim komputerze, poza kontenerem, przy każdym jego starcie. Skryptów spoza .devcontainer, które uruchamia, flow nie pilnuje, a agent może je zmienić. Dlatego flow up odmówi, dopóki nie ustawisz allow_unsafe_container w ~/.config/flow/config.json.")
	}
	if err := a.confirm(ctx, "Zatwierdzić tę konfigurację dla "+r.Worktree+"?"); err != nil {
		return err
	}
	// Zapis obejmuje to, co człowiek zobaczył, nawet gdy pliki już są inne.
	if err := e.ApproveTrust(ctx, r.Worktree, func() (string, error) { return store.Approve(now) }); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Zatwierdzone.")
	return a.remember(ctx, r)
}

// remember dopisuje repozytorium do listy dla flow status --all.
func (a *app) remember(ctx context.Context, r state.Repo) error {
	if err := a.Repos.Add(ctx, repos.Of(gitx.Repo{Common: r.CommonDir})); err != nil {
		return fmt.Errorf("konfiguracja jest zatwierdzona, ale flow status --all nie pokaże tego repozytorium: %w", err)
	}
	return nil
}

// warnHooks: własny git człowieka uruchomiłby hooki, które może zmienić agent.
func (a *app) warnHooks(ctx context.Context, repo gitx.Repo) error {
	path, err := repo.HooksInWorkspace(ctx)
	if path != "" {
		fmt.Fprintf(a.out, "Uwaga: core.hooksPath wskazuje na %s w projekcie. Sprawdź te pliki, zanim użyjesz własnego gita, bo agent może je zmienić.\n", path)
	}
	return err
}
