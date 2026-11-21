package main

import (
	"log/slog"
	"strings"
)

// The config map is assembled from tiers, bottom up, and this file holds the one
// that lives in the database. The ladder, in the order config.Merge takes it
// (later wins), is:
//
//	embedded mini.yaml  ->  stored settings  ->  environment  ->  -c specs  ->  flags
//
// which is docs/config-inventory.md \u00a710.1 read as a call. Two things fall out of
// doing it this way rather than passing a store down to every reader. The first is
// that a consumer of the merged map cannot tell where a value came from, which is
// the point of a precedence order: model.NewSushi asks for `base_url` and gets an
// answer. The second is that per-session settings need no new mechanism -- they are
// a second settings layer merged one position higher, and the day a pane can set
// "this conversation runs in yolo" is a call-site change here, not a change to the
// agent.
//
// The ordering constraint that is NOT free: the store has to be open before the
// configuration is assembled, so buildRun opens it first. That inverts the historic
// order (config, then store) and it is why applyConcurrency ever existed as an
// after-the-fact resolver -- it was reading the store on a map that had already been
// merged without it.

// settingsStore is the seam the stored tier reads through. *session.Store satisfies
// it; nil means "no database in this process", which is what the pure-config tests
// and any future store-less host pass.
type settingsStore interface {
	AllSettings() (map[string]string, error)
	ProjectSettings(project string) (map[string]string, error)
}

// settingsLayerName is where the tier's provenance is recorded for the log line, so
// "which tier answered" stays answerable after the merge collapses them together.
const settingsLayerName = "settings"

// settingsConfigLayer turns remembered rows into a nested config map.
//
// The key IS the config path: `model.base_url` in the settings table is
// model.base_url in the map, with no translation table between the two
// vocabularies. That is a deliberate refusal to invent a second naming scheme --
// §7 of the survey proposed `provider.base_url` alongside the file's
// `model.base_url`, and every one of those pairs is a mapping that can drift and a
// thing the pane has to know twice. One string names a setting in the file, in the
// database, in `mini config set`, and in the window.
//
// Rows whose key holds no "." are therefore not configuration, and are skipped
// rather than rejected: `thinking_shown` and `window_width` are front-end state that
// is read directly from the store, and `gc.keep_per_project` is the store's own
// policy. A dot is the difference between "a path into the config map" and "a name
// some code chose", and the rule is stated here so the next key picks a side on
// purpose.
// projectSettingsLayer is the same shape scoped to one project, and the reason the
// project tier sits where it does: a session's project is recorded on its row and
// chosen when the session is created or reloaded, so this layer cannot be folded into
// the process merge at all -- there is no project to ask about until there is a
// session, and a project inferred from the launch directory would be a different
// session's answer.
//
// An unknown project returns an empty layer, which is not a special case: most
// projects have no overrides, and the run continues on the global settings and the
// shipped defaults. A store that will not answer is logged and treated the same way,
// because a preference tier must never be able to refuse a start.
func projectSettingsLayer(store settingsStore, project string) map[string]any {
	out := map[string]any{}
	if store == nil || project == "" {
		return out
	}
	rows, err := store.ProjectSettings(project)
	if err != nil {
		slog.Debug("could not read project settings", "project", project, "err", err)
		return out
	}
	for key, value := range rows {
		if !strings.Contains(key, ".") || strings.TrimSpace(value) == "" {
			continue
		}
		insertPath(out, key, value)
	}
	return out
}

func settingsConfigLayer(store settingsStore) map[string]any {
	out := map[string]any{}
	if store == nil {
		return out
	}
	rows, err := store.AllSettings()
	if err != nil {
		// A preference is a nicety. A store that will not answer costs this run its
		// remembered settings and nothing else -- the run still starts, still reads
		// its defaults, and still records the reason in the log. Hanging a window on
		// it is the failure the per-call timeout exists to prevent, so it must not be
		// reintroduced here by treating it as fatal.
		slog.Debug("could not read stored settings", "err", err)
		return out
	}
	for key, value := range rows {
		if !strings.Contains(key, ".") || strings.TrimSpace(value) == "" {
			continue
		}
		// Values stay strings. Every accessor in the config package already coerces
		// them the way pydantic did -- Int and Float parse numeric strings, Bool
		// parses "true"/"false", StringSlice treats a bare string as one element --
		// so the tier needs no type oracle, and a stored value reads exactly like the
		// YAML line it overrides. What that means in exchange is that validation
		// belongs at the WRITE end (a pane and `mini config set` reject nonsense),
		// because a nonsense number here falls back to the default rather than to an
		// error nobody would see.
		insertPath(out, key, value)
	}
	return out
}
