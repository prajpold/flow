package config

import (
	"path"
	"strings"
)

// alwaysCritical to pliki, które mogą wpłynąć na hosta, kontener lub
// zachowanie agenta. Są krytyczne niezależnie od konfiguracji.
var alwaysCritical = []string{
	".flow/**", ".devcontainer/**", ".devcontainer.json", ".claude/**", "CLAUDE.md",
	".mcp.json", ".husky/**", ".tuicrignore", ".gitignore", ".gitattributes",
}

// CriticalFiles wybiera z listy pliki krytyczne.
func (r Repo) CriticalFiles(files []string) []string {
	var out []string
	for _, f := range files {
		if matchAny(alwaysCritical, f) || matchAny(r.CriticalPathPatterns, f) {
			out = append(out, f)
		}
	}
	return out
}

func matchAny(patterns []string, file string) bool {
	for _, p := range patterns {
		if match(strings.Split(p, "/"), strings.Split(file, "/")) {
			return true
		}
	}
	return false
}

// match dopasowuje ścieżkę segment po segmencie; "**" to dowolna ich liczba.
func match(pattern, file []string) bool {
	if len(pattern) == 0 {
		return len(file) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(file); i++ {
			if match(pattern[1:], file[i:]) {
				return true
			}
		}
		return false
	}
	if len(file) == 0 {
		return false
	}
	ok, _ := path.Match(pattern[0], file[0])
	return ok && match(pattern[1:], file[1:])
}

func checkPattern(p string) error {
	_, err := path.Match(p, "")
	if p == "" {
		return path.ErrBadPattern
	}
	return err
}
