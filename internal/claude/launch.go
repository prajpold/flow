package claude

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/auth"
)

var varName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// launcher tworzy skrypt sh, który ustawia logowanie i zamienia się w claude.
// Sekret przychodzi pierwszą linią stdin, a read nie czyta z potoku nic
// ponad nią, więc reszta stdin to dokładnie prompt.
func launcher(env auth.Env) (string, error) {
	names := append(append([]string{env.SecretVar}, env.Unset...), env.UnsetPrefixes...)
	for _, name := range append(names, slices.Collect(maps.Keys(env.Set))...) {
		if !varName.MatchString(name) {
			return "", fmt.Errorf("zła nazwa zmiennej środowiskowej %q", name)
		}
	}
	var b strings.Builder
	b.WriteString("IFS= read -r flow_secret && [ -n \"$flow_secret\" ] || { echo 'flow: brak tokenu na stdin' >&2; exit 97; }\n")
	for _, name := range env.Unset {
		fmt.Fprintf(&b, "unset %s\n", name)
	}
	if len(env.UnsetPrefixes) > 0 {
		b.WriteString("for n in $(env | sed -n 's/^\\([A-Za-z_][A-Za-z0-9_]*\\)=.*/\\1/p'); do\n\tcase $n in\n")
		for _, prefix := range env.UnsetPrefixes {
			fmt.Fprintf(&b, "\t%s*) unset \"$n\" ;;\n", prefix)
		}
		b.WriteString("\tesac\ndone\n")
	}
	for _, name := range slices.Sorted(maps.Keys(env.Set)) {
		fmt.Fprintf(&b, "export %s='%s'\n", name, strings.ReplaceAll(env.Set[name], "'", `'\''`))
	}
	fmt.Fprintf(&b, "export %s=\"$flow_secret\"\nunset flow_secret\nexec claude \"$@\"\n", env.SecretVar)
	return b.String(), nil
}

// mask zastępuje sekret gwiazdkami, także gdy jest podzielony między dwa
// zapisy. Końcówkę, która może być początkiem sekretu, trzyma do flush.
type mask struct {
	secret  []byte
	w       io.Writer
	pending []byte
	err     error
}

const masked = "***"

func (m *mask) Write(p []byte) (int, error) {
	if m.err != nil {
		return 0, m.err
	}
	data := bytes.ReplaceAll(append(m.pending, p...), m.secret, []byte(masked))
	keep := min(len(m.secret)-1, len(data))
	for !bytes.HasPrefix(m.secret, data[len(data)-keep:]) {
		keep--
	}
	m.pending = bytes.Clone(data[len(data)-keep:])
	if _, m.err = m.w.Write(data[:len(data)-keep]); m.err != nil {
		return 0, m.err
	}
	return len(p), nil
}

func (m *mask) flush() error {
	if m.err == nil && len(m.pending) > 0 {
		_, m.err = m.w.Write(m.pending)
		m.pending = nil
	}
	return m.err
}

// tail pamięta koniec stderr.
type tail struct {
	max  int
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if extra := len(t.data) - t.max; extra > 0 {
		t.data = append(t.data[:0], t.data[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(strings.ToValidUTF8(string(t.data), "")) }
