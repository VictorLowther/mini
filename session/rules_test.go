package session

import (
	"reflect"
	"testing"
)

func TestRulesRoundTripRewriteAndCascade(t *testing.T) {
	s, _ := openStore(t)
	sess := newSession(t, s)

	if got, err := s.Rules(sess.ID); err != nil || got != nil {
		t.Fatalf("rules on a fresh session = %v, %v; want nil with no error", got, err)
	}

	want := map[string]any{
		"mode":              "yolo",
		"whitelist_actions": []any{"^git status$", "^pwd$"},
		"read_allow":        []any{"/tmp/a"},
	}
	if err := s.SaveRules(sess.ID, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Rules(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Rules() = %#v, want %#v", got, want)
	}

	// A mode switch replaces the snapshot rather than leaving two versions.
	if err := s.SaveRules(sess.ID, map[string]any{"mode": "confirm"}); err != nil {
		t.Fatal(err)
	}
	got, err = s.Rules(sess.ID)
	if err != nil || !reflect.DeepEqual(got, map[string]any{"mode": "confirm"}) {
		t.Fatalf("Rules() after rewrite = %#v, %v", got, err)
	}
	var rows int
	if err := s.db.QueryRow(`SELECT count(*) FROM session_rules WHERE session_id = ?`, sess.ID.String()).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("%d rule rows after a rewrite, want 1", rows)
	}

	// Rules belong to the session: deleting it takes the snapshot with it.
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, sess.ID.String()); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM session_rules WHERE session_id = ?`, sess.ID.String()).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("%d rule rows left after the session was deleted", rows)
	}
}

func TestRulesRefuseACorruptRow(t *testing.T) {
	s, _ := openStore(t)
	sess := newSession(t, s)
	if _, err := s.db.Exec(`INSERT INTO session_rules (session_id, rules, updated_at) VALUES (?, ?, 0)`,
		sess.ID.String(), "{not json"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Rules(sess.ID); err == nil {
		t.Fatal("a corrupt rule row decoded to an empty rule set; the gate could change without anyone asking")
	}
}
