package ui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
	"uuid"
)

// TestReplayShowsTheFirstTask is the reported bug in its real shape: a session is
// run against a store, its rows are read back the way a resumed tab reads them, and
// the transcript must still contain the message the human opened with. It used not
// to: that row carried no extra, and "no extra" was how every surface decided a row
// was prompt plumbing rather than a turn.
func TestReplayShowsTheFirstTask(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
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
	l := &agent.Loop{Cfg: c, Model: outputs(t, submit("done")),
		Env: &env.Local{Timeout: 10 * time.Second}, Recorder: sess}
	if _, err := l.Run(context.Background(), "quantise the 70b"); err != nil {
		t.Fatal(err)
	}

	// The title is backfilled from the human's own first message. The row now
	// carries an extra, so the rule that found it ("a user row with none") had to
	// become a rule about authorship - and a session that lost its title would be a
	// silent cost of fixing the transcript.
	fresh, err := st.Get(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Title != "quantise the 70b" {
		t.Errorf("session title = %q, want the task", fresh.Title)
	}

	q := newTestQueue(t)
	g := NewGUI(GUIOptions{
		Cfg: c, Loop: l, Model: &model.Sushi{Model: "alpha"}, ConfigName: "mini",
		App: test.NewApp(), Post: q.add, Resume: transcriptOf(t, sess),
	})
	p := attachPane(g, q)
	p.do(func() { p.prepareTranscript() })

	got := p.transcript()
	if !strings.Contains(got, "quantise the 70b") {
		t.Errorf("the replay lost the session's first task:\n%s", got)
	}
	if strings.Contains(got, "sys") {
		t.Errorf("the system prompt reached the replayed transcript:\n%s", got)
	}
	// The human's own words, on the human's side - the row is a task, not the
	// harness reporting on one.
	if a := p.firstArea("harness"); a != nil {
		t.Errorf("the opening task was attributed to the harness: %q", headerText(a))
	}
	if a := p.firstArea("user"); a == nil || !strings.Contains(transcriptText(a), "quantise") {
		t.Errorf("the opening task is not a user card:\n%s", got)
	}
}

// TestGUIFirstTurnStillStreamsUnderTheTaskRow is the regression the fix nearly
// caused. Retiring the streaming buffers is what stops one turn's text being
// prepended to the next, and it is posted so that the chunks of the turn that
// just ended paint first. The row that opens a session has no such turn behind
// it, and it lands immediately before the first call - so a retirement posted
// for it ran after that call had already written its first chunks, and a session's
// opening turn streamed to an empty card.
func TestGUIFirstTurnStillStreamsUnderTheTaskRow(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })
	p.do(func() { p.v.rootC.Resize(fyne.NewSize(420, 640)) })

	p.Message(model.Message{"role": "user", "content": "quantise the 70b",
		"extra": map[string]any{"interrupt_type": model.KindUserNewTask,
			userTypedKey: true, "turn": int64(2)}})
	p.Reasoning("thinking-1")
	p.Content("content-1")
	drainPosts()

	got := p.transcript()
	if !strings.Contains(got, "content-1") {
		t.Errorf("the row that opened the session swallowed the first turn's stream:\n%s", got)
	}
	if !strings.Contains(got, "quantise the 70b") {
		t.Errorf("the opening task is missing:\n%s", got)
	}
}
