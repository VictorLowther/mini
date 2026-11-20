package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/session"
)

// The global .env is retired. It was a cleartext file that turned itself into the
// process environment at startup, which is how a credential written by a setup
// wizard reached every shell the model later ran (survey 5), how two settings were
// read and ignored (6.3), and how `mini config set thinking_shown false` could
// report success while changing nothing (6.6). Its three provider keys are settings
// like any other and now live in the settings table, where the precedence ladder can
// see them (cmd/mini/layers.go).
//
// What remains here is the move, and the move is deliberately conservative: it never
// overwrites a row a human already set, and it renames the file instead of deleting
// it. A migration that destroys the only copy of somebody's configuration in order to
// stop reading it has traded one problem for a worse one, and a renamed file leaves
// the question "what did mini find on my machine" answerable after the fact.

// envToSetting is the whole of the old file's vocabulary, mapped onto the one
// vocabulary the tiers share. Keys absent from this map are not settings -- they are
// foreign variables a user parked for PATH/EDITOR convenience, and survey 6.6
// established that the loader could only ever supply variables NOT already set, so
// the common ones never worked anyway. They stay in the renamed file for the owner to
// move wherever they actually belong.
var envToSetting = map[string]string{
	"MINI_MODEL_NAME":                     "model.model_name",
	"MINI_BASE_URL":                       "model.base_url",
	"MINI_API_KEY":                        "model.api_key",
	"MINI_THINKING":                       "model.reasoning_effort",
	"MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT": "model.retry_stop_after_attempt",
}

// migratedDotEnvName is what the file becomes. Kept in the same directory, with a
// name that says what happened to it, because the alternative -- deleting it -- makes
// the migration unreviewable by anyone but the person who ran it.
const migratedDotEnvName = ".env.migrated"

// openStore finds and opens the session store from any entry point, and being one
// function is the whole fix for survey 6.2 and 6.18: `buildRun` called the loader and
// EnsureStateDir, `mini sessions` and `mini config` called neither, so a state
// directory named in configuration sent the GUI to one database and the history
// commands to another, and the history commands could not even create theirs on a
// machine mini had never run on. Three callers, one order, no path that gets to
// forget a step.
func openStore() (*session.Store, error) {
	bootstrapFromDotEnv()
	if _, err := config.EnsureStateDir(); err != nil {
		return nil, fmt.Errorf("session store: %w", err)
	}
	store, err := session.Open(config.SessionDB(), config.ToolCallResultsDir())
	if err != nil {
		return nil, fmt.Errorf("session store: %w", err)
	}
	return store, nil
}

// bootstrapFromDotEnv honours MINI_STATE_DIR from the global file, and it is the only
// key the retired file can still supply. It has to run BEFORE the store opens,
// because it says where the store is -- that is the whole content of survey 4's
// "the environment decides where the database is, so nothing can live in it", and the
// one thing a settings table cannot do is locate itself.
//
// Without this, an install that set MINI_STATE_DIR in .env would open $HOME/.mini
// after the migration, find it empty, and report a user's entire history as gone --
// not lost, just no longer where mini is looking, which is worse because it is
// silent. Every other key the file held is a setting and moves below; this one is a
// location, and it gets exactly this much longer life.
func bootstrapFromDotEnv() {
	if os.Getenv("MINI_STATE_DIR") != "" {
		return // the real environment already answered
	}
	values, err := config.LoadEnv(config.GlobalConfigFile())
	if err != nil {
		return // no file, or an unreadable one: the default location stands
	}
	if d := strings.TrimSpace(values["MINI_STATE_DIR"]); d != "" {
		_ = os.Setenv("MINI_STATE_DIR", d)
	}
}

// migrateDotEnv moves the provider keys out of the global .env and into the settings
// table, once. It runs before the configuration is assembled so that the very first
// GUI-first start after this change opens with the model the last terminal start
// saved, rather than with a setup question.
//
// MINI_CONFIGURED is the one key deliberately left behind, and dropping it is the
// correction rather than the oversight: its whole meaning was "stop asking", which a
// user could satisfy while nothing was configured at all (6.12 made it truthy on
// presence, so MINI_CONFIGURED=false meant configured). Whether to ask is now answered
// by the thing it was standing in for -- does a model resolve -- and a sentinel that
// can be true with an empty provider is strictly worse than no sentinel.
func migrateDotEnv(store *session.Store) error {
	if store == nil {
		return nil
	}
	path := config.GlobalConfigFile()
	if _, err := os.Stat(path); err != nil {
		return nil // nothing to migrate, which is every run after the first
	}
	values, err := config.LoadEnv(path)
	if err != nil {
		// Unreadable is not a reason to refuse to start, and it is not a reason to
		// throw the file away either: leave it exactly where it is and say so, so the
		// user can fix it and the next start migrates.
		slog.Warn("could not read the retired global config; leaving it in place", "path", path, "err", err)
		return nil
	}
	existing, err := store.AllSettings()
	if err != nil {
		slog.Warn("could not read stored settings; leaving the retired global config in place", "err", err)
		return nil
	}
	moved, skipped := 0, 0
	write := map[string]string{}
	for envName, key := range envToSetting {
		raw, ok := values[envName]
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		if _, taken := existing[key]; taken {
			// A remembered setting wins over what the file said. The file is the
			// older answer, and overwriting a choice with a leftover is how a
			// migration turns into a rollback.
			skipped++
			continue
		}
		write[key] = raw
		moved++
	}
	if len(write) > 0 {
		if err := store.SetSettingValues(write); err != nil {
			// Fail before renaming, not after: a file moved out of the way with its
			// values unwritten is the data loss this function exists to avoid.
			return fmt.Errorf("session store: migrate global config: %w", err)
		}
	}
	if err := os.Rename(path, filepath.Join(filepath.Dir(path), migratedDotEnvName)); err != nil {
		slog.Warn("could not retire the global config file", "path", path, "err", err)
		return nil
	}
	if moved > 0 || skipped > 0 {
		slog.Info("global config retired into the session database",
			"moved", moved, "kept_existing", skipped, "was", path,
			"now", filepath.Join(filepath.Dir(path), migratedDotEnvName))
	}
	return nil
}
