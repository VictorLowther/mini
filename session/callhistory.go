package session

import (
	"errors"
	"fmt"
)

// Reading the ledger back, for skill aging.
//
// docs/skills-memory-survey.md §7.10 Rule 3 asks for "when was
// ~/.mini/skills-learned/foo/SKILL.md last read, per project" and insists it is a
// query and not a new store: qwen needs `skill-curator.json` plus a lock, atomic
// writes and rollback only because its harness keeps no record of tool invocations,
// while mini writes the command text of every call into `tool_calls` (calls.go:57,
// turns.go:225) and never rewrites it. So the evidence already exists and this file
// only reads it. Nothing here creates a table, a column or an index, and nothing here
// writes: the aging sweep that consumes this is a `skills` package change, and the
// ledger stays the ledger.

// ErrStopWalk is returned by a WalkToolCalls callback to say "I have what I came
// for". WalkToolCalls turns it into a nil error, so a caller that stops early does not
// have to distinguish its own decision from a failure; any other error from fn is
// passed through untouched.
//
// It is not database/sql.ErrEarlyExit, which is the sentinel for the same idea on a
// Rows cursor: that one is gone from the standard library as of the go1.27 toolchain
// this builds with, and a contract this API's callers write against should not depend
// on which sentinels the pool happens to export.
var ErrStopWalk = errors.New("session store: stop walking tool calls")

// ToolCallRef is one ledger row on the read side: what ran, as which tool, and when.
//
// Command is whatever commandArg (turns.go:241) chose to remember - the shell line for
// bash, the bare path for `read`, an id for the job tools - which is the whole reason
// this query is possible: a `read` of a SKILL.md leaves that path in the row as written,
// so the question "did anyone open this file" is answered without parsing stored JSON
// arguments, and a `cat` or `sed -n` of the same file is answered by the same column.
//
// Name is carried because the column's meaning differs by tool and a caller may want
// to weigh them differently: a `read` of a path proves the file was opened, while a
// `job_kill` naming a job id is not evidence of anything. The existing definition of
// "this session read that skill" (skills.Set.Loaded) ignores the distinction and so,
// for now, must this query; the field is here so ignoring it stays a decision.
type ToolCallRef struct {
	Name    string
	Command string
	// CreatedAt is unix milliseconds, the timestamp the row was born with - not the
	// session's updated_at, which moves when anything in the session moves.
	CreatedAt int64
}

// WalkToolCalls visits every command the ledger holds for one project, newest first,
// calling fn per row until it returns ErrStopWalk or any other error. project == ""
// means every project, which is what a global learned root needs: a skill under
// ~/.mini/skills-learned is used from whatever checkout the human happens to be in,
// and per-project aging would archive a skill that another project reads daily.
// since drops rows older than that timestamp; 0 drops none.
//
// Why matching is not done here. The question the sweep asks is "does this command
// reference this path", and that predicate already has an owner: skills.containsPath
// (skills.go:630), used by Set.Loaded. It is a byte test on the character *after* the
// match - end of string, a separator, or a non-name byte - so `/skills/go` does not
// match `/skills/golang` but `/skills/go/references/notes.md` does match `/skills/go`.
// Saying the same thing in SQL is where that agreement is lost:
//
//   - LIKE is a substring match with no boundary at all, so LIKE '%/skills/go%' is the
//     sibling false positive IsSkillPath (skills.go:404) was written to refuse, and the
//     sweep would archive a skill as unused while its sibling was being read, or the
//     other way round.
//   - LIKE's own metacharacters are ordinary bytes in a path. `_` appears in real
//     directory names and matches any one character, `\` is LIKE's escape character,
//     and a path in quotes is not the path in the column; all of that has to be escaped
//     per dialect, and SQLite's default ESCAPE differs from every other engine's.
//   - The boundary rule would then live in two places, and only one of them has tests
//     (skills/skills_test.go). A store that disagrees with Set.Loaded is worse than a
//     slow one: /skills would keep saying a skill is unread while the sweep archives it.
//
// Registering containsPath as a SQL function is the obvious third answer, and the
// ncruces driver can do it. It does not survive a pooled *sql.DB: functions are
// per-connection, the store hands out up to four (store.go:343), and nothing in the
// pool guarantees which one a Query gets - so the matcher would exist on some
// connections and raise "no such function" on others, which is a heisenbug in a
// read-only query. If the sweep ever needs this pushed into SQL, it goes through the
// store's own connection setup, not through a callback registered here.
//
// So SQL answers "when and from which project" and Go answers "which path".
//
// It is a walk rather than a []ToolCallRef because of that same scale: the busiest
// project in the live store on this machine holds 17,692 rows and about 10 MB of command
// text, one row reaching 33 KB - a heredoc that writes a whole Go file into a `cat >` is
// a command, and it is stored verbatim. A caller that wants the newest hit per skill
// directory should not have to hold all of that to get it.
//
// What the walk saves is that 10 MB, and not the scan. Newest-first lets a caller stop
// early, but only once every directory it wants has been credited, and the ordinary case
// is that one of them never will be: folding over the ten skills this machine actually
// discovers, seven have no read row at all, so the walk runs to the end and the stop
// never fires. Treat `since` as the knob that bounds the work and the order as a
// property the caller may or may not get to use.
//
// One pass does answer every directory in a root, which is what the per-path question
// §7.10's sentence suggests would not: that is N passes over the same table.
//
// The matching staying in the caller has a cost argument beside the agreement one:
// skills.Set.Loaded reports every skill a command credits, so one call per row is
// enough, and calling it once per skill instead measured 2.1 s for this project against
// 0.24 s for one call per row - same answer, nine times the work, and it is the shape a
// caller reaches for naturally if handed a slice of rows and left to it.
//
// fn runs while the cursor is open, so it must not call back into the store: with the
// pool capped at four, a nested query is a second held connection rather than a
// freebie.
//
// There is no index for this, and the one that would help is not free. EXPLAIN QUERY
// PLAN on the real store shows SEARCH s USING INDEX idx_sessions_project_updated
// (project=?) then SEARCH t USING PRIMARY KEY (session_id=?), with a temp B-tree for the
// ORDER BY; that SQL costs 16 ms in the sqlite3 CLI. The caller does not pay 16 ms: the
// same walk measured in process, with a callback that does nothing but count, is ~0.3 s
// for all 17,692 rows, because the rest of the time is shipping 10 MB of command text
// across cgo. An index on tool_calls (created_at) cannot touch that - it would serve an
// ordering the scan already does in 16 ms - while spreading write amplification over a
// table that already takes a row per call (17,627 of them against 31,970 turns rows, so
// turns is the busier insert). So: no index, and a sweep that runs this at every process
// start should expect ~0.3 s on a store this size. That is what `since` is for.
func (s *Store) WalkToolCalls(project string, since int64, fn func(ToolCallRef) error) error {
	// Built the way List builds its query (store.go:862) rather than with a
	// `(? = '' OR project = ?)` clause: an OR against a parameter is a constant the
	// planner cannot see through, and this query is only cheap because it can.
	q := `SELECT t.name, t.command, t.created_at FROM tool_calls t JOIN sessions s ON s.id = t.session_id`
	var args []any
	if project != "" {
		q += ` WHERE s.project = ? AND t.created_at >= ?`
		args = append(args, project, since)
	} else {
		q += ` WHERE t.created_at >= ?`
		args = append(args, since)
	}
	// created_at alone does not order two calls stamped in the same millisecond, and
	// two calls in the same turn routinely are: (session_id, tcno) is the row's own
	// UNIQUE key, so the walk is a total order and two runs over the same database
	// visit the same rows in the same sequence.
	q += ` ORDER BY t.created_at DESC, t.session_id ASC, t.tcno ASC`

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return fmt.Errorf("session store: walk tool calls: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var ref ToolCallRef
		if err := rows.Scan(&ref.Name, &ref.Command, &ref.CreatedAt); err != nil {
			return fmt.Errorf("session store: scan tool call: %w", err)
		}
		if err := fn(ref); err != nil {
			// A stop is a decision the caller made, not a failure, so it comes back
			// as nil; any other error is the caller's own and is passed through
			// unwrapped rather than dressed up as a store error. Whether the walk
			// stopped early or ran out is the caller's to know - it is the caller
			// that stopped it, and it knows what it had found by then.
			if errors.Is(err, ErrStopWalk) {
				return nil
			}
			return err
		}
	}
	return rows.Err()
}
