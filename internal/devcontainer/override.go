package devcontainer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/trust"
)

const workspaceVar = "${containerWorkspaceFolder}"

// override dopisuje do zatwierdzonej konfiguracji montowanie repozytorium
// agenta. --override-config zastępuje całą konfigurację, a --mount nie
// przyjmuje readonly.
func (c *Container) override(files trust.Snapshot) ([]byte, error) {
	name, data := files.Devcontainer()
	cfg, err := trust.ParseJSONC(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if !c.AllowUnsafe {
		if err := c.safeConfig(cfg); err != nil {
			return nil, err
		}
	}
	if strings.ContainsAny(c.agentGit(), ",\"") {
		return nil, fmt.Errorf("ścieżka %s zawiera znak, którego nie przyjmuje Docker", c.agentGit())
	}
	mounts, ok := cfg["mounts"].([]any)
	if !ok && cfg["mounts"] != nil {
		return nil, fmt.Errorf("%s: mounts musi być listą", name)
	}
	if c.Repo.Linked() {
		mounts = append(mounts,
			"source="+c.gitFile()+",target="+workspaceVar+"/.git,type=bind,readonly",
			"source="+c.agentGit()+",target="+linkedGit+",type=bind")
	} else {
		mounts = append(mounts, "source="+c.agentGit()+",target="+workspaceVar+"/.git,type=bind")
	}
	cfg["mounts"] = mounts

	env, ok := cfg["containerEnv"].(map[string]any)
	if !ok {
		if cfg["containerEnv"] != nil {
			return nil, fmt.Errorf("%s: containerEnv musi być obiektem", name)
		}
		env = map[string]any{}
	}
	if err := safeDirectory(env); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	cfg["containerEnv"] = env

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err = enc.Encode(cfg)
	return out.Bytes(), err
}

// safeDirectory dodaje do ustawień Gita w kontenerze safe.directory. Bez tego
// Git na Colimie przez chwilę po starcie zgłasza "dubious ownership".
func safeDirectory(env map[string]any) error {
	n := 0
	if v, ok := env["GIT_CONFIG_COUNT"]; ok {
		var err error
		if n, err = strconv.Atoi(fmt.Sprint(v)); err != nil || n < 0 {
			return fmt.Errorf("GIT_CONFIG_COUNT w containerEnv musi być liczbą, a jest %v", v)
		}
	}
	i := strconv.Itoa(n)
	env["GIT_CONFIG_KEY_"+i] = "safe.directory"
	env["GIT_CONFIG_VALUE_"+i] = workspaceVar
	env["GIT_CONFIG_COUNT"] = strconv.Itoa(n + 1)
	return nil
}

const allowHint = "; jeśli to świadoma decyzja, ustaw allow_unsafe_container w ~/.config/flow/config.json"

// safeConfig odmawia przed startem, gdy zagrożenie widać w devcontainer.json.
// Resztę, na przykład Compose i features, sprawdza safe po starcie.
func (c *Container) safeConfig(cfg map[string]any) error {
	if cfg["privileged"] == true {
		return errors.New("kontener ma opcję privileged" + allowHint)
	}
	var sources []string
	mount := func(v any) {
		switch v := v.(type) {
		case string:
			sources = append(sources, mountSource(v))
		case map[string]any:
			s, _ := v["source"].(string)
			sources = append(sources, s)
		}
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
				return errors.New("kontener ma opcję --privileged" + allowHint)
			}
		case "--mount":
			mount(value)
		case "-v", "--volume":
			src, _, _ := strings.Cut(value, ":")
			sources = append(sources, src)
		}
	}
	for _, src := range sources {
		src = os.Expand(src, func(name string) string {
			switch kind, v, _ := strings.Cut(name, ":"); {
			case kind == "localEnv" || kind == "env":
				v, _, _ = strings.Cut(v, ":")
				return os.Getenv(v)
			case name == "localWorkspaceFolder":
				return c.Repo.Root
			}
			return ""
		})
		if why := c.danger(src); why != "" {
			return errors.New(why + allowHint)
		}
	}
	return nil
}

func mountSource(mount string) string {
	for _, part := range strings.Split(mount, ",") {
		if k, v, _ := strings.Cut(part, "="); k == "source" || k == "src" {
			return v
		}
	}
	return ""
}

// danger rozpoznaje montowanie, które oddaje agentowi hosta.
func (c *Container) danger(source string) string {
	if !filepath.IsAbs(source) {
		return "" // wolumen
	}
	for _, src := range realPaths(source) {
		if contains(src, c.Home) {
			return "kontener ma dostęp do całego katalogu domowego (" + source + ")"
		}
		sockets := []string{"/var/run/docker.sock", "/run/docker.sock", filepath.Join(c.Home, ".docker/run/docker.sock")}
		if path, ok := strings.CutPrefix(os.Getenv("DOCKER_HOST"), "unix://"); ok {
			sockets = append(sockets, path)
		}
		for _, s := range sockets {
			for _, sock := range realPaths(s) {
				if contains(src, sock) {
					return "kontener ma dostęp do gniazda Dockera (" + source + ")"
				}
			}
		}
		if filepath.Base(src) == "docker.sock" {
			return "kontener ma dostęp do gniazda Dockera (" + source + ")"
		}
	}
	return ""
}

// forbidden to montowania zakazane zawsze, także z allow_unsafe_container:
// stan i token flow oraz prawdziwe .git.
func (c *Container) forbidden(source, target, workspace string) string {
	for _, src := range realPaths(source) {
		if src == c.agentGit() || src == c.gitFile() {
			return ""
		}
		if contains(src, c.Home) {
			return "" // cały katalog domowy to świadoma zgoda, patrz danger
		}
		for _, private := range c.Private {
			if contains(src, private) || contains(private, src) {
				return "kontener ma dostęp do katalogu flow (" + source + ")"
			}
		}
		// W katalogu projektu prawdziwe .git zasłania repozytorium agenta.
		if src == c.Repo.Root && target == workspace {
			continue
		}
		if contains(src, c.Repo.Common) || contains(c.Repo.Common, src) {
			return "kontener ma dostęp do prawdziwego .git (" + source + ")"
		}
	}
	return ""
}

// contains mówi, czy inner to outer albo coś w nim.
func contains(outer, inner string) bool {
	rel, err := filepath.Rel(outer, inner)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func realPaths(p string) []string {
	p = filepath.Clean(p)
	// Docker Desktop dopisuje ten przedrostek do ścieżek hosta.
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

	HostConfig struct{ Privileged bool }
	Mounts     []struct{ Type, Source, Destination string }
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

// safe sprawdza to, co naprawdę powstało, razem z innymi usługami Compose.
func (c *Container) safe(ctx context.Context, res upResult) error {
	info, err := c.inspect(ctx, res.ContainerID)
	if err != nil {
		return err
	}
	if len(info) != 1 {
		return errors.New("docker inspect nie zna kontenera")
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
	for _, box := range info {
		if box.HostConfig.Privileged && !c.AllowUnsafe {
			return errors.New("kontener działa jako privileged" + allowHint)
		}
		for _, m := range box.Mounts {
			if m.Type != "bind" {
				continue
			}
			if why := c.forbidden(m.Source, m.Destination, res.WorkspaceFolder); why != "" {
				return errors.New(why)
			}
			if why := c.danger(m.Source); why != "" && !c.AllowUnsafe {
				return errors.New(why + allowHint)
			}
		}
	}
	return nil
}
