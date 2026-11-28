package session

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/VictorLowther/mini/model"
)

// TestSkillUsageSurvivesCollection is the reason this table exists.
//
// The first implementation answered "was this skill read?" by trawling tool_calls, and
// tool_calls belong to a session tree: the collector deletes them once a project has been
// idle past gc.idle_days. So a skill read three weeks ago was indistinguishable from one
// never read, and with the shipped defaults - 15-day collection inside a 90-day disuse
// window - the sweep archived working skills under a notice claiming they had gone
// unused. Aging one subsystem off another subsystem's retention policy is the mismatch,
// and this test is the property that makes it impossible to reintroduce quietly: after
// the collector has taken every session and every tool call, the skill's use record is
// still there.
//
// Red if: skill_usage gains a foreign key to sessions, or the collector learns to clear
// it.
func TestSkillUsageSurvivesCollection(t *testing.T) {
	st, _ := openStore(t)
	sess := newSession(t, st)
	dir := "/state/skills-learned/keepme"
	at := time.Now().Add(-21 * 24 * time.Hour)
	if err := sess.RecordSkillUse(dir, "keepme", "learned", at); err != nil {
		t.Fatal(err)
	}
	// Real rows to collect: the session has recorded calls, so a cascade has
	// something to take and the survival below means something.
	seq, err := sess.RecordMessage(model.Message{"role": "assistant", "content": "work",
		"extra": map[string]any{"actions": []model.Action{{Command: "echo hi"}}}})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	msg := mustMsg(t, sess, seq)
	for i := 0; i < 3; i++ {
		if _, err := sess.OpenToolCall(msg, i, model.Action{Command: "echo hi"}); err != nil {
			t.Fatalf("open call: %v", err)
		}
	}
	used, err := st.SkillUses("")
	if err != nil {
		t.Fatal(err)
	}
	if len(used) != 1 || used[0].Dir != dir || used[0].Uses != 1 {
		t.Fatalf("recorded use = %+v", used)
	}

	// Collect everything, hard: idle for no time at all, keep none. This is the
	// configuration that destroys the evidence in the trawl design.
	plan, err := st.RunGC(GCConfig{Keep: 0, IdleDays: 0}, nil)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(plan.Sweep) == 0 {
		t.Fatal("the collector took nothing, so this test proves nothing about survival")
	}
	if _, err := st.Get(sess.Row.ID); err == nil {
		t.Error("the session survived the collection; the fixture is not testing what it claims")
	}

	used, err = st.SkillUses("")
	if err != nil {
		t.Fatal(err)
	}
	if len(used) != 1 || used[0].Dir != dir {
		t.Fatalf("the use record was collected with the session: %+v", used)
	}
}

// TestRecordSkillUseKeepsTheNewestTimestamp covers the upsert: one row per skill, the
// newest read winning, and the counter accumulating. Aging reads last_used and nothing
// else, so a monotonic regression here (an old read overwriting a new one) would archive
// a live skill while the table looks populated.
func TestRecordSkillUseKeepsTheNewestTimestamp(t *testing.T) {
	st, _ := openStore(t)
	sess := newSession(t, st)
	dir := "/state/skills-learned/one"
	old := time.Now().Add(-10 * time.Minute)
	fresh := time.Now()

	for _, at := range []time.Time{old, fresh, old} {
		if err := sess.RecordSkillUse(dir, "one", "learned", at); err != nil {
			t.Fatal(err)
		}
	}
	uses, err := st.SkillUses("")
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 1 {
		t.Fatalf("%d rows for one directory, want one: %+v", len(uses), uses)
	}
	if !uses[0].LastUsed.After(old) {
		t.Errorf("last_used = %v; an older read overwrote a newer one", uses[0].LastUsed)
	}
	if uses[0].Uses != 3 {
		t.Errorf("uses = %d, want 3", uses[0].Uses)
	}
}

// TestSkillUsesDoesNotInventRows keeps the empty case honest: an empty map and a nil map
// mean different things to the sweep, and a query that returned a row for a directory
// nobody opened would keep a dead skill advertised forever.
func TestSkillUsesDoesNotInventRows(t *testing.T) {
	st, _ := openStore(t)
	uses, err := st.SkillUses("/no-such-project")
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 0 {
		t.Fatalf("%d rows from an empty table: %+v", len(uses), uses)
	}
}

// TestForgetSkillUsageIsExact guards the one destructive call on this table. It is given
// directories the caller has confirmed absent, and a prefix or pattern here would delete
// the evidence for a skill that still exists - the same false miss, arrived at from the
// other side.
func TestForgetSkillUsageIsExact(t *testing.T) {
	st, _ := openStore(t)
	sess := newSession(t, st)
	keep := "/state/skills-learned/go"
	gone := "/state/skills-learned/golang"
	for _, d := range []string{keep, gone} {
		if err := sess.RecordSkillUse(d, filepath.Base(d), "learned", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// Forget the SHORTER directory. A LIKE or a prefix here would take the other one
	// with it, which is the same boundary IsSkillPath and SkillForPath state: /go is a
	// literal prefix of /golang. Deleting a live skill's evidence is the false miss
	// again, arrived at from the cleanup side, and it is the reason this takes a list
	// of confirmed-absent paths rather than a root to clear.
	if err := st.ForgetSkillUsage([]string{keep}); err != nil {
		t.Fatal(err)
	}
	uses, err := st.SkillUses("")
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 1 || uses[0].Dir != gone {
		t.Fatalf("want only %q left, got %+v", gone, uses)
	}
	// And forgetting something never recorded is not an error: the sweep may call it
	// for every skill that has left the disk, including ones that predate the table.
	if err := st.ForgetSkillUsage([]string{"/never/heard/of"}); err != nil {
		t.Errorf("forgetting an unknown directory failed: %v", err)
	}
}
