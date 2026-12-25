package trust

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/config"
)

type Source struct {
	Name  string
	Files Snapshot
}

type featureSet struct {
	repo   string
	main   bool
	values map[string]any
	pins   map[string]string
}

func Features(list []Source) (merged map[string]any, warnings []string, err error) {
	var own, others []featureSet
	for i, s := range list {
		name, data := s.Files.Devcontainer()
		var box map[string]any
		if name != "" {
			cfg, err := ParseJSONC(data)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %s: %w", s.Name, name, err)
			}
			var ok bool
			if box, ok = cfg["features"].(map[string]any); !ok && cfg["features"] != nil {
				return nil, nil, fmt.Errorf("%s: %s: features must be an object", s.Name, name)
			}
		}
		pins, err := s.Files.pins(name)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		var extra map[string]any
		if f, ok := s.Files[repoConfig]; ok {
			cfg, err := config.ParseRepo(f.Data)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", s.Name, err)
			}
			extra = cfg.ContainerFeatures
		}
		if i == 0 {
			own = append(own, featureSet{repo: s.Name, main: true, values: box, pins: pins})
		} else {
			others = append(others, featureSet{repo: s.Name, values: box, pins: pins})
		}
		own = append(own, featureSet{repo: s.Name, values: extra})
	}
	merged = map[string]any{}
	chosen := map[string]string{}
	options := map[string]any{}
	from := map[string]string{}
	for _, set := range append(own, others...) {
		for _, ref := range slices.Sorted(maps.Keys(set.values)) {
			if !set.main && !config.RegistryFeature(ref) {
				warnings = append(warnings, fmt.Sprintf("%s: Feature %s is not from a registry, so it is skipped", set.repo, ref))
				continue
			}
			id := featureID(ref)
			if old, ok := chosen[id]; ok && !(set.main && from[id] == set.repo) {
				if old != ref || !sameOptions(options[id], set.values[ref]) {
					warnings = append(warnings, fmt.Sprintf("%s: Feature %s differs from the one set by %s, which wins", set.repo, ref, from[id]))
				}
				continue
			}
			chosen[id], options[id], from[id] = ref, set.values[ref], set.repo
			if pin, ok := set.pins[ref]; ok {
				merged[pin] = set.values[ref]
			} else {
				merged[ref] = set.values[ref]
			}
			if !set.main && !hasVersion(set.values[ref]) {
				warnings = append(warnings, fmt.Sprintf("%s: Feature %s has no version option, so it installs its current default", set.repo, ref))
			}
		}
	}
	return merged, warnings, nil
}

func (s Snapshot) pins(devcontainer string) (map[string]string, error) {
	name := dirLock
	if devcontainer == ".devcontainer.json" {
		name = rootLock
	}
	f, ok := s[name]
	if !ok || len(strings.TrimSpace(string(f.Data))) == 0 {
		return nil, nil
	}
	var lock struct {
		Features map[string]struct {
			Resolved string `json:"resolved"`
		} `json:"features"`
	}
	if err := json.Unmarshal(f.Data, &lock); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	pins := map[string]string{}
	for ref, f := range lock.Features {
		if strings.HasPrefix(f.Resolved, featureID(ref)+"@sha256:") && config.RegistryFeature(f.Resolved) {
			pins[ref] = f.Resolved
		}
	}
	return pins, nil
}

func featureID(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return strings.ToLower(ref)
}

func sameOptions(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(x) == string(y)
}

func hasVersion(options any) bool {
	switch v := options.(type) {
	case string:
		return v != ""
	case map[string]any:
		version, _ := v["version"].(string)
		return version != ""
	}
	return false
}
