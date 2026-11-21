package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// settings is the database's global half. sessions/turns/tool_calls are
// per-session history, and all of it is deletable; the settings table holds
// the small amount of interface state a human expects to still be there the
// next time they open mini - whether the model's thinking is shown, how big
// the window was - which belongs to nobody's session and must survive
// `mini sessions` cleanup and a deleted history.
//
// One row per key rather than one JSON document: `sqlite3 ~/.mini/sessions.db
// 'select * from settings'` reads like the preference list it is, and a value
// a future version cannot parse costs one key instead of the whole document.
// The keys and their meanings live with the front end that owns them (see
// ui/prefs.go); this layer is a type-free text store, so the interface never
// has to import this package.
//
// Every settings call is context-bounded, which the transcript writes are
// not: a sticky preference is a nicety, and a busy database (the agent
// goroutine is mid-turn, or another mini holds the write lock for the whole
// 30s busy_timeout) must not be able to hang a window closing.

// settingTimeout bounds one settings read or write. Reads normally return in
// microseconds; the cap exists for the locked-database case.
const settingTimeout = 2 * time.Second

// AllSettings returns every remembered key. The table has been enumerable since
// it was the only way to answer "what does mini remember about me" -- which, when
// the store held three GUI keys, was a rhetorical question, and is not any more
// now that provider settings arrive in it. The caller must be able to redact:
// use IsSecretSetting, because a list that prints values prints credentials too.
func (s *Store) AllSettings() (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings ORDER BY key`)
	if err != nil {
		return nil, fmt.Errorf("session store: settings: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("session store: settings scan: %w", err)
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetSettingValues writes several keys in one transaction.
//
// The single-key SetSetting is capped at settingTimeout per call, and that cap is
// what keeps a busy database from hanging a window -- but a settings pane saves a
// FORM, and a dozen sequential calls is a dozen caps on the calling goroutine.
// Behind another process holding the write lock for the full 30s busy_timeout, that
// is not a slow keystroke, it is a dead window (survey 4). One transaction costs
// the lock once and either all of the pane's changes land or none of them do, which
// is also the only honest answer to a Save button.
func (s *Store) SetSettingValues(values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("session store: settings batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`)
	if err != nil {
		return fmt.Errorf("session store: settings batch prepare: %w", err)
	}
	defer stmt.Close()
	now := time.Now().UnixMilli()
	for k, v := range values {
		if _, err := stmt.ExecContext(ctx, k, v, now); err != nil {
			return fmt.Errorf("session store: settings batch %q: %w", k, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("session store: settings batch commit: %w", err)
	}
	return nil
}

// IsSecretSetting reports keys whose value must never be printed, logged, or
// handed to an enumeration caller that echoes what it lists. The marker lives here
// rather than in a column because the set is a property of the vocabulary, not of a
// row: `model.api_key` is a credential whoever wrote it, and a schema field an
// attacker-with-file-access can flip is not a guard.
//
// It is deliberately a list of names rather than a pattern: "contains key" would
// match `monkey_business` and, worse, would silently pass a new secret named
// something unfishy. A new secret key has to appear here to be redacted, which is
// the failure direction worth choosing.
func IsSecretSetting(key string) bool {
	switch key {
	case "model.api_key":
		return true
	}
	return false
}

// SetSetting writes one global key, creating or replacing it.
func (s *Store) SetSetting(key, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("session store: setting %q: %w", key, err)
	}
	return nil
}

// Setting reads one global key. ok is false when the key was never written,
// which is how a front end tells "no stored opinion" from a stored default -
// the two differ, because a preference someone set once should win over what
// this version of mini would have defaulted to.
func (s *Store) Setting(key string) (value string, ok bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	err = s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("session store: setting %q: %w", key, err)
	}
	return value, true, nil
}

// DeleteSetting forgets one key, so the next read reports "no stored
// opinion". Unknown keys are not an error.
func (s *Store) DeleteSetting(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key)
	if err != nil {
		return fmt.Errorf("session store: unset %q: %w", key, err)
	}
	return nil
}

// SettingsChange is one scope's worth of edits from the settings pane: the keys to
// write and the keys to forget, applied together.
type SettingsChange struct {
	Set   map[string]string
	Unset []string
}

// Empty reports whether there is nothing to do, which lets a Save button that changed
// nothing decline the write rather than restamp updated_at on every row.
func (c SettingsChange) Empty() bool {
	return len(c.Set) == 0 && len(c.Unset) == 0
}

// saveSettings is the one transaction behind both scopes. It exists as a single
// implementation because a Save button that wrote three keys and failed on the fourth
// would leave the pane showing a mixture nobody asked for -- and because the two
// tables differ only in their column list, which is exactly the kind of difference
// that goes wrong when it is spliced into SQL as a fragment. So each scope spells its
// own two statements in full: they read differently, and both compile the first time.
//
// The write is prepared once and reused, the whole thing sits inside the settings
// timeout like every other call here, and an empty change takes no lock at all.
func (s *Store) saveSettings(project string, c SettingsChange) error {
	if c.Empty() {
		return nil
	}
	stmts := globalStatements
	args := func(key, value string, now int64) []any { return []any{key, value, now} }
	delArgs := func(key string) []any { return []any{key} }
	if project != "" {
		stmts = projectStatements
		args = func(key, value string, now int64) []any { return []any{project, key, value, now} }
		delArgs = func(key string) []any { return []any{project, key} }
	}

	upsertSQL, deleteSQL := stmts.upsert, stmts.remove
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("session store: settings save: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	upsert, err := tx.PrepareContext(ctx, upsertSQL)
	if err != nil {
		return fmt.Errorf("session store: settings prepare: %w", err)
	}
	defer upsert.Close()
	now := time.Now().UnixMilli()
	for k, v := range c.Set {
		if _, err := upsert.ExecContext(ctx, args(k, v, now)...); err != nil {
			return fmt.Errorf("session store: settings %q: %w", k, err)
		}
	}

	del, err := tx.PrepareContext(ctx, deleteSQL)
	if err != nil {
		return fmt.Errorf("session store: settings delete prepare: %w", err)
	}
	defer del.Close()
	for _, k := range c.Unset {
		if _, err := del.ExecContext(ctx, delArgs(k)...); err != nil {
			return fmt.Errorf("session store: settings delete %q: %w", k, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("session store: settings commit: %w", err)
	}
	return nil
}

// The two scopes, stated in full. A column-list fragment shared between an INSERT and
// a DELETE is how you end up generating "WHERE project, key = ?", which is not SQL --
// the two statements cannot be built from one prefix, so they are not built from one
// prefix here.
type settingStatements struct{ upsert, remove string }

var (
	globalStatements = settingStatements{upsert: `INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		remove: `DELETE FROM settings WHERE key = ?`,
	}
	projectStatements = settingStatements{upsert: `INSERT INTO project_settings (project, key, value, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (project, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		remove: `DELETE FROM project_settings WHERE project = ? AND key = ?`,
	}
)

// SaveSettings writes and forgets global keys in one transaction.
func (s *Store) SaveSettings(c SettingsChange) error {
	return s.saveSettings("", c)
}

// SaveProjectSettings does the same for one project's scope.
func (s *Store) SaveProjectSettings(project string, c SettingsChange) error {
	return s.saveSettings(project, c)
}

// Projects lists every project mini has seen, for the scope picker in the settings
// pane. It is the union of what sessions belong to and what settings were ever written
// for, because a checkout configured through the pane and then deleted from the
// history must still be reachable -- otherwise the only way to change one of its
// settings is to remember the exact path and type it, which is a repair task and not a
// user interface.
//
// The empty project is left out: it is what a session with no workdir records, and it
// is not a choice anybody would recognise in a list.
func (s *Store) Projects() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT project FROM sessions WHERE project <> ''
		 UNION SELECT DISTINCT project FROM project_settings WHERE project <> ''
		 ORDER BY project`)
	if err != nil {
		return nil, fmt.Errorf("session store: projects: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("session store: projects scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
