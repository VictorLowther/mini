package model

import (
	"strings"
	"testing"
	"unicode/utf8"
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

// A condition cut at the byte bound must not leave half a rune in the map the
// model reads back. The Japanese rune here straddles the bound; the cut backs
// off to its start instead.
func TestCoerceTruncatesConditionAtRuneBoundary(t *testing.T) {
	l := Ledger{Condition: strings.Repeat("a", LedgerMaxCondition-1) + "日本語" + "tail"}
	notes := l.Coerce()
	want := strings.Repeat("a", LedgerMaxCondition-1)
	if l.Condition != want {
		t.Errorf("condition is %d bytes, want %d bytes ending at a rune start",
			len(l.Condition), len(want))
	}
	if !utf8.ValidString(l.Condition) {
		t.Error("Coerce left an invalid UTF-8 condition")
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "condition truncated") {
		t.Errorf("notes = %v, want the truncation reported", notes)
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

// TestObjectiveSurvivesEveryModelWrite is the half of §2.5 that did not change: a
// call that never mentions the destination cannot move it. It used to be true by
// construction - the arguments had no objective field at all - and is true by the
// absent-means-unchanged rule now, which is the same protection against a status
// tick rewriting what the session is for.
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

// TestModelSetsTheObjectiveOnce is the amended §2.5: writable at creation,
// immutable after. First-write-wins is what lets a session whose human never named
// a goal still hold one, and the lock is what stops the destination drifting.
func TestModelSetsTheObjectiveOnce(t *testing.T) {
	next, notes := Ledger{}.Apply(LedgerArgs{
		HasObjective: true, Objective: "make the ingest job resumable",
	})
	if next.Objective != "make the ingest job resumable" {
		t.Fatalf("an unset map refused its first objective: %q / %v", next.Objective, notes)
	}
	if next.SetBy != SetByModel {
		t.Errorf("a model-written objective was attributed to %q", next.SetBy)
	}
	if len(notes) != 0 {
		t.Errorf("a clean creation write was reported as a repair: %v", notes)
	}

	settled := Ledger{Objective: "make the ingest job resumable", SetBy: SetByModel}
	again, notes := settled.Apply(LedgerArgs{
		HasObjective: true, Objective: "make it faster instead",
		HasItems: true, Items: []LedgerItem{{Content: "a step", Status: LedgerActive}},
	})
	if again.Objective != settled.Objective || again.SetBy != SetByModel {
		t.Errorf("the destination was amended: %q / %q", again.Objective, again.SetBy)
	}
	// The refusal is about the objective and nothing else: dropping the route
	// with it would punish the map for a mistake in one field.
	if len(again.Items) != 1 {
		t.Errorf("refusing the objective lost the route: %+v", again.Items)
	}
	if len(notes) == 0 {
		t.Error("an amended objective was refused silently; the model has to be told the field is closed")
	}
}

// TestHumanObjectiveOutranksTheModel's is the asymmetry that makes the reversal
// safe: whoever wrote the destination keeps it, and the human's write - --goal or
// Session > Set goal - always occupies the slot before the model's first call.
func TestHumanObjectiveOutranksTheModel(t *testing.T) {
	stored := Ledger{Objective: "stop the nightly export from timing out", SetBy: SetByHuman}
	next, notes := stored.Apply(LedgerArgs{HasObjective: true, Objective: "rewrite it shorter"})
	if next.Objective != stored.Objective {
		t.Errorf("a model write replaced the human's destination: %q", next.Objective)
	}
	if next.SetBy != SetByHuman {
		t.Errorf("authorship was overwritten: %q", next.SetBy)
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "already set (stop the nightly export") {
		t.Errorf("the refusal did not quote what won: %v", notes)
	}
}

func TestEmptyObjectiveDoesNotClearTheDestination(t *testing.T) {
	stored := Ledger{Objective: "make it resumable", SetBy: SetByModel}
	next, notes := stored.Apply(LedgerArgs{HasObjective: true, Objective: "   "})
	if next.Objective != "make it resumable" {
		t.Errorf("a blank objective cleared the destination: %q", next.Objective)
	}
	if len(notes) == 0 {
		t.Error("clearing is the human's act; the model has to be told it did not happen")
	}
	// And on an unset map a blank objective is still not a destination.
	blank, _ := Ledger{}.Apply(LedgerArgs{HasObjective: true, Objective: ""})
	if blank.Objective != "" || blank.SetBy != "" {
		t.Errorf("an empty write locked the field around nothing: %+v", blank)
	}
}

func TestOversizeObjectiveIsRefusedNotTruncated(t *testing.T) {
	long := strings.Repeat("x", LedgerMaxObjective+10)
	next, notes := Ledger{}.Apply(LedgerArgs{HasObjective: true, Objective: long})
	if next.Objective != "" {
		t.Errorf("an over-long destination was stored anyway (%d chars)", len(next.Objective))
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "over the") {
		t.Errorf("the refusal did not name the limit: %v", notes)
	}
	// Coerce no longer cuts an objective either: §2.5 forbids half a
	// destination, and a stored one is reported rather than rewritten.
	stored := Ledger{Objective: long}
	coerced := stored
	coerced.Coerce()
	if len(coerced.Objective) != len(long) {
		t.Error("Coerce truncated the destination, which §2.5 forbids")
	}
}

// TestLedgerSchemaAdvertisesTheObjective is the one-home rule applied here: the
// one-shot constraint is enforced in Apply, so the schema has to say so - a field
// the model is told about in prose that the code contradicts is worse than a field
// it was never offered.
func TestLedgerSchemaAdvertisesTheObjective(t *testing.T) {
	fn, _ := LEDGER_TOOL["function"].(map[string]any)
	params, _ := fn["parameters"].(map[string]any)
	props, _ := params["properties"].(map[string]any)
	obj, ok := props["objective"].(map[string]any)
	if !ok {
		t.Fatal("the ledger tool offers no objective field, so §2.5's reversal is not live")
	}
	desc, _ := obj["description"].(string)
	for _, want := range []string{"only", "once", "refused"} {
		if !strings.Contains(desc, want) {
			t.Errorf("the objective's description never says it is %q: %s", want, desc)
		}
	}
	// `looked` is still unreachable: a check the model can mark done is a claim.
	if _, bad := props["looked"]; bad {
		t.Error("the schema offers `looked`, which the harness owns")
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

// TestLongNotesAreStoredWhole is the rule the truncating Coerce used to break:
// ledger text belongs to the session, and a note trimmed to fit a target is the
// fact lost - section 4.2 exists because the note is what makes a done line worth
// carrying through a rebuild.
func TestLongNotesAreStoredWhole(t *testing.T) {
	long := strings.Repeat("offsets are per-partition, not shared across the broker. ", 19) +
		"And the ones already committed cannot be replayed"
	l := Ledger{Items: []LedgerItem{{Content: "rule out the offset store",
		Status: LedgerAbandoned, Note: long}}}
	notes := l.Coerce()
	if got := l.Items[0].Note; got != long {
		t.Errorf("the tool trimmed a note from %d to %d characters; ledger text is not the harness's to cut",
			len(long), len(got))
	}
	// The target still earns its keep as a warning, which is the difference
	// between a soft cap and a silent one.
	if len(notes) == 0 || !strings.Contains(notes[0], "stored whole") {
		t.Errorf("an over-long note was stored without a word to the model: %v", notes)
	}
	// A note inside the target is not noise.
	quiet := Ledger{Items: []LedgerItem{{Content: "x", Status: LedgerDone, Note: "kept"}}}
	if got := quiet.Coerce(); len(got) != 0 {
		t.Errorf("a note inside the target was reported as a repair: %v", got)
	}
}

// TestLongContentIsStoredWhole is the other half of not trimming ledger text.
// The note cap had a target to warn against; the content cap had nothing behind it
// in the design at all, which is the whole reason it is gone rather than softened.
func TestLongContentIsStoredWhole(t *testing.T) {
	long := "rebuild the offset store so that a restart resumes mid-partition " +
		"without replaying the compacted log, which means the checkpoint has to " +
		"carry the segment id as well as the position"
	l := Ledger{Items: []LedgerItem{{Content: long, Status: LedgerDone}}}
	if notes := l.Coerce(); len(notes) != 0 {
		t.Errorf("a long route line was reported as a repair: %v", notes)
	}
	if l.Items[0].Content != long {
		t.Errorf("the tool trimmed a route line from %d to %d characters", len(long), len(l.Items[0].Content))
	}
	// Whitespace still folds, because the render is a table.
	flowed := Ledger{Items: []LedgerItem{{Content: "rule out  the\nshard path", Status: LedgerAbandoned}}}
	flowed.Coerce()
	if got := flowed.Items[0].Content; got != "rule out the shard path" {
		t.Errorf("content = %q, want the words folded onto one row", got)
	}
	// And a blank line is still dropped rather than stored as an empty row.
	blank := Ledger{Items: []LedgerItem{{Content: "   \n  ", Status: LedgerDone}, {Content: "real", Status: LedgerPending}}}
	notes := blank.Coerce()
	if len(blank.Items) != 1 || blank.Items[0].Content != "real" {
		t.Errorf("a blank item was kept: %+v", blank.Items)
	}
	if len(notes) == 0 {
		t.Error("dropping a blank item went unreported")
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

// TestSummaryWhenDropsTheStaleFloor is the display rule: a session mid-step is not a
// session waiting on the human, and a rail that says otherwise stops being believed.
// Summary keeps the clause because it is what the model is shown - the model owns the
// declaration and needs to see it standing in order to correct it.
func TestSummaryWhenDropsTheStaleFloor(t *testing.T) {
	l := Ledger{
		Items: []LedgerItem{{Content: "await the answer", Status: LedgerPending}},
		Floor: FloorHuman,
	}
	if got := l.Summary(); !strings.Contains(got, "waiting on the human") {
		t.Errorf("the observation dropped the model's own declaration: %q", got)
	}
	if got := l.SummaryWhen(true); strings.Contains(got, "waiting") {
		t.Errorf("a running turn still reports a wait: %q", got)
	}
	if got := l.SummaryWhen(false); !strings.Contains(got, "waiting on the human") {
		t.Errorf("an idle session lost the floor: %q", got)
	}
	// The parts that are true either way stay put.
	for _, got := range []string{l.Summary(), l.SummaryWhen(true)} {
		if !strings.Contains(got, "1/1 done") && !strings.Contains(got, "1 pending") {
			t.Errorf("counts missing from %q", got)
		}
	}
}

// TestLedgerSchemaAdvertisesTheReset is the one-home rule for the reset: the
// parser accepts {} and Apply clears the map, so the schema cannot keep
// demanding items or leave the gesture undocumented.
func TestLedgerSchemaAdvertisesTheReset(t *testing.T) {
	fn, _ := LEDGER_TOOL["function"].(map[string]any)
	desc, _ := fn["description"].(string)
	if !strings.Contains(desc, "{}") || !strings.Contains(desc, "reset") {
		t.Errorf("the ledger description never names the empty-object reset: %s", desc)
	}
	params, _ := fn["parameters"].(map[string]any)
	if req, ok := params["required"].([]string); ok {
		for _, name := range req {
			if name == "items" {
				t.Error("the schema still requires items on every call, so {} cannot be sent")
			}
		}
	}
}

// TestResetIsOnlyTheEmptyObject pins the gesture at the argument boundary:
// a call that merely omits keys is not a reset, and a reset clears the fields
// that a normal write cannot reach.
func TestResetIsOnlyTheEmptyObject(t *testing.T) {
	if !LedgerArgsOf(map[string]any{}).Reset {
		t.Error("an empty argument object did not ask for a reset")
	}
	for _, args := range []map[string]any{
		{"items": []any{}},
		{"condition": ""},
		{"floor": FloorNone},
		{"objective": "a destination"},
	} {
		if LedgerArgsOf(args).Reset {
			t.Errorf("%v was read as a reset", args)
		}
	}
	full := Ledger{
		Objective: "the old destination", SetBy: SetByHuman, Condition: "the old condition",
		Items: []LedgerItem{{Content: "old step", Status: LedgerDone}},
		Floor: FloorHuman, Looked: true,
	}
	got, notes := full.Apply(LedgerArgs{Reset: true})
	if !got.Empty() || got.Objective != "" || got.SetBy != "" || got.Condition != "" ||
		got.Floor != "" || got.Looked {
		t.Errorf("reset left fields behind: %+v", got)
	}
	if !strings.Contains(strings.Join(notes, " "), "reset") {
		t.Errorf("the reset was not reported: %v", notes)
	}
}
