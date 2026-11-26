package ui

import (
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
	"uuid"
)

// TestReopenedWindowShowsWhatIsStillOwed is the visible half of the durable queue.
// A steering line typed in an earlier process is a row this process owes, and if
// the transcript draws nothing the human has to conclude their words were thrown
// away - which is exactly the failure the table was added to end, now on the side
// of the interface that a person actually reads.
func TestReopenedWindowShowsWhatIsStillOwed(t *testing.T) {
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sess, err := st.Create(session.Row{ID: uuid.NewV7(), Workdir: dir, Project: dir, ModelName: "test"})
	if err != nil {
		t.Fatal(err)
	}

	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Model: &model.Deterministic{},
		Env: &env.Local{Timeout: 10 * time.Second}, Recorder: sess, Sess: sess}
	l.QueueMessage(model.Message{
		"role":    "user",
		"content": "do not touch the build directory",
		"extra":   map[string]any{"interrupt_type": "UserSteering"},
	})

	// A window opened over that session, with nothing delivered yet: the resume
	// transcript has no such row, because the message never reached a turn.
	g := NewGUI(GUIOptions{
		Cfg: c, Loop: l, Model: &model.Sushi{Model: "alpha"}, ConfigName: "mini",
		App: test.NewApp(), Post: newTestQueue(t).add, Resume: nil,
	})
	g.prepareTranscript()

	if len(g.v.pending) != 1 {
		t.Fatalf("the waiting region holds %d cards; an owed message is invisible", len(g.v.pending))
	}
	if g.v.pending[0].text != "do not touch the build directory" {
		t.Errorf("waiting card = %q", g.v.pending[0].text)
	}
	// Drawing it must not consume it: the loop still has to deliver this on its
	// next boundary, and a peek that claimed the row would silently eat the text.
	if n, _ := sess.CountPendingMessages(); n != 1 {
		t.Errorf("%d rows left after the window looked at them, want 1 still owed", n)
	}
}
