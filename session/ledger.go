package session

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/VictorLowther/mini/model"
)

// The map lives on the session row and nowhere else, which is what makes it
// survive everything the transcript does not: a restart, a resume, a fork, and
// the several compaction cycles a long session goes through even against a
// large window (docs/polya-rewrite.md §4). It is deliberately not mirrored into
// a file - qwen-code's sidecar is written and never read back in production
// (todoWrite.ts:643 has no non-test caller), so its resumed sessions "have" a
// todo list only because the transcript happens to still echo one.

// LedgerStats is what one write reports: the map's size now, and the largest it
// has been. The peaks are the reason the size limit can stay soft - the hard cap
// should be a number picked from a distribution, and this is the distribution
// being collected (§13).
type LedgerStats struct {
	Bytes     int
	Items     int
	PeakBytes int
	PeakItems int
	// Cleared is set when a write emptied the route, which is legal but is the
	// most likely accident of a full-replace design and so is worth naming.
	Cleared bool
}

// GetLedger loads the session's map. A session that has never called the tool
// reads back as the zero map with no error: "no map yet" is a state, not a
// failure. A map that is stored but unreadable is the opposite, and the error is
// returned rather than swallowed - silently treating a corrupt map as empty
// would tell a resumed session it had never started.
func (s *Session) GetLedger() (model.Ledger, error) {
	var raw string
	err := s.store.db.QueryRow(`SELECT ledger FROM sessions WHERE id = ?`, s.ID.String()).Scan(&raw)
	if err != nil {
		// No row is reported rather than read as "no map": a session handle whose
		// row is gone is a different emergency than a session that has not used
		// the tool yet, and answering the first with the second's empty map is
		// how a session comes back believing it never started.
		return model.Ledger{}, fmt.Errorf("session store: read ledger: %w", err)
	}
	return model.ParseLedger(raw)
}

// PutLedger writes the whole map and folds its size into the recorded peaks.
//
// One statement, and one *scoped* UPDATE: sessions is also written by
// RecordProgress (turns.go:404), shown_order, opened_by and the tcno counter, and
// crush's experience is the warning here - its Save rewrites seven columns at
// once, which can lose a concurrent write and forced it to hoist a UI-only flag
// out of the table entirely (session.go:98-100). Naming only the ledger columns
// means a map write and a cost write cannot overwrite each other.
//
// The max() comparisons are in the SQL rather than read-modify-written in Go so
// that two ledger calls in one turn - which mini runs concurrently, unlike
// crush's serialised runner - cannot both observe the old peak and lose the
// larger of the two.
func (s *Session) PutLedger(l model.Ledger) (LedgerStats, error) {
	raw, err := l.Bytes()
	if err != nil {
		return LedgerStats{}, fmt.Errorf("session store: marshal ledger: %w", err)
	}
	size, items := len(raw), len(l.Items)
	var st LedgerStats
	st.Bytes, st.Items, st.Cleared = size, items, items == 0
	err = s.store.db.QueryRow(`
		UPDATE sessions
		   SET ledger = ?,
		       ledger_peak = CASE WHEN ? > ledger_peak THEN ? ELSE ledger_peak END,
		       ledger_peak_items = CASE WHEN ? > ledger_peak_items THEN ? ELSE ledger_peak_items END,
		       updated_at = ?
		 WHERE id = ?
		RETURNING ledger_peak, ledger_peak_items`,
		string(raw), size, size, items, items, time.Now().UnixMilli(), s.ID.String(),
	).Scan(&st.PeakBytes, &st.PeakItems)
	if errors.Is(err, sql.ErrNoRows) {
		// The UPDATE matched nothing: the row is gone mid-run. RecordProgress
		// says the same thing in the same words (turns.go:407-409) so a caller
		// can match either path.
		return st, fmt.Errorf("session store: unknown session %q", s.ID)
	}
	if err != nil {
		return st, fmt.Errorf("session store: save ledger: %w", err)
	}
	return st, nil
}

// SetLedgerObjective names the destination over whatever the map already holds,
// which is the human's prerogative and the half of §2.5 that one-shot does not
// constrain: a person restating what they want is not the drift the rule guards
// against. The `ledger` tool reaches the same field through Ledger.Apply instead,
// where it is taken only while the map holds none - so the protection against a
// model quietly re-scoping its own brief is the one-shot write, not an absent
// field, and there is still no revision counter or approval stamp anywhere.
//
// An empty objective clears the destination and its authorship together: half a
// goal statement with a name attached is worse than none.
func (s *Session) SetLedgerObjective(objective, by string) (LedgerStats, error) {
	l, err := s.GetLedger()
	if err != nil {
		return LedgerStats{}, err
	}
	if objective == "" {
		l.Objective, l.SetBy = "", ""
	} else {
		l.Objective = objective
		// Authorship is carried, never inferred, exactly as the opening
		// transcript row carries it (agent/agent.go:1781-1800): a child's
		// destination was written by its parent, and a map that cannot say who
		// set it cannot be trusted about it.
		if by == "" {
			by = "human"
		}
		l.SetBy = by
	}
	return s.PutLedger(l)
}

// SetLedgerLooked records the harness's own fact that this session has been
// asked to examine its result (§6). It is a setter rather than a field on the
// tool's arguments for the reason every peer gave up on: a `verified` status the
// model can write is a claim, not a check, and the survey found no harness in the
// set that ships one.
func (s *Session) SetLedgerLooked(looked bool) (LedgerStats, error) {
	l, err := s.GetLedger()
	if err != nil {
		return LedgerStats{}, err
	}
	l.Looked = looked
	return s.PutLedger(l)
}

// SetLedgerFloor moves the map's floor without touching the route. This is the
// harness's half of the floor: when the loop stops on an outstanding question,
// the next delivery has to be labelled as a report rather than an answer (§5).
func (s *Session) SetLedgerFloor(floor string) (LedgerStats, error) {
	l, err := s.GetLedger()
	if err != nil {
		return LedgerStats{}, err
	}
	l.Floor = floor
	return s.PutLedger(l)
}
