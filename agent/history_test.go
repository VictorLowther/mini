package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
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
