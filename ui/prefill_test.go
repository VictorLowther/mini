package ui

// The line between the footer and the input box that says the model call in flight
// is still alive. What it must never do is be the only thing the window says, and
// what it must never do is stay up after the wait ended.

import (
	"testing"
	"time"

	"github.com/VictorLowther/mini/model"
)

func TestPrefillLineReportsTheWaitThenClearsIt(t *testing.T) {
	p := newGUIForTest(t, newConfig("yolo"), newTestLoop())

	// The one form the watcher can produce today. setPrefill still draws counts
	// when something hands it a Prefill with them, but nothing does: the gauges are
	// server-wide and cannot be tied to the request asking, so the read is commented
	// out and this line is elapsed-only (model/prefill.go,
	// TODO(prefill-provenance)). Testing the counts branch here would only prove
	// that a code path no caller reaches still formats a string.
	p.do(func() { p.v.setPrefill(&model.Prefill{Elapsed: 12 * time.Second}) })
	if got, want := p.v.prefill.Text, "waiting for the model · 12s"; got != want {
		t.Errorf("elapsed-only text = %q, want %q", got, want)
	}

	// And the wait is over: the row goes away rather than sitting there frozen at
	// its last percentage, which is the difference between a cue and a lie.
	p.do(func() { p.v.setPrefill(nil) })
	if p.v.prefill.Visible() {
		t.Error("the line outlived the wait it was reporting")
	}
}
