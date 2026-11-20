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
