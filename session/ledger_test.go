package session

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/VictorLowther/mini/model"
	"uuid"
)

func TestLedgerRoundTripAndAbsence(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)

	// A session that has never called the tool has no map, and that is a state
	// rather than an error - the alternative is that every fresh session's first
	// observation reports a failure it did not cause.
	got, err := s.GetLedger()
	if err != nil {
		t.Fatalf("empty ledger: %v", err)
	}
	if !got.Empty() {
		t.Fatalf("fresh session has a map: %+v", got)
	}

	in := model.Ledger{
		Objective: "make the ingest job resumable", SetBy: "human",
		Condition: "a restart resumes at the last committed offset",
		Items: []model.LedgerItem{
			{Content: "rule out the offset store", Status: model.LedgerAbandoned,
				Note: "offsets are per-partition; not the cause"},
			{Content: "checkpoint before commit", Status: model.LedgerActive},
			{Content: "prove it with a kill -9", Status: model.LedgerPending},
		},
		Floor: model.FloorWork,
	}
	st1, err := s.PutLedger(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if out.Objective != in.Objective || out.SetBy != "human" || out.Condition != in.Condition {
		t.Errorf("header lost: %+v", out)
	}
	if len(out.Items) != 3 || out.Items[0].Note == "" || out.Items[2].Status != model.LedgerPending {
		t.Errorf("route lost: %+v", out.Items)
	}
	if out.Floor != model.FloorWork {
		t.Errorf("floor lost: %q", out.Floor)
	}
	if st1.Items != 3 || st1.Bytes == 0 || st1.PeakBytes < st1.Bytes {
		t.Errorf("stats = %+v", st1)
	}

	// Survives reopening the store, which is the resume path.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(filepath.Join(filepath.Dir(st.path), "sessions.db"), filepath.Join(filepath.Dir(filepath.Dir(st.path)), "tcr"))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	st = st2
	reopened, err := st.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reopened.GetLedger()
	if err != nil {
		t.Fatalf("read after reopen: %v", err)
	}
	if again.Items[1].Content != "checkpoint before commit" {
		t.Errorf("map did not survive the store being reopened: %+v", again.Items)
	}
}

// TestLedgerPeaksOnlyGrow is the reason the counters exist: the cap is soft, so
// the evidence for a hard one is the high-water mark, not the current size. A
// session that condenses its map to two lines must not erase the fact that it
// once needed forty.
func TestLedgerPeaksOnlyGrow(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)

	big := model.Ledger{}
	for i := 0; i < 30; i++ {
		big.Items = append(big.Items, model.LedgerItem{Content: "a reasonably long route line to be measured", Status: model.LedgerPending})
	}
	first, err := s.PutLedger(big)
	if err != nil {
		t.Fatal(err)
	}
	small, err := s.PutLedger(model.Ledger{Items: []model.LedgerItem{{Content: "one", Status: model.LedgerDone}}})
	if err != nil {
		t.Fatal(err)
	}
	if small.Items != 1 {
		t.Errorf("current item count = %d, want 1", small.Items)
	}
	if small.PeakItems != first.PeakItems {
		t.Errorf("peak items fell: %d after shrinking, was %d", small.PeakItems, first.PeakItems)
	}
	if small.PeakBytes < first.PeakBytes {
		t.Errorf("peak bytes fell: %d after shrinking, was %d", small.PeakBytes, first.PeakBytes)
	}
	// And a write larger than the first raises it again - the counter is a max,
	// not a latch on the first value.
	first2, err := s.PutLedger(model.Ledger{Objective: string(make([]byte, 4000))})
	if err != nil {
		t.Fatal(err)
	}
	if first2.PeakBytes <= small.PeakBytes {
		t.Errorf("peak did not rise on a larger write: %d then %d", small.PeakBytes, first2.PeakBytes)
	}
}

// TestLedgerWriteIsScoped guards against the crush hazard: its Save rewrites
// seven columns at once, so a concurrent write can lose a just-saved todo list
// (session.go:98-100), and it had to move a UI flag out of the table to escape
// it. mini writes sessions from several places - cost, tcno, shown_order,
// opened_by - so a map write that names more than the map would eventually eat
// one of them.
func TestLedgerWriteIsScoped(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)

	if err := s.RecordProgress(1.25, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutLedger(model.Ledger{Items: []model.LedgerItem{{Content: "a", Status: model.LedgerActive}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProgress(2.5, 9); err != nil {
		t.Fatal(err)
	}
	row, err := st.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Cost != 2.5 || row.NCalls != 9 {
		t.Errorf("cost/calls lost across a ledger write: %v / %d", row.Cost, row.NCalls)
	}
	l, err := s.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 1 {
		t.Errorf("map lost across a progress write: %+v", l.Items)
	}
}

// TestObjectiveWriteKeepsTheRoute: setting the destination is a human act and
// must not be able to redraw the map it lands on.
func TestObjectiveWriteKeepsTheRoute(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)
	if _, err := s.PutLedger(model.Ledger{
		Condition: "the suite is green",
		Items:     []model.LedgerItem{{Content: "fix the flake", Status: model.LedgerActive}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetLedgerObjective("stop the nightly export from timing out", ""); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if got.Objective == "" || got.SetBy != "human" {
		t.Errorf("objective/author = %q/%q", got.Objective, got.SetBy)
	}
	if got.Condition != "the suite is green" || len(got.Items) != 1 {
		t.Errorf("setting the destination disturbed the map: %+v", got)
	}
	// Clearing it clears the authorship with it: a destination nobody set should
	// not come with a name attached.
	if _, err := s.SetLedgerObjective("", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetLedger(); got.Objective != "" || got.SetBy != "" {
		t.Errorf("clearing the objective left authorship: %+v", got)
	}
	if len(got.Items) != 1 {
		t.Errorf("clearing the objective disturbed the route: %+v", got.Items)
	}
}

// TestLedgerLookedAndFloorAreHarnessWrites: these two are set through the store
// and never through the tool's arguments, which is what keeps a model from
// marking its own result verified (§6) or from silently claiming it was waiting
// on the human (§5).
func TestLedgerLookedAndFloorAreHarnessWrites(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)
	if _, err := s.PutLedger(model.Ledger{Items: []model.LedgerItem{{Content: "a", Status: model.LedgerDone}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetLedgerLooked(true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetLedgerFloor(model.FloorHuman); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if !got.Looked || got.Floor != model.FloorHuman {
		t.Errorf("harness fields not persisted: %+v", got)
	}
	// A model write that re-sends the route leaves both alone, because neither
	// is reachable from the tool's arguments.
	next, _ := got.Apply(model.LedgerArgs{HasItems: true,
		Items: []model.LedgerItem{{Content: "b", Status: model.LedgerPending}}})
	if _, err := s.PutLedger(next); err != nil {
		t.Fatal(err)
	}
	after, err := s.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if !after.Looked {
		t.Error("a route write cleared the harness's looked flag")
	}
}

// TestLedgerMigration covers the path the schema const cannot: a database made
// before the map existed has to gain the columns on open, or every long-lived
// store silently loses its maps on upgrade. oldSessionsDDL is the table exactly
// as it was pre-lineage, so this exercises all of them at once.
func TestLedgerMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	raw, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(oldSessionsDDL); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewV7()
	now := time.Now().UnixMilli()
	if _, err := raw.Exec(`INSERT INTO sessions (id, title, workdir, project, model, cost, n_calls, exit_status, next_tcno, created_at, updated_at)
		VALUES (?, 'legacy', '/w', '/p', 'test', 0, 0, '', 0, ?, ?)`, id.String(), now, now); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path, filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatalf("open legacy database: %v", err)
	}
	defer st.Close()

	sess, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := sess.GetLedger(); err != nil || !got.Empty() {
		t.Fatalf("migrated session should read an empty map, got %+v / %v", got, err)
	}
	if _, err := sess.PutLedger(model.Ledger{Objective: "o",
		Items: []model.LedgerItem{{Content: "a", Status: model.LedgerDone}}}); err != nil {
		t.Fatalf("write to migrated table: %v", err)
	}
	// Opening twice must be harmless - column presence is checked against
	// sqlite_master, not assumed from a migration table that does not exist.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path, filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatalf("reopen migrated database: %v", err)
	}
	defer st2.Close()
	sess2, err := st2.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := sess2.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if got.Objective != "o" || len(got.Items) != 1 {
		t.Errorf("map lost across the second open: %+v", got)
	}
}

// TestLedgerUnknownSession is the counterpart to the empty-map case: a handle
// whose row is gone must report it. Answering "no map yet" instead would let a
// session GC'd mid-run come back believing it had never started.
func TestLedgerUnknownSession(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)
	if _, err := s.PutLedger(model.Ledger{Objective: "o"}); err != nil {
		t.Fatal(err)
	}
	ghost := &Session{Row: Row{ID: uuid.NewV7()}, store: st}
	if _, err := ghost.GetLedger(); err == nil {
		t.Error("a missing row must be reported, not read as an empty map")
	}
	if _, err := ghost.PutLedger(model.Ledger{Objective: "o"}); err == nil {
		t.Error("saving onto a missing row must be reported")
	}
}
