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

	p.do(func() {
		p.v.setPrefill(&model.Prefill{Live: 137000, Expected: 524000, Elapsed: 41 * time.Second})
	})
	if !p.v.prefill.Visible() {
		t.Fatal("a prefill the server reported counts for drew nothing")
	}
	if got, want := p.v.prefill.Text, "prefilling 137k/524k tok (26%) · 41s"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}

	// A server that forwards no counts (a non-sushi endpoint, or a step still
	// queued) still gets the one thing that separates work from a hang.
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
