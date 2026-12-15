package agent

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
)

func TestHistoryObservation(t *testing.T) {
	l, jm, _ := newJobLoop(t, &model.Deterministic{}, &env.Local{Timeout: 5 * time.Second})
	l.Sess = jm.Session
	if _, err := jm.Session.RecordMessage(model.Message{"role": "user", "content": "the post-migration price column is prc_v2"}); err != nil {
		t.Fatal(err)
	}

	search := l.historyObservation(model.Action{Tool: model.ToolHistory, Args: map[string]any{"query": "prc_v2"}})
	if search.ReturnCode != 0 {
		t.Fatalf("search failed: %q", search.View)
	}
	if !strings.Contains(search.View, "search result(s)") || !strings.Contains(search.View, "seq 1") {
		t.Errorf("search observation lacks coordinates:\n%s", search.View)
	}
	if !strings.Contains(search.View, "episode:") || !strings.Contains(search.View, "hits)") {
		t.Errorf("search observation dropped the episode scent:\n%s", search.View)
	}

	window := l.historyObservation(model.Action{Tool: model.ToolHistory, Args: map[string]any{
		"from_seq": 1, "to_seq": 1,
	}})
	if window.ReturnCode != 0 || !strings.Contains(window.View, "window result(s)") || !strings.Contains(window.View, "prc_v2") {
		t.Errorf("window observation is not verbatim:\n%s", window.View)
	}

	unwired := (&Loop{}).historyObservation(model.Action{Tool: model.ToolHistory, Args: map[string]any{"query": "x"}})
	if unwired.ReturnCode == 0 || !strings.Contains(unwired.View, "no store") {
		t.Errorf("a loop without a store must say so: %q", unwired.View)
	}
}

// A child gets `history` so it can recall turns an earlier compaction took
// out of its window, but its parent's transcript is written live and is not
// its history. Both query modes must ignore a passed session or project and
// stay on the child's own row; the same arguments still work for a top-level
// loop, which is what proves the scope is conditional on the session kind.
func TestSubagentHistoryIsScopedToItsOwnSession(t *testing.T) {
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	parent, err := st.Create(session.Row{ID: uuid.NewV7(), Workdir: dir, Project: dir, ModelName: "test"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.Create(session.Row{
		ID: uuid.NewV7(), ParentID: parent.ID.String(), Kind: session.KindSubagent,
		Workdir: dir, Project: dir, ModelName: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parent.RecordMessage(model.Message{"role": "user", "content": "parentonly zephyrseven"}); err != nil {
		t.Fatal(err)
	}
	if _, err := child.RecordMessage(model.Message{"role": "user", "content": "childonly marigoldnine"}); err != nil {
		t.Fatal(err)
	}

	// Window mode with the parent's id: the child sees its own turn, not the
	// parent's.
	win := (&Loop{Sess: child}).historyObservation(model.Action{Tool: model.ToolHistory, Args: map[string]any{
		"session": parent.ID.String(), "from_seq": 1, "to_seq": 50,
	}})
	if strings.Contains(win.View, "zephyrseven") || !strings.Contains(win.View, "marigoldnine") {
		t.Errorf("a child's window reached outside its own session: %s", win.View)
	}

	// Search mode with both overrides: still the child's own turns only.
	other := (&Loop{Sess: child}).historyObservation(model.Action{Tool: model.ToolHistory, Args: map[string]any{
		"query": "zephyrseven", "session": parent.ID.String(), "project": "*",
	}})
	if other.ReturnCode != 0 || strings.Contains(other.View, "zephyrseven") {
		t.Errorf("a child's search reached its parent: %s", other.View)
	}
	own := (&Loop{Sess: child}).historyObservation(model.Action{Tool: model.ToolHistory, Args: map[string]any{
		"query": "marigoldnine", "session": parent.ID.String(), "project": "*",
	}})
	if !strings.Contains(own.View, "marigoldnine") {
		t.Errorf("a child could not recall its own turn: %s", own.View)
	}

	// The identical search from a top-level session does reach the parent, so
	// the restriction is the child's session kind and not the query shape.
	top := (&Loop{Sess: parent}).historyObservation(model.Action{Tool: model.ToolHistory, Args: map[string]any{
		"query": "zephyrseven", "session": parent.ID.String(),
	}})
	if !strings.Contains(top.View, "zephyrseven") {
		t.Errorf("the parent's own history was hidden from a top-level loop: %s", top.View)
	}
}

// A UUIDv7's first segment is mostly its timestamp, so every session opened
// inside the same minute renders as the same eight characters. The observation
// has to show a prefix the model can paste back into `session:` to reach one
// session, not a prefix that silently merges several.
func TestHistoryObservationDisambiguatesSessionIDs(t *testing.T) {
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a, err := st.Create(session.Row{
		ID:      uuid.MustParse("01a276ae-d352-7000-8000-000000000001"),
		Workdir: dir, Project: dir, ModelName: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.Create(session.Row{
		ID:      uuid.MustParse("01a276ae-d355-7000-8000-000000000002"),
		Workdir: dir, Project: dir, ModelName: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*session.Session{a, b} {
		if _, err := s.RecordMessage(model.Message{"role": "user", "content": "sharedmarker note"}); err != nil {
			t.Fatal(err)
		}
	}

	view := (&Loop{Sess: a}).historyObservation(model.Action{
		Tool: model.ToolHistory, Args: map[string]any{"query": "sharedmarker"},
	}).View
	for _, id := range []string{"01a276ae-d352", "01a276ae-d355"} {
		if !strings.Contains(view, "\n"+id+" seq 1 [") {
			t.Errorf("history observation does not disambiguate %s:\n%s", id, view)
		}
	}
}
