package session

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"uuid"

	"github.com/VictorLowther/mini/model"
)

// These are the store half of the desktop's session restore: which rows a window
// was showing, in what order, and the rule that the ending does not decide
// whether a conversation comes back.

func ids(rows []Row) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Title)
	}
	return out
}

func TestShownRoundTripsStripState(t *testing.T) {
	s, _ := openStore(t)
	a := newSession(t, s)
	b := newSession(t, s)
	c := newSession(t, s)
	for _, sess := range []*Session{a, b, c} {
		if err := s.SetShownOrder(sess.ID.String(), 0); err != nil {
			t.Fatal(err)
		}
	}
	// Nothing was ever displayed: a batch or print run leaves 0, so it never
	// resurrects into somebody's window.
	if got, err := s.Shown(); err != nil || len(got) != 0 {
		t.Fatalf("Shown() = %v, %v, want empty for sessions no window held", ids(got), err)
	}

	// Written out of order on purpose: the strip order is what must come back,
	// not creation order and not the last touch.
	for _, pair := range []struct {
		id  *Session
		ord int
	}{{c, 1}, {a, 2}, {b, 3}} {
		if err := s.SetShownOrder(pair.id.ID.String(), pair.ord); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Shown()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != c.ID || got[1].ID != a.ID || got[2].ID != b.ID {
		t.Fatalf("Shown() came back as %v, want strip order c,a,b", ids(got))
	}
	if got[0].ShownOrder != 1 {
		t.Errorf("Row.ShownOrder = %d, want it readable back for callers that reorder", got[0].ShownOrder)
	}

	// Closing a tab clears its slot; the remaining gaps are harmless because the
	// values only have to be monotone.
	if err := s.SetShownOrder(a.ID.String(), 0); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Shown()
	if len(got) != 2 || got[0].ID != c.ID || got[1].ID != b.ID {
		t.Errorf("after closing a tab Shown() = %v, want c,b", ids(got))
	}
}

func TestShownIgnoresHowTheSessionEnded(t *testing.T) {
	s, _ := openStore(t)
	live := newSession(t, s)
	done := newSession(t, s)
	failed := newSession(t, s)
	for _, sess := range []*Session{live, done, failed} {
		if err := s.SetShownOrder(sess.ID.String(), 1); err != nil {
			t.Fatal(err)
		}
	}
	// One submitted, one died with a RuntimeError - the endings a human actually
	// hits, and none of them is a reason to leave a conversation out of the
	// window the human was reading.
	record(t, done, model.Message{"role": "exit", "content": "all finished",
		"extra": map[string]any{"exit_status": model.KindSubmitted}})
	record(t, failed, model.Message{"role": "exit", "content": "context canceled",
		"extra": map[string]any{"exit_status": "RuntimeError"}})

	got, err := s.Shown()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Errorf("Shown() returned %d sessions, want all three regardless of exit state: %v", len(got), ids(got))
	}
}

func TestShownIncludesSubagentTabs(t *testing.T) {
	s, _ := openStore(t)
	parent := newSession(t, s)
	kid := newChild(t, s, parent, "worker")
	if err := s.SetShownOrder(kid.ID.String(), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetShownOrder(parent.ID.String(), 2); err != nil {
		t.Fatal(err)
	}
	got, err := s.Shown()
	if err != nil {
		t.Fatal(err)
	}
	// A child was a tab too, so restore brings it back beside its parent rather
	// than dropping the half of the strip that happens to be a subagent.
	if len(got) != 2 || got[0].ID != kid.ID || got[1].ID != parent.ID {
		t.Errorf("Shown() = %v, want the child first and the parent second", ids(got))
	}
}

func TestShownOrderMigratesAnOldDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(oldSessionsDDL); err != nil {
		t.Fatal(err)
	}
	// A row written before any window could hold more than one session has
	// nothing to remember, so it must arrive as not displayed rather than as a
	// gap or an error.
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT INTO sessions (id, title, workdir, project, model, cost, n_calls, exit_status, next_tcno, created_at, updated_at)
VALUES ('01800000-0000-7000-8000-000000000001', 'legacy', '/w', '/p', 'test', 0, 0, '', 0, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path, filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	defer s.Close()
	if got, err := s.Shown(); err != nil || len(got) != 0 {
		t.Fatalf("Shown() on a migrated database = %v, %v, want empty", ids(got), err)
	}
	if err := s.SetShownOrder("01800000-0000-7000-8000-000000000001", 1); err != nil {
		t.Fatalf("SetShownOrder on a migrated database: %v", err)
	}
	got, err := s.Shown()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "legacy" || got[0].ShownOrder != 1 {
		t.Fatalf("the migrated row did not round-trip: %+v", got)
	}
}

// TestTreeActivityIsTheWholeTree pins what the picker's recency column means: the
// newest update anywhere in the tree, subagents included - the same aggregate the
// sweep groups by, so a list cannot rank a session as older than the collector
// thinks it is. A parent that dispatched a helper and has said nothing since is not
// idle, and showing its own row timestamp would put two attempts at the same task in
// the wrong order.
func TestTreeActivityIsTheWholeTree(t *testing.T) {
	s, _ := openStore(t)
	old := int64(1_700_000_000_000)
	parent, err := s.Create(Row{ID: uuid.NewV7(), Workdir: "/w", Project: "/p",
		ModelName: "test", UpdatedAt: old})
	if err != nil {
		t.Fatal(err)
	}
	quiet := newSession(t, s)
	// A sibling tree, so the grouping is proved rather than assumed: the answer must
	// not be one global maximum handed to every row.
	if err := s.SetShownOrder(quiet.ID.String(), 1); err != nil {
		t.Fatal(err)
	}

	kid := newChild(t, s, parent, "worker")
	later := old + 60_000
	if _, err := s.db.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`, later, kid.ID.String()); err != nil {
		t.Fatal(err)
	}

	got, err := s.TreeActivity()
	if err != nil {
		t.Fatal(err)
	}
	if got[parent.ID.String()] != later {
		t.Errorf("parent tree last moved at %v, want the child's %v", got[parent.ID.String()], later)
	}
	if got[quiet.ID.String()] != quiet.UpdatedAt {
		t.Errorf("a tree with no children reported %v, want its own %v", got[quiet.ID.String()], quiet.UpdatedAt)
	}
}

// TestOpenSubagentsAreTheOnesThatWereOpen is the restore fan-out's source: the
// children that had tabs when the parent did, in strip order, and none of the ones
// the human had already closed. A closed tab is shown_order 0 - the human shut it on
// purpose, and resurrection is not the same thing as restoration.
func TestOpenSubagentsAreTheOnesThatWereOpen(t *testing.T) {
	s, _ := openStore(t)
	parent := newSession(t, s)
	other := newSession(t, s)
	left := newChild(t, s, parent, "shut-before-quitting")
	first := newChild(t, s, parent, "leftmost")
	second := newChild(t, s, parent, "rightmost")
	// Written out of order: strip position, not creation order, is what the restored
	// tabs have to come back as.
	for _, pair := range []struct {
		id  *Session
		ord int
	}{{second, 3}, {left, 2}, {first, 1}} {
		if err := s.SetShownOrder(pair.id.ID.String(), pair.ord); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetShownOrder(other.ID.String(), 4); err != nil {
		t.Fatal(err)
	}
	kidOfOther := newChild(t, s, other, "belongs to somebody else")
	if err := s.SetShownOrder(kidOfOther.ID.String(), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetShownOrder(left.ID.String(), 0); err != nil {
		t.Fatal(err)
	}

	got, err := s.OpenSubagents(parent.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != first.ID || got[1].ID != second.ID {
		t.Errorf("OpenSubagents = %v, want the two still-open children in strip order", ids(got))
	}
	// A parent no window ever held has nothing to bring back.
	if none, err := s.OpenSubagents(left.ID.String()); err != nil || len(none) != 0 {
		t.Errorf("OpenSubagents on a childless id = %v, %v, want empty", ids(none), err)
	}
}
