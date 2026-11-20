package ui

// The collection pane: the restore's widget, asked to do the one thing that cannot
// be taken back. What these tests hold is the reuse (the same list, the same skip
// rule, the same scroller) and the arm (a destructive batch is confirmed by pressing
// it twice, on the same set).

import (
	"fmt"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

// findButtonPrefix finds a button whose label starts with a prefix, which is how a
// test presses a button that re-labels itself when it is armed - the relabelling is
// the feature, so looking the old label up afterwards would be testing a pane that
// never confirmed anything.
func findButtonPrefix(t *testing.T, o fyne.CanvasObject, prefix string) *widget.Button {
	t.Helper()
	if b, ok := o.(*widget.Button); ok && strings.HasPrefix(b.Text, prefix) {
		return b
	}
	if c, ok := o.(*fyne.Container); ok {
		for _, ch := range c.Objects {
			if b := findButtonPrefix(t, ch, prefix); b != nil {
				return b
			}
		}
	}
	if sc, ok := o.(*container.Scroll); ok {
		return findButtonPrefix(t, sc.Content, prefix)
	}
	if v, ok := o.(interface{ CreateRenderer() fyne.WidgetRenderer }); ok {
		for _, ch := range v.CreateRenderer().Objects() {
			if b := findButtonPrefix(t, ch, prefix); b != nil {
				return b
			}
		}
	}
	return nil
}

// paneText is everything the collection pane has to say, in the words it says them
// in - heading, note, status - which is what a test checks when the requirement is
// about what the human is told.
func paneText(p *sessionPicker) string {
	parts := []string{p.heading.Text, p.status.Text}
	if p.sub != nil {
		parts = append(parts, p.sub.Text)
	}
	return strings.Join(parts, "\n")
}

// deleteFixture is a window with a collection pane open and three sessions on offer.
func deleteFixture(t *testing.T, held string, errs map[string]error) (*GUI, *[]string, *int) {
	t.Helper()
	a := newTestWindow(t, "yolo", "alpha")
	if held != "" {
		a.sh.sessions[0].sessionID = held
	}
	rows := candidateRows(3)
	a.sh.candidates = func() []SessionSummary {
		kept := make([]SessionSummary, 0, len(rows))
		for _, r := range rows {
			kept = append(kept, r)
		}
		return kept
	}
	var asked []string
	deletes := 0
	a.sh.deleter = func(ids []string) map[string]error {
		asked = append(asked, ids...)
		deletes++
		out := map[string]error{}
		for _, id := range ids {
			out[id] = errs[id]
			if errs[id] != nil {
				continue // refused: the row is still in the store, so still listed
			}
			for i, r := range rows {
				if r.ID == id {
					rows = append(rows[:i:i], rows[i+1:]...)
					break
				}
			}
		}
		return out
	}
	a.sh.deletePicker()
	settle()
	return a, &asked, &deletes
}

func TestGUIDeletePaneIsTheSessionListAgain(t *testing.T) {
	rows := candidateRows(3)
	a, _, _ := deleteFixture(t, rows[1].ID, nil)

	if a.sh.picker == nil {
		t.Fatal("the collection pane never took the strip's slot")
	}
	if got := a.sh.picker.item.Text; got != "delete sessions" {
		t.Errorf("the tab is titled %q", got)
	}
	// The same widget, so the same guarantees: a scroller around the rows, which is
	// what stops a long store inflating the window, and the session this window is
	// already showing left out of the list - removing the rows under a live tab is
	// not a thing a delete pane should offer.
	pickerScroller(t, a.sh)
	text := paneText(a.sh.picker.view)
	// The session this window is already showing is not on offer: removing the rows
	// under a live tab is not a choice this pane should be giving.
	for _, r := range a.sh.picker.view.shown {
		if r.ID == rows[1].ID {
			t.Errorf("the session this window is showing was offered for deletion: %+v", r)
		}
	}
	for _, want := range []string{"subagents", "result files", "Delete"} {
		if !strings.Contains(text, want) {
			t.Errorf("the collection pane never said anything about %q:\n%s", want, text)
		}
	}
}

func TestGUIDeleteArmsBeforeItDeletes(t *testing.T) {
	rows := candidateRows(3)
	a, asked, deletes := deleteFixture(t, "", nil)

	check(t, a, rows[0].ID)
	pressDelete(t, a)
	if *deletes != 0 {
		t.Fatalf("the first press deleted %d batches; a single click must not destroy a tree", *deletes)
	}
	if got := statusOf(a); !strings.Contains(got, "press") || !strings.Contains(got, "confirm") {
		t.Errorf("arming left the pane saying %q", got)
	}
	// The button now says what the next press means.
	if b := findButtonPrefix(t, a.sh.picker.item.Content, "Delete 1"); b == nil {
		t.Error("the armed button did not re-label itself")
	}

	pressDelete(t, a)
	if *deletes != 1 {
		t.Fatalf("the second press ran %d batches, want the one it confirmed", *deletes)
	}
	if len(*asked) != 1 || (*asked)[0] != rows[0].ID {
		t.Errorf("the deleter received %v, want just the checked row", *asked)
	}
	if got := statusOf(a); !strings.Contains(got, "1 session deleted") {
		t.Errorf("after the batch the pane says %q", got)
	}
	// And the arm is spent: a third press arms again rather than deleting twice,
	// which is the difference between an arm and a mode.
	pressDelete(t, a)
	if *deletes != 1 {
		t.Errorf("a press after a completed batch deleted again (%d batches)", *deletes)
	}
}

func TestGUIDeleteArmingIsAboutTheSetItNamed(t *testing.T) {
	rows := candidateRows(3)
	a, asked, deletes := deleteFixture(t, "", nil)

	// Arm on one row, then check a second. The confirmation the human gave was about
	// one session; acting on two would be the pane deciding for itself.
	check(t, a, rows[0].ID)
	pressDelete(t, a)
	check(t, a, rows[1].ID)
	pressDelete(t, a)
	if *deletes != 0 {
		t.Errorf("widening the selection after arming deleted %d batches: %v", *deletes, *asked)
	}
	if got := statusOf(a); !strings.Contains(got, "2 sessions") {
		t.Errorf("re-arming on the larger set did not say so: %q", got)
	}
	// Now the second set is confirmed, and it is the two rows.
	pressDelete(t, a)
	if *deletes != 1 || len(*asked) != 2 {
		t.Errorf("confirming the new set ran %d batches over %v", *deletes, *asked)
	}
}

func TestGUIDeleteCarriesOnPastARefusalAndNamesIt(t *testing.T) {
	rows := candidateRows(3)
	held := fmt.Errorf("session is open in another mini process (pid 4242)")
	a, asked, deletes := deleteFixture(t, "", map[string]error{rows[1].ID: held})

	check(t, a, rows[0].ID)
	check(t, a, rows[1].ID)
	pressDelete(t, a)
	pressDelete(t, a)

	if *deletes != 1 || len(*asked) != 2 {
		t.Fatalf("the batch did not go through both rows: %d calls, %v", *deletes, *asked)
	}
	got := statusOf(a)
	// Named by the row the human read, not by the uuid that addressed it.
	if !strings.Contains(got, "session 1") || !strings.Contains(got, "4242") {
		t.Errorf("the refusal is not attributable:\n%s", got)
	}
	if !strings.Contains(got, "1 deleted") {
		t.Errorf("the pane did not say how much of the batch succeeded: %q", got)
	}
	// And the row that is gone leaves the list: the pane re-reads, so what is on
	// screen is what the store now holds rather than what was there when it was
	// opened. `session 0` was deleted for good; `session 1` was refused and stays.
	settle()
	if len(a.sh.picker.view.entries) != 2 {
		t.Fatalf("the pane refilled to %d rows, want the two the store still has",
			len(a.sh.picker.view.entries))
	}
	for _, e := range a.sh.picker.view.entries {
		if e.row.ID == rows[0].ID {
			t.Error("the deleted row is still on offer")
		}
	}
}

// check ticks the row with that id, the way a human does: by its checkbox.
func check(t *testing.T, a *GUI, id string) {
	t.Helper()
	p := a.sh.picker.view
	for _, e := range p.entries {
		if e.row.ID == id {
			test.Tap(e.check)
			settle()
			return
		}
	}
	t.Fatalf("no row %q in the collection pane", id)
}

// pressDelete presses whatever the pane's destructive button is currently called.
func pressDelete(t *testing.T, a *GUI) {
	t.Helper()
	b := findButtonPrefix(t, a.sh.picker.item.Content, deleteVerb)
	if b == nil {
		t.Fatal("the collection pane has no Delete button on screen")
	}
	test.Tap(b)
	settle()
}

func statusOf(a *GUI) string { return a.sh.picker.view.status.Text }
