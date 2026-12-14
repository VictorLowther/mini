package session

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/model"
	"uuid"
)

func TestHistorySearchAndWindow(t *testing.T) {
	store, _ := openStore(t)
	sess := newSession(t, store)
	record(t, sess, model.Message{"role": "user", "content": "check the electronics price prc_v2 after the migration"})
	record(t, sess, model.Message{"role": "assistant", "content": "the post-migration column is prc_v2"})

	hits, err := sess.Search("prc_v2", "/p", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %d", len(hits))
	}
	if hits[0].SessionID != sess.ID.String() || hits[0].HitsInSession != 2 {
		t.Errorf("hit lacks coordinates: %+v", hits[0])
	}
	if len(hits[0].Content) == 0 {
		t.Error("search hit has no snippet")
	}
	if others, err := sess.Search("prc_v2", "/other", "", 10); err != nil || len(others) != 0 {
		t.Errorf("project filter leaked: %d hits, err %v", len(others), err)
	}

	window, err := sess.Window("", 2, 2, 10)
	if err != nil || len(window) != 1 || window[0].Seq != 2 {
		t.Fatalf("window: %d hits, err %v", len(window), err)
	}
	if !strings.Contains(window[0].Content, "prc_v2") {
		t.Errorf("window is not verbatim: %q", window[0].Content)
	}

	// fillSlotSeq-style in-place updates must remove the old postings.
	if _, err := store.db.Exec(`UPDATE turns SET content='nothing relevant here', tool_calls='' WHERE session_id=? AND seq=2`, sess.ID.String()); err != nil {
		t.Fatal(err)
	}
	after, err := sess.Search("prc_v2", "/p", "", 10)
	if err != nil || len(after) != 1 || after[0].Seq != 1 {
		t.Errorf("stale posting after update: %d hits, err %v", len(after), err)
	}
}

func TestRowIDMigrationPreservesToolCalls(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	legacy, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = legacy.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err = legacy.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	// Downgrade the three tables to the shape the first schema shipped.
	for _, name := range rowIDTables {
		var ddl string
		if err = legacy.QueryRow(`SELECT sql FROM sqlite_master WHERE name=?`, name).Scan(&ddl); err != nil {
			t.Fatal(err)
		}
		old := strings.Replace(ddl, "CREATE TABLE IF NOT EXISTS "+name+" (", "CREATE TABLE "+name+"_legacy (", 1)
		if old == ddl {
			old = strings.Replace(ddl, "CREATE TABLE "+name+" (", "CREATE TABLE "+name+"_legacy (", 1)
		}
		old = strings.TrimSpace(old) + " WITHOUT ROWID"
		for _, q := range []string{old,
			`INSERT INTO ` + name + `_legacy SELECT * FROM ` + name,
			`DROP TABLE ` + name,
			`ALTER TABLE ` + name + `_legacy RENAME TO ` + name} {
			if _, err = legacy.Exec(q); err != nil {
				t.Fatalf("%s: %v", q[:40], err)
			}
		}
	}
	id := uuid.NewV7().String()
	for _, q := range []string{
		`INSERT INTO sessions (id, kind, root_id, project, created_at, updated_at) VALUES (` +
			"'" + id + `', 'top', '` + id + `', '/p', 1, 1)`,
		`INSERT INTO turns (session_id, seq, role, content, created_at) VALUES ('` + id + `', 1, 'assistant', 'migrated prc_v2 turn', 1)`,
		`INSERT INTO tool_calls (session_id, turn, idx, tcno, command, created_at) VALUES ('` + id + `', 1, 0, 1, 'echo hi', 1)`,
	} {
		if _, err = legacy.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	legacy.Close()

	store, err := Open(path, filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var turns, calls int
	if err = store.db.QueryRow(`SELECT count(*) FROM turns`).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if err = store.db.QueryRow(`SELECT count(*) FROM tool_calls`).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if turns != 1 || calls != 1 {
		t.Fatalf("migration lost rows: turns=%d tool_calls=%d", turns, calls)
	}
	var ddl string
	for _, name := range rowIDTables {
		if err = store.db.QueryRow(`SELECT sql FROM sqlite_master WHERE name=?`, name).Scan(&ddl); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(ddl, "WITHOUT ROWID") {
			t.Errorf("%s is still WITHOUT ROWID", name)
		}
	}
	var hits int
	if err = store.db.QueryRow(`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH 'prc_v2'`).Scan(&hits); err != nil || hits != 1 {
		t.Errorf("backfill: %d hits, err %v", hits, err)
	}
}
