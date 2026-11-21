// Package config is mini's configuration layering: recursive merge with an UNSET
// sentinel, and the three kinds of -c spec (a key=value override, an explicitly named
// config file, a built-in name).
//
// Two things it no longer does, both of them the point of a change rather than an
// accident. It does not search for configuration: there is no candidate list, no
// $MINI_CONFIG_DIR, and nothing read from the working directory unless the user named
// that exact path (docs/config-inventory.md 6.21, 11.1). And it no longer owns the
// global .env -- the file is retired and its settings migrate into the session
// database; what remains of the dotenv reader lives in dotenv.go for as long as that
// move has to work on an existing install.
package config

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	// What a spec IS gets decided from its text, and never by looking around. There
	// are three kinds, in the order they are recognised:
	//
	//	key=value   an override on one path
	//	a path      an explicit file the user named, read from exactly that path
	//	a bare name one of the configurations built into this binary
	//
	// The middle one is allowed because naming a file on the command line IS the
	// explicit act; what is dead is discovering one. The old code searched three
	// places -- the literal path, $MINI_CONFIG_DIR, then configs/<spec> read FIRST
	// from the working directory -- so a configs/mini.yaml sitting wherever mini
	// happened to be launched replaced the whole system configuration, prompts and
	// agent.mode and whitelist_actions included, with nothing merged back from the
	// shipped copy (docs/config-inventory.md 6.21). A precedence ladder whose
	// bottom tier varies with the cwd is not a ladder, and neither the working
	// directory nor any environment variable appears in the order mini follows.
	//
	// A path is therefore read literally or not at all: no search, no candidates,
	// no extension rewriting -- `foo.json` stays `foo.json` and fails with the name
	// the user typed rather than being quietly re-extensioned into a different file.
	if strings.Contains(spec, "=") {
		return KeyOverride(spec)
	}
	if isExplicitPath(spec) {
		data, err := os.ReadFile(spec)
		if err != nil {
			return nil, fmt.Errorf("reading the config file %q: %w", spec, err)
		}
		return parseConfigYAML(spec, data)
	}
	return Embedded(spec)
}

// isExplicitPath distinguishes "a file I am naming" from "a built-in name". A
// separator or a YAML extension means the first; anything else means the second,
// which is what keeps a bare `-c mini` from becoming a filesystem probe that a file
// called `mini` in the current directory could win.
func isExplicitPath(spec string) bool {
	if strings.ContainsAny(spec, "/\\") {
		return true
	}
	switch strings.ToLower(filepath.Ext(spec)) {
	case ".yaml", ".yml":
		return true
	}
	return false
}

func parseConfigYAML(name string, data []byte) (map[string]any, error) {
	var m map[string]any
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parsing config %q: %w", name, err)
	}
	return m, nil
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
	return parseConfigYAML("built-in:"+name, data)
}
