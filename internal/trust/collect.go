package trust

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"
)

const (
	repoConfig = ".flow/config.json"
	maxFiles   = 2000
	maxBytes   = 10 << 20
)

// configPaths: miejsca, w których devcontainer CLI szuka konfiguracji.
var configPaths = []string{".devcontainer/devcontainer.json", ".devcontainer.json"}

// File to zatwierdzany plik.
type File struct {
	Exec bool   `json:"exec"`
	Data []byte `json:"data"`
}

// Snapshot to pliki, które decydują o hoście i kontenerze (§4.1 pkt 3).
type Snapshot map[string]File

// collector czyta workspace, w którym agent mógł przygotować dowolne pliki.
type collector struct {
	root  *os.Root
	files Snapshot
	bytes int
}

func collect(workspace string) (Snapshot, error) {
	// os.Root nie pozwala wyjść poza workspace, nawet gdy plik podmieni się
	// w trakcie czytania.
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	c := &collector{root: root, files: Snapshot{}}
	for _, name := range []string{repoConfig, ".devcontainer.json"} {
		if err := c.add(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	if err := c.addDir(".devcontainer"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	name, data := c.files.Devcontainer()
	if name == "" {
		return nil, errors.New("brak konfiguracji kontenera, dodaj .devcontainer/devcontainer.json")
	}
	cfg, err := ParseJSONC(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return c.files, c.references(path.Dir(name), cfg)
}

// lstat odrzuca dowiązania w całej ścieżce, a nie tylko na końcu.
func (c *collector) lstat(name string) (fs.FileInfo, error) {
	var info fs.FileInfo
	parts := strings.Split(name, "/")
	for i := range parts {
		var err error
		p := strings.Join(parts[:i+1], "/")
		if info, err = c.root.Lstat(p); err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s jest dowiązaniem symbolicznym, a pliki konfiguracji muszą być zwykłymi plikami", p)
		}
	}
	return info, nil
}

func (c *collector) add(name string) error {
	if _, ok := c.files[name]; ok {
		return nil
	}
	info, err := c.lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s nie jest zwykłym plikiem", name)
	}
	// O_NONBLOCK i O_NOFOLLOW na wypadek podmiany po sprawdzeniu.
	f, err := c.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if info, err = f.Stat(); err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s nie jest zwykłym plikiem", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes-c.bytes+1)))
	if err != nil {
		return err
	}
	c.bytes += len(data)
	if c.bytes > maxBytes || len(c.files) >= maxFiles {
		return fmt.Errorf("konfiguracja kontenera jest za duża (limit: %d plików, %d MB)", maxFiles, maxBytes>>20)
	}
	c.files[name] = File{Exec: info.Mode()&0o111 != 0, Data: data}
	return nil
}

func (c *collector) addDir(name string) error {
	info, err := c.lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s nie jest katalogiem", name)
	}
	d, err := c.root.Open(name)
	if err != nil {
		return err
	}
	entries, err := d.ReadDir(maxFiles + 1)
	d.Close()
	if err != nil && err != io.EOF {
		return err
	}
	if len(entries) > maxFiles {
		return fmt.Errorf("za dużo plików w %s", name)
	}
	for _, e := range entries {
		// .DS_Store tworzy Finder przy samym oglądaniu katalogu.
		if e.Name() == ".DS_Store" {
			continue
		}
		p := name + "/" + e.Name()
		if e.IsDir() {
			err = c.addDir(p)
		} else {
			err = c.add(p)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// reference dodaje plik wskazany w konfiguracji względem katalogu dir.
func (c *collector) reference(dir, name string) (string, error) {
	p, err := resolve(dir, name)
	if err != nil {
		return "", err
	}
	if err := c.add(p); err != nil {
		return "", fmt.Errorf("plik wskazany w konfiguracji kontenera: %w", err)
	}
	return p, nil
}

func resolve(dir, name string) (string, error) {
	if strings.Contains(name, "$") {
		return "", fmt.Errorf("ścieżka %q zawiera zmienną, więc flow nie może pilnować tego pliku", name)
	}
	p := path.Join(dir, filepath.ToSlash(name))
	if path.IsAbs(name) || !filepath.IsLocal(p) {
		return "", fmt.Errorf("ścieżka %q wychodzi poza projekt", name)
	}
	return p, nil
}

func (c *collector) references(dir string, cfg map[string]any) error {
	build, _ := cfg["build"].(map[string]any)
	for _, v := range []any{cfg["dockerFile"], build["dockerfile"]} {
		if name, ok := v.(string); ok {
			if _, err := c.reference(dir, name); err != nil {
				return err
			}
		}
	}
	names := stringsOf(cfg["dockerComposeFile"])
	if len(names) == 0 {
		return nil
	}
	// Compose bierze z .env wartości zmiennych, także w ścieżkach montowania.
	first, err := resolve(dir, names[0])
	if err != nil {
		return err
	}
	for _, env := range []string{".env", path.Join(path.Dir(first), ".env")} {
		if err := c.add(env); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	seen := map[string]bool{}
	for _, name := range names {
		if err := c.compose(dir, name, seen); err != nil {
			return err
		}
	}
	return nil
}

type composeFile struct {
	Include  []yaml.Node `yaml:"include"`
	Services map[string]struct {
		Build   yaml.Node `yaml:"build"`
		Extends yaml.Node `yaml:"extends"`
		EnvFile yaml.Node `yaml:"env_file"`
	} `yaml:"services"`
}

// compose dodaje plik Compose i wszystko, co on wskazuje.
func (c *collector) compose(dir, name string, seen map[string]bool) error {
	p, err := c.reference(dir, name)
	if err != nil || seen[p] {
		return err
	}
	seen[p] = true
	var f composeFile
	if err := yaml.Unmarshal(c.files[p].Data, &f); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	dir = path.Dir(p)
	for i := range f.Include {
		paths, envs, err := include(&f.Include[i])
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		for _, inc := range paths {
			if err := c.compose(dir, inc, seen); err != nil {
				return err
			}
		}
		for _, env := range envs {
			if _, err := c.reference(dir, env); err != nil {
				return err
			}
		}
	}
	for _, s := range f.Services {
		if file := field(&s.Extends, "file"); file != "" {
			if err := c.compose(dir, file, seen); err != nil {
				return err
			}
		}
		envs, err := paths(&s.EnvFile)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		for _, env := range envs {
			// Brakujący env_file to problem Compose, a nie zaufania. Gdy się
			// pojawi, odcisk się zmieni.
			if _, err := c.reference(dir, env); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := c.buildFile(dir, &s.Build); err != nil {
			return err
		}
	}
	return nil
}

func (c *collector) buildFile(dir string, build *yaml.Node) error {
	build = deref(build)
	if build.IsZero() {
		return nil
	}
	context, dockerfile := ".", "Dockerfile"
	if build.Kind == yaml.ScalarNode {
		context = build.Value
	} else {
		if v := field(build, "context"); v != "" {
			context = v
		}
		if field(build, "dockerfile_inline") != "" {
			return nil
		}
		if v := field(build, "dockerfile"); v != "" {
			dockerfile = v
		}
	}
	if strings.Contains(context, "://") || strings.HasPrefix(context, "git@") {
		return nil // zdalny kontekst, agent nie ma do niego dostępu
	}
	context, err := resolve(dir, context)
	if err != nil {
		return err
	}
	_, err = c.reference(context, dockerfile)
	return err
}

// deref rozwija aliasy YAML (*nazwa).
func deref(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// field zwraca tekstowe pole mapy, także dołączone przez <<.
func field(n *yaml.Node, key string) string {
	var m map[string]any
	if n = deref(n); n.Kind != yaml.MappingNode || n.Decode(&m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// include obsługuje obie postacie: tekst albo mapę z path i env_file.
func include(n *yaml.Node) (files, envs []string, err error) {
	if n = deref(n); n.Kind != yaml.MappingNode {
		files, err = paths(n)
		return files, nil, err
	}
	var m map[string]yaml.Node
	if err := n.Decode(&m); err != nil {
		return nil, nil, err
	}
	p, e := m["path"], m["env_file"]
	if files, err = paths(&p); err == nil {
		envs, err = paths(&e)
	}
	return files, envs, err
}

// paths czyta tekst, listę tekstów albo listę map z polem path.
func paths(n *yaml.Node) ([]string, error) {
	n = deref(n)
	switch n.Kind {
	case 0:
		return nil, nil
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return nil, nil
		}
		return []string{n.Value}, nil
	case yaml.MappingNode:
		if p := field(n, "path"); p != "" {
			return []string{p}, nil
		}
	case yaml.SequenceNode:
		var out []string
		for _, item := range n.Content {
			p, err := paths(item)
			if err != nil {
				return nil, err
			}
			out = append(out, p...)
		}
		return out, nil
	}
	return nil, fmt.Errorf("linia %d: nieznany zapis ścieżki", n.Line)
}

func stringsOf(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Devcontainer zwraca nazwę i treść devcontainer.json.
func (s Snapshot) Devcontainer() (name string, data []byte) {
	for _, p := range configPaths {
		if f, ok := s[p]; ok {
			return p, f.Data
		}
	}
	return "", nil
}

func (s Snapshot) names() []string {
	var out []string
	for name := range s {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}
