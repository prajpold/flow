package devcontainer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/trust"
)

const workspaceVar = "${containerWorkspaceFolder}"

func (c *Container) config() (name string, cfg map[string]any, err error) {
	files, err := c.main().approved()
	if err != nil {
		return "", nil, err
	}
	name, data := files.Devcontainer()
	if name == "" {
		return "", nil, trust.ErrNoContainer
	}
	if cfg, err = trust.ParseJSONC(data); err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	return name, cfg, nil
}

func (r Repo) approved() (trust.Snapshot, error) {
	files, err := r.Trust.Approved(r.Hash)
	if err == nil && files == nil {
		err = engine.ErrUntrusted
	}
	return files, err
}

func (c *Container) features() (map[string]any, error) {
	var list []trust.Source
	for _, r := range c.Repos {
		files, err := r.approved()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.Name, err)
		}
		list = append(list, trust.Source{Name: r.Name, Files: files})
	}
	merged, _, err := trust.Features(list)
	return merged, err
}

func (c *Container) Dirs() ([]string, error) {
	_, cfg, err := c.config()
	if err != nil {
		return nil, err
	}
	return c.dirs(cfg)
}

func (c *Container) dirs(cfg map[string]any) ([]string, error) {
	main := "/workspaces/" + filepath.Base(c.root())
	if v, ok := cfg["workspaceFolder"].(string); ok && v != "" {
		main = path.Clean(c.expand(v))
	}
	out := []string{main}
	parent := path.Dir(main)
	for _, r := range c.Repos[1:] {
		dir := path.Join(parent, r.Name)
		if !path.IsAbs(dir) || strings.ContainsAny(dir, ",\"") {
			return nil, fmt.Errorf("directory %s in the container has a forbidden name", dir)
		}
		if parent == "/" && systemDirs[r.Name] {
			return nil, fmt.Errorf("repository %s would hide the system directory %s in the container; set workspaceFolder to a subdirectory, for example /workspaces/%s", r.Name, dir, path.Base(main))
		}
		out = append(out, dir)
	}
	return out, nil
}

var systemDirs = map[string]bool{
	"bin": true, "boot": true, "dev": true, "etc": true, "flow-git": true, "home": true, "lib": true, "lib64": true,
	"media": true, "mnt": true, "opt": true, "proc": true, "root": true, "run": true, "sbin": true, "srv": true,
	"sys": true, "tmp": true, "usr": true, "var": true,
}

func (c *Container) override() (data []byte, hash string, err error) {
	name, cfg, err := c.config()
	if err != nil {
		return nil, "", err
	}
	if !c.AllowUnsafe {
		if err := c.safeConfig(cfg); err != nil {
			return nil, "", err
		}
	}
	dirs, err := c.dirs(cfg)
	if err != nil {
		return nil, "", err
	}
	if features, err := c.features(); err != nil {
		return nil, "", err
	} else if len(features) > 0 {
		cfg["features"] = features
	}
	mounts, ok := cfg["mounts"].([]any)
	if !ok && cfg["mounts"] != nil {
		return nil, "", fmt.Errorf("%s: mounts must be a list", name)
	}
	env, ok := cfg["containerEnv"].(map[string]any)
	if !ok {
		if cfg["containerEnv"] != nil {
			return nil, "", fmt.Errorf("%s: containerEnv must be an object", name)
		}
		env = map[string]any{}
	}
	for i, r := range c.Repos {
		if strings.ContainsAny(r.agentGit()+r.Git.Root, ",\"") {
			return nil, "", fmt.Errorf("path %s or %s contains a character that Docker does not accept", r.agentGit(), r.Git.Root)
		}
		dir := dirs[i]
		if i == 0 {
			dir = workspaceVar
		} else {
			mounts = append(mounts, "source="+r.Git.Root+",target="+dir+",type=bind")
		}
		if r.Git.Linked() {
			mounts = append(mounts,
				"source="+r.gitFile()+",target="+dir+"/.git,type=bind,readonly",
				"source="+r.agentGit()+",target="+r.boxGit()+",type=bind")
		} else {
			mounts = append(mounts, "source="+r.agentGit()+",target="+dir+"/.git,type=bind")
		}
		if err := safeDirectory(env, dir); err != nil {
			return nil, "", fmt.Errorf("%s: %w", name, err)
		}
	}
	cfg["mounts"], cfg["containerEnv"] = mounts, env
	if data, err = encode(cfg); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	hash = hex.EncodeToString(sum[:])
	args, ok := cfg["runArgs"].([]any)
	if !ok && cfg["runArgs"] != nil {
		return nil, "", fmt.Errorf("%s: runArgs must be a list", name)
	}
	cfg["runArgs"] = append(args, "--label", taskLabel+"="+c.Task, "--label", configLabel+"="+hash)
	data, err = encode(cfg)
	return data, hash, err
}

func encode(cfg map[string]any) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(cfg)
	return out.Bytes(), err
}

func safeDirectory(env map[string]any, dir string) error {
	n := 0
	if v, ok := env["GIT_CONFIG_COUNT"]; ok {
		var err error
		if n, err = strconv.Atoi(fmt.Sprint(v)); err != nil || n < 0 {
			return fmt.Errorf("GIT_CONFIG_COUNT in containerEnv must be a number, got %v", v)
		}
	}
	i := strconv.Itoa(n)
	env["GIT_CONFIG_KEY_"+i] = "safe.directory"
	env["GIT_CONFIG_VALUE_"+i] = dir
	env["GIT_CONFIG_COUNT"] = strconv.Itoa(n + 1)
	return nil
}

const allowHint = "; if this is intended, set allow_unsafe_container in ~/.config/flow/config.json"

func (c *Container) safeConfig(cfg map[string]any) error {
	if cfg["initializeCommand"] != nil {
		return errors.New("initializeCommand runs on your computer, outside the container, and the agent can change the scripts it runs" + allowHint)
	}
	if cfg["dockerComposeFile"] != nil {
		return errors.New("Docker Compose is not safely supported yet: include, extends and .env can point to files that flow trust does not guard" + allowHint)
	}
	if cfg["privileged"] == true {
		return errors.New("the container has the privileged option" + allowHint)
	}
	caps, _ := cfg["capAdd"].([]any)
	for _, v := range caps {
		if why := riskyCap(fmt.Sprint(v)); why != "" {
			return errors.New(why + allowHint)
		}
	}
	var sources []string
	mount := func(v any) {
		switch v := v.(type) {
		case string:
			sources = append(sources, mountSource(v))
		case map[string]any:
			s, _ := v["source"].(string)
			if v["type"] == "bind" {
				s = bindPath(s)
			}
			sources = append(sources, s)
		}
	}
	volume := func(v string) {
		src, _, _ := strings.Cut(c.expand(v), ":")
		sources = append(sources, src)
	}
	mount(cfg["workspaceMount"])
	mounts, _ := cfg["mounts"].([]any)
	for _, m := range mounts {
		mount(m)
	}
	args, _ := cfg["runArgs"].([]any)
	for i, a := range args {
		arg := fmt.Sprint(a)
		name, value, joined := strings.Cut(arg, "=")
		if !joined && i+1 < len(args) {
			value = fmt.Sprint(args[i+1])
		}
		switch name {
		case "--privileged":
			if !joined || value != "false" {
				return errors.New("the container has the --privileged option" + allowHint)
			}
			continue
		case "--mount":
			mount(value)
			continue
		case "-v", "--volume":
			volume(value)
			continue
		}
		if v, ok := strings.CutPrefix(arg, "-v"); ok {
			volume(v)
		}
	}
	for _, src := range sources {
		for _, path := range c.hostPaths(c.expand(src)) {
			why := c.danger(path)
			if why == "" {
				why = c.insideWorkspace(path)
			}
			if why != "" {
				return errors.New(why + allowHint)
			}
		}
	}
	return nil
}

var variable = regexp.MustCompile(`\$\{([^}]*)\}`)

func (c *Container) expand(s string) string {
	return variable.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		switch kind, v, _ := strings.Cut(name, ":"); {
		case kind == "localEnv" || kind == "env":
			v, fallback, _ := strings.Cut(v, ":")
			if value, ok := os.LookupEnv(v); ok {
				return value
			}
			return fallback
		case name == "localWorkspaceFolder":
			return c.root()
		case name == "localWorkspaceFolderBasename":
			return filepath.Base(c.root())
		}
		return ""
	})
}

func (c *Container) hostPaths(source string) []string {
	switch {
	case filepath.IsAbs(source):
		return []string{source}
	case strings.Contains(source, "/"), strings.HasPrefix(source, "."):
		return []string{filepath.Join(c.root(), source), filepath.Join(c.Home, source)}
	}
	return nil
}

func bindPath(source string) string {
	if source == "" || filepath.IsAbs(source) || strings.HasPrefix(source, "$") {
		return source
	}
	return "./" + source
}

func mountSource(mount string) string {
	source, bind := "", false
	for _, part := range strings.Split(mount, ",") {
		k, v, _ := strings.Cut(part, "=")
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "source", "src":
			source = v
		case "type":
			bind = v == "bind"
		}
	}
	if bind {
		return bindPath(source)
	}
	return source
}

func (c *Container) insideWorkspace(source string) string {
	for _, r := range c.Repos {
		if why := insideOf(r.Git.Root, source); why != "" {
			return why
		}
	}
	return ""
}

func insideOf(workspace, source string) string {
	root, err := os.Stat(workspace)
	if err != nil {
		return "cannot check the project directory: " + err.Error()
	}
	for _, src := range realPaths(source) {
		if src == workspace {
			continue
		}
		inside := contains(workspace, src)
		for dir := filepath.Dir(src); !inside && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			info, err := os.Stat(dir)
			inside = err == nil && os.SameFile(info, root)
		}
		if inside {
			return "the container separately mounts a part of the project directory (" + source + "), which the agent could replace with a link to another place on your computer"
		}
	}
	return ""
}

func (c *Container) danger(source string) string {
	for _, src := range realPaths(source) {
		if contains(src, c.Home) {
			return "the container has access to the whole home directory (" + source + ")"
		}
		sockets := []string{"/var/run/docker.sock", "/run/docker.sock", filepath.Join(c.Home, ".docker/run/docker.sock")}
		if path, ok := strings.CutPrefix(os.Getenv("DOCKER_HOST"), "unix://"); ok {
			sockets = append(sockets, path)
		}
		for _, s := range sockets {
			for _, sock := range realPaths(s) {
				if contains(src, sock) {
					return "the container has access to the Docker socket (" + source + ")"
				}
			}
		}
		if filepath.Base(src) == "docker.sock" {
			return "the container has access to the Docker socket (" + source + ")"
		}
	}
	return ""
}

func (c *Container) forbidden(source, target string, dirs []string) string {
	for _, src := range realPaths(source) {
		if c.agentPath(src) {
			return ""
		}
		if contains(src, c.Home) {
			return ""
		}
		for _, private := range c.Private {
			if contains(src, private) || contains(private, src) {
				return "the container has access to the flow directory (" + source + ")"
			}
		}
		for i, r := range c.Repos {
			if src == r.Git.Root && target == dirs[i] {
				continue
			}
			if contains(src, r.Git.Common) || contains(r.Git.Common, src) {
				return "the container has access to the real .git (" + source + ")"
			}
		}
	}
	return ""
}

func (c *Container) agentPath(src string) bool {
	return slices.ContainsFunc(c.Repos, func(r Repo) bool { return src == r.agentGit() || src == r.gitFile() })
}

func contains(outer, inner string) bool {
	rel, err := filepath.Rel(outer, inner)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func realPaths(p string) []string {
	p = filepath.Clean(p)
	if s, ok := strings.CutPrefix(p, "/host_mnt/"); ok {
		p = "/" + s
	}
	if real, err := filepath.EvalSymlinks(p); err == nil && real != p {
		return []string{p, real}
	}
	return []string{p}
}

type containerInfo struct {
	ID     string `json:"Id"`
	Config struct{ Labels map[string]string }
	State  struct{ Running bool }

	HostConfig hostConfig
	Mounts     []struct{ Type, Source, Destination string }
}

type hostConfig struct {
	Privileged  bool
	CapAdd      []string
	Devices     []struct{ PathOnHost string }
	PidMode     string
	IpcMode     string
	UsernsMode  string
	NetworkMode string
}

var riskyCaps = map[string]bool{
	"ALL": true, "SYS_ADMIN": true, "SYS_MODULE": true, "SYS_RAWIO": true,
	"DAC_READ_SEARCH": true, "BPF": true, "SYS_BOOT": true,
}

func riskyCap(name string) string {
	if riskyCaps[strings.TrimPrefix(strings.ToUpper(name), "CAP_")] {
		return "the container has the capability " + name
	}
	return ""
}

func (h hostConfig) risk() string {
	if h.Privileged {
		return "the container runs as privileged"
	}
	for _, name := range h.CapAdd {
		if why := riskyCap(name); why != "" {
			return why
		}
	}
	if len(h.Devices) > 0 {
		return "the container has access to the device " + h.Devices[0].PathOnHost
	}
	for _, mode := range []struct{ name, value string }{
		{"processes", h.PidMode}, {"IPC", h.IpcMode}, {"user namespace", h.UsernsMode}, {"network", h.NetworkMode},
	} {
		if mode.value == "host" {
			return "the container shares the " + mode.name + " of the host"
		}
	}
	return ""
}

func (c *Container) inspect(ctx context.Context, ids ...string) ([]containerInfo, error) {
	var out bytes.Buffer
	if err := c.docker(ctx, &out, append([]string{"inspect", "--type", "container"}, ids...)...); err != nil {
		return nil, err
	}
	var info []containerInfo
	if err := json.Unmarshal(out.Bytes(), &info); err != nil {
		return nil, fmt.Errorf("docker inspect: %w", err)
	}
	return info, nil
}

func (c *Container) safe(ctx context.Context, res upResult) error {
	info, err := c.inspect(ctx, res.ContainerID)
	if err != nil {
		return err
	}
	if len(info) != 1 {
		return errors.New("docker inspect does not know the container")
	}
	if project := info[0].Config.Labels["com.docker.compose.project"]; project != "" {
		var out bytes.Buffer
		if err := c.docker(ctx, &out, "ps", "--quiet", "--no-trunc", "--filter", "label=com.docker.compose.project="+project); err != nil {
			return err
		}
		if info, err = c.inspect(ctx, append(strings.Fields(out.String()), res.ContainerID)...); err != nil {
			return err
		}
	}
	dirs, err := c.Dirs()
	if err != nil {
		return err
	}
	dirs[0] = res.WorkspaceFolder
	for _, box := range info {
		if why := box.HostConfig.risk(); why != "" && !c.AllowUnsafe {
			return errors.New(why + allowHint)
		}
		for _, m := range box.Mounts {
			if m.Type != "bind" {
				continue
			}
			if why := c.forbidden(m.Source, m.Destination, dirs); why != "" {
				return errors.New(why)
			}
			if c.AllowUnsafe {
				continue
			}
			why := c.danger(m.Source)
			if why == "" && !c.agentPath(m.Source) {
				why = c.insideWorkspace(m.Source)
			}
			if why != "" {
				return errors.New(why + allowHint)
			}
		}
	}
	return nil
}
