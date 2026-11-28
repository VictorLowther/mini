package main

import (
	"os"
	"strconv"
	"strings"
)

// envSettingLayer is the declared-environment tier: the variables that, when set,
// outrank every stored setting and every shipped default but lose to the command
// line. Until now those variables were consulted in whichever reader happened to
// want them -- model/sushi.go passes config.FirstEnv as the `def` argument of a
// config.String -- which worked while nothing in the config map could disagree, and
// stopped working the moment mini.yaml began shipping a base_url: a shipped default
// arriving through the map beats a `def` argument by construction, so an exported
// MINI_BASE_URL silently lost to the file. That is the inversion rule 1 of
// docs/config-inventory.md \u00a710 forbids, and this table is what forbids it again.
//
// One table instead of scattered fallbacks also makes the tier auditable: this is
// the whole contract of what mini reads from the environment as configuration,
// which is more than can be said for five call sites that each knew their own name.
// It is also the vocabulary of the MINI_ aliases `mini config set` accepts and of
// the retired .env's migration; all three read this table, so none can drift.
//
// Bootstrap variables are deliberately not here. MINI_STATE_DIR, MINI_CONFIG_DIR,
// MINI_CONFIG_PATH and MINI_GLOBAL_CONFIG_DIR select where the other tiers live, so
// they cannot themselves be a tier -- and they are read by the code that finds them,
// which no map can be consulted for.
var envSettingLayer = []struct {
	// name is the environment variable.
	name string
	// path is the dotted config key it lands on, matching the sections in
	// mini.yaml, so the merged map cannot tell an env value from a declared one.
	path string
	// integer reads are parsed, and a value that will not parse is treated as
	// unset rather than as zero: MINI_GLOBAL-style "silently unlimited" was one of
	// the findings this rewrite is meant to retire (\u00a76.3).
	integer bool
}{
	{"MINI_MODEL_NAME", "model.model_name", false},
	{"MINI_BASE_URL", "model.base_url", false},
	{"MINI_API_KEY", "model.api_key", false},
	{"MINI_THINKING", "model.reasoning_effort", false},
	{"MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT", "model.retry_stop_after_attempt", true},
}

// envConfigLayer builds the nested map for every variable that is actually set.
//
// Empty means unset, which is what config.FirstEnv already does and is not a
// detail: a pane that clears a credential exports MINI_API_KEY="", and treating that
// as a value would pin "no key" over a stored one, which is the opposite of the
// intent and the only way this tier could silently break a run.
func envConfigLayer() map[string]any {
	out := map[string]any{}
	for _, e := range envSettingLayer {
		raw, ok := os.LookupEnv(e.name)
		if !ok {
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		var value any = raw
		if e.integer {
			n, err := strconv.Atoi(raw)
			if err != nil || n <= 0 {
				// Nonsense is not an opinion. Leave the tier untouched and let the
				// lower tiers answer, rather than installing a zero that reads like
				// a chosen limit -- the failure mode of the deleted global budgets.
				continue
			}
			value = n
		}
		insertPath(out, e.path, value)
	}
	return out
}

// insertPath nests one dotted key into a map, creating sections as it goes. It is
// the inverse of config.Sub, and it exists so this tier arrives in the same shape
// the file does -- a reader of the merged map should not be able to tell where a
// value came from, because that is what the tiers are for.
func insertPath(m map[string]any, path string, value any) {
	parts := strings.Split(path, ".")
	node := m
	for _, p := range parts[:len(parts)-1] {
		next, ok := node[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			node[p] = next
		}
		node = next
	}
	node[parts[len(parts)-1]] = value
}
