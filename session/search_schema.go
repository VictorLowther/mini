package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// rowIDTables is the exact set of tables the first schema shipped WITHOUT
// ROWID. Every other table, notably pending_messages, already has one and
// pending.go relies on its id being the rowid.
var rowIDTables = []string{"turns", "tool_calls", "jobs"}

// migrateRowIDs rebuilds those three tables as rowid tables. It runs with FK
// enforcement off (see Store.Open): dropping turns under enforcement cascades
// away its tool_calls children even with defer_foreign_keys, and the rebuild
// would silently lose exactly the rows the search index is meant to find.
//
// The new DDL is derived from the stored CREATE statement rather than written
// out a second time, so a future column added to schema cannot be forgotten
// here. Indexes are restored by re-running the idempotent schema const after
// this function, because DROP TABLE removes them with the old table.
func migrateRowIDs(db sqlRunner) error {
	for _, name := range rowIDTables {
		var ddl string
		err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name = ?`, name).Scan(&ddl)
		if errors.Is(err, sql.ErrNoRows) {
			continue // new database: schema already created the rowid shape
		}
		if err != nil {
			return fmt.Errorf("session store: inspect %s: %w", name, err)
		}
		if !strings.Contains(ddl, "WITHOUT ROWID") {
			continue
		}
		rebuilt := name + "_rowid"
		// sqlite_master normalises away IF NOT EXISTS and may quote the name
		// after a RENAME, so accept every spelling the driver can hand back.
		create := ""
		for _, prefix := range []string{
			"CREATE TABLE IF NOT EXISTS " + name + " (",
			"CREATE TABLE IF NOT EXISTS \"" + name + "\" (",
			"CREATE TABLE " + name + " (",
			"CREATE TABLE \"" + name + "\" (",
		} {
			if strings.Contains(ddl, prefix) {
				create = strings.Replace(ddl, prefix, "CREATE TABLE "+rebuilt+" (", 1)
				break
			}
		}
		if create == "" {
			return fmt.Errorf("session store: unrecognised %s DDL, refusing to rebuild: %.90q", name, ddl)
		}
		create = strings.Replace(create, "WITHOUT ROWID", "", 1)
		for _, q := range []string{
			`DROP TABLE IF EXISTS ` + rebuilt, // a crashed earlier run may have left it
			create,
			`INSERT INTO ` + rebuilt + ` SELECT * FROM ` + name,
			`DROP TABLE ` + name,
			`ALTER TABLE ` + rebuilt + ` RENAME TO ` + name,
		} {
			if _, err := db.Exec(q); err != nil {
				return fmt.Errorf("session store: rebuild %s as rowid: %w", name, err)
			}
		}
	}
	return nil
}

// checkForeignKeys runs after the migration transaction commits and FK
// enforcement is back on. A clean rebuild leaves nothing to report; anything
// else means the migration lost or orphaned rows and must not be accepted.
func checkForeignKeys(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("session store: foreign key check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		var table, parent, fkid string
		var row any
		if err := rows.Scan(&table, &row, &parent, &fkid); err != nil {
			return fmt.Errorf("session store: read foreign key violation: %w", err)
		}
		return fmt.Errorf("session store: migration left a foreign key violation in %s", table)
	}
	return rows.Err()
}

// turns_fts is an external-content index: the text stays in turns and the
// index holds only postings. External content does not maintain itself, so the
// update and delete triggers must first remove the old terms with FTS5's
// ('delete', rowid, ...) command - a plain replace leaves the old term matching.
// Each statement is executed separately because trigger bodies contain the
// semicolons that the driver's multi-statement exec is not meant to parse.
var searchIndexStatements = []string{
	`CREATE VIRTUAL TABLE IF NOT EXISTS turns_fts USING fts5(
		session_id UNINDEXED, seq UNINDEXED, role UNINDEXED,
		content, reasoning, tool_calls,
		content='turns', content_rowid='rowid', tokenize='unicode61')`,
	`CREATE TRIGGER IF NOT EXISTS turns_search_ai AFTER INSERT ON turns BEGIN
		INSERT INTO turns_fts(rowid, session_id, seq, role, content, reasoning, tool_calls)
		VALUES (new.rowid, new.session_id, new.seq, new.role, new.content, new.reasoning, new.tool_calls);
	END`,
	`CREATE TRIGGER IF NOT EXISTS turns_search_ad AFTER DELETE ON turns BEGIN
		INSERT INTO turns_fts(turns_fts, rowid, session_id, seq, role, content, reasoning, tool_calls)
		VALUES ('delete', old.rowid, old.session_id, old.seq, old.role, old.content, old.reasoning, old.tool_calls);
	END`,
	`CREATE TRIGGER IF NOT EXISTS turns_search_au AFTER UPDATE ON turns BEGIN
		INSERT INTO turns_fts(turns_fts, rowid, session_id, seq, role, content, reasoning, tool_calls)
		VALUES ('delete', old.rowid, old.session_id, old.seq, old.role, old.content, old.reasoning, old.tool_calls);
		INSERT INTO turns_fts(rowid, session_id, seq, role, content, reasoning, tool_calls)
		VALUES (new.rowid, new.session_id, new.seq, new.role, new.content, new.reasoning, new.tool_calls);
	END`,
}

// ensureSearchIndex creates the index and its triggers, then rebuilds the
// postings from turns. The rebuild is the canonical FTS5 command for an
// external-content table: it derives every posting from the content table, so
// an index left stale or empty by a previous run is repaired in one statement.
func ensureSearchIndex(db sqlRunner) error {
	for _, q := range searchIndexStatements {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("session store: create search index: %w", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO turns_fts(turns_fts) VALUES('rebuild')`); err != nil {
		return fmt.Errorf("session store: rebuild search index: %w", err)
	}
	return nil
}
