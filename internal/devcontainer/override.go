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

// config czyta zatwierdzoną konfigurację głównego repozytorium.
func (c *Container) config() (name string, cfg map[string]any, err error) {
	files, err := c.Trust.Approved(c.Hash)
	if err != nil {
		return "", nil, err
	}
	if files == nil {
		return "", nil, engine.ErrUntrusted
	}
	name, data := files.Devcontainer()
	if cfg, err = trust.ParseJSONC(data); err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	return name, cfg, nil
}

// Dirs zwraca katalogi repozytoriów w kontenerze. Pozostałe leżą obok
// głównego, więc ../<nazwa> działa tak samo jak na hoście.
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
			return nil, fmt.Errorf("katalog %s w kontenerze ma niedozwoloną nazwę", dir)
		}
		if parent == "/" && systemDirs[r.Name] {
			return nil, fmt.Errorf("repozytorium %s zasłoniłoby katalog systemowy %s w kontenerze; ustaw workspaceFolder na podkatalog, na przykład /workspaces/%s", r.Name, dir, path.Base(main))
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

// override dopisuje do zatwierdzonej konfiguracji montowanie repozytoriów
// i etykiety. --override-config zastępuje całą konfigurację, a --mount nie
// przyjmuje readonly. hash nie obejmuje etykiet, bo jest jedną z nich.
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
	mounts, ok := cfg["mounts"].([]any)
	if !ok && cfg["mounts"] != nil {
		return nil, "", fmt.Errorf("%s: mounts musi być listą", name)
	}
	env, ok := cfg["containerEnv"].(map[string]any)
	if !ok {
		if cfg["containerEnv"] != nil {
			return nil, "", fmt.Errorf("%s: containerEnv musi być obiektem", name)
		}
		env = map[string]any{}
	}
	for i, r := range c.Repos {
		if strings.ContainsAny(r.agentGit()+r.Git.Root, ",\"") {
			return nil, "", fmt.Errorf("ścieżka %s albo %s zawiera znak, którego nie przyjmuje Docker", r.agentGit(), r.Git.Root)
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
		return nil, "", fmt.Errorf("%s: runArgs musi być listą", name)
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

// safeDirectory dodaje do ustawień Gita w kontenerze safe.directory. Bez tego
// Git na Colimie przez chwilę po starcie zgłasza "dubious ownership".
func safeDirectory(env map[string]any, dir string) error {
	n := 0
	if v, ok := env["GIT_CONFIG_COUNT"]; ok {
		var err error
		if n, err = strconv.Atoi(fmt.Sprint(v)); err != nil || n < 0 {
			return fmt.Errorf("GIT_CONFIG_COUNT w containerEnv musi być liczbą, a jest %v", v)
		}
	}
	i := strconv.Itoa(n)
	env["GIT_CONFIG_KEY_"+i] = "safe.directory"
	env["GIT_CONFIG_VALUE_"+i] = dir
	env["GIT_CONFIG_COUNT"] = strconv.Itoa(n + 1)
	return nil
}

const allowHint = "; jeśli to świadoma decyzja, ustaw allow_unsafe_container w ~/.config/flow/config.json"

// safeConfig odmawia przed startem, gdy zagrożenie widać w devcontainer.json.
// Resztę, na przykład features i metadane obrazu, sprawdza safe po starcie.
func (c *Container) safeConfig(cfg map[string]any) error {
	if cfg["initializeCommand"] != nil {
		return errors.New("initializeCommand działa na Twoim komputerze, poza kontenerem, a skrypty, które uruchamia, może zmienić agent" + allowHint)
	}
	if cfg["dockerComposeFile"] != nil {
		return errors.New("Docker Compose nie jest jeszcze wspierany bezpiecznie: include, extends i .env mogą wskazywać pliki, których flow trust nie pilnuje" + allowHint)
	}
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
				return errors.New("kontener ma opcję --privileged" + allowHint)
			}
			continue
		case "--mount":
			mount(value)
			continue
		case "-v", "--volume":
			volume(value)
			continue
		}
		// Krótka opcja może mieć wartość bez odstępu: -v/a:/b.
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

// expand podstawia zmienne devcontainer.json, które mogą być w ścieżce hosta.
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

// hostPaths zamienia źródło na ścieżki bezwzględne. Docker liczy względne od
// katalogu, w którym działa, a człowiek zwykle od projektu, więc sprawdzamy oba.
func (c *Container) hostPaths(source string) []string {
	switch {
	case filepath.IsAbs(source):
		return []string{source}
	case strings.Contains(source, "/"), strings.HasPrefix(source, "."):
		return []string{filepath.Join(c.root(), source), filepath.Join(c.Home, source)}
	}
	return nil // nazwa wolumenu
}

// bindPath odróżnia względną ścieżkę od nazwy wolumenu.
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

// insideWorkspace odrzuca montowanie części projektu. Agent może podmienić
// taki katalog na dowiązanie do dowolnego miejsca na hoście, a Docker
// zamontuje jego cel.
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
		return "nie można sprawdzić katalogu projektu: " + err.Error()
	}
	for _, src := range realPaths(source) {
		if src == workspace {
			continue
		}
		inside := contains(workspace, src)
		// Porównanie plików wykrywa inną wielkość liter i dowiązania w ścieżce.
		for dir := filepath.Dir(src); !inside && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			info, err := os.Stat(dir)
			inside = err == nil && os.SameFile(info, root)
		}
		if inside {
			return "kontener montuje osobno część katalogu projektu (" + source + "), którą agent może podmienić na dowiązanie do innego miejsca na Twoim komputerze"
		}
	}
	return ""
}

// danger rozpoznaje montowanie, które oddaje agentowi hosta.
func (c *Container) danger(source string) string {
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
// stan i token flow oraz prawdziwe .git. dirs to katalogi repozytoriów
// w kontenerze.
func (c *Container) forbidden(source, target string, dirs []string) string {
	for _, src := range realPaths(source) {
		if c.agentPath(src) {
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
		for i, r := range c.Repos {
			// W katalogu projektu prawdziwe .git zasłania repozytorium agenta.
			if src == r.Git.Root && target == dirs[i] {
				continue
			}
			if contains(src, r.Git.Common) || contains(r.Git.Common, src) {
				return "kontener ma dostęp do prawdziwego .git (" + source + ")"
			}
		}
	}
	return ""
}

// agentPath: to montowanie dodał sam flow.
func (c *Container) agentPath(src string) bool {
	return slices.ContainsFunc(c.Repos, func(r Repo) bool { return src == r.agentGit() || src == r.gitFile() })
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
	dirs, err := c.Dirs()
	if err != nil {
		return err
	}
	dirs[0] = res.WorkspaceFolder
	for _, box := range info {
		if box.HostConfig.Privileged && !c.AllowUnsafe {
			return errors.New("kontener działa jako privileged" + allowHint)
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
