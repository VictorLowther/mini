// Package session is the transcript's source of truth: one global SQLite
// database holding sessions, turns, tool-call records, and job records (plus a
// global settings row-per-key table for interface state that outlives a
// session), the per-call result files under <tcrBase>/<uuid>/<tcno>.log that
// hold every command's complete merged stdout+stderr, and the per-job files
// under <tcrBase>/<uuid>/job-<id>.log that hold a background run's output while
// it keeps growing. Tool output never enters the database; the call row only
// names the byte range the model was shown. Jobs are durable for a different
// reason: a job must be findable after the turn that started it has been
// summarized away, and after the process that started it has died.
package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"uuid"

	"github.com/ncruces/go-sqlite3/driver" // registers the "sqlite3" dialect
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

// Store is one open session database.
type Store struct {
	db      *sql.DB
	tcrBase string
	// pid is this process, stamped into sessions.opened_by on claim.
	pid int
	// path is the database file, kept so the mode can be restated on close.
	path string
}

// sqlRunner is the read/write surface shared by *sql.DB and *sql.Tx. Migrations
// take it rather than *sql.DB so one startup can put every schema change in a
// single transaction; two processes opening the same legacy file must not both
// decide an ALTER is still needed.
type sqlRunner interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// migrationGate is a test-only seam held just after the migration transaction
// begins, so a test can prove a second Open waits for the first to commit. It
// is nil in every real run.
var migrationGate func()

// schema has no version tracking: mini is 0.1.0 and no legacy databases
// exist; the first breaking change adds PRAGMA user_version. db.Exec without
// arguments runs every ;-separated statement (ncruces driver.go:414-436), so
// this may be one const; parameterized queries must stay single statements.
const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	id          TEXT    NOT NULL PRIMARY KEY,
	-- Lineage (docs/parallel-sessions.md §5.3, §5.11). parent_id is nullable
	-- rather than '' DEFAULT because it carries a foreign key, and SQLite
	-- exempts NULL from FK enforcement while '' would be an unresolvable id -
	-- the same reason jobs.pid is nullable. ON DELETE CASCADE is the
	-- *constraint*, not the cleanup: Store.Delete collects the subtree first,
	-- because the result files are named after rows that CASCADE has already
	-- erased by the time it runs, so a cascade-only design leaks directories
	-- permanently (see the note there). root_id is the top-level ancestor's own
	-- id, and a top-level session is its own root, which is what makes
	-- "everything in this run" one indexed predicate with no OR clause to
	-- forget; Create backfills it so '' never persists. kind reuses the two
	-- words the job kinds already use (jobs.go:16-19) and carries no CHECK, for
	-- the same reason jobs.kind does not: a constraint added by ALTER TABLE
	-- cannot carry one, so a CHECK here would exist on databases created fresh
	-- and be absent on every database that predates this column, and a rule
	-- whose force depends on when the file was first created is worse than the
	-- Go-side default in Create.
	parent_id   TEXT    REFERENCES sessions (id) ON DELETE CASCADE,
	root_id     TEXT    NOT NULL DEFAULT '',
	kind        TEXT    NOT NULL DEFAULT 'top',
	title       TEXT    NOT NULL DEFAULT '',
	workdir     TEXT    NOT NULL DEFAULT '',
	project     TEXT    NOT NULL DEFAULT '',
	model       TEXT    NOT NULL DEFAULT '',
	cost        REAL    NOT NULL DEFAULT 0,
	n_calls     INTEGER NOT NULL DEFAULT 0,
	exit_status TEXT    NOT NULL DEFAULT '',
	next_tcno   INTEGER NOT NULL DEFAULT 0,
	-- opened_by is the pid of the mini process that currently holds this session,
	-- 0 for nobody. It is not a lease: there is no heartbeat and no fencing
	-- token, and it cannot be, because the store's stance is deliberately "no
	-- flock/lease machinery" (see Open). What it does is make that stance
	-- enforceable. The comment used to claim two processes driving one session
	-- "only produces interleaved turns"; A-6 showed the real consequence is that
	-- the second opener sweeps the first one's *running* jobs to orphaned and
	-- queues a firing that tells the first process's model nobody owns work that
	-- is still burning - and when that job then finishes, its outcome is
	-- discarded. A refusal is cheaper than a lease and strictly better than a
	-- silent wrong answer.
	opened_by   INTEGER NOT NULL DEFAULT 0,
	-- shown_order is the desktop's memory of which sessions its tab strip was
	-- holding: 0 means not displayed, and any positive value means it was, the
	-- number being its position in the strip when last written. One column
	-- carries both facts because the second is meaningless without the first,
	-- and because bringing three tabs back in the order the human left them is
	-- the difference between "your sessions came back" and "some sessions came
	-- back". Values need only be monotone, not dense - a closed tab leaves a
	-- gap, and an ordering survives gaps - but the window renumbers the strip on
	-- every attach and close regardless, which keeps the column self-healing
	-- after a crash instead of accumulating positions nothing holds.
	--
	-- It is window state, not a claim about the present. A process that died
	-- leaves nonzero values behind, deliberately: restoring what was running
	-- regardless of how it ended is exactly the crash case, so this column is
	-- not filtered by exit_status and must not start to be. A caller deciding
	-- what to *offer* therefore asks which sessions this window holds right now
	-- rather than reading this column - a stale nonzero is normal, not a lock.
	-- Only a GUI writes it: batch and print runs leave 0, so a scripted session
	-- never resurrects into somebody's window.
	shown_order INTEGER NOT NULL DEFAULT 0,
	-- ledger is the session's map: the destination, the route, and whose move it
	-- is, as one JSON document (docs/polya-rewrite.md). One column and not a
	-- table because it is one document per session that is never queried by
	-- item -- an item is fetched by reading the map, exactly as a human reads a
	-- map -- and because a row that outlives its session would be a map with no
	-- territory. Empty string is "never written", which ParseLedger reads as the
	-- zero map rather than as a decode failure.
	--
	-- The two peak columns exist because the size limit is deliberately soft, and
	-- a soft limit is a measurement rig wearing a guardrail's clothes: the hard
	-- cap has to be picked from the distribution of peaks across real sessions
	-- rather than from a guess written down first (§13). A status-bar counter is
	-- only visible while a window is open, so the number that decides the future
	-- threshold is stored here, and it costs two max() comparisons in the one
	-- statement that saves the map.
	ledger            TEXT    NOT NULL DEFAULT '',
	ledger_peak       INTEGER NOT NULL DEFAULT 0,
	ledger_peak_items INTEGER NOT NULL DEFAULT 0,
	-- prompt_version is the shipped prompt revision this session last read, 0 for a
	-- session that predates the stamp. It exists because the row above it decides
	-- whether a methodology change can ever reach a long-running conversation:
	-- constraint 2 replays the STORED system prompt, which is right for a config
	-- toggle and fatal for a loop rewrite, since the sessions that most need the
	-- new habit are the ones already carrying an old one (docs/skills-memory-survey.md
	-- §12.5). A resume appends the current text when this differs from agent.PromptVersion, and
	-- not otherwise, so swapping the shipped skill set cannot silently move a
	-- session from one arm of a comparison to the other.
	--
	-- 0 rather than 1 as the default is the rollout, not a gap: every database
	-- written before this column existed differs from the current revision, so the
	-- first resume of every existing session is told the current prompt once. The stored
	-- system message is never rewritten - it is the prompt cache prefix, and editing it
	-- would cost every later request its prefill - so 'stable' means the notice is not
	-- repeated, not that the first message changed.
	prompt_version  INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL,
	updated_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_project_updated ON sessions (project, updated_at DESC);
-- idx_sessions_root and idx_sessions_parent are deliberately NOT created here.
-- The schema const is exec'd before migrateSessionLineage, and an index over a
-- column a legacy database does not have yet fails the whole exec. Both are
-- created by that migration instead, so a fresh and a migrated database still
-- end up with the same shape.

CREATE TABLE IF NOT EXISTS settings (
	key        TEXT    NOT NULL PRIMARY KEY,
	value      TEXT    NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL
);

-- Project configuration, one row per key per project, joined on the same string
-- sessions.project already holds. No projects table and no foreign key: the
-- session's own recorded project is the identity, a project with no rows simply
-- has no overrides, and nothing here has to be created before it can be used.
-- ON DELETE is not an option because there is nothing to delete -- these rows are
-- configuration, and configuration outlives the sessions that read it, exactly as
-- the global table above does.
CREATE TABLE IF NOT EXISTS project_settings (
	project    TEXT    NOT NULL,
	key        TEXT    NOT NULL,
	value      TEXT    NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (project, key)
);

-- Permission rules, one JSON document per session. The keys are the agent.*
-- config paths without the prefix: what a session actually ran under is a
-- property of that conversation, like its system prompt, and a reopen must not
-- silently change the gate because a machine-wide setting moved. A separate
-- table keeps the sessions schema/sessionColumns/scanSession lockstep intact.
CREATE TABLE IF NOT EXISTS session_rules (
	session_id TEXT NOT NULL PRIMARY KEY REFERENCES sessions (id) ON DELETE CASCADE,
	rules      TEXT NOT NULL DEFAULT '{}',
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS turns (
	session_id   TEXT    NOT NULL,
	seq          INTEGER NOT NULL,
	role         TEXT    NOT NULL,
	content      TEXT    NOT NULL DEFAULT '',
	reasoning    TEXT    NOT NULL DEFAULT '',
	tool_calls   TEXT    NOT NULL DEFAULT '',
	tool_call_id TEXT    NOT NULL DEFAULT '',
	extra        TEXT    NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	PRIMARY KEY (session_id, seq),
	FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS tool_calls (
	session_id     TEXT    NOT NULL,
	turn           INTEGER NOT NULL,
	idx            INTEGER NOT NULL,
	tcno           INTEGER NOT NULL,
	id             TEXT    NOT NULL DEFAULT '',
	name           TEXT    NOT NULL DEFAULT 'bash',
	command        TEXT    NOT NULL,
	status         TEXT    NOT NULL DEFAULT 'started'
	CHECK (status IN ('started','completed')),
	returncode     INTEGER NOT NULL DEFAULT 0,
	cwd            TEXT    NOT NULL DEFAULT '',
	output_bytes   INTEGER NOT NULL DEFAULT 0,
	view_offset    INTEGER NOT NULL DEFAULT 0,
	view_elided    INTEGER NOT NULL DEFAULT 0,
	result_turn    INTEGER,
	created_at     INTEGER NOT NULL,
	PRIMARY KEY (session_id, turn, idx),
	UNIQUE (session_id, tcno),
	FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE,
	FOREIGN KEY (session_id, turn) REFERENCES turns (session_id, seq) ON DELETE CASCADE,
	FOREIGN KEY (session_id, result_turn) REFERENCES turns (session_id, seq) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS jobs (
	id           TEXT    NOT NULL,
	kind         TEXT    NOT NULL DEFAULT 'bash',
	session_id   TEXT    NOT NULL,
	parent_id    TEXT    NOT NULL DEFAULT '',
	tcno         INTEGER,
	label        TEXT    NOT NULL DEFAULT '',
	command      TEXT    NOT NULL DEFAULT '',
	description  TEXT    NOT NULL DEFAULT '',
	state        TEXT    NOT NULL DEFAULT 'running'
		CHECK (state IN ('running','completed','failed','killed','orphaned')),
	pid          INTEGER,
	pgid         INTEGER,
	output_path  TEXT    NOT NULL,
	exit_code    INTEGER,
	exit_reason  TEXT    NOT NULL DEFAULT '',
	started_at   INTEGER NOT NULL,
	ended_at     INTEGER,
	updated_at   INTEGER NOT NULL,
	-- (session_id, id), not id alone: a job id is a per-session handle the model
	-- quotes back ("j12"), and every read, kill and sweep in this store is
	-- scoped to a session. An id-only key makes two sessions' first jobs collide
	-- across the whole database, which is exactly what the live run found -
	-- UNIQUE constraint failed on the second session to background anything.
	PRIMARY KEY (session_id, id),
	FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_jobs_session_started ON jobs (session_id, started_at DESC, id);
CREATE INDEX IF NOT EXISTS idx_jobs_parent ON jobs (parent_id);

CREATE TABLE IF NOT EXISTS job_events (
	id           INTEGER NOT NULL PRIMARY KEY,
	session_id   TEXT    NOT NULL,
	job_id       TEXT    NOT NULL,
	monitor_id   TEXT    NOT NULL DEFAULT 'exit',
	reason       TEXT    NOT NULL,
	line_no      INTEGER,
	byte_offset  INTEGER,
	matched      TEXT    NOT NULL DEFAULT '',
	context      TEXT    NOT NULL DEFAULT '',
	elapsed      INTEGER NOT NULL DEFAULT 0,
	exit_code    INTEGER,
	fired_at     INTEGER NOT NULL,
	delivered_at INTEGER,
	FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE,
	FOREIGN KEY (session_id, job_id) REFERENCES jobs (session_id, id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_job_events_pending ON job_events (session_id, delivered_at, id);

-- The durable edge from a parent's agent job to the child session that runs
-- it. host used to keep this only in Process.agentJobs, so a restart left both
-- transcripts in the store and nothing able to route a follow-up or a child's
-- final report between them. Both directions are answered here: the parent's
-- job row knows its child, and a child knows which job of its parent owes it a
-- report. A bash job has no row, so nothing about its shape changes.
CREATE TABLE IF NOT EXISTS agent_jobs (
	parent_id TEXT NOT NULL,
	job_id    TEXT NOT NULL,
	child_id  TEXT NOT NULL,
	PRIMARY KEY (parent_id, job_id),
	FOREIGN KEY (parent_id, job_id) REFERENCES jobs (session_id, id) ON DELETE CASCADE,
	FOREIGN KEY (child_id) REFERENCES sessions (id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_agent_jobs_child ON agent_jobs (child_id);

-- The messages the loop has been given and has not taken yet: steering typed
-- during a turn in flight, a parent's message to a running child, and the notice
-- that the human just changed the destination. They are the same object as a job
-- firing - a debt owed to the next model call - and they get a table for the same
-- reason: a firing survives a restart because it is a row, and a human's words
-- used to survive only as long as the Loop that held the slice. delivered_at is
-- stamped after the text reaches turns, so a crash in between replays the message
-- rather than losing it.
--
-- supersede groups the rows that replace one another instead of queueing up: the
-- goal notice says only "the destination changed", so two edits before the next
-- turn are one notice, and the map already holds the latest words. Empty means
-- never superseded, which is every human message - two steering lines are two
-- things the model has to read.
CREATE TABLE IF NOT EXISTS pending_messages (
	id             INTEGER NOT NULL PRIMARY KEY,
	session_id     TEXT    NOT NULL,
	role           TEXT    NOT NULL DEFAULT 'user',
	content        TEXT    NOT NULL,
	extra          TEXT    NOT NULL DEFAULT '',
	supersede      TEXT    NOT NULL DEFAULT '',
	queued_at      INTEGER NOT NULL,
	delivered_at   INTEGER,
	FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_pending_messages_undelivered ON pending_messages (session_id, delivered_at, id);
-- skill_usage is one row per skill directory that has ever been opened, and it
-- deliberately has NO foreign key to sessions.
--
-- The alternative was to derive skill use by trawling tool_calls for commands whose
-- text names a skill path, which is what the first version did. That couples a
-- long-lived lifecycle decision to the shortest-lived data in the database: the
-- collector deletes session trees (and their cascaded tool_calls) after gc.idle_days,
-- so a skill read three weeks ago looks identical to one never read, and the default
-- 15-day window sits inside the default 90-day disuse TTL. Measured against a real
-- store, that archived a skill used 21 days earlier under a notice claiming 90 days of
-- disuse. Aging one subsystem off another subsystem's retention policy is the mismatch;
-- the fact "this skill was read at T" belongs to skill management and is kept here.
--
-- Keyed by directory rather than name because two learned roots can hold the same name
-- and only one of them was opened. The uses column is kept for reporting; last_used is the only
-- field aging reads. Rows are tiny and bounded by the number of skills on disk, so
-- there is no retention policy for this table and adding one would recreate the bug.
CREATE TABLE IF NOT EXISTS skill_usage (
	dir       TEXT    NOT NULL PRIMARY KEY,
	skill     TEXT    NOT NULL DEFAULT '',
	origin    TEXT    NOT NULL DEFAULT '',
	project   TEXT    NOT NULL DEFAULT '',
	last_used INTEGER NOT NULL DEFAULT 0,
	uses      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_skill_usage_last ON skill_usage (last_used DESC);
`

// Open prepares the database at path. Result files live under
// <tcrBase>/<session uuid>/<tcno>.log; tcrBase is never stored in a row.
func Open(path, tcrBase string) (*Store, error) {
	// The store is about to hold credentials, so it is made private before the
	// first byte of anything is written to it. Creating the file with the mode we
	// want is the only ordering that works: sqlite creates it on first write, and a
	// chmod after that write leaves a window in which a secret sat world-readable
	// for exactly as long as it took to notice.
	if err := createPrivate(path); err != nil {
		return nil, err
	}
	// The `file:` prefix is load-bearing: the driver parses _pragma/_txlock
	// only for URL-form DSNs (driver/driver.go:176-195). Building that URL with
	// net/url rather than string concatenation is what keeps a '#', '?' or '%'
	// in the state directory literal: url.URL escapes the path and SQLite
	// unescapes it, where concatenation would make the rest a fragment, a query
	// or a bad escape. Setting _pragma also suppresses the driver's own
	// one-minute busy timeout, so busy_timeout is ours to set. It comes first
	// so every later pragma - journal_mode in particular - waits for another
	// opener's write lock instead of failing immediately. foreign_keys(1) is
	// what makes the schema's constraints and cascades real; SQLite defaults
	// enforcement OFF.
	u := url.URL{
		Scheme: "file",
		Path:   path,
		RawQuery: "_txlock=immediate" +
			"&_pragma=busy_timeout(30000)" +
			"&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)" +
			"&_pragma=foreign_keys(1)",
	}
	dsn := u.String()
	db, err := driver.Open(dsn, fts5.Register)
	if err != nil {
		return nil, fmt.Errorf("session store: open: %w", err)
	}
	// A small pool, bounded as a resource and not as a lock.
	//
	// This setting has carried two false justifications, both now measured. The first:
	// "multiple pool connections interleaving writes/checkpoints desync the WAL
	// header" - 8 writers x 200 inserts against 8 readers x 400 counts over several
	// connections leaves integrity_check ok, a clean checkpoint and no lost rows. The
	// second, mine: that the wake path needs one connection to order a monitor's
	// INSERT against the step boundary's read - it does not, because job/local.go
	// raises its signal only after the firing has been written ("say so after the
	// write and never before") and the woken waiter re-reads rather than trusting the
	// hint, and a read issued after a write returned sees it every time (5000 pairs,
	// no stale read; TestCommittedWriteIsVisibleOnEveryConnection).
	//
	// A pool size is not a synchronization primitive and should not be reasoned about
	// as one: it serializes reads that WAL is designed to let run concurrently, its
	// wait has no timeout at all (busy_timeout answers lock contention, and a wait for
	// a connection is not that), and one held Rows starves every other caller in the
	// process - which is why Delete and the gc sweep each carry a rows.Close() that
	// exists only because of the cap. It also protects nothing worth protecting, since
	// the store's own stance is that N *processes* write this file: ordering that has
	// to hold across processes cannot come from this process's pool.
	//
	// So ordering lives where it is actually asserted, and belongs in one of three
	// places: a signal sent after the write (the wake path), one owner for a sequence
	// (job.Manager.ClaimFirings is at-most-once because the hold and the boundary drain
	// both run on the agent goroutine - if a second consumer is ever added, THAT is the
	// change that needs a transaction, and SQLite's answer to a table lock is
	// BEGIN IMMEDIATE, already used by the settings and turn writers), and single
	// statements where a value must be allocated or compared atomically
	// (UPDATE ... RETURNING next_tcno, UPDATE jobs ... WHERE state = 'running').
	//
	// Four, as a resource bound: WAL readers hold snapshots, and a long-lived reader is
	// what makes a checkpoint report busy and lets -wal keep growing, so the number of
	// connections is worth keeping near the number of sessions a window holds. Writes
	// still serialize on SQLite's write lock, which is the only serialization the schema
	// has ever asked for.
	db.SetMaxOpenConns(4)
	// WAL siblings are created by the driver on the first write, so they cannot be
	// mode-controlled at creation; and an existing store from before this change is
	// 0644 on disk no matter what we do about new ones. Both get corrected here,
	// every open, which also means the fix reaches a database that has already been
	// world-readable rather than only the ones made from now on. Survey 5 measured
	// sessions.db, -wal and -shm all -rw-r--r-- inside a drwx------ home: the
	// directory was the only guard, and a directory mode protects nothing in a
	// backup, a support bundle, or a sync client.
	privateSiblings(path)
	// One BEGIN IMMEDIATE (the DSN's _txlock) covers every startup schema
	// change. Two processes opening one legacy file used to interleave their
	// presence checks and ALTERs: both could see a missing column and the
	// second ALTER then failed with "duplicate column name". The write lock is
	// taken before any check, so the second opener sees the first's committed
	// shape and adds nothing.
	// The rowid rebuild has to switch FK enforcement off on the connection that
	// owns the migration transaction: PRAGMA foreign_keys is a no-op inside a
	// transaction, and PRAGMA defer_foreign_keys does not stop the cascade that
	// DROP TABLE turns would otherwise perform on tool_calls. Pin one connection
	// for the whole window so the setting and the transaction belong together.
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("session store: pin migration connection: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		conn.Close()
		db.Close()
		return nil, fmt.Errorf("session store: disable foreign keys for migration: %w", err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		conn.Close()
		db.Close()
		return nil, fmt.Errorf("session store: begin migration: %w", err)
	}
	if migrationGate != nil {
		migrationGate()
	}
	if err := migrateSchema(tx); err != nil {
		tx.Rollback()
		conn.Close()
		db.Close()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		conn.Close()
		db.Close()
		return nil, fmt.Errorf("session store: commit migration: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
		conn.Close()
		db.Close()
		return nil, fmt.Errorf("session store: restore foreign keys: %w", err)
	}
	if err := checkForeignKeys(ctx, conn); err != nil {
		conn.Close()
		db.Close()
		return nil, err
	}
	conn.Close()
	// A reader is what makes SQLite map the -shm sidecar, so the mode sweep is not
	// complete until one has run; counting the settings table is the cheapest read
	// that touches what every start needs anyway. Without this the database is 0600
	// and its two shadows are 0644, which is the same leak wearing a different
	// filename -- survey 5 measured all three.
	var ignored int
	if err := db.QueryRow(`SELECT count(*) FROM settings`).Scan(&ignored); err != nil {
		db.Close()
		return nil, fmt.Errorf("session store: settings read: %w", err)
	}
	privateSiblings(path)
	return &Store{db: db, tcrBase: tcrBase, pid: os.Getpid(), path: path}, nil
}

// migrateSchema applies every startup change in the caller's transaction.
//
// The order is the one the old sequence had: owner and job keys are inspected
// first, then the schema const, then the lineage/shown/ledger/prompt columns.
// After the schema exec, not before: a database created fresh gets its columns
// from the const above and the later migrations return immediately, so there
// is one spelling of the table. Only a database that predates lineage reaches
// the ALTERs, and doing it in this order is what keeps the two from disagreeing.
func migrateSchema(db sqlRunner) error {
	if err := migrateSessionOwner(db); err != nil {
		return err
	}
	if err := migrateJobKeys(db); err != nil {
		return err
	}
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("session store: migrate: %w", err)
	}
	if err := migrateRowIDs(db); err != nil {
		return err
	}
	// Rebuild dropped each table's indexes with the table. The schema const is
	// idempotent, so running it again restores them from the one spelling.
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("session store: migrate: %w", err)
	}
	if err := migrateSessionLineage(db); err != nil {
		return err
	}
	if err := migrateSessionShown(db); err != nil {
		return err
	}
	if err := migrateSessionLedger(db); err != nil {
		return err
	}
	if err := migrateSessionPromptVersion(db); err != nil {
		return err
	}
	return ensureSearchIndex(db)
}

// migrateJobKeys rebuilds the job tables when they were created with an
// id-only primary key, which is the shape the first version of this table had
// and which cannot hold two sessions' first jobs.
//
// Rebuilding rather than rewriting rows is deliberate: the schema has no version
// tracking (see the note on schema above), the tables are new, and what they can
// contain from the affected build is a handful of finished rows and their
// firings - history, not state. Preserved: nothing worth the extra failure mode
// of a column swap under foreign keys, and the note is worth more than the rows.
func migrateJobKeys(db sqlRunner) error {
	var ddl string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'jobs'`).Scan(&ddl)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // fresh database: the schema const creates the right shape
	}
	if err != nil {
		return fmt.Errorf("session store: inspect jobs table: %w", err)
	}
	// SQLite stores the CREATE text verbatim, and the shipped version aligned
	// its columns with runs of spaces - so comparing against any single-spacing
	// spelling silently never matches, which is exactly how this migration
	// passed its own test and then failed against a real database. Collapse the
	// whitespace and match on that.
	if !strings.Contains(strings.Join(strings.Fields(ddl), " "),
		"id TEXT NOT NULL PRIMARY KEY") {
		return nil // already per-session keyed, or hand-edited and none of our business
	}
	if _, err := db.Exec(`DROP TABLE IF EXISTS job_events; DROP TABLE IF EXISTS jobs;`); err != nil {
		return fmt.Errorf("session store: rebuild job tables: %w", err)
	}
	return nil
}

// migrateSessionLineage adds the lineage columns to a sessions table created
// before they existed, and backfills root_id so it is a real invariant rather
// than a column that is sometimes empty.
//
// ALTER TABLE rather than a rebuild, which is what migrateJobKeys above does -
// and the difference is the cost of each. Rebuilding jobs was cheap because
// nothing else references it; rebuilding sessions would have to move every turn,
// tool_call, job and job_event with their cascades intact and foreign_keys ON,
// for a change that adds three nullable-or-defaulted columns. ADD COLUMN can do
// that here, with two constraints that shape the result: an added column cannot
// carry a CHECK (why kind has no constraint in schema), and an added column with
// a REFERENCES clause must default to NULL (why parent_id is nullable rather
// than the ” jobs.parent_id uses). Both are honored in the const, so fresh and
// migrated databases end up with the same shape.
func migrateSessionLineage(db sqlRunner) error {
	have, err := sessionColumnsPresent(db)
	if err != nil {
		return err
	}
	for _, col := range []struct{ name, ddl string }{
		{"parent_id", `ALTER TABLE sessions ADD COLUMN parent_id TEXT REFERENCES sessions (id) ON DELETE CASCADE`},
		{"root_id", `ALTER TABLE sessions ADD COLUMN root_id TEXT NOT NULL DEFAULT ''`},
		{"kind", `ALTER TABLE sessions ADD COLUMN kind TEXT NOT NULL DEFAULT 'top'`},
	} {
		if have[col.name] {
			continue
		}
		if _, err := db.Exec(col.ddl); err != nil {
			return fmt.Errorf("session store: add sessions.%s: %w", col.name, err)
		}
	}
	// Every row that exists is the root of its own tree: no database this code
	// ever wrote has a child in it, so backfilling to id is the whole truth and
	// not a guess. It also has to happen before Create can inherit a parent's
	// root, or a new child would resolve its root to '' and share a tree with
	// every other row that missed the backfill.
	if _, err := db.Exec(`UPDATE sessions SET root_id = id WHERE root_id = ''`); err != nil {
		return fmt.Errorf("session store: backfill root_id: %w", err)
	}
	for _, idx := range []string{
		`CREATE INDEX IF NOT EXISTS idx_sessions_root ON sessions (root_id, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_parent ON sessions (parent_id)`,
	} {
		if _, err := db.Exec(idx); err != nil {
			return fmt.Errorf("session store: lineage index: %w", err)
		}
	}
	return nil
}

// migrateSessionShown adds the tab-strip column to a sessions table that predates
// it. A database written before any GUI could hold more than one session has
// nothing to remember, so every row defaults to 0 - not displayed - and the
// first window to open a session from it starts the record from there.
//
// It reads column presence through sessionColumnsPresent rather than matching the
// stored DDL the way migrateSessionOwner above does: column presence is a fact,
// and a string match on spacing is the guess that has already passed its own test
// and failed against a real database once in this file.
func migrateSessionShown(db sqlRunner) error {
	have, err := sessionColumnsPresent(db)
	if err != nil {
		return err
	}
	if have["shown_order"] {
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN shown_order INTEGER NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("session store: add sessions.shown_order: %w", err)
	}
	return nil
}

// sessionColumnsPresent reads the live table shape rather than pattern-matching
// the stored CREATE text the way migrateJobKeys must. Column presence is a
// fact; a DDL string match is a guess about spacing, and migrateJobKeys' own
// comment records how that guess once passed its test and failed against a real
// database.
func sessionColumnsPresent(db sqlRunner) (map[string]bool, error) {
	rows, err := db.Query(`SELECT name FROM pragma_table_info('sessions')`)
	if err != nil {
		return nil, fmt.Errorf("session store: read sessions columns: %w", err)
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("session store: read sessions columns: %w", err)
		}
		have[n] = true
	}
	return have, rows.Err()
}

// SweepLineage deletes child sessions whose parent no longer exists, along with
// their files, and returns one warning per session it removed.
//
// A child outlives its parent only by accident: rows removed by a build that
// predated the recursive Delete, a hand-edited database, or a crash between the
// parent's DELETE and the child's directory removal. Such a row is not history
// anyone can read - it was one step inside a conversation that no longer exists
// - and its files are the garbage §5.11's ruling accepts on purpose, so the
// sweep is what makes that acceptance safe rather than a slow leak.
//
// It runs at open, before any session can start, for the same reason the job
// sweep does: it is a statement about what this process did not create, and it
// must be true before anything reads the registry.
func (s *Store) SweepLineage() ([]string, error) {
	rows, err := s.db.Query(`SELECT id, title FROM sessions
WHERE parent_id IS NOT NULL AND parent_id <> ''
  AND NOT EXISTS (SELECT 1 FROM sessions p WHERE p.id = sessions.parent_id)`)
	if err != nil {
		return nil, fmt.Errorf("session store: find orphaned children: %w", err)
	}
	type orphan struct{ id, title string }
	var found []orphan
	for rows.Next() {
		var o orphan
		if err := rows.Scan(&o.id, &o.title); err != nil {
			rows.Close()
			return nil, fmt.Errorf("session store: find orphaned children: %w", err)
		}
		found = append(found, o)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close() // release the single connection before the deletes

	warnings := make([]string, 0, len(found))
	for _, o := range found {
		name := o.title
		if name == "" {
			name = o.id
		}
		id, err := uuid.Parse(o.id)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("subagent session %s has an unparseable id and was left alone", o.id))
			continue
		}
		if err := s.Delete(id); err != nil {
			warnings = append(warnings, fmt.Sprintf("subagent session %s could not be removed: %v", name, err))
			continue
		}
		warnings = append(warnings, fmt.Sprintf("removed subagent session %s: its parent session is gone", name))
	}
	return warnings, nil
}

// SweepStrayResults removes per-session result directories that no session row
// names, and returns how many.
//
// This is the other half of the leak. Delete removes rows first and files
// second, deliberately - a directory going missing while its row still lives
// would leave a transcript citing bytes that are not there - so a crash in
// between strands directories that nothing will ever name again. tcrBase
// outlives the database's knowledge of them, and these are the biggest files
// mini writes.
//
// It is conservative in three ways, because a sweep that deletes the wrong
// directory destroys a live run's evidence: only entries that are directories
// are considered, only those whose name parses as a session uuid, and only
// those with no row. A row is never removed here, so a session that exists in
// another process keeps its files whatever else is on the disk.
func (s *Store) SweepStrayResults() (int, error) {
	entries, err := os.ReadDir(s.tcrBase)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil // nothing has ever written a result file
	}
	if err != nil {
		return 0, fmt.Errorf("session store: read %s: %w", s.tcrBase, err)
	}
	removed := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id, err := uuid.Parse(e.Name())
		if err != nil {
			continue // not ours
		}
		var exists bool
		err = s.db.QueryRow(`SELECT 1 FROM sessions WHERE id = ?`, id.String()).Scan(&exists)
		if err == nil {
			continue // a live row owns this directory
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return removed, fmt.Errorf("session store: check session %s: %w", id, err)
		}
		if err := os.RemoveAll(filepath.Join(s.tcrBase, e.Name())); err != nil {
			return removed, fmt.Errorf("session store: remove stray %s: %w", e.Name(), err)
		}
		removed++
	}
	return removed, nil
}

// Close closes the underlying database.
func (s *Store) Close() error {
	err := s.db.Close()
	// Restated on the way out as well as on the way in. A checkpoint can truncate
	// and rebuild the -wal, and a store that sits on disk between runs is the thing
	// a backup or a sync client will copy, which is exactly the case survey 5 says
	// the directory mode does not protect.
	privateSiblings(s.path)
	return err
}

// KindTop names a session a human started. Its counterpart, KindSubagent, is
// declared with the job kinds in jobs.go:16-19, and the two tables share the
// vocabulary deliberately: one set of words answers "who made this" whatever
// the row is. The kind is checked in Go rather than by a CHECK constraint for
// the reason spelled out on the column in schema.
const KindTop = "top"

// Row is one sessions record.
type Row struct {
	ID       uuid.UUID
	ParentID string
	RootID   string
	// Kind is KindTop or KindSubagent. The distinction is load-bearing in two
	// places that look unrelated: a subagent session is neither resumable nor
	// removable on its own (docs/parallel-sessions.md §5.4, §5.11), and both
	// commands reach a session through Find, so one filter enforces both.
	Kind       string
	Title      string
	Workdir    string
	Project    string
	ModelName  string
	Cost       float64
	NCalls     int
	ExitStatus string
	// ShownOrder is the tab-strip position a GUI last held this session at, 0
	// when no window is showing it. See the schema note: it is memory, not a
	// lock, and a stale nonzero after a crash is the point of it.
	ShownOrder int
	// PromptVersion is the revision of the shipped prompt this session last read;
	// 0 means it predates the stamp and will be told the current prompt on its next resume.
	PromptVersion int
	CreatedAt     int64
	UpdatedAt     int64
}

// Session is a Row bound to the store that owns it.
type Session struct {
	Row
	store *Store
}

// sessionColumns is the one projection every reader of the table uses, so a new
// column is added in one place - and scanSession below must gain the matching
// destination in the same order; that pairing is the whole contract.
const sessionColumns = "id, parent_id, root_id, kind, title, workdir, project, model, cost, n_calls, exit_status, shown_order, prompt_version, created_at, updated_at"

func scanSession(sc interface{ Scan(dest ...any) error }) (Row, error) {
	var (
		r        Row
		id       string
		parentID sql.NullString
	)
	if err := sc.Scan(&id, &parentID, &r.RootID, &r.Kind, &r.Title,
		&r.Workdir, &r.Project, &r.ModelName,
		&r.Cost, &r.NCalls, &r.ExitStatus, &r.ShownOrder, &r.PromptVersion, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return Row{}, err
	}
	r.ParentID = parentID.String // a NULL parent - a top-level session - reads ""
	parsed, err := uuid.Parse(id)
	if err != nil {
		return Row{}, fmt.Errorf("session store: bad id %q: %w", id, err)
	}
	r.ID = parsed
	return r, nil
}

// Create inserts a new session row, filling in the lineage defaults so the
// columns cannot be left half-true by a caller that did not think about them.
// Zero timestamps are filled with now.
func (s *Store) Create(r Row) (*Session, error) {
	now := time.Now().UnixMilli()
	if r.CreatedAt == 0 {
		r.CreatedAt = now
	}
	if r.UpdatedAt == 0 {
		r.UpdatedAt = now
	}
	if r.Kind == "" {
		r.Kind = KindTop
	}
	switch r.Kind {
	case KindTop, KindSubagent:
	default:
		return nil, fmt.Errorf("session store: unknown session kind %q", r.Kind)
	}

	// A child resolves its own root and its parent's authority here, so no
	// launcher can decide "inherit" differently later - zero's discipline of
	// resolving before the seam (swarm/member.go:23), and the reason the row
	// carries a resolved root rather than a trail of pointers.
	var parentArg any
	if r.ParentID != "" {
		var proot, pkind string
		err := s.db.QueryRow(`SELECT root_id, kind FROM sessions WHERE id = ?`, r.ParentID).Scan(&proot, &pkind)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("session store: parent session %q does not exist", r.ParentID)
		}
		if err != nil {
			return nil, fmt.Errorf("session store: read parent session: %w", err)
		}
		// The two-level tree gets a backstop here as well as in prompt and tool
		// visibility (docs/parallel-sessions.md §5.6). Enforcing it only by
		// hiding the spawn tool leaves the rule true because nothing asked
		// otherwise; this makes a grandchild impossible for any caller, including
		// a test, a future kind, or a hand-written row - and two layers that
		// agree are two layers that cannot drift.
		if pkind != KindTop {
			return nil, fmt.Errorf("session store: session %q is a %s and cannot have children", r.ParentID, pkind)
		}
		parentArg = r.ParentID
		if r.RootID == "" {
			// firstNonEmpty(parent.Root, parent.ID): a parent predating this
			// column has root_id '' and is its own root.
			r.RootID = proot
			if r.RootID == "" {
				r.RootID = r.ParentID
			}
		}
	}
	if r.RootID == "" {
		r.RootID = r.ID.String() // a top-level session is its own tree
	}

	_, err := s.db.Exec(`INSERT INTO sessions (id, parent_id, root_id, kind, title, workdir, project, model, cost, n_calls, exit_status, next_tcno, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`,
		r.ID.String(), parentArg, r.RootID, r.Kind, r.Title, r.Workdir, r.Project, r.ModelName,
		r.Cost, r.NCalls, r.ExitStatus, r.CreatedAt, r.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("session store: create: %w", err)
	}
	return &Session{Row: r, store: s}, nil
}

// FindAny is Find without the kind filter: it resolves a prefix to any session,
// a top-level conversation or a subagent alike.
//
// It exists for export only, and the separation is the point. `kind = 'top'` is
// what makes a subagent neither resumable nor removable by a human (§5.4, §5.11),
// and both `-r` and `mini sessions rm` resolve through Find - so widening Find to
// answer "which session should I rewrite" would quietly undo those two rules while
// answering a third question that never needed them, "whose transcript may I write
// out to a file?".
func (s *Store) FindAny(project, prefix string) (*Session, error) {
	rows, err := s.db.Query(`SELECT `+sessionColumns+` FROM sessions
WHERE (? = '' OR project = ? OR root_id = ? OR parent_id = ?) AND substr(id, 1, length(?)) = ?
ORDER BY updated_at DESC, id DESC LIMIT 2`, project, project, project, project, prefix, prefix)
	if err != nil {
		return nil, fmt.Errorf("session store: find any: %w", err)
	}
	defer rows.Close()
	var found []Row
	for rows.Next() {
		r, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		return nil, sql.ErrNoRows
	case 2:
		return nil, fmt.Errorf("session store: ambiguous session prefix %q (at least %s and %s)",
			prefix, found[0].ID, found[1].ID)
	}
	return &Session{Row: found[0], store: s}, nil
}

// Get fetches a session by full id; unknown ids give sql.ErrNoRows.
func (s *Store) Get(id uuid.UUID) (*Session, error) {
	row, err := scanSession(s.db.QueryRow(`SELECT `+sessionColumns+` FROM sessions WHERE id = ?`, id.String()))
	if err != nil {
		return nil, err
	}
	return &Session{Row: row, store: s}, nil
}

// Find resolves a uuid prefix ("" = the whole id) inside project; it returns
// sql.ErrNoRows when nothing matches and an error naming the ambiguous prefix
// when more than one session matches. project "" searches every project.
func (s *Store) Find(project, prefix string) (*Session, error) {
	// kind = 'top' is the whole enforcement of two rules that look unrelated:
	// a subagent session is not resumable (§5.4) and not removable except with
	// its parent (§5.11), and both -r and `mini sessions rm` resolve their
	// argument here. A prefix that names a child is simply not found, which is
	// the correct answer to both commands at once.
	rows, err := s.db.Query(`SELECT `+sessionColumns+` FROM sessions
WHERE kind = 'top' AND (? = '' OR project = ?) AND substr(id, 1, length(?)) = ?
ORDER BY updated_at DESC, id DESC LIMIT 2`, project, project, prefix, prefix)
	if err != nil {
		return nil, fmt.Errorf("session store: find: %w", err)
	}
	defer rows.Close()
	var found []Row
	for rows.Next() {
		r, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		return nil, sql.ErrNoRows
	case 2:
		return nil, fmt.Errorf("session store: ambiguous session prefix %q (at least %s and %s)",
			prefix, found[0].ID, found[1].ID)
	}
	return &Session{Row: found[0], store: s}, nil
}

// List returns sessions newest-update first. project "" lists every project
// when all is true; all with an empty project is how `mini sessions --all`
// reads the whole database.
func (s *Store) List(project string, all bool, limit int) ([]Row, error) {
	// Top-level only, for the same reason Find is: this is what `mini sessions`
	// shows and what findResumable picks the newest of, and either would be a
	// lie about the human's own conversation if a subagent's row could appear in
	// it (docs/parallel-sessions.md §3.5.7). Children have Children below.
	q := `SELECT ` + sessionColumns + ` FROM sessions WHERE kind = 'top'`
	var args []any
	if !all && project != "" {
		q += ` AND project = ?`
		args = append(args, project)
	}
	q += ` ORDER BY updated_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("session store: list: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Children lists the subagent sessions spawned by one parent, oldest first.
// List and Find never return these rows; this is the only way to them, because
// the whole point of the kind column is that a child is not an endpoint (see
// Find). It exists for the report and the roster of docs/parallel-sessions.md
// §7 step 7, and for nothing that resumes or removes.
func (s *Store) Children(parentID string) ([]Row, error) {
	rows, err := s.db.Query(`SELECT `+sessionColumns+` FROM sessions
WHERE parent_id = ? ORDER BY created_at ASC, id ASC`, parentID)
	if err != nil {
		return nil, fmt.Errorf("session store: children: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TreeActivity is the moment each session tree last moved, keyed by the tree's root
// id: the newest updated_at over the root and all of its subagents.
//
// It is the same aggregate PlanGC groups by, in the same words, so "when was this
// last active" has one answer in this package. The distinction matters for a list a
// human chooses from: a parent that dispatched a helper an hour ago and has said
// nothing since is *not* an hour stale, and showing its own row timestamp would rank
// the two attempts at a task in the wrong order and invite the human to pick the
// older one.
//
// Every tree is answered, not only the ones listed, because the read is one grouped
// scan either way; a caller that has the top-level rows in hand looks its own id up.
func (s *Store) TreeActivity() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT ` + treeUnitSQL + ` AS unit, ` + treeLastUsedSQL + ` AS last_used
FROM sessions s GROUP BY unit`)
	if err != nil {
		return nil, fmt.Errorf("session store: tree activity: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var unit string
		var at int64
		if err := rows.Scan(&unit, &at); err != nil {
			return nil, fmt.Errorf("session store: scan tree activity: %w", err)
		}
		out[unit] = at
	}
	return out, rows.Err()
}

// OpenSubagents lists the children a window was displaying when their parent was
// open, in strip order, oldest position first.
//
// This is what makes restoring a top-level session restore the tabs that belonged to
// it: a helper the human had open beside its parent was being read, and a strip that
// comes back with the parent alone has lost half of it. "Open" is the strip's own
// memory - shown_order, the same column Shown reads for the startup restore, and
// subject to the same caveat: a process that died leaves its values behind, which is
// exactly the crash case this serves. A child that was closed before the window went
// away has shown_order 0 and does not come back, because the human shut that tab on
// purpose.
//
// Children only, and only under one parent: `List` never returns a child row (see
// Find), and a tree is two levels deep by construction, so one query is the whole
// set.
func (s *Store) OpenSubagents(parentID string) ([]Row, error) {
	rows, err := s.db.Query(`SELECT `+sessionColumns+` FROM sessions
WHERE parent_id = ? AND shown_order > 0 ORDER BY shown_order ASC, id ASC`, parentID)
	if err != nil {
		return nil, fmt.Errorf("session store: open subagents: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetShownOrder records that a GUI is displaying this session at strip position
// order, or - with 0 - that no window holds it any more.
//
// The window renumbers its whole strip on every attach and close rather than
// writing only the changed row. That is a handful of UPDATEs on a handful of tabs,
// and it buys a column that cannot accumulate two tabs claiming one position after
// a crash, or drift into ordering that no window ever had.
func (s *Store) SetShownOrder(id string, order int) error {
	if order < 0 {
		order = 0
	}
	if _, err := s.db.Exec(`UPDATE sessions SET shown_order = ? WHERE id = ?`, order, id); err != nil {
		return fmt.Errorf("session store: set shown_order: %w", err)
	}
	return nil
}

// Shown lists every session a window was displaying when it last ran, in strip
// order - top-level conversations and subagents alike, because to the strip a tab
// is a tab and the human expects the children back beside their parents.
//
// It is deliberately unfiltered by exit_status, kind, project and age: the rule is
// to bring back what was open however it ended. A session that submitted, was
// cancelled, or died with the process is still one the human was looking at, and
// "regardless of the exit state" is what makes the restore complete rather than a
// guess about which endings are worth recovering.
//
// The rows can name sessions another process has since claimed - a second GUI, a
// batch run that resumed one of them with -r. Callers must therefore treat a
// refused open as an ordinary per-session outcome, not assume the list is theirs to
// restore; see host for how that is reported.
func (s *Store) Shown() ([]Row, error) {
	rows, err := s.db.Query(`SELECT ` + sessionColumns + ` FROM sessions
WHERE shown_order > 0 ORDER BY shown_order ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("session store: shown: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TreeTotals is the inclusive cost and call count of a whole run - the
// top-level session plus every subagent under it - as one derived query rather
// than a number stored on the parent.
//
// That choice is the point. crush accumulates a child's spend into its parent
// and therefore needs rolledUpCost to remember how much it has already folded
// in, because the child's own total is cumulative across every run
// (docs/parallel-sessions.md §5.8, agent_dispatch.go:173-176). Nothing here is
// accumulated, so nothing can be double-counted, no ordering between a child
// finishing and the parent's ledger being written can be wrong, and a crash
// between the two still answers correctly. It also keeps Loop.Cost and
// Loop.NCalls off the table: those are agent-goroutine-only by contract
// (agent.go:696-698), and any rollup that added into them from a child's
// watcher would be a data race this package could not prevent.
//
// root_id is indexed for this; the coalesce guards a row whose root_id is still
// ” from before the backfill, which would otherwise answer for itself alone.
func (s *Store) TreeTotals(rootID string) (cost float64, calls int, err error) {
	err = s.db.QueryRow(`SELECT coalesce(sum(cost), 0), coalesce(sum(n_calls), 0)
FROM sessions WHERE root_id = ? OR id = ?`, rootID, rootID).Scan(&cost, &calls)
	if err != nil {
		return 0, 0, fmt.Errorf("session store: tree totals: %w", err)
	}
	return cost, calls, nil
}

// Delete removes a session, every subagent session under it, and all of their
// files. A child is removable only with its parent, and only with its parent
// (docs/parallel-sessions.md §5.11): removing one before its parent destroys
// data the parent may still use, and removing one after is garbage the sweep
// below collects.
//
// The subtree is collected BEFORE anything is deleted, which is the entire
// reason this function is not one DELETE and one RemoveAll. Result files live
// outside the database at <tcrBase>/<uuid>, a path *derived from the row*
// (tcrDir, tcr.go:12), so once ON DELETE CASCADE has erased a child row nothing
// can name its directory again - the rows are gone and the path is computed
// from them. A cascade-only design therefore leaks every subagent's command
// output and job logs permanently, and the leak never stops costing, because
// those are the largest files mini writes. Background job logs are covered by
// the same single RemoveAll per session, since JobPath puts them inside the
// session directory rather than beside it (jobs.go:156-158).
//
// WHERE parent_id = ? rather than root_id = ?: a child shares its root with its
// siblings, so a root-scoped delete would take out brothers and sisters that
// were not asked about. Collecting by parent_id is complete at any depth we can
// reach, because Create refuses a grandchild (see the note there) - the two-
// level tree is what makes one hop the whole subtree.
func (s *Store) Delete(id uuid.UUID) error {
	kids, err := s.db.Query(`SELECT id FROM sessions WHERE parent_id = ?`, id.String())
	if err != nil {
		return fmt.Errorf("session store: collect subtree: %w", err)
	}
	ids := []string{id.String()}
	for kids.Next() {
		var k string
		if err := kids.Scan(&k); err != nil {
			kids.Close()
			return fmt.Errorf("session store: collect subtree: %w", err)
		}
		ids = append(ids, k)
	}
	if err := kids.Err(); err != nil {
		kids.Close()
		return fmt.Errorf("session store: collect subtree: %w", err)
	}
	kids.Close() // drop the read snapshot before the writes below

	res, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id.String())
	if err != nil {
		return fmt.Errorf("session store: delete: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("session store: unknown session %q", id)
	}

	// Files after rows: a directory removed while its row still lives leaves a
	// transcript pointing at bytes that are gone, which is worse than the
	// reverse - the reverse is what SweepFilelessSessions collects, and the row
	// still describes what happened.
	var failures []string
	for _, one := range ids {
		if err := os.RemoveAll(filepath.Join(s.tcrBase, one)); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", one, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("session store: %d of %d result directories survived deletion (%s)",
			len(failures), len(ids), strings.Join(failures, "; "))
	}
	return nil
}

// migrateSessionOwner adds sessions.opened_by to a database created before it
// existed. SQLite has no "ADD COLUMN IF NOT EXISTS", so the check is against
// sqlite_master, matching the pragmatic style of migrateJobKeys.
func migrateSessionOwner(db sqlRunner) error {
	var ddl string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'sessions'`).Scan(&ddl)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // fresh database: the schema const creates the column
	}
	if err != nil {
		return fmt.Errorf("session store: inspect sessions table: %w", err)
	}
	if strings.Contains(strings.Join(strings.Fields(ddl), " "), "opened_by") {
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN opened_by INTEGER NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("session store: add opened_by: %w", err)
	}
	return nil
}

// migrateSessionLedger adds the map and its two peak counters to a sessions
// table that predates them. Same shape as migrateSessionOwner: SQLite has no
// ADD COLUMN IF NOT EXISTS, so presence is checked against sqlite_master, and a
// fresh database needs nothing because the schema const already created them.
// The three ALTERs are separate statements because SQLite adds one column per
// statement, and they are separate Execs rather than one semicolon-joined
// string so a half-applied migration names the column that failed.
func migrateSessionLedger(db sqlRunner) error {
	var ddl string
	err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'sessions'`).Scan(&ddl)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // fresh database: the schema const creates the columns
	}
	if err != nil {
		return fmt.Errorf("session store: inspect sessions table: %w", err)
	}
	flat := strings.Join(strings.Fields(ddl), " ")
	for _, col := range []struct{ name, ddl string }{
		{"ledger", `ALTER TABLE sessions ADD COLUMN ledger TEXT NOT NULL DEFAULT ''`},
		{"ledger_peak", `ALTER TABLE sessions ADD COLUMN ledger_peak INTEGER NOT NULL DEFAULT 0`},
		{"ledger_peak_items", `ALTER TABLE sessions ADD COLUMN ledger_peak_items INTEGER NOT NULL DEFAULT 0`},
	} {
		if strings.Contains(flat, col.name) {
			continue
		}
		if _, err := db.Exec(col.ddl); err != nil {
			return fmt.Errorf("session store: add %s: %w", col.name, err)
		}
	}
	return nil
}

// Owner reports the pid that holds the named session, 0 when nobody does.
//
// An unreadable row reports 0 rather than an owner, because the only caller uses
// this to decide whether to *refuse* a resume: a store hiccup must not be able to
// tell a human their own session is locked by somebody else.
func (s *Store) Owner(id string) (int, error) {
	var pid int
	err := s.db.QueryRow(`SELECT opened_by FROM sessions WHERE id = ?`, id).Scan(&pid)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("session store: read session owner: %w", err)
	}
	return pid, nil
}

// ErrAlreadyClaimed reports that a session's owner changed after it was read.
// It is distinct from a database error so a caller that checked Owner can tell
// "somebody got there first" from "the store broke".
var ErrAlreadyClaimed = errors.New("session store: session already claimed")

// Claim stamps this process as the holder of the session row, but only if the
// row still shows expectedOwner - the pid the caller saw when it decided this
// session was free (0 for an unowned row). The compare and the write are one
// statement: a second process claiming between a read and an unconditional
// update would otherwise overwrite the first claim and leave two processes
// driving one session. Callers must handle ErrAlreadyClaimed by refusing the
// resume rather than retrying blindly.
func (s *Session) Claim(expectedOwner int) error {
	return s.store.ClaimSession(s.ID.String(), expectedOwner)
}

// ClaimSession is the same compare-and-write without a Session object, so a
// resume target can be reserved before the process itself starts.
func (s *Store) ClaimSession(id string, expectedOwner int) error {
	res, err := s.db.Exec(`UPDATE sessions SET opened_by = ?, updated_at = ? WHERE id = ? AND opened_by = ?`,
		s.pid, time.Now().UnixMilli(), id, expectedOwner)
	if err != nil {
		return fmt.Errorf("session store: claim session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("session store: claim session rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrAlreadyClaimed, id)
	}
	return nil
}

// Release hands the session back. It is deliberately not a close: the row
// outlives the process, and only this process's own stamp is cleared, so a
// release racing a newer claim by another pid cannot wipe that claim out.
func (s *Session) Release() error {
	_, err := s.store.db.Exec(`UPDATE sessions SET opened_by = 0 WHERE id = ? AND opened_by = ?`,
		s.ID.String(), s.store.pid)
	if err != nil {
		return fmt.Errorf("session store: release session: %w", err)
	}
	return nil
}

// createPrivate opens (or creates) a file with 0600 and closes it. An existing file
// is left alone here -- privateSiblings restates the mode on every open, so a store
// created before this change is not skipped because it already exists.
func createPrivate(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("session store: create %s: %w", path, err)
	}
	return f.Close()
}

// privateSiblings forces 0600 on the database and its WAL sidecars. Failures are
// logged rather than returned: a filesystem that will not grant the mode (a volume
// mounted with a fixed mode, an ACL the owner cannot change) should not stop mini
// from running -- but it must say so, because a store that silently stayed readable
// is the exact condition this exists to prevent, and the operator is the only party
// who can do anything about it.
func privateSiblings(path string) {
	for _, sibling := range []string{"", "-wal", "-shm"} {
		p := path + sibling
		fi, err := os.Stat(p)
		if err != nil {
			continue // not created yet, which is normal for -shm until a reader arrives
		}
		if fi.Mode().Perm() == 0o600 {
			continue
		}
		if err := os.Chmod(p, 0o600); err != nil {
			slog.Warn("could not make the session store private", "path", p, "mode", fi.Mode().Perm(), "err", err)
			continue
		}
		slog.Info("session store mode corrected", "path", p)
	}
}

// migrateSessionPromptVersion adds the prompt revision column to a sessions table
// that predates it, and the default is the whole point.
//
// A legacy row lands on 0 rather than on the current revision, which means the
// first resume of every session that exists is told the current prompt once and
// thereafter keeps the transcript it was given. That is not a migration cost to be minimised:
// it is §12.5's rollout mechanism. A methodology change otherwise reaches only
// conversations started after the binary, which is precisely the set that did not
// need it, and it makes an A/B comparison meaningless, because a resumed control
// arm and a resumed treatment arm would differ by transcript accident rather than
// by design. One cache miss per pre-existing session, once, buys the change the
// ability to land at all.
func migrateSessionPromptVersion(db sqlRunner) error {
	have, err := sessionColumnsPresent(db)
	if err != nil {
		return err
	}
	if have["prompt_version"] {
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE sessions ADD COLUMN prompt_version INTEGER NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("session store: add sessions.prompt_version: %w", err)
	}
	return nil
}

// SetPromptVersion records the prompt revision a session has been shown, and moves
// the cached row with the write so a reader of Row.PromptVersion sees the new value
// without a re-query.
//
// It is a separate statement rather than a term on the turn save because it is true
// once per resume and the save happens every step: the field records which prompt
// the conversation is carrying, which is a fact about the session's birth, not about
// its latest turn.
func (s *Session) SetPromptVersion(v int) error {
	if _, err := s.store.db.Exec(`UPDATE sessions SET prompt_version = ? WHERE id = ?`, v, s.Row.ID.String()); err != nil {
		return fmt.Errorf("session store: set prompt_version: %w", err)
	}
	s.Row.PromptVersion = v
	return nil
}
