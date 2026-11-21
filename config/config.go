// Package config ports mini-swe-agent's configuration layering: recursive
// merge with an UNSET sentinel, config-spec resolution (file, embedded name,
// or key=value override) and the global .env file.
package config

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed configs
var embedded embed.FS

// Unset is the sentinel for "this option was not given on the command line".
// Merge skips it, which is what lets CLI flags merge on top of config files
// without clobbering them with zero values.
var Unset any = new(struct{})

// Merge merges maps left to right: later values win, nested maps are merged
// recursively, lists are replaced, Unset values are skipped and nil maps are
// ignored. Inputs are never mutated.
func Merge(ms ...map[string]any) map[string]any {
	result := map[string]any{}
	for _, m := range ms {
		if m == nil {
			continue
		}
		for k, v := range m {
			if v == Unset {
				continue
			}
			if vm, ok := v.(map[string]any); ok {
				// Merge even when there is no counterpart, to deep-copy and
				// strip nested Unset values.
				if em, ok := result[k].(map[string]any); ok {
					result[k] = Merge(em, vm)
				} else {
					result[k] = Merge(vm)
				}
				continue
			}
			result[k] = v
		}
	}
	return result
}

// Resolve and forceYAMLSuffix are gone with the file layer they served. Their
// candidate list -- the literal path, $MINI_CONFIG_DIR, then configs/<spec> read
// FIRST from the working directory and only then from the embedded copy -- is what
// made a checkout able to set mini's confirmation policy, and their with_suffix
// behaviour silently rewrote foo.json to foo.yaml on the way past. Both rules were
// upstream's, and neither survives a precedence order that has a defaults tier.

// KeyOverride interprets a "a.b.c=value" spec as a nested map. The value is
// JSON-decoded when possible ("42", "true", `["a","b"]`, `{"k":"v"}`), and
// kept as a raw string otherwise.
func KeyOverride(spec string) (map[string]any, error) {
	key, raw, ok := strings.Cut(spec, "=")
	if !ok {
		return nil, fmt.Errorf("invalid config spec %q: missing '='", spec)
	}
	var value any = raw
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		value = raw
	}
	keys := strings.Split(key, ".")
	for _, k := range keys {
		if k == "" {
			return nil, fmt.Errorf("invalid config spec %q: empty config key", spec)
		}
	}
	result := map[string]any{}
	current := result
	for _, k := range keys[:len(keys)-1] {
		next := map[string]any{}
		current[k] = next
		current = next
	}
	current[keys[len(keys)-1]] = value
	return result, nil
}

// FromSpec turns a single -c argument into a config map: key=value overrides
// and YAML files (on disk or embedded), which is what mini-swe-agent calls
// get_config_from_spec.
func FromSpec(spec string) (map[string]any, error) {
	// Only key=value survives. The file and name forms went with the discovery
	// order below: a -c that could name a file meant the configuration depended on
	// the working directory, and a configs/mini.yaml in whatever directory mini was
	// launched from REPLACED the system config wholesale -- prompts, agent.mode,
	// whitelist_actions and all, with nothing merged back from the shipped copy. A
	// cloned repository could therefore choose the confirmation policy of anyone who
	// ran mini inside it (docs/config-inventory.md 6.21), and the "system default"
	// tier varied by cwd, which no tier in a precedence order should.
	if !strings.Contains(spec, "=") {
		return nil, fmt.Errorf(
			"%q is not a config override: mini no longer loads config files, so -c takes key=value only (for example -c model.max_tokens=2048); the built-in defaults are always the base layer",
			spec)
	}
	return KeyOverride(spec)
}

// Embedded returns one of the shipped configurations by name, and it is the ONLY way
// configuration text enters the program. That restriction is the point: the file
// layer had three search candidates, one of them the working directory, and there is
// no version of "the defaults must always be present" that survives a directory
// being able to replace them.
func Embedded(name string) (map[string]any, error) {
	data, err := embedded.ReadFile("configs/" + name + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("reading the built-in config %q: %w", name, err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parsing the built-in config %q: %w", name, err)
	}
	return m, nil
}
