package session

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/VictorLowther/mini/model"
)

// The pending queue is the human's words that the loop has been handed but has
// not taken. It deliberately mirrors job_events rather than inventing a second
// shape: a firing and a steering line are both "something the next model call is
// owed", both are claimed only once delivered, and both have to outlive the
// process that incurred them.
//
// The table replaces what used to be Loop.queued, an in-memory slice. A message
// typed while a command was running was drawn as a waiting card and lived only in
// that Loop: quit before the next Query and the text was gone, with nothing in the
// resumed transcript to show it had ever existed.

// QueuePendingMessage records one message the loop will be told at its next
// boundary. supersede names a group whose earlier undelivered rows this message
// replaces; an empty group queues behind what is already waiting.
//
// The delete and the insert share a transaction so that the replacement is one
// step: two goal edits in a row must never leave two notices in the queue, and a
// delete that committed without its insert would leave the human with none.
func (s *Session) QueuePendingMessage(m model.Message, supersede string) (int64, error) {
	role, _ := m["role"].(string)
	if role == "" {
		role = "user"
	}
	content, _ := m["content"].(string)
	extraJSON := ""
	if extra, ok := m["extra"]; ok {
		b, err := json.Marshal(extra)
		if err != nil {
			return 0, fmt.Errorf("session store: marshal pending extra: %w", err)
		}
		extraJSON = string(b)
	}
	now := time.Now().UnixMilli()

	tx, err := s.store.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("session store: begin queue: %w", err)
	}
	defer tx.Rollback()

	if supersede != "" {
		if _, err := tx.Exec(`DELETE FROM pending_messages
 WHERE session_id = ? AND supersede = ? AND delivered_at IS NULL`,
			s.ID.String(), supersede); err != nil {
			return 0, fmt.Errorf("session store: supersede pending: %w", err)
		}
	}
	var id int64
	err = tx.QueryRow(`INSERT INTO pending_messages (session_id, role, content, extra, supersede, queued_at)
VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
		s.ID.String(), role, content, extraJSON, supersede, now).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("session store: queue message: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("session store: commit queue: %w", err)
	}
	return id, nil
}

// PendingMessages returns what the loop is owed, oldest first, and the ids the
// caller must claim once the text has reached turns. id is the rowid, so arrival
// order and insertion order cannot disagree - which is the whole reason the queue
// can be drained by a different process than the one that filled it.
func (s *Session) PendingMessages(limit int) ([]model.Message, []int64, error) {
	if limit <= 0 {
		limit = 64
	}
	rows, err := s.store.db.Query(`SELECT id, role, content, extra FROM pending_messages
 WHERE session_id = ? AND delivered_at IS NULL ORDER BY id LIMIT ?`, s.ID.String(), limit)
	if err != nil {
		return nil, nil, fmt.Errorf("session store: pending messages: %w", err)
	}
	defer rows.Close()

	var msgs []model.Message
	var ids []int64
	for rows.Next() {
		var (
			id        int64
			role      string
			content   string
			extraJSON string
		)
		if err := rows.Scan(&id, &role, &content, &extraJSON); err != nil {
			return nil, nil, fmt.Errorf("session store: scan pending message: %w", err)
		}
		m := model.Message{"role": role, "content": content}
		if extraJSON != "" && extraJSON != "null" {
			var extra map[string]any
			if err := json.Unmarshal([]byte(extraJSON), &extra); err != nil {
				// A row the harness cannot decode is not a reason to stop the run,
				// but the text still has to reach the model: drop the card data and
				// say so in the transcript rather than dropping the message.
				m["content"] = content + "\n\n(the harness could not read this message's metadata: " + err.Error() + ")"
			} else if len(extra) > 0 {
				m["extra"] = extra
			}
		}
		msgs = append(msgs, m)
		ids = append(ids, id)
	}
	return msgs, ids, rows.Err()
}

// MarkPendingDelivered retires rows after they have been written into turns. It
// runs after the record, never before, so the failure mode is a replayed message
// rather than a lost one; a caller that claims first can lose a human's words to a
// crash in the middle.
func (s *Session) MarkPendingDelivered(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	var args []any
	ph := ""
	for i, id := range ids {
		if i > 0 {
			ph += ","
		}
		ph += "?"
		args = append(args, id)
	}
	_, err := s.store.db.Exec(`UPDATE pending_messages SET delivered_at = ?
 WHERE session_id = ? AND id IN (`+ph+`) AND delivered_at IS NULL`,
		append([]any{time.Now().UnixMilli(), s.ID.String()}, args...)...)
	if err != nil {
		return fmt.Errorf("session store: mark pending delivered: %w", err)
	}
	return nil
}

// CountPendingMessages is how many the loop still owes. It exists for the front
// ends and the tests: the waiting region of a transcript can be rebuilt from the
// queue after a restart, and a resumed session should not look like nobody said
// anything.
func (s *Session) CountPendingMessages() (int, error) {
	var n int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM pending_messages
 WHERE session_id = ? AND delivered_at IS NULL`, s.ID.String()).Scan(&n); err != nil {
		return 0, fmt.Errorf("session store: count pending: %w", err)
	}
	return n, nil
}
