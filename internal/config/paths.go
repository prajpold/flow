package config

import (
	"path"
	"strings"
)

var alwaysCritical = []string{
	".flow/**", ".claude/**", "CLAUDE.md", ".mcp.json", ".husky/**", ".github/**",
	"mise.toml", "openspec/config.yaml", "openspec/config.yml", ".gitignore", ".gitattributes",
}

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
