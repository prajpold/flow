package tools

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeBox struct {
	calls  [][]string
	answer func(ctx context.Context, n int, out io.Writer) (int, error)
}

func (f *fakeBox) Exec(ctx context.Context, _, _ string, args []string, _ io.Reader, out, _ io.Writer) (int, error) {
	f.calls = append(f.calls, args)
	return f.answer(ctx, len(f.calls), out)
}

func (f *fakeBox) Script(_ context.Context, _ io.Reader, out io.Writer, _ string, args ...string) error {
	f.calls = append(f.calls, args)
	_, err := io.WriteString(out, `{"PATH":"/home/agent/.flow/mise/data/installs/node/22/bin:/usr/bin"}`)
	return err
}

func installer(answer func(ctx context.Context, n int, out io.Writer) (int, error)) (Installer, *fakeBox) {
	f := &fakeBox{answer: answer}
	return Installer{Box: f, Home: "/home/agent", Timeout: 50 * time.Millisecond}, f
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
	i, f := installer(func(ctx context.Context, n int, _ io.Writer) (int, error) {
		if n == 2 {
			<-ctx.Done()
			return 0, ctx.Err()
		}
		return 0, nil
	})
	if err := i.Install(t.Context(), map[string]string{"node": "22", "java": "21"}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range f.calls {
		got = append(got, c[0])
	}
	if !slices.Equal(got, []string{miseVersion, "java@21", "java@21", "node@22"}) {
		t.Fatal(got)
	}

	i, f = installer(func(_ context.Context, n int, out io.Writer) (int, error) {
		if n == 1 {
			return 0, nil
		}
		io.WriteString(out, "mise: no such version\n")
		return 1, nil
	})
	if err := i.Install(t.Context(), map[string]string{"node": "0"}); err == nil || !strings.Contains(err.Error(), "no such version") || len(f.calls) != 3 {
		t.Fatal(err, f.calls)
	}

	i, f = installer(nil)
	if err := i.Install(t.Context(), nil); err != nil || len(f.calls) != 0 {
		t.Fatal(err, f.calls)
	}
}

func TestInstallCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	i, f := installer(func(context.Context, int, io.Writer) (int, error) { cancel(); return 0, context.Canceled })
	if err := i.Install(ctx, map[string]string{"node": "22"}); !errors.Is(err, context.Canceled) || len(f.calls) != 1 {
		t.Fatal(err, f.calls)
	}
}

func TestEnv(t *testing.T) {
	i, f := installer(nil)
	env, err := i.Env(t.Context(), map[string]string{"node": "22", "go": "1.25"})
	if err != nil || len(env) != 1 || !slices.Equal(f.calls[0], []string{"go@1.25", "node@22"}) {
		t.Fatal(env, err, f.calls)
	}
	root := "/home/agent/.flow/mise/data/installs/"
	env, err = parseEnv([]byte(`{"PATH":"`+root+`node/22/bin:relative:/usr/bin:`+root+`../x","JAVA_HOME":"`+root+`java/21","ANTHROPIC_API_KEY":"x","HOME":"/x","LD_PRELOAD":"x","bad name":"x","GH_TOKEN":"x"}`), root)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(env, "|"); got != "PATH="+root+"node/22/bin:/usr/bin|JAVA_HOME="+root+"java/21" {
		t.Fatal(got)
	}
	for _, bad := range []string{"", "[]", `{"PATH":"/usr/bin"}`} {
		if _, err := parseEnv([]byte(bad), root); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestHosts(t *testing.T) {
	if Hosts(nil) != nil || !slices.Contains(Hosts(map[string]string{"node": "22"}), "nodejs.org:443") {
		t.Fatal(Hosts(nil))
	}
}
