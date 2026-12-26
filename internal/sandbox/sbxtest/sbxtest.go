package sbxtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/sandbox"
)

const variable = "FLOW_FAKE_SBX"

type Fake struct {
	t   testing.TB
	Dir string
}

const openSpec = `#!/bin/sh
change=$2
case $1 in
validate) echo '{"items":[{"id":"x","type":"change","valid":true,"issues":[]}]}' ;;
archive)
	to=openspec/changes/archive/2026-12-26-$change
	mkdir -p openspec/changes/archive && mv "openspec/changes/$change" "$to" || exit 1
	for f in "$to"/specs/*/spec.md; do
		[ ! -e "$f" ] || { d=openspec/specs/$(basename "$(dirname "$f")") && mkdir -p "$d" && cp "$f" "$d/spec.md"; }
	done
	echo '{"archive":{"archivedAs":"2026-12-26-'"$change"'"}}' ;;
new) mkdir -p "openspec/changes/$3" && echo '{}' ;;
instructions) echo '{"artifactId":"'"$2"'","instruction":"Official text for '"$2"'"}' ;;
config) ;;
init)
	for name in openspec-apply-change openspec-verify-change; do
		mkdir -p ".claude/skills/$name" && printf -- '---\nname: %s\nallowed-tools: Bash(openspec:*)\n---\nDo it\n' "$name" >".claude/skills/$name/SKILL.md"
	done ;;
*) echo "unknown command $1" >&2; exit 1 ;;
esac
`

func Main(m *testing.M) {
	dir, program := os.Getenv(variable), filepath.Base(os.Args[0])
	if !filepath.IsAbs(dir) && (program == "sbx" || program == "setsid" || program == "sudo") {
		os.Exit(125)
	}
	switch program {
	case "sbx":
		os.Exit(sbx(dir, os.Args[1:]))
	case "setsid":
		os.Exit(setsid(os.Args[1:]))
	case "sudo":
		os.Exit(sudo(dir, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func New(t testing.TB) *Fake {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &Fake{t: t, Dir: dir}
	for _, name := range []string{"sbx", "bin/setsid", "bin/sudo"} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
		if err := os.Symlink(self, filepath.Join(dir, name)); err != nil {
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
	t.Setenv(variable, dir)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Cleanup(func() {
		for _, name := range names(dir) {
			end(dir, name, "")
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

func (f *Fake) Status(name string) string { return read(f.Dir, "boxes", name, "status") }

func read(parts ...string) string {
	data, _ := os.ReadFile(filepath.Join(parts...))
	return string(data)
}

func names(dir string) []string {
	entries, _ := os.ReadDir(filepath.Join(dir, "boxes"))
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func end(dir, name, task string) {
	pids, _ := os.ReadDir(filepath.Join(dir, "boxes", name, "pids"))
	for _, p := range pids {
		if task != "" && read(dir, "boxes", name, "pids", p.Name()) != task {
			continue
		}
		if pid, err := strconv.Atoi(p.Name()); err == nil && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		os.Remove(filepath.Join(dir, "boxes", name, "pids", p.Name()))
	}
}

func sbx(dir string, args []string) int {
	line, _ := json.Marshal(args)
	if log, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		log.Write(append(line, '\n'))
		log.Close()
	}
	fail := func(format string, args ...any) int { fmt.Fprintf(os.Stderr, "ERROR: "+format+"\n", args...); return 1 }
	if len(args) < 2 || args[0] != "--no-input" {
		return fail("expected --no-input")
	}
	for _, name := range []string{"SSH_AUTH_SOCK", "GH_TOKEN", "GITHUB_TOKEN", "ANTHROPIC_API_KEY"} {
		if _, ok := os.LookupEnv(name); ok {
			return fail("%s reached sbx", name)
		}
	}
	args = args[1:]
	command := args[0]
	if text, err := os.ReadFile(filepath.Join(dir, "fail-"+command)); err == nil {
		return fail("%s", text)
	}
	value := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	box := func(name string) string { return filepath.Join(dir, "boxes", name) }
	status := func(name, value string) { os.WriteFile(filepath.Join(box(name), "status"), []byte(value), 0o600) }
	exists := func(name string) bool { _, err := os.Stat(box(name)); return name != "" && err == nil }
	switch command {
	case "version", "diagnose":
		fmt.Println(read(dir, command))
	case "settings":
		text := read(dir, "setting-"+args[2])
		if text == "" {
			text = "false"
		}
		fmt.Println(text)
	case "policy":
		switch args[1] {
		case "ls":
			fmt.Println(read(dir, "policy"))
		case "check":
			answer := read(dir, "probe")
			if text := read(dir, "probe-"+args[len(args)-1]); text != "" {
				answer = text
			}
			fmt.Println(answer)
			if !strings.Contains(answer, `"allowed":true`) {
				return 1
			}
		case "rm":
			if !slices.Contains(args, "--force") {
				return fail("prompts are disabled by --no-input")
			}
			f, _ := os.OpenFile(filepath.Join(box(value("--sandbox")), "allowed"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			fmt.Fprintln(f, "-"+value("--resource"))
			f.Close()
		case "allow":
			name := value("--sandbox")
			if !exists(name) {
				return fail("no such sandbox: %s", name)
			}
			f, _ := os.OpenFile(filepath.Join(box(name), "allowed"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			fmt.Fprintln(f, args[len(args)-1])
			f.Close()
		}
	case "secret":
		text := read(dir, "secret-"+value("--service"))
		if slices.Contains(args, "--json") && text == "" {
			text = `{"secrets":[]}`
		}
		fmt.Println(text)
	case "ls":
		list := []map[string]string{}
		for _, name := range names(dir) {
			list = append(list, map[string]string{"name": name, "status": read(box(name), "status"), "agent": "claude"})
		}
		json.NewEncoder(os.Stdout).Encode(list)
	case "inspect":
		if !exists(args[1]) {
			return fail("no such sandbox: %s", args[1])
		}
		text := read(dir, "inspect")
		if text == "" {
			text = `{"name":"x","agent":"claude","state":"running","auth_mode":"none","runtime_mounts":[],"host_mounts":[],"working_dir":"","effective_working_dir":"/home/agent/workspace"}`
		}
		fmt.Println(text)
	case "create":
		name := value("--name")
		if exists(name) || args[len(args)-1] != "claude" {
			return fail("cannot create %s", name)
		}
		for _, d := range []string{"home", "pids"} {
			os.MkdirAll(filepath.Join(box(name), d), 0o700)
		}
		tool := filepath.Join(box(name), "home/.flow/tools/openspec")
		os.MkdirAll(filepath.Join(tool, "bin"), 0o700)
		os.WriteFile(filepath.Join(tool, "bin/openspec"), []byte(openSpec), 0o700)
		os.WriteFile(filepath.Join(tool, "version"), []byte(openspec.Version+" "+openspec.NodeVersion+"\n"), 0o600)
		status(name, "running")
		fmt.Fprintln(os.Stderr, "Created sandbox", name)
	case "stop":
		if !exists(args[1]) {
			return fail("no such sandbox: %s", args[1])
		}
		for read(dir, "hold-stop") != "" {
			os.WriteFile(filepath.Join(dir, "at-stop"), nil, 0o600)
			time.Sleep(20 * time.Millisecond)
		}
		end(dir, args[1], "")
		status(args[1], "stopped")
	case "rm":
		name := args[len(args)-1]
		if !slices.Contains(args, "--force") || !exists(name) {
			return fail("cannot remove %s", name)
		}
		end(dir, name, "")
		os.RemoveAll(box(name))
	case "port":
		switch args[1] {
		case "publish":
			os.WriteFile(filepath.Join(box(args[2]), "port"), []byte(args[3]), 0o600)
		case "unpublish":
			os.Remove(filepath.Join(box(args[2]), "port"))
		case "ls":
			fmt.Printf(`[{"host_ip":"127.0.0.1","host_port":49152,"sandbox_port":%s,"protocol":"tcp4"}]`+"\n", read(box(args[2]), "port"))
		}
	case "exec":
		return execute(dir, args[1:], exists, status)
	default:
		return fail("unknown command %s", command)
	}
	return 0
}

func execute(dir string, args []string, exists func(string) bool, status func(name, value string)) int {
	i := slices.Index(args, "--")
	name, argv := args[i-1], args[i+1:]
	if !exists(name) {
		fmt.Fprintln(os.Stderr, "ERROR: no such sandbox:", name)
		return 125
	}
	status(name, "running")
	box := filepath.Join(dir, "boxes", name)
	program := argv[0]
	if own := filepath.Join(dir, "bin", program); !strings.Contains(program, "/") && isFile(own) {
		program = own
	}
	cmd := exec.Command(program, argv[1:]...)
	cmd.Env = []string{
		"COPYFILE_DISABLE=1",
		"HOME=" + filepath.Join(box, "home"), "PATH=" + filepath.Join(dir, "bin") + ":" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1", "GH_TOKEN=gho_sbxproxymanaged", "FAKE_BOX=" + box, "TMPDIR=" + os.TempDir(), variable + "=" + dir, "GORACE=atexit_sleep_ms=0",
	}
	for j, a := range args[:i-1] {
		switch a {
		case "-e":
			cmd.Env = append(cmd.Env, args[j+1])
		case "-w":
			cmd.Dir = args[j+1]
		}
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return wait(cmd)
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func register(box string, pid int, task string) string {
	path := filepath.Join(box, "pids", strconv.Itoa(pid))
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
		f.WriteString(task)
		f.Close()
	}
	return path
}

func sudo(dir string, args []string) int {
	args = args[1:]
	i := slices.Index(args, "flow-cgroup")
	if i < 0 {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if cmd.Run() != nil {
			return 1
		}
		return 0
	}
	box, verb, task := os.Getenv("FAKE_BOX"), args[i+1], args[i+2]
	if _, err := os.Stat(filepath.Join(dir, "fail-"+verb)); err == nil {
		return 1
	}
	switch verb {
	case "join":
		os.WriteFile(filepath.Join(box, "pids", args[i+3]), []byte(task), 0o600)
	case "end":
		end(dir, filepath.Base(box), task)
	}
	return 0
}

func setsid(args []string) int {
	waiting := args[0] == "-w"
	if waiting {
		args = args[1:]
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if !waiting {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return 127
		}
		register(os.Getenv("FAKE_BOX"), cmd.Process.Pid, os.Getenv("FLOW_TASK"))
		return 0
	}
	cmd.ExtraFiles = []*os.File{os.NewFile(3, "stderr")}
	return wait(cmd)
}

func wait(cmd *exec.Cmd) int {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		if errors.Is(err, exec.ErrNotFound) {
			return 127
		}
		return 125
	}
	box := os.Getenv("FAKE_BOX")
	for _, kv := range cmd.Env {
		if value, ok := strings.CutPrefix(kv, "FAKE_BOX="); ok {
			box = value
		}
	}
	task := ""
	if cmd.Env == nil {
		task = os.Getenv("FLOW_TASK")
	}
	pid := register(box, cmd.Process.Pid, task)
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		os.Remove(pid)
		if err != nil {
			io.WriteString(os.Stderr, err.Error())
			return 125
		}
		return 0
	}
	if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return exit.ExitCode()
}
