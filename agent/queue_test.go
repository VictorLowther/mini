package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

func steering(text string) model.Message {
	return model.Message{
		"role":    "user",
		"content": text,
		"extra":   map[string]any{"interrupt_type": "UserSteering"},
	}
}

func countText(msgs []model.Message, want string) int {
	n := 0
	for _, m := range msgs {
		if c, _ := m["content"].(string); strings.Contains(c, want) {
			n++
		}
	}
	return n
}

// TestQueuedMessageOutlivesTheLoopThatReceivedIt is the reason the queue is a
// table. A steering line used to live in Loop.queued, so quitting between the
// keystroke and the next model call deleted it: the window had drawn a waiting card
// and the resumed transcript showed no gap, because there was nothing there to be
// missing. A job firing has never had that problem, because it is a row.
func TestQueuedMessageOutlivesTheLoopThatReceivedIt(t *testing.T) {
	m1 := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("stopping here")}}
	l1, jm, _ := newJobLoop(t, m1, &env.Local{Timeout: 5 * time.Second})
	l1.Sess = jm.Session

	l1.QueueMessage(steering("do not touch the build directory"))

	// Durable, and not yet in the history: it waits for a boundary like always.
	if n, err := jm.Session.CountPendingMessages(); err != nil || n != 1 {
		t.Fatalf("pending rows = %d (%v), want 1", n, err)
	}
	if got := countText(l1.Messages(), "do not touch"); got != 0 {
		t.Errorf("a queued message joined the history immediately (%d copies)", got)
	}

	// A second Loop over the same session is what a restarted process is: it has
	// no memory of the slice, and it still owes the model the sentence.
	m2 := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("understood, leaving it alone")}}
	l2, _, _ := newJobLoop(t, m2, &env.Local{Timeout: 5 * time.Second})
	l2.Sess = jm.Session
	if _, err := run(t, l2, "carry on"); err != nil {
		t.Fatal(err)
	}
	if got := countText(l2.Messages(), "do not touch the build directory"); got != 1 {
		t.Errorf("the resumed run carries it %d times, want exactly once", got)
	}
	if n, _ := jm.Session.CountPendingMessages(); n != 0 {
		t.Errorf("%d rows still owed after delivery; the claim never ran", n)
	}
	// And it arrived where steering is useful: before the model answered, not
	// after. A message that lands behind the turn it was meant to change is a
	// message about the last turn.
	firstAssistant, queued := -1, -1
	for i, msg := range l2.Messages() {
		if role, _ := msg["role"].(string); role == "assistant" && firstAssistant < 0 {
			firstAssistant = i
		}
		if c, _ := msg["content"].(string); strings.Contains(c, "do not touch") && queued < 0 {
			queued = i
		}
	}
	if queued > firstAssistant {
		t.Errorf("steering arrived after the model had answered: queued %d, first assistant %d",
			queued, firstAssistant)
	}
}

// TestGoalNoticeOutlivesTheProcessThatArmedIt closes the gap the in-memory flag
// left: a destination named from the window, and then the window closed, still has
// to be read before the next turn is worth anything.
func TestGoalNoticeOutlivesTheProcessThatArmedIt(t *testing.T) {
	m1 := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("ok")}}
	l1, jm, _ := newJobLoop(t, m1, &env.Local{Timeout: 5 * time.Second})
	l1.Sess = jm.Session
	if err := l1.SetGoal("make the nightly report reproducible"); err != nil {
		t.Fatal(err)
	}
	if n, err := jm.Session.CountPendingMessages(); err != nil || n != 1 {
		t.Fatalf("arming the notice left %d rows (%v), want 1", n, err)
	}

	m2 := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("read it, carrying on")}}
	l2, _, _ := newJobLoop(t, m2, &env.Local{Timeout: 5 * time.Second})
	l2.Sess = jm.Session
	if _, err := run(t, l2, "carry on"); err != nil {
		t.Fatal(err)
	}
	if got := len(goalNoticeOf(l2.Messages())); got != 1 {
		t.Fatalf("the restarted session was told about the destination %d times, want once", got)
	}
	// The window's goal is still the map's destination, and the notice is what
	// pointed at it rather than a copy of it.
	back, err := jm.Session.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if back.Objective != "make the nightly report reproducible" {
		t.Errorf("the destination did not survive either: %q", back.Objective)
	}
}

// TestTwoGoalEditsAcrossTwoProcessesAreOneNotice checks that supersede works on a
// real queue: the newest edit is the only one the next turn has to be told about.
func TestTwoGoalEditsAcrossTwoProcessesAreOneNotice(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("ok")}}
	l, jm, _ := newJobLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Sess = jm.Session
	for _, g := range []string{"first", "actually, second"} {
		if err := l.SetGoal(g); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := jm.Session.CountPendingMessages(); n != 1 {
		t.Errorf("%d notices queued for two edits, want 1", n)
	}
	// Steering is not superseded, because two human lines are two instructions.
	l.QueueMessage(steering("and do not restart the service"))
	l.QueueMessage(steering("also, keep the log"))
	if n, _ := jm.Session.CountPendingMessages(); n != 3 {
		t.Errorf("%d rows after two steering lines, want the notice plus both", n)
	}
}
