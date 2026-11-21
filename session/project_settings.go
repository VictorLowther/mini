package session

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Project configuration: the tier between the global settings and everything the
// user declares for a run (docs/config-inventory.md \u00a710.1).
//
// It is keyed by the project string the session row already carries, which is what
// keeps this whole tier additive: no projects table, no column on sessions, no
// touching the schema const / sessionColumns / scanSession lockstep that \u00a74 calls
// "the whole contract". A project is whatever sessions.project says it is, and it is
// decided when the session is created or reloaded -- never re-derived from where the
// executable happened to start, which is the reason this tier could not live in the
// config merge at process start at all.
//
// Absence is the common case and is not a problem: a project with no rows runs on the
// global settings and the shipped defaults, and no read distinguishes "empty" from
// "unknown project". A missing table would be a different matter, which is why the
// lookup errors rather than returning an empty map -- a schema that failed to create
// must not be reported as "this project has no preferences", because the difference is
// silently wrong settings versus a visible failure.

// ProjectSettings returns one project's remembered keys.
func (s *Store) ProjectSettings(project string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	rows, err := s.db.QueryContext(ctx,
		`SELECT key, value FROM project_settings WHERE project = ? ORDER BY key`, project)
	if err != nil {
		return nil, fmt.Errorf("session store: project settings %q: %w", project, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("session store: project settings scan: %w", err)
		}
		out[k] = v
	}
	return out, rows.Err()
}

// ProjectSetting reads one key for one project.
func (s *Store) ProjectSetting(project, key string) (value string, ok bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	err = s.db.QueryRowContext(ctx,
		`SELECT value FROM project_settings WHERE project = ? AND key = ?`, project, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("session store: project setting %q/%q: %w", project, key, err)
	}
	return value, true, nil
}

// SetProjectSettingValues writes several keys for one project in one transaction,
// for the same reason SetSettingValues exists: a pane saves a form, and the
// settings timeout is per call.
func (s *Store) SetProjectSettingValues(project string, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("session store: project settings batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO project_settings (project, key, value, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (project, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`)
	if err != nil {
		return fmt.Errorf("session store: project settings prepare: %w", err)
	}
	defer stmt.Close()
	now := time.Now().UnixMilli()
	for k, v := range values {
		if _, err := stmt.ExecContext(ctx, project, k, v, now); err != nil {
			return fmt.Errorf("session store: project settings %q/%q: %w", project, k, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("session store: project settings commit: %w", err)
	}
	return nil
}

// DeleteProjectSetting forgets one key for one project, which is that project's
// route back to the global value and thence to the shipped default.
func (s *Store) DeleteProjectSetting(project, key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), settingTimeout)
	defer cancel()
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM project_settings WHERE project = ? AND key = ?`, project, key)
	if err != nil {
		return fmt.Errorf("session store: delete project setting %q/%q: %w", project, key, err)
	}
	return nil
}
