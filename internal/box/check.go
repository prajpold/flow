package box

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/prajpold/flow/internal/engine"
)

type Result struct {
	Name string
	Err  error
}

func Check(ctx context.Context, u User) error {
	for _, r := range Checks(ctx, u) {
		if r.Err != nil {
			return fmt.Errorf("%w: isolation check failed: %s: %w", engine.ErrContainer, r.Name, r.Err)
		}
	}
	return nil
}

func Checks(ctx context.Context, u User) []Result {
	list := []Result{{"flow image and user", checkImage()}}
	if list[0].Err != nil {
		return list
	}
	return append(list,
		Result{"no Docker access", checkDocker()},
		Result{"container privileges", fromFile("/proc/self/status", checkCapabilities)},
		Result{"no directories from the device", fromFile("/proc/self/mountinfo", checkMounts)},
		Result{"separate processes and network", checkNamespaces()},
		Result{"flow cannot become root", checkRoot(ctx)},
		Result{"task user " + u.Name, u.check(ctx)},
	)
}

func fromFile(name string, check func(string) error) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	return check(string(data))
}

func checkImage() error {
	info, err := os.Stat(imageFile)
	if err != nil {
		return errors.New("flow runs only inside its own container")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s was changed", imageFile)
	}
	if uid := os.Getuid(); uid != 1000 || os.Geteuid() != uid {
		return fmt.Errorf("flow runs as user %d, start it as the user flow: docker exec -u flow", uid)
	}
	return nil
}

func checkDocker() error {
	if os.Getenv("DOCKER_HOST") != "" {
		return errors.New("DOCKER_HOST is set in the container")
	}
	for _, name := range []string{"/var/run/docker.sock", "/run/docker.sock", "/run/containerd/containerd.sock", "/run/podman/podman.sock"} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the container has %s", name)
		}
	}
	return nil
}

const allowedCapabilities = 1<<6 | 1<<7 | 1<<29

func checkCapabilities(status string) error {
	for _, line := range strings.Split(status, "\n") {
		if value, ok := strings.CutPrefix(line, "CapBnd:"); ok {
			caps, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
			if err != nil {
				return err
			}
			if extra := caps &^ allowedCapabilities; extra != 0 {
				return fmt.Errorf("the container has additional capabilities (%#x), start it from docker/compose.yml", extra)
			}
			return nil
		}
	}
	return errors.New("cannot read the capabilities of the container")
}

func checkMounts(info string) error {
	readOnly := false
	for _, line := range strings.Split(strings.TrimSpace(info), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		f, fs := strings.Fields(left), strings.Fields(right)
		if !ok || len(f) < 6 || len(fs) < 1 {
			return fmt.Errorf("cannot read the mount list: %.80q", line)
		}
		root, target := f[3], f[4]
		if target == "/" {
			readOnly = slices.Contains(strings.Split(f[5], ","), "ro")
			continue
		}
		if !expectedMount(root, target, fs[0]) {
			return fmt.Errorf("unexpected mount %s, only the volumes from docker/compose.yml are allowed", target)
		}
	}
	if !readOnly {
		return errors.New("the main file system is writable, start the container with read_only")
	}
	return nil
}

func expectedMount(root, target, kind string) bool {
	switch target {
	case "/etc/resolv.conf", "/etc/hostname", "/etc/hosts", "/sbin/docker-init", "/usr/sbin/docker-init":
		return true
	case "/dev", "/dev/shm", "/run", "/tmp":
		return kind == "tmpfs" && root == "/"
	case "/dev/pts", "/dev/console":
		return kind == "devpts"
	case "/dev/mqueue":
		return kind == "mqueue"
	}
	switch {
	case target == "/proc" || strings.HasPrefix(target, "/proc/"):
		return kind == "proc" || kind == "tmpfs"
	case target == "/sys" || strings.HasPrefix(target, "/sys/"):
		return kind == "sysfs" || kind == "tmpfs" || kind == "cgroup" || kind == "cgroup2"
	}
	return path.Base(root) == "_data"
}

func checkNamespaces() error {
	if data, err := os.ReadFile("/proc/2/comm"); err == nil && strings.TrimSpace(string(data)) == "kthreadd" {
		return errors.New("the container shares processes with the device")
	}
	if _, err := os.Lstat("/sys/class/net/docker0"); err == nil {
		return errors.New("the container shares the network with the device")
	}
	return nil
}

func checkRoot(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "-u", "root", "--", "/usr/bin/true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return errors.New("sudo lets flow act as root")
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &exit):
		return nil
	}
	return err
}

const checkUser = `
[ "$(id -u)" = "$1" ] || fail "the process runs as another user"
while read -r key value rest; do
	case $key in
	NoNewPrivs:) [ "$value" = 1 ] || fail "the process can gain privileges"; nnp=1 ;;
	CapInh:|CapPrm:|CapEff:|CapAmb:) [ -z "$(printf %s "$value" | tr -d 0)" ] || fail "the process has capabilities" ;;
	esac
done </proc/self/status
[ "$nnp" = 1 ] || fail "cannot read the privileges of the process"
[ "$(stat -c %u:%g:%a "$HOME")" = "0:$1:770" ] || fail "$HOME has a wrong owner or mode"
for d in /home/flow /var/lib/flow /tasks/*; do
	[ "$d" != "$HOME" ] || continue
	if [ -r "$d" ] || [ -w "$d" ] || [ -x "$d" ]; then fail "the task user has access to $d"; fi
done
for f in /opt/flow-tools /usr/local/bin /usr/local/bin/flow /etc/flow-image; do
	[ ! -w "$f" ] || fail "the task user can change $f"
done
if sudo -n -u flow true 2>/dev/null; then fail "the task user can act as flow"; fi
`

func (u User) check(ctx context.Context) error {
	return u.Script(ctx, nil, io.Discard, checkUser, strconv.Itoa(u.ID))
}
