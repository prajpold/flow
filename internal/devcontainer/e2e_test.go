package devcontainer

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/trust"
)

// TestE2E działa w prawdziwym kontenerze i jest domyślnie wyłączony:
//
//	FLOW_E2E=1 go test -run TestE2E ./internal/devcontainer
//
// Potrzebuje działającego Dockera, devcontainer CLI w PATH i obrazu bazowego.
// Usuwa tylko kontener i obraz, które sam utworzył.
func TestE2E(t *testing.T) {
	if os.Getenv("FLOW_E2E") != "1" {
		t.Skip("ustaw FLOW_E2E=1")
	}
	home, err := os.UserHomeDir()
	must(t, err)
	for name, linked := range map[string]bool{"zwykle": false, "worktree": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Colima udostępnia kontenerom tylko katalog domowy.
			dir, err := os.MkdirTemp(home, ".flow-e2e-*")
			must(t, err)
			t.Cleanup(func() { os.RemoveAll(dir) })
			e2e(t, home, dir, linked)
		})
	}
}

func e2e(t *testing.T, home, dir string, linked bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	// Nazwa katalogu trafia do nazwy obrazu, więc musi być niepowtarzalna.
	main := filepath.Join(dir, strings.ToLower(strings.TrimPrefix(filepath.Base(dir), ".")))
	must(t, os.Mkdir(main, 0o700))
	git(t, main, "init", "-q", "-b", "main")
	for k, v := range map[string]string{"user.name": "Test", "user.email": "test@example.com", "commit.gpgsign": "false"} {
		git(t, main, "config", k, v)
	}
	write(t, main, "plik", "start\n")
	write(t, main, ".devcontainer/devcontainer.json", `{ "build": {"dockerfile": "Dockerfile"}, "remoteUser": "vscode", }`)
	write(t, main, ".devcontainer/Dockerfile", `FROM mcr.microsoft.com/devcontainers/base:ubuntu-24.04
RUN printf '#!/bin/sh\necho "2.1.999 (atrapa)"\n' > /usr/local/bin/claude && chmod +x /usr/local/bin/claude
`)
	git(t, main, "add", ".")
	git(t, main, "commit", "-q", "-m", "start")
	root := main
	if linked {
		root += "-zadanie"
		git(t, main, "worktree", "add", "-q", "-b", branch, root)
	} else {
		git(t, main, "switch", "-q", "-c", branch)
	}
	repo, err := gitx.Find(ctx, root)
	must(t, err)
	stateDir := filepath.Join(dir, "stan")
	var log bytes.Buffer
	c := &Container{
		Task: "e2e", Repos: []Repo{{Git: repo, Name: "projekt", StateDir: stateDir}}, Home: home, Private: []string{stateDir},
		Trust: trust.Store{Dir: filepath.Join(stateDir, "trust"), Workspace: root}, Log: &log,
	}
	files, err := c.Trust.Files()
	must(t, err)
	c.Hash, err = c.Trust.Approve(files)
	must(t, err)
	t.Cleanup(func() {
		// Etykieta zawiera niepowtarzalny katalog tego testu.
		out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=devcontainer.local_folder="+root).Output()
		for _, id := range strings.Fields(string(out)) {
			image, _ := exec.Command("docker", "inspect", "-f", "{{.Config.Image}}", id).Output()
			exec.Command("docker", "rm", "-f", id).Run()
			if name := strings.TrimSpace(string(image)); strings.HasPrefix(name, "vsc-"+filepath.Base(root)) {
				exec.Command("docker", "rmi", name).Run()
			}
		}
	})
	id, err := c.Up(ctx)
	if err != nil {
		t.Fatalf("%v\n%s", err, &log)
	}
	t.Logf("kontener %.12s", id)

	r := AgentRepo{Box: c}
	start, err := repo.Head(ctx)
	must(t, err)
	must(t, r.Prepare(ctx, branch, start))
	inBox := func(script string) string {
		t.Helper()
		var out bytes.Buffer
		if err := c.script(ctx, 0, nil, &out, script); err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return strings.TrimSpace(out.String())
	}
	if refs := inBox("git for-each-ref --format='%(refname)'; git status --porcelain"); refs != "refs/heads/"+branch {
		t.Fatalf("w kontenerze: %s", refs)
	}
	inBox("echo zmiana >> plik && git commit -qam krok && echo nowy > nowy")
	must(t, r.CommitLeftovers(ctx, "reszta"))
	want := inBox("git rev-parse HEAD")
	if got, err := r.Import(ctx, branch, start); got != want || err != nil {
		t.Fatal(got, want, err)
	}
	if clean, err := repo.Clean(ctx); !clean || err != nil {
		t.Fatal("host nie jest czysty:", err, git(t, root, "status", "--porcelain"))
	}
	if n, _ := repo.CountCommits(ctx, "main", branch); n != 2 {
		t.Fatal("commity:", n)
	}
	must(t, r.Prepare(ctx, branch, want))

	var out bytes.Buffer
	if code, err := c.RunTests(ctx, "KOD", ".", "echo wynik; echo blad >&2; exit 3", &out); code != 3 || err != nil || out.String() != "wynik\nblad\n" {
		t.Fatalf("%d, %v, %q", code, err, &out)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := c.RunTests(runCtx, "DLUGI", ".", "trap '' INT; sleep 300 & sleep 300", &bytes.Buffer{})
		done <- err
	}()
	for inBox("cat /tmp/flow-DLUGI.pid 2>/dev/null || true") == "" {
		time.Sleep(200 * time.Millisecond)
	}
	stop()
	<-done
	if ok, err := c.Alive(ctx, "DLUGI"); !ok || err != nil {
		t.Fatal("Alive:", ok, err)
	}
	must(t, c.Signal(ctx, "DLUGI", syscall.SIGTERM))
	time.Sleep(time.Second)
	if ok, err := c.Alive(ctx, "DLUGI"); ok || err != nil {
		t.Fatal("proces przeżył SIGTERM:", err)
	}
	if left := inBox("pgrep -x sleep -a | grep 300 || true"); left != "" {
		t.Fatal("zostały procesy:", left)
	}
	must(t, c.Stop(ctx))
	if ids, err := c.running(ctx); len(ids) != 0 || err != nil {
		t.Fatal(ids, err)
	}
	// Zatrzymany kontener wstaje ponownie z tym samym repozytorium agenta.
	if again, err := c.Up(ctx); again != id || err != nil {
		t.Fatal(again, err)
	}
}
