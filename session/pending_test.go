package session

import (
	"path/filepath"
	"testing"

	"github.com/VictorLowther/mini/model"
)

func queueMessage(t *testing.T, s *Session, text, kind, group string) int64 {
	t.Helper()
	id, err := s.QueuePendingMessage(model.Message{
		"role": "user", "content": text,
		"extra": map[string]any{"interrupt_type": kind},
	}, group)
	if err != nil {
		t.Fatalf("queue %q: %v", text, err)
	}
	return id
}

// TestPendingQueueIsFIFOAndClaimsOnce is the queue's whole contract: rows come
// back in the order they were written, a claim retires them, and a second claim of
// the same ids changes nothing - which is what lets a crash between recording the
// turn and claiming the row cost a replay rather than a loss.
func TestPendingQueueIsFIFOAndClaimsOnce(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)
	if n, err := s.CountPendingMessages(); err != nil || n != 0 {
		t.Fatalf("a fresh session owes %d messages (%v)", n, err)
	}

	queueMessage(t, s, "first", "UserSteering", "")
	queueMessage(t, s, "second", "UserSteering", "")

	msgs, ids, err := s.PendingMessages(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0]["content"] != "first" || msgs[1]["content"] != "second" {
		t.Fatalf("queue order is not arrival order: %+v", msgs)
	}
	// The card metadata has to survive the round trip, or a resumed session
	// cannot tell a steering line from a harness notice and draws both wrong.
	extra, _ := msgs[0]["extra"].(map[string]any)
	if extra["interrupt_type"] != "UserSteering" {
		t.Errorf("extra did not survive the queue: %+v", msgs[0]["extra"])
	}

	if err := s.MarkPendingDelivered(ids); err != nil {
		t.Fatal(err)
	}
	if left, _, _ := s.PendingMessages(0); len(left) != 0 {
		t.Errorf("%d rows were re-offered after being claimed", len(left))
	}
	if err := s.MarkPendingDelivered(ids); err != nil {
		t.Errorf("re-claiming delivered rows failed: %v", err)
	}
}

// TestPendingLimitLeavesTheRestOwed is the bound: a drain takes what one boundary
// can carry and the remainder stays a debt, never a drop.
func TestPendingLimitLeavesTheRestOwed(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)
	for _, text := range []string{"one", "two", "three"} {
		queueMessage(t, s, text, "UserSteering", "")
	}
	msgs, ids, err := s.PendingMessages(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0]["content"] != "one" {
		t.Fatalf("limit returned %+v", msgs)
	}
	if err := s.MarkPendingDelivered(ids); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountPendingMessages(); n != 1 {
		t.Errorf("%d rows left after a bounded drain, want the third still owed", n)
	}
}

// TestPendingSupersedeReplacesOnlyItsGroup is the goal notice's rule: the message
// says only that the map moved, so the newest edit is the only one worth
// delivering. A human's two steering lines are two things to read and must never
// replace each other.
func TestPendingSupersedeReplacesOnlyItsGroup(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)
	queueMessage(t, s, "do not touch the build directory", "UserSteering", "")
	queueMessage(t, s, "notice: first goal", "GoalUpdate", "goal")
	queueMessage(t, s, "notice: latest goal", "GoalUpdate", "goal")

	msgs, _, err := s.PendingMessages(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("queue holds %d rows, want the steering line plus one notice: %+v", len(msgs), msgs)
	}
	if msgs[0]["content"] != "do not touch the build directory" {
		t.Errorf("superseding disturbed the unrelated row: %v", msgs[0]["content"])
	}
	if msgs[1]["content"] != "notice: latest goal" {
		t.Errorf("the surviving notice is the stale one: %v", msgs[1]["content"])
	}
	// A delivered notice is history; the next arm cannot delete it.
	if _, ids, _ := s.PendingMessages(0); len(ids) > 0 {
		if err := s.MarkPendingDelivered(ids); err != nil {
			t.Fatal(err)
		}
	}
	queueMessage(t, s, "notice: after delivery", "GoalUpdate", "goal")
	if n, _ := s.CountPendingMessages(); n != 1 {
		t.Errorf("%d rows after superseding an undelivered one, want 1", n)
	}
	stored, _, _ := s.PendingMessages(0)
	if len(stored) == 0 || stored[0]["content"] != "notice: after delivery" {
		t.Error("supersede reached past the delivered row and deleted history")
	}
}

// TestPendingRowsLeaveWithTheSession holds the cascade: gc deletes a session tree,
// and an undelivered message must not outlive the conversation it belongs to.
func TestPendingRowsLeaveWithTheSession(t *testing.T) {
	st, _ := openStore(t)
	s := newSession(t, st)
	queueMessage(t, s, "orphan me", "UserSteering", "")
	if _, err := st.db.Exec(`DELETE FROM sessions WHERE id = ?`, s.ID.String()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRow(`SELECT count(*) FROM pending_messages`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d pending rows survived their session; the cascade is missing", n)
	}
}

// TestPendingSurvivesReopeningTheStore is the property the in-memory slice never
// had: a queue written by one handle is read by another, which is the whole
// difference between a debt and a lost message.
func TestPendingSurvivesReopeningTheStore(t *testing.T) {
	st, dir := openStore(t)
	s := newSession(t, st)
	queueMessage(t, s, "typed while the command ran", "UserSteering", "")
	st.Close()

	reopened, err := Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	rs, err := reopened.Get(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	msgs, ids, err := rs.PendingMessages(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || len(ids) != 1 || msgs[0]["content"] != "typed while the command ran" {
		t.Fatalf("the queue did not survive reopening: %+v", msgs)
	}
}
