package ui

// The window without a conversation in it. A GUI-first start means the program can
// have a window before it has a session, so everything that used to be true because a
// session always came first - the strip has a tab, there is something to copy a
// directory from, there is a transcript for a note to land in - has to be true again
// with none of that.

import (
	"errors"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// emptyWindow builds the window `mini` opens when the invocation named nothing: no
// session, no loop, no model - just the seams a pane needs to start one.
func emptyWindow(t *testing.T, startDir string) (*Window, *postQueue) {
	t.Helper()
	q := newTestQueue(t)
	rows := candidateRows(2)
	w := NewWindow(GUIOptions{
		App: test.NewApp(), Post: q.add, StartDir: startDir,
		Opener: func(dir string) (GUIOptions, error) {
			return GUIOptions{Cfg: newConfig("yolo"), Model: modelSushi("beta"),
				Loop: newTestLoop(), Dir: dir, TabLabel: "the new one", SessionID: "new-1"}, nil
		},
		Candidates: func() []SessionSummary { return rows },
		Restorer: func(id string) ([]GUIOptions, error) {
			return []GUIOptions{{Cfg: newConfig("yolo"), Model: modelSushi("beta"),
				Loop: newTestLoop(), TabLabel: id, SessionID: id}}, nil
		},
	})
	return w, q
}

func TestNewWindowStartsWithNoConversation(t *testing.T) {
	w, _ := emptyWindow(t, "/src/here")
	if got := w.SessionsOpen(); got != 0 {
		t.Errorf("a window that was given no conversation opened %d of them", got)
	}
	if got := len(w.sh.tabs.Items); got != 0 {
		t.Errorf("the strip arrived with %d tabs, want none: %v", got, labels(w.sh.tabs.Items))
	}
	// Nothing is selected, and every shell-level operation still has to be safe: the
	// first thing the human does may be a menu command, and the window cannot
	// promise a session is there to receive its note.
	if g := w.sh.selected(); g != nil {
		t.Error("an empty window reports a selected session")
	}
	w.sh.reopenPicker()
	settle()
	if w.sh.picker == nil {
		t.Fatal("the restore pane could not open in a window with no session")
	}
	// A failure has nowhere to be said in, which is the honest answer and must be a
	// log line rather than a nil dereference in front of the human.
	w.sh.reportRestoreFailure("the one that closed", errors.New("locked elsewhere"))
	settle()
}

func TestEmptyWindowArrivesOnTheNewSessionPane(t *testing.T) {
	w, _ := emptyWindow(t, "/src/here")
	w.ShowNewSession()
	settle()

	if w.sh.picker == nil {
		t.Fatal("the arrival pane never opened")
	}
	entry := findEntry(t, w.sh.picker.item.Content)
	// With no session to copy from, the directory mini was started in is the only
	// honest suggestion - and the human is one edit away from any other.
	if entry.Text != "/src/here" {
		t.Errorf("the pane suggested %q, want the directory mini started in", entry.Text)
	}
	// It is dismissible, and dismissing it leaves the window in the state it started
	// in rather than in a half-open one: no tab, free slot, nothing retained.
	test.Tap(findButton(t, w.sh.picker.item.Content, "Cancel"))
	if w.sh.picker != nil {
		t.Error("cancelling the arrival pane left it in the slot")
	}
	if got := len(w.sh.tabs.Items); got != 0 {
		t.Errorf("the cancelled pane left %d tabs behind", got)
	}
	w.ShowNewSession()
	settle()
	if w.sh.picker == nil {
		t.Error("the pane could not be opened again after being dismissed")
	}
}

// TestEmptyWindowStartsItsFirstSession is the point of the whole pane: the human
// names a directory, and that becomes the conversation - not a session in whatever
// directory happened to be current when the process started.
func TestEmptyWindowStartsItsFirstSession(t *testing.T) {
	w, _ := emptyWindow(t, "/src/here")
	w.ShowNewSession()
	settle()

	entry := findEntry(t, w.sh.picker.item.Content)
	entry.SetText("/tmp/second/checkout")
	entry.OnSubmitted(entry.Text)
	waitFor(t, "the first session to reach the strip", func() bool {
		return w.SessionsOpen() == 1
	})
	if w.sh.picker != nil {
		t.Error("the pane stayed in the slot after the session it started arrived")
	}
	if got := labels(w.sh.tabs.Items); len(got) != 1 || got[0] == "new session" {
		t.Errorf("strip = %v, want the session and no pane", got)
	}
	if g := w.sh.selected(); g == nil || g.dir != "/tmp/second/checkout" {
		t.Errorf("the session that arrived is %+v, want the directory that was typed", g)
	}
	// And the pane that opened it is gone rather than merely hidden, so the strip
	// the human is left with is the one they asked for.
	if w.sh.liveSessions() != 1 {
		t.Errorf("%d sessions registered", w.sh.liveSessions())
	}
}

func TestWindowPanesShareOneSlot(t *testing.T) {
	w, _ := emptyWindow(t, "/src/here")
	w.ShowNewSession()
	settle()
	first := w.sh.picker

	// A second pane does not stack: the slot is showing the first one.
	w.sh.post(w.sh.openSetup)
	settle()
	if w.sh.picker != first {
		t.Errorf("a second pane replaced the first: %v", w.sh.picker.item.Text)
	}
	if got := len(w.sh.tabs.Items); got != 1 {
		t.Errorf("%d tabs after opening a second pane, want the one already there: %v",
			got, labels(w.sh.tabs.Items))
	}
	// Closing it and opening another reuses the slot cleanly.
	w.sh.closePicker()
	w.sh.reopenPicker()
	settle()
	if w.sh.picker == nil || w.sh.picker.view == nil {
		t.Fatal("the restore pane did not take the freed slot")
	}
	if !strings.Contains(w.sh.picker.item.Text, "restore") {
		t.Errorf("the tab is %q", w.sh.picker.item.Text)
	}
	// And a session opened into a window that has a pane gets its own tab beside it.
	if _, err := w.OpenSession(GUIOptions{Cfg: newConfig("yolo"), Model: modelSushi("beta"),
		Loop: newTestLoop(), TabLabel: "work", SessionID: "s1", Dir: "/w"}); err != nil {
		t.Fatal(err)
	}
	settle()
	if w.SessionsOpen() != 1 || len(w.sh.tabs.Items) != 2 {
		t.Errorf("strip = %v with %d sessions", labels(w.sh.tabs.Items), w.SessionsOpen())
	}
}

// modelSushi and newTestLoop are the minimum a session needs to be attachable: the
// window does not care what the model does, but openSession installs the streaming
// handler and the retry notice onto the client it is given.
func modelSushi(name string) *model.Sushi { return &model.Sushi{Model: name} }

func newTestLoop() *agent.Loop {
	c := newConfig("yolo")
	return &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}}
}
