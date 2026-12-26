package tools

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/box"
)

type fakeUser struct {
	calls  [][]string
	kills  int
	answer func(ctx context.Context, n int, out io.Writer) error
}

func (f *fakeUser) Script(ctx context.Context, _ io.Reader, out io.Writer, _ string, args ...string) error {
	f.calls = append(f.calls, args)
	return f.answer(ctx, len(f.calls), out)
}

func (f *fakeUser) KillAll(context.Context) error { f.kills++; return nil }

func installer(t *testing.T, answer func(ctx context.Context, n int, out io.Writer) error) (Installer, *fakeUser) {
	f := &fakeUser{answer: answer}
	return Installer{User: f, Lock: filepath.Join(t.TempDir(), "locks", "tools.lock"), Timeout: 50 * time.Millisecond}, f
}

func TestValidate(t *testing.T) {
	for _, bad := range []map[string]string{
		{"node": ""}, {"node": "22 --force"}, {"node": "path:/x"}, {"npm:x": "1"}, {"-f": "1"}, {"node": "-1"}, {"../x": "1"}, {"node": "system"}, {"github:a/b": "1"},
	} {
		if Validate(bad) == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if err := Validate(map[string]string{"node": "24.18.0", "java": "21.0.13.1+2.0.LTS", "ruby": "3.4", "go": "latest"}); err != nil {
		t.Error(err)
	}
}

func TestInstallRetriesOnce(t *testing.T) {
	i, f := installer(t, func(ctx context.Context, n int, out io.Writer) error {
		if n == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	if err := i.Install(t.Context(), map[string]string{"node": "22", "java": "21"}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 3 || f.calls[0][0] != "java@21" || f.calls[1][0] != "java@21" || f.calls[2][0] != "node@22" || f.kills != 3 {
		t.Fatal(f.calls, f.kills)
	}

	i, f = installer(t, func(_ context.Context, _ int, out io.Writer) error {
		io.WriteString(out, "mise: no such version\n")
		return errors.New("exit status 1")
	})
	if err := i.Install(t.Context(), map[string]string{"node": "0"}); err == nil || !strings.Contains(err.Error(), "no such version") || len(f.calls) != 2 {
		t.Fatal(err, f.calls)
	}
}

func TestInstallCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	i, f := installer(t, func(context.Context, int, io.Writer) error { cancel(); return context.Canceled })
	if err := i.Install(ctx, map[string]string{"node": "22"}); !errors.Is(err, context.Canceled) || len(f.calls) != 1 || f.kills != 1 {
		t.Fatal(err, f.calls, f.kills)
	}
}

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.lock")
	unlock, err := lockFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := lockFile(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	unlock()
	if unlock, err = lockFile(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestParseEnv(t *testing.T) {
	env, err := parseEnv([]byte(`{"PATH":"/opt/flow-tools/data/installs/node/22/bin:/usr/bin:/opt/flow-tools/data/installs/../../x:/tasks/01/bin","JAVA_HOME":"/opt/flow-tools/data/installs/java/21","ANTHROPIC_API_KEY":"x","HOME":"/x","LD_PRELOAD":"x","bad name":"x","GH_TOKEN":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "PATH=/opt/flow-tools/data/installs/node/22/bin:" + basePath + "|JAVA_HOME=/opt/flow-tools/data/installs/java/21"
	if got := strings.Join(env, "|"); got != want {
		t.Fatal(got)
	}
	for _, bad := range []string{"", "[]", `{"PATH":"/usr/bin"}`} {
		if _, err := parseEnv([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestInContainer(t *testing.T) {
	if _, err := os.Stat("/etc/flow-image"); err != nil || os.Getenv("FLOW_REFUSED") != "" {
		t.Skip("needs the flow container")
	}
	var log bytes.Buffer
	i := New(filepath.Join(t.TempDir(), "tools.lock"), &log)
	want := map[string]string{"node": "24.18.0"}
	if err := i.Install(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if err := i.Install(t.Context(), map[string]string{"node": "0.0.1"}); err == nil {
		t.Fatal("installed a version that does not exist")
	}
	env, err := i.Env(t.Context(), want)
	if err != nil {
		t.Fatal(err)
	}
	u, err := box.Agent(30)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := u.With(env...).Script(t.Context(), nil, &out, `node --version; [ ! -w "$(command -v node)" ] || fail writable; npm --version >/dev/null`); err != nil || strings.TrimSpace(out.String()) != "v24.18.0" {
		t.Fatal(err, out.String(), env)
	}
	if _, err := i.Env(t.Context(), map[string]string{"node": "20.0.0"}); err == nil {
		t.Fatal("a tool that is not installed has an environment")
	}
}
