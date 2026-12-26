package e2e

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const image = "flow-e2e"

type container struct {
	name string
	bins string
}

func run(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(cmd.Args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	return run(t, exec.Command("docker", args...))
}

func setup(t *testing.T) string {
	t.Helper()
	if os.Getenv("FLOW_E2E") != "1" {
		t.Skip("set FLOW_E2E=1")
	}
	if os.Getenv("FLOW_E2E_NO_BUILD") != "1" {
		docker(t, "build", "-q", "-t", image, "-f", "../docker/Dockerfile", "..")
	}
	return t.TempDir()
}

func build(t *testing.T, bins, pkg string) string {
	t.Helper()
	arch := docker(t, "image", "inspect", "-f", "{{.Architecture}}", image)
	bin := filepath.Join(bins, pkg+".test")
	cmd := exec.Command("go", "test", "-c", "-o", bin, "../internal/"+pkg)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	run(t, cmd)
	return bin
}

func start(t *testing.T) container {
	t.Helper()
	c := container{name: fmt.Sprintf("flow-e2e-%d", os.Getpid()), bins: t.TempDir()}
	override := filepath.Join(c.bins, "override.yml")
	text := fmt.Sprintf("services:\n  flow:\n    container_name: %s\n    image: %s\n    pull_policy: never\n    restart: \"no\"\n", c.name, image)
	if err := os.WriteFile(override, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	compose := []string{"compose", "-p", c.name, "-f", "../docker/compose.yml", "-f", override}
	t.Cleanup(func() {
		if out, err := exec.Command("docker", append(compose, "down", "--volumes", "--timeout", "2")...).CombinedOutput(); err != nil {
			t.Errorf("docker compose down: %v\n%s", err, out)
		}
	})
	docker(t, append(compose, "up", "-d", "--no-build")...)
	return c
}

func (c container) test(t *testing.T, bin string, args ...string) {
	t.Helper()
	stream(t, bin, append([]string{"exec", "-i", "-u", "flow", c.name}, launch(args...)...)...)
}

func launch(args ...string) []string {
	script := `d=/home/flow; [ -w "$d" ] || d=/tasks; f=$(mktemp -p "$d") || exit 1; cat >"$f" && chmod 0700 "$f" && "$f" "$@" </dev/null; c=$?; rm -f "$f"; exit $c`
	return append([]string{"sh", "-c", script, "sh"}, args...)
}

func stream(t *testing.T, bin string, args ...string) {
	t.Helper()
	f, err := os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = f, &out, &out
	if err := cmd.Run(); err != nil {
		t.Errorf("%v\n%s", err, &out)
		return
	}
	t.Log(out.String())
}

func TestPackagesInContainer(t *testing.T) {
	t.Parallel()
	bins := setup(t)
	c := start(t)
	for _, pkg := range []string{"box", "tools"} {
		t.Run(pkg, func(t *testing.T) {
			t.Parallel()
			c.test(t, build(t, bins, pkg), "-test.v", "-test.timeout=10m")
		})
	}
}

func TestUnsafeContainerIsRefused(t *testing.T) {
	bin := build(t, setup(t), "box")
	safe := []string{"--cap-drop=ALL", "--cap-add=SETUID", "--cap-add=SETGID", "--cap-add=AUDIT_WRITE", "--read-only", "--tmpfs=/tmp:mode=1777", "--tmpfs=/run:mode=0755", "--init"}
	for name, c := range map[string]struct {
		want string
		args []string
	}{
		"privileged":    {"additional capabilities", []string{"--privileged", "--read-only", "--tmpfs=/tmp:mode=1777", "--tmpfs=/run:mode=0755"}},
		"defaults":      {"additional capabilities", nil},
		"docker socket": {"docker.sock", append([]string{"-v", "/var/run/docker.sock:/var/run/docker.sock"}, safe...)},
		"hidden socket": {"unexpected mount /srv/s", append([]string{"-v", "/var/run/docker.sock:/srv/s"}, safe...)},
		"host pid":      {"shares processes", append([]string{"--pid=host"}, safe...)},
		"host network":  {"shares the network", append([]string{"--network=host"}, safe...)},
		"as root":       {"runs as user 0", append([]string{"-u", "0"}, safe...)},
		"writable root": {"writable", []string{"--cap-drop=ALL", "--cap-add=SETUID", "--cap-add=SETGID", "--cap-add=AUDIT_WRITE"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := append([]string{"run", "--rm", "-i", "-v", "/home/flow", "-v", "/tasks", "-e", "FLOW_REFUSED=" + c.want}, c.args...)
			stream(t, bin, append(append(args, image), launch("-test.v", "-test.run=^TestCheckRefused$")...)...)
		})
	}
}
