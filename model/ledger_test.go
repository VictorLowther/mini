package model

import (
	"strings"
	"testing"
)

// TestCoerceRepairsRatherThanRejects is the regression gate for the rule that a
// bad status must never cost the session its map: zero documents that a
// rejected update "freezes the plan panel on its previous state"
// (update_plan.go:128-132), and a stale map is worse than a coerced one.
func TestCoerceRepairsRatherThanRejects(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", LedgerPending},
		{"pending", LedgerPending},
		{"in_progress", LedgerActive},
		{"IN PROGRESS", LedgerActive},
		{"doing", LedgerActive},
		{"completed", LedgerDone},
		{"finished", LedgerDone},
		{"abandoned", LedgerAbandoned},
		{"failed", LedgerAbandoned},
		{"dead end", LedgerAbandoned},
		// The word that must NOT become abandoned: in zero "blocked" means
		// "gave up" in a plan and "waiting on the user" in a goal, and one
		// document needs one meaning. Waiting is the floor's job (§2.3).
		{"blocked", LedgerPending},
		{"inventing_this", LedgerPending},
	}
	for _, c := range cases {
		l := Ledger{Items: []LedgerItem{{Content: "a step", Status: c.in}}}
		l.Coerce()
		if got := l.Items[0].Status; got != c.want {
			t.Errorf("status %q coerced to %q, want %q", c.in, got, c.want)
		}
	}
}

// TestCoerceReportsTheWordTheModelUsed: a silent repair is a map the model
// cannot learn from. The reported word is what makes the next call right.
func TestCoerceReportsTheWordTheModelUsed(t *testing.T) {
	l := Ledger{Items: []LedgerItem{{Content: "wire the client", Status: "wip-ish"}}}
	notes := l.Coerce()
	if l.Items[0].Status != LedgerPending {
		t.Fatalf("status = %q, want pending", l.Items[0].Status)
	}
	if len(notes) == 0 || !strings.Contains(notes[0], `"wip-ish"`) {
		t.Fatalf("notes = %v, want one naming the rejected status", notes)
	}
}

// TestSingleActiveKeepsTheLastClaim is the cardinality rule. It keeps the last
// rather than the first (zero's choice, update_plan.go:170-187) on the reading
// that a model holding two open items has usually finished the first and
// forgotten to tick it - and the demotion is reported, so the guess is
// correctable rather than load-bearing.
func TestSingleActiveKeepsTheLastClaim(t *testing.T) {
	l := Ledger{Items: []LedgerItem{
		{Content: "one", Status: LedgerActive},
		{Content: "two", Status: LedgerActive},
		{Content: "three", Status: LedgerActive},
	}}
	notes := l.Coerce()
	want := []string{LedgerDone, LedgerDone, LedgerActive}
	for i, it := range l.Items {
		if it.Status != want[i] {
			t.Errorf("item %d = %q, want %q", i+1, it.Status, want[i])
		}
	}
	if !contains(notes, "only one item may be active, so the earlier 2 were marked done") {
		t.Errorf("notes = %v, want the demotion reported", notes)
	}
}

func TestSingleActiveLeavesOneAlone(t *testing.T) {
	l := Ledger{Items: []LedgerItem{{Content: "one", Status: LedgerActive}}}
	if n := singleActive(l.Items); n != 0 {
		t.Fatalf("demoted %d with a single active item", n)
	}
}

// TestObjectiveSurvivesEveryModelWrite is the structural half of "clarification
// only" (§2.5, §12.2). The tool's arguments simply do not contain the
// destination, so there is no path by which a status tick rewrites it - which is
// why there is no revision counter and no approval stamp anywhere in this file.
func TestObjectiveSurvivesEveryModelWrite(t *testing.T) {
	stored := Ledger{Objective: "make the ingest job resumable", SetBy: "human",
		Condition: "restart after SIGKILL picks up at the last committed offset",
		Looked:    true}
	next, _ := stored.Apply(LedgerArgs{
		HasItems: true,
		Items:    []LedgerItem{{Content: "something else entirely", Status: LedgerDone}},
	})
	if next.Objective != stored.Objective {
		t.Errorf("objective rewritten: %q", next.Objective)
	}
	if next.SetBy != "human" {
		t.Errorf("objective authorship lost: %q", next.SetBy)
	}
	if next.Condition != stored.Condition {
		t.Errorf("condition rewritten by a call that never mentioned it: %q", next.Condition)
	}
	if !next.Looked {
		t.Error("looked cleared by a model write; the harness owns that flag")
	}
}

// TestConditionAbsentIsNotConditionCleared is the one departure from
// full-replace, and the reason for it: a model that sends a status update while
// thinking about the route should not be able to erase the destination by
// forgetting it. Absent means unchanged; "" means cleared. Both must stay
// expressible, or the field cannot be corrected once written.
func TestConditionAbsentIsNotConditionCleared(t *testing.T) {
	stored := Ledger{Condition: "tests pass on the arm64 builder"}

	kept, _ := stored.Apply(LedgerArgs{HasItems: true,
		Items: []LedgerItem{{Content: "a step", Status: LedgerActive}}})
	if kept.Condition != stored.Condition {
		t.Errorf("condition lost on a call that omitted it: %q", kept.Condition)
	}

	cleared, _ := stored.Apply(LedgerArgs{HasCond: true, Condition: ""})
	if cleared.Condition != "" {
		t.Errorf("explicit empty condition did not clear it: %q", cleared.Condition)
	}

	// And items follow the opposite rule: absent items leave the route alone,
	// because a floor-only update (the common case when stopping to ask) must
	// not clear the map.
	unchanged, _ := stored.Apply(LedgerArgs{HasFloor: true, Floor: FloorHuman})
	if len(unchanged.Items) != 0 || unchanged.Floor != FloorHuman {
		t.Errorf("floor-only write disturbed the map: %+v", unchanged)
	}
}

func TestItemsAbsentKeepsTheRoute(t *testing.T) {
	stored := Ledger{Items: []LedgerItem{{Content: "keep me", Status: LedgerPending}}}
	next, notes := stored.Apply(LedgerArgs{HasFloor: true, Floor: FloorWork})
	if len(next.Items) != 1 || next.Items[0].Content != "keep me" {
		t.Fatalf("items rewritten by a call that carried none: %+v", next.Items)
	}
	if len(notes) != 0 {
		t.Errorf("unexpected notes: %v", notes)
	}
}

func TestClearingTheRouteIsReported(t *testing.T) {
	stored := Ledger{Items: []LedgerItem{{Content: "was here", Status: LedgerDone}}}
	next, notes := stored.Apply(LedgerArgs{HasItems: true})
	if len(next.Items) != 0 {
		t.Fatalf("route not cleared: %+v", next.Items)
	}
	if !contains(notes, "the map now has no items: the route was cleared") {
		t.Errorf("clearing the route went unreported: %v", notes)
	}
}

// TestBareStringItemIsAPendingLine is permissiveness with a reason: models
// sketch routes as lists of strings, and refusing the call loses the sketch.
func TestBareStringItemIsAPendingLine(t *testing.T) {
	a := LedgerArgsOf(map[string]any{"items": []any{"reproduce it", "bisect"}})
	if !a.HasItems || len(a.Items) != 2 {
		t.Fatalf("items = %+v", a.Items)
	}
	if a.Items[0].Content != "reproduce it" || a.Items[0].Status != LedgerPending {
		t.Errorf("first item = %+v, want pending", a.Items[0])
	}
}

func TestBlankItemIsDroppedWithANote(t *testing.T) {
	l := Ledger{Items: []LedgerItem{{Content: "   ", Status: LedgerDone}, {Content: "real", Status: LedgerPending}}}
	notes := l.Coerce()
	if len(l.Items) != 1 || l.Items[0].Content != "real" {
		t.Fatalf("items = %+v", l.Items)
	}
	if !contains(notes, "dropped an item with no content") {
		t.Errorf("notes = %v", notes)
	}
}

// TestOversizeWarnsAndStillWrites: every size limit here is soft by decision
// (§2.8). Refusal would be the same mistake as refusing a bad status, and the
// hard cap is a future decision made against recorded peaks.
func TestOversizeWarnsAndStillWrites(t *testing.T) {
	l := Ledger{}
	for i := 0; i < LedgerMaxItems+3; i++ {
		l.Items = append(l.Items, LedgerItem{Content: "step", Status: LedgerPending})
	}
	notes := l.Coerce()
	if len(l.Items) != LedgerMaxItems+3 {
		t.Fatalf("items trimmed to %d; nothing may auto-trim the map", len(l.Items))
	}
	if !containsPrefix(notes, "the map holds 27 items") {
		t.Errorf("no over-item warning: %v", notes)
	}
	raw, err := l.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(l.WarnSize(raw), "|"), "KiB") && len(raw) > LedgerMaxBytes {
		t.Errorf("no over-byte warning for a %d B map", len(raw))
	}
}

func TestNoteIsFlattenedToText(t *testing.T) {
	l := Ledger{Items: []LedgerItem{{
		Content: "first", Status: LedgerDone,
		Note: "the offset lives in\n  two places"}}}
	l.Coerce()
	if got := l.Items[0].Note; got != "the offset lives in two places" {
		t.Errorf("note = %q, want a single flattened line", got)
	}
}

func TestRemainingExcludesAbandoned(t *testing.T) {
	l := Ledger{Items: []LedgerItem{
		{Content: "a", Status: LedgerDone},
		{Content: "b", Status: LedgerAbandoned},
		{Content: "c", Status: LedgerPending},
	}}
	if n := l.Remaining(); n != 1 {
		t.Errorf("Remaining() = %d, want 1: an abandoned trail is not unfinished work", n)
	}
	if !l.IsWorkPending() {
		t.Error("a pending item must read as work outstanding")
	}
}

func TestRenderCarriesTheDeadTrails(t *testing.T) {
	l := Ledger{Objective: "stop the flaky export", SetBy: "human",
		Condition: "the export suite passes three runs in a row",
		Items: []LedgerItem{
			{Content: "suspect the shared clock", Status: LedgerAbandoned,
				Note: "clock is per-process; ruled out by the pid in the trace"},
			{Content: "bound the retry window", Status: LedgerActive},
		}}
	l.Coerce()
	// Whitespace-collapsed: the render pads the status column for the human
	// reading it, and what is being pinned here is that every fact survives,
	// not how wide the column is.
	got := flat(l.Render())
	for _, want := range []string{
		"objective (human): stop the flaky export",
		"condition: the export suite passes three runs in a row",
		"[abandoned] suspect the shared clock — clock is per-process; ruled out by the pid in the trace",
		"[active] bound the retry window",
		"0/2 done",
		"1 active",
		"1 abandoned",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("render drops %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "map ") {
		t.Errorf("render omits the size readout the soft cap depends on:\n%s", got)
	}
}

// flat collapses runs of whitespace so a test can assert on what the map says
// rather than on its column widths.
func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestRenderWithoutAnObjectiveSaysSo(t *testing.T) {
	if got := (Ledger{}).Render(); !strings.Contains(got, "ask the human") {
		t.Errorf("empty map does not point at the human:\n%s", got)
	}
}

func TestFloorCoercion(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", FloorNone}, {"none", FloorNone}, {"user", FloorHuman},
		{"waiting on the user", FloorHuman}, {"jobs", FloorWork},
		{"subagent", FloorWork}, {"nonsense", FloorNone},
	}
	for _, c := range cases {
		l := Ledger{Floor: c.in}
		l.Coerce()
		if l.Floor != c.want {
			t.Errorf("floor %q coerced to %q, want %q", c.in, l.Floor, c.want)
		}
	}
}

func TestParseLedgerRoundTripAndGarbage(t *testing.T) {
	in := Ledger{Objective: "o", Condition: "c", Floor: FloorHuman,
		Items: []LedgerItem{{Content: "x", Status: LedgerActive, Note: "n"}}}
	raw, err := in.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	out, err := ParseLedger(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if out.Objective != in.Objective || out.Items[0].Note != "n" || out.Floor != FloorHuman {
		t.Errorf("round trip lost data: %+v", out)
	}
	if empty, err := ParseLedger(""); err != nil || !empty.Empty() {
		t.Errorf("an unset map must parse empty, got %+v / %v", empty, err)
	}
	if _, err := ParseLedger("{not json"); err == nil {
		t.Error("a corrupt map must be reported, not read as empty: that is a session that silently lost its place")
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

func containsPrefix(ss []string, prefix string) bool {
	for _, s := range ss {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
