package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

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

// migratedDotEnvName is what the file becomes. Kept in the same directory, with a
// name that says what happened to it, because the alternative -- deleting it -- makes
// the migration unreviewable by anyone but the person who ran it.
const migratedDotEnvName = ".env.migrated"

// dotEnvClaimName is the short-lived marker that says one start owns the move.
// It is created with O_EXCL before the file is read, which is the only atomic
// claim the filesystem gives us without a second store.
const dotEnvClaimName = ".env.migrating"

// migrationClaimAge is how long a claim may live before it is called stale. A
// start that died between claiming and renaming would otherwise lock its
// install out of the migration forever; an hour is longer than any healthy
// move, which is a few file reads and one database write.
const migrationClaimAge = time.Hour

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
	if d := dotEnvStateDir(); d != "" {
		_ = os.Setenv("MINI_STATE_DIR", d)
	}
}

// dotEnvStateDir reads MINI_STATE_DIR from whichever retired file is present.
// Two starts racing on the first rename used to disagree about the database:
// one saw .env, the other saw nothing and fell back to the default location.
// The migrated copy is the same file under its new name, so consulting it when
// .env has no answer makes both starts land on the same state directory.
func dotEnvStateDir() string {
	path := config.GlobalConfigFile()
	values, err := config.LoadEnv(path)
	if err == nil {
		if d := strings.TrimSpace(values["MINI_STATE_DIR"]); d != "" {
			return d
		}
	}
	values, err = config.LoadEnv(filepath.Join(filepath.Dir(path), migratedDotEnvName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(values["MINI_STATE_DIR"])
}

// claimDotEnvMigration takes the exclusive right to read and retire the global
// file. The claim is created before the read, so a concurrent start cannot see
// one side of the rename that this start is about to perform; it records the
// source it claimed for the same reason. A second starter proceeds without
// migrating -- the winner owns the move -- and a claim older than
// migrationClaimAge is removed so a crashed move does not block every later
// start.
func claimDotEnvMigration() (source string, release func(), ok bool) {
	dir := config.ConfigDir()
	claim := filepath.Join(dir, dotEnvClaimName)
	open := func() (*os.File, error) {
		return os.OpenFile(claim, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
	f, err := open()
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			return "", nil, false // an unreadable directory is not a reason to move anything
		}
		if !staleDotEnvClaim(claim) {
			return "", nil, false
		}
		if err := os.Remove(claim); err != nil {
			return "", nil, false
		}
		if f, err = open(); err != nil {
			return "", nil, false // another start recovered at the same time
		}
	}
	source = filepath.Join(dir, ".env")
	if _, err := os.Stat(source); err != nil {
		source = filepath.Join(dir, migratedDotEnvName)
	}
	_, _ = fmt.Fprintln(f, source)
	if err := f.Close(); err != nil {
		_ = os.Remove(claim)
		return "", nil, false
	}
	return source, func() { _ = os.Remove(claim) }, true
}

func staleDotEnvClaim(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return true // a claim we cannot inspect cannot hold a lock
	}
	return time.Since(info.ModTime()) > migrationClaimAge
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
	source, release, ok := claimDotEnvMigration()
	if !ok {
		return nil // another start owns the move, or the directory is unreadable
	}
	defer release()
	values, err := config.LoadEnv(source)
	if err != nil {
		// Unreadable is not a reason to refuse to start, and it is not a reason to
		// throw the file away either: leave it exactly where it is and say so, so the
		// user can fix it and the next start migrates.
		slog.Warn("could not read the retired global config; leaving it in place", "path", source, "err", err)
		return nil
	}
	moved, skipped := 0, 0
	write := map[string]string{}
	// Only the names in envSettingLayer are settings. Anything else in the file was
	// a convenience variable parked there for PATH/EDITOR, and survey 6.6 established
	// that the retired loader could only supply variables NOT already set, so the
	// common ones never worked anyway. They stay in the renamed file for their owner
	// to move wherever they actually belong.
	for _, e := range envSettingLayer {
		raw, ok := values[e.name]
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		write[e.path] = raw
	}
	// Read the table again immediately before writing. A pane can save between
	// the claim and here, and the file is always the older answer: inserting
	// only keys that are still absent keeps a stale migration from rolling that
	// choice back.
	existing, err := store.AllSettings()
	if err != nil {
		slog.Warn("could not read stored settings; leaving the retired global config in place", "err", err)
		return nil
	}
	insert := map[string]string{}
	for key, raw := range write {
		if _, taken := existing[key]; taken {
			skipped++
			continue
		}
		insert[key] = raw
		moved++
	}
	if len(insert) > 0 {
		if err := store.SetSettingValues(insert); err != nil {
			// Fail before renaming, not after: a file moved out of the way with its
			// values unwritten is the data loss this function exists to avoid.
			return fmt.Errorf("session store: migrate global config: %w", err)
		}
	}
	archived := filepath.Join(filepath.Dir(source), migratedDotEnvName)
	if source != archived {
		if err := os.Rename(source, archived); err != nil {
			slog.Warn("could not retire the global config file", "path", source, "err", err)
			return nil
		}
	}
	if moved > 0 || skipped > 0 {
		slog.Info("global config retired into the session database",
			"moved", moved, "kept_existing", skipped, "was", source, "now", archived)
	}
	return nil
}
