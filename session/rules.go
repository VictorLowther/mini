package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"uuid"
)

// SaveRules stores one session's permission-prompting rules as a single JSON
// document. A session has one rule set, never a list of historical ones, so a
// rewrite replaces the row rather than appending to it.
func (s *Store) SaveRules(id uuid.UUID, rules map[string]any) error {
	if rules == nil {
		rules = map[string]any{}
	}
	blob, err := json.Marshal(rules)
	if err != nil {
		return fmt.Errorf("session store: rules encode: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO session_rules (session_id, rules, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET rules = excluded.rules,
		                                      updated_at = excluded.updated_at`,
		id.String(), string(blob), time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("session store: rules save %s: %w", id, err)
	}
	return nil
}

// Rules returns the rules stored for a session, or nil when it has none. A row
// that cannot be decoded is an error, not an empty rule set: falling back to
// today's config after a storage failure is how a session quietly ends up with
// a different gate from the one it was approved under.
func (s *Store) Rules(id uuid.UUID) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	var blob string
	err := s.db.QueryRowContext(ctx,
		`SELECT rules FROM session_rules WHERE session_id = ?`, id.String()).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session store: rules read %s: %w", id, err)
	}
	rules := map[string]any{}
	if err := json.Unmarshal([]byte(blob), &rules); err != nil {
		return nil, fmt.Errorf("session store: rules decode %s: %w", id, err)
	}
	return rules, nil
}
