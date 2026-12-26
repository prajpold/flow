package sbxtest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/sandbox"
	"github.com/prajpold/flow/internal/sandbox/sbxtest/fakebox"
)

type Fake struct {
	t   testing.TB
	Dir string
}

var program string

func Main(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "flow-fakes-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	program = filepath.Join(dir, "fakebox")
	if out, err := exec.Command("go", "build", "-o", program, "github.com/prajpold/flow/internal/sandbox/sbxtest/fakebox/cmd").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "the fake programs could not be built: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

func New(t testing.TB) *Fake {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &Fake{t: t, Dir: dir}
	for _, name := range []string{"sbx", "bin/setsid", "bin/sudo"} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
		if err := os.Symlink(program, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.Set("version", `{"client":{"version":"v0.57.0","revision":"0","build_id":"0"},"server":{"state":"running","version":"v0.57.0","api_version":"0.68.0"}}`)
	f.Set("diagnose", `{"version":"1.1","checks":[{"id":"daemon","name":"Daemon","status":"pass","message":"healthy"},{"id":"authentication","name":"Authentication","status":"pass","message":"authenticated"}],"summary":{"pass":2,"warn":0,"fail":0,"skip":0}}`)
	f.Set("policy", `{"rules":[{"id":"default-ai-services","scope":"global","applies_to":"all","resource_type":"network","decision":"allow","resources":["api.anthropic.com:443","**.openai.com:443"],"status":"active","actions":["net:connect:tcp"]}]}`)
	f.Set("probe", `{"action":"net:connect:tcp","allowed":false,"context":"global","deny_kind":"implicit","governance":{"active":false},"reason":"No matching allow rule (default deny)","type":"network"}`)
	f.Set("secret-anthropic", `{"secrets":[{"scope":"global","type":"service","name":"anthropic","secret":"(oauth configured)"}]}`)
	f.Program("claude", `[ "$1" = --version ] && echo "2.1.300 (Claude Code)"`)
	f.Program("docker", `echo "$FLOW_TASK $*" >>"$FAKE_BOX/docker"`)
	f.Program("df", `echo "Filesystem 1024-blocks Used Available Capacity Mounted"; echo "overlay 30787492 3284 $(cat "$FAKE_BOX/../../free" 2>/dev/null || echo 29194960) 1% /"`)
	t.Cleanup(func() {
		for _, name := range fakebox.Names(dir) {
			fakebox.End(dir, name, "")
		}
	})
	return f
}

func (f *Fake) CLI() sandbox.CLI { return sandbox.CLI{Program: filepath.Join(f.Dir, "sbx")} }

func (f *Fake) Home(name string) string { return filepath.Join(f.Dir, "boxes", name, "home") }

func (f *Fake) Box(name string) sandbox.Box {
	return sandbox.Box{CLI: f.CLI(), Name: name, Task: "task-a1b2c3", Port: 20100, Home: f.Home(name)}
}

func (f *Fake) Set(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.Dir, name), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *Fake) Program(name, script string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.Dir, "bin", name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		f.t.Fatal(err)
	}
}

func (f *Fake) Calls() []string {
	data, _ := os.ReadFile(filepath.Join(f.Dir, "calls"))
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (f *Fake) Status(name string) string { return fakebox.Read(f.Dir, "boxes", name, "status") }
