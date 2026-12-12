package agent

import (
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
	"uuid"
)

// ledgerLoop builds a loop wired to a real session row, which is the only way to
// test the map: its whole purpose is to be stored, re-read, and survive.
// ledgerLoop is a session with a store and nothing else. It seeds no
// destination, because loadLedger seeds none: a test that needs a goal says so,
// through the tool - which gets one shot - or through SetGoal, which is the
// human's write.
func ledgerLoop(t *testing.T, origin string) (*Loop, *session.Session) {
	t.Helper()
	return ledgerLoopKind(t, origin, session.KindTop)
}

// ledgerLoopKind is the same session with a chosen row kind, for the behaviour that
// differs by it - the look-back, which is a question for a session that can resume work
// and not for one whose final turn is its deliverable.
func ledgerLoopKind(t *testing.T, origin, kind string) (*Loop, *session.Session) {
	t.Helper()
	st, _ := openParallelStore(t)
	t.Cleanup(func() { st.Close() })
	sess, err := st.Create(session.Row{
		ID: uuid.NewV7(), Kind: kind, Workdir: t.TempDir(),
		Project: "test", ModelName: "test-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := config.Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	cfg := ConfigFromMap(config.Sub(merged, "agent"))
	cfg.OutputPath = ""
	l := &Loop{
		Cfg: cfg, Model: &model.Deterministic{}, Recorder: sess, Sess: sess,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Origin: origin,
	}
	l.loadLedger()
	return l, sess
}

func ledgerAction(args map[string]any) model.Action {
	return model.Action{Tool: model.ToolLedger, Args: args}
}

// TestLedgerWriteIsStoredAndEchoedWhole is the tool's whole contract: the map
// comes back as the observation, because the echo is the read-back path - mini
// does not re-inject per turn, and codex's 12-byte "Plan updated" beside a full
// list for the human is the failure this avoids (docs/polya-rewrite.md §1.5).
func TestLedgerWriteIsStoredAndEchoedWhole(t *testing.T) {
	l, sess := ledgerLoop(t, "")

	res := l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "make the ingest job resumable",
		"condition": "a restart resumes at the last committed offset",
		"items": []any{
			map[string]any{"content": "rule out the offset store", "status": "abandoned",
				"note": "offsets are per-partition"},
			map[string]any{"content": "checkpoint before commit", "status": "in_progress"},
		},
		"floor": "work",
	}))
	if res.ReturnCode != 0 {
		t.Fatalf("ledger call failed: %s %s", res.View, res.ExceptionInfo)
	}
	for _, want := range []string{
		"objective (model): make the ingest job resumable",
		"condition: a restart resumes at the last committed offset",
		"[abandoned] rule out the offset store",
		"offsets are per-partition",
		"[active] checkpoint before commit", // coerced from in_progress
		"waiting on running work",
	} {
		if !strings.Contains(flatMap(res.View), want) {
			t.Errorf("observation drops %q:\n%s", want, res.View)
		}
	}
	if res.Extra[model.LedgerCardKey] == nil || res.Extra[model.LedgerCardKey] == "" {
		t.Error("no card line recorded; the collapsed card would render the whole body")
	}
	// Stored, not just returned.
	back, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Items) != 2 || back.Floor != model.FloorWork {
		t.Errorf("map not persisted: %+v", back)
	}
	// And self-contained: no result file was opened for it.
	if res.OutputPath != "" {
		t.Errorf("the map wrote a result file (%s) to hold bytes the process already had", res.OutputPath)
	}
}

// TestLedgerObjectiveIsWritableOnceAndThenImmutable is the amended rule (§2.5)
// in one test. The destination is writable, so a session whose human never named
// one can still hold it; and writable exactly once, so that the cheapest way out of
// a hard loop - re-scoping the goal - is still not available through the map.
// Enforcement moved from the absence of a field into Apply.
func TestLedgerObjectiveIsWritableOnceAndThenImmutable(t *testing.T) {
	l, sess := ledgerLoop(t, "")

	res := l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "stop the nightly export from timing out",
		"items":     []any{map[string]any{"content": "one", "status": "done"}},
	}))
	if res.ReturnCode != 0 {
		t.Fatalf("a map with no destination should accept one: %s %s", res.View, res.ExceptionInfo)
	}
	got, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if got.Objective != "stop the nightly export from timing out" {
		t.Errorf("the creation write was not stored: %q", got.Objective)
	}
	if got.SetBy != model.SetByModel {
		t.Errorf("a model-written objective was attributed to %q, want %q", got.SetBy, model.SetByModel)
	}

	// The next call's attempt is refused and the rest of it still lands: losing
	// the route to protect the destination is the wrong trade, and the note is
	// what tells the model the door is shut.
	res = l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "make the export print a nice summary instead",
		"items":     []any{map[string]any{"content": "two", "status": "pending"}},
	}))
	got, _ = sess.GetLedger()
	if got.Objective != "stop the nightly export from timing out" {
		t.Errorf("the destination was amended on a second write: %q", got.Objective)
	}
	if got.SetBy != model.SetByModel {
		t.Errorf("authorship was rewritten along with it: %q", got.SetBy)
	}
	// And the rest of the write landed. The route here is the one this call sent -
	// full replace, as the tool says - so the check is that refusing the
	// destination did not take the map down with it.
	if len(got.Items) != 1 || got.Items[0].Content != "two" {
		t.Errorf("refusing the objective lost the route too: %+v", got.Items)
	}
	if !strings.Contains(res.View, "cannot be amended") {
		t.Errorf("the refusal was not reported to the model:\n%s", res.View)
	}

	// Same for the harness's own look-back fact, which still has no field at all.
	doc, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	doc.Looked = true
	if _, err := sess.PutLedger(doc); err != nil {
		t.Fatal(err)
	}
	l.loadLedger()
	l.ledgerObservation(ledgerAction(map[string]any{
		"looked": true,
		"items":  []any{map[string]any{"content": "two", "status": "pending"}},
	}))
	if got, _ = sess.GetLedger(); !got.Looked {
		t.Error("looked was cleared by a model write")
	}
}

// TestHumanGoalIsAlreadyTakenAtTheFirstWrite is the case that matters in practice:
// the human named the destination before the model's first call, so the model's own
// reading of the task is a guess and loses - and the note says what won.
func TestHumanGoalIsAlreadyTakenAtTheFirstWrite(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	doc, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	doc.Objective, doc.SetBy = "make it resumable", model.SetByHuman
	if _, err := sess.PutLedger(doc); err != nil {
		t.Fatal(err)
	}
	l.loadLedger()
	res := l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "make it faster",
		"items":     []any{map[string]any{"content": "one", "status": "active"}},
	}))
	if back, _ := sess.GetLedger(); back.Objective != "make it resumable" {
		t.Errorf("the model overwrote the human's destination: %q", back.Objective)
	}
	if !strings.Contains(res.View, "already set (make it resumable)") {
		t.Errorf("the note did not name the destination that won:\n%s", res.View)
	}
}

// TestLedgerPicksUpAGoalTheHumanSetMidConversation is why the observation
// re-reads the row instead of trusting the loop's own copy: the map has two
// authors, and a cached copy held across turns would let the next model write
// silently overwrite a destination set between turns.
func TestLedgerPicksUpAGoalTheHumanSetMidConversation(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	l.ledgerObservation(ledgerAction(map[string]any{
		"items": []any{map[string]any{"content": "start", "status": "active"}},
	}))
	doc, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	doc.Objective, doc.SetBy = "actually, make it resumable", "human"
	if _, err := sess.PutLedger(doc); err != nil {
		t.Fatal(err)
	}
	res := l.ledgerObservation(ledgerAction(map[string]any{
		"items": []any{map[string]any{"content": "continue", "status": "done"}},
	}))
	if !strings.Contains(res.View, "objective (human): actually, make it resumable") {
		t.Errorf("the model's write lost the human's goal:\n%s", res.View)
	}
}

// TestLedgerCallsInOneTurnDoNotLoseEachOther: a loop runs a turn's calls
// concurrently (agent.go:2613-2641), and the map is read-modify-written. crush
// gets away with no lock because its runner serialises non-parallel tools
// (fantasy/agent.go:1705-1726); mini cannot.
func TestLedgerCallsInOneTurnDoNotLoseEachOther(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.ledgerObservation(ledgerAction(map[string]any{
				"items": []any{map[string]any{"content": "a step", "status": "pending"}},
			}))
		}()
	}
	wg.Wait()
	if got, err := sess.GetLedger(); err != nil || len(got.Items) != 1 {
		t.Fatalf("concurrent writes corrupted the map: %+v / %v", got, err)
	}
	// The point of the mutex is not that the final shape is small but that every
	// write saw a readable document: a torn read-modify-write shows up as an
	// error result rather than as a bad shape.
	l2, _ := ledgerLoop(t, "")
	var res struct {
		mu    sync.Mutex
		codes []int
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := l2.ledgerObservation(ledgerAction(map[string]any{
				"floor": "human",
				"items": []any{map[string]any{"content": "x", "status": "done"}},
			}))
			res.mu.Lock()
			res.codes = append(res.codes, r.ReturnCode)
			res.mu.Unlock()
		}()
	}
	wg.Wait()
	for _, c := range res.codes {
		if c != 0 {
			t.Fatalf("a concurrent ledger call failed outright (code %d)", c)
		}
	}
}

// TestTopLevelMapStartsWithNoDestination is the reversal of the seed. An opening
// message is a human input rather than a goal, so a fresh map holds no
// destination, and drawing a route on it must not require inventing one (§2.5).
func TestTopLevelMapStartsWithNoDestination(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	back, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if back.Objective != "" || back.SetBy != "" {
		t.Errorf("a fresh map arrived pre-seeded: %q / %q", back.Objective, back.SetBy)
	}
	if got := l.LedgerStatus(); got != "" {
		t.Errorf("an empty map should add nothing to the footer, got %q", got)
	}
	if !strings.Contains(l.ledger.Render(), "(none set") {
		t.Errorf("a map without a destination should say so:\n%s", l.ledger.Render())
	}
	// Understanding the problem comes first, so the map has to work without an
	// answer to it - and the echo has to keep saying what is missing.
	res := l.ledgerObservation(ledgerAction(map[string]any{
		"items": []any{map[string]any{"content": "ask what 'better' means here", "status": "active"}},
	}))
	if res.ReturnCode != 0 {
		t.Fatalf("a session with no destination could not use the map: %s", res.ExceptionInfo)
	}
	if !strings.Contains(res.View, "(none set") {
		t.Errorf("the echo stopped naming the gap once the map had a route:\n%s", res.View)
	}
}

// TestModelObjectiveOversizeIsRefusedNotTruncated: half a goal statement is a
// different goal, so the cap rejects rather than cuts, and leaves the slot free for
// a destination stated in fewer words. The doc's §2.5 says this for the human's
// write; it is the same rule now that the model can write.
func TestModelObjectiveOversizeIsRefusedNotTruncated(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	long := strings.Repeat("x", model.LedgerMaxObjective+10)
	res := l.ledgerObservation(ledgerAction(map[string]any{
		"objective": long,
		"items":     []any{map[string]any{"content": "one", "status": "active"}},
	}))
	back, _ := sess.GetLedger()
	if back.Objective != "" {
		t.Errorf("an over-long objective was truncated into the destination (%d chars)", len(back.Objective))
	}
	if !strings.Contains(res.View, "over the") {
		t.Errorf("the refusal did not say why:\n%s", res.View)
	}
	res = l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "make it resumable",
		"items":     []any{map[string]any{"content": "one", "status": "active"}},
	}))
	if back, _ = sess.GetLedger(); back.Objective != "make it resumable" {
		t.Errorf("a refused write spent the one-shot slot: %q (%s)", back.Objective, res.View)
	}
}

// TestChildMapStartsWithNoDestination: a child's opening prompt is its
// destination, which is why seeding looked defensible here - and why it was still
// the wrong mechanism, spending the one-shot field on a copy of bytes already in
// the child's context. The guidance moved into the subagent's prompt (§1).
func TestChildMapStartsWithNoDestination(t *testing.T) {
	l, sess := ledgerLoop(t, "quantise-70b")
	if back, _ := sess.GetLedger(); back.Objective != "" {
		t.Errorf("a child's map was pre-seeded from its parent's prompt: %q", back.Objective)
	}
	l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "quantise the 70b model to 4-bit and report the perplexity",
		"items":     []any{map[string]any{"content": "quantise", "status": "active"}},
	}))
	back, _ := sess.GetLedger()
	if back.SetBy != model.SetByModel {
		t.Errorf("a child naming its own destination was attributed to %q, want model", back.SetBy)
	}
}

func TestLedgerWithoutAStoreSaysSo(t *testing.T) {
	l := &Loop{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	res := l.ledgerObservation(ledgerAction(map[string]any{"items": []any{}}))
	if res.ReturnCode == 0 {
		t.Fatal("a loop with no store must report that the map has nowhere to live")
	}
	if !strings.Contains(res.View, "no store") {
		t.Errorf("unhelpful refusal: %q", res.View)
	}
}

func TestLedgerStatusLine(t *testing.T) {
	l, _ := ledgerLoop(t, "")
	if got := l.LedgerStatus(); got != "" {
		t.Errorf("a session that never wrote the map should add nothing to the footer, got %q", got)
	}
	l.ledgerObservation(ledgerAction(map[string]any{
		"floor": "human",
		"items": []any{
			map[string]any{"content": "one", "status": "done"},
			map[string]any{"content": "two", "status": "pending"},
		},
	}))
	got := l.LedgerStatus()
	for _, want := range []string{"1/2 done", "awaiting you", "B"} {
		if !strings.Contains(got, want) {
			t.Errorf("status line %q lacks %q", got, want)
		}
	}
	if !strings.HasPrefix(got, "· ") {
		t.Errorf("status line must join the footer with the same separator as paused/jobs: %q", got)
	}

	// "awaiting you" is a claim about the human, so it appears only when the map
	// says the floor is theirs. A session that stopped because it was finished
	// must not tell the human they owe it an answer - that is the confusion the
	// floor exists to remove, now painted on the window frame.
	l2, _ := ledgerLoop(t, "")
	l2.ledgerObservation(ledgerAction(map[string]any{
		"floor": "none",
		"items": []any{
			map[string]any{"content": "one", "status": "done"},
			map[string]any{"content": "two", "status": "pending"},
		},
	}))
	if got := l2.LedgerStatus(); strings.Contains(got, "awaiting") {
		t.Errorf("a session that is simply working claims to be waiting on the human: %q", got)
	}
}

// TestLedgerFloorIsReadableByTheLoop is the seam §5's delivery fix hangs on: the
// loop asks who has the floor before it resumes itself on a delivery.
func TestLedgerFloorIsReadableByTheLoop(t *testing.T) {
	l, _ := ledgerLoop(t, "")
	if f := l.LedgerFloor(); f != "" {
		t.Errorf("fresh map floor = %q, want unset", f)
	}
	l.ledgerObservation(ledgerAction(map[string]any{
		"floor": "human",
		"items": []any{map[string]any{"content": "one", "status": "pending"}},
	}))
	if f := l.LedgerFloor(); f != model.FloorHuman {
		t.Errorf("floor = %q, want %q", f, model.FloorHuman)
	}
}

func TestLedgerSizeWarningRidesTheObservation(t *testing.T) {
	l, _ := ledgerLoop(t, "")
	items := make([]any, 0, model.LedgerMaxItems+2)
	for i := 0; i < model.LedgerMaxItems+2; i++ {
		items = append(items, map[string]any{"content": "a step", "status": "pending"})
	}
	res := l.ledgerObservation(ledgerAction(map[string]any{"items": items}))
	if res.ReturnCode != 0 {
		t.Fatalf("an over-large map must still be written, got failure: %s", res.ExceptionInfo)
	}
	if !strings.Contains(res.View, "over the") {
		t.Errorf("no soft-cap warning:\n%s", res.View)
	}
}

// flatMap collapses runs of whitespace, so a test can assert on what the map
// says rather than on how wide the render pads its status column.
func flatMap(s string) string { return strings.Join(strings.Fields(s), " ") }

// TestCompactionCarriesTheMapWhole is the requirement the whole feature rests on:
// a session that has been through a rebuild still knows its destination, its
// route, and - the part a paraphrase always loses - which trails it already
// walked into. The map is appended verbatim rather than handed to the summariser
// to fold into prose, for exactly the reason qwen's debugging skill states as the
// cost of not doing it: "you start forgetting what you already tried and what you
// ruled out" (SKILL.md:154).
func TestCompactionCarriesTheMapWhole(t *testing.T) {
	d := det(4, "## Goal\nCarry on.")
	l, rec := compactionLoop(t, d)
	l.ledger = model.Ledger{
		Objective: "make the ingest job resumable", SetBy: "human",
		Condition: "a restart resumes at the last committed offset",
		Items: []model.LedgerItem{
			{Content: "rule out the offset store", Status: model.LedgerAbandoned,
				Note: "offsets are per-partition, not shared"},
			{Content: "checkpoint before commit", Status: model.LedgerActive},
		},
		Floor: model.FloorWork,
	}
	if _, err := run(t, l, "the task"); err != nil {
		t.Fatal(err)
	}
	var joined strings.Builder
	for _, m := range rec.seen {
		if c, _ := m["content"].(string); c != "" {
			joined.WriteString(c)
			joined.WriteString("\n")
		}
	}
	got := flatMap(joined.String())
	for _, want := range []string{
		"Working map (carried verbatim",
		"objective (human): make the ingest job resumable",
		"condition: a restart resumes at the last committed offset",
		"[abandoned] rule out the offset store — offsets are per-partition, not shared",
		"[active] checkpoint before commit",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the rebuild lost %q:\n%s", want, got)
		}
	}
}

// TestCompactionPromptDistinguishesTheTwoCases: the summary is the resumption
// document when there is no map and the redundant one when there is, and one
// instruction cannot serve both - telling a mapless session not to restate the
// route loses the route.
func TestCompactionPromptDistinguishesTheTwoCases(t *testing.T) {
	d := det(2, "## Goal\nCarry on.")
	l, _ := compactionLoop(t, d)
	if got := l.compactionPrompt(); !strings.Contains(got, "no working map") {
		t.Errorf("a session without a map was told not to write the route:\n%s", got)
	}
	l.ledger = model.Ledger{Objective: "o"}
	if got := l.compactionPrompt(); !strings.Contains(got, "carried verbatim below") {
		t.Errorf("a session with a map was asked to restate it:\n%s", got)
	}
}

// TestGoalAtStartupNamesTheDestination: --goal is the human's own write, and the
// only one that happens before the model's first turn. It used to have to outrank
// the task seed; with the seed gone it is simply the one harness write the map
// takes, which is why it is attributed to a keyboard and not to the loop.
func TestGoalAtStartupNamesTheDestination(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	l.Goal = "make the nightly export resumable"
	l.loadLedger()
	back, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if back.Objective != "make the nightly export resumable" {
		t.Errorf("objective = %q, want the stated goal", back.Objective)
	}
	if back.SetBy != model.SetByHuman {
		t.Errorf("a --goal was attributed to %q", back.SetBy)
	}
}

// TestGoalReplacesAnObjectiveOnResume: one-shot is a rule about the tool, not
// about the human. A resume that passes --goal is them restating their own
// destination and always lands; reopening the session without one must not free
// the slot again, or every resume would be a chance to re-scope the goal.
func TestGoalReplacesAnObjectiveOnResume(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "the original ask",
		"items":     []any{map[string]any{"content": "one", "status": "active"}},
	}))
	if first, _ := sess.GetLedger(); first.Objective != "the original ask" {
		t.Fatalf("the creation write did not land: %q", first.Objective)
	}

	l.Goal = "actually: make it resumable"
	l.loadLedger()
	back, _ := sess.GetLedger()
	if back.Objective != "actually: make it resumable" {
		t.Errorf("an explicit --goal over a written objective was ignored: %q", back.Objective)
	}
	if back.SetBy != model.SetByHuman {
		t.Errorf("a restated goal lost its authorship: %q", back.SetBy)
	}

	l2, _ := ledgerLoop(t, "")
	l2.Sess = sess
	l2.loadLedger()
	l2.ledgerObservation(ledgerAction(map[string]any{
		"objective": "and then something else",
		"items":     []any{map[string]any{"content": "two", "status": "done"}},
	}))
	if back, _ = sess.GetLedger(); back.Objective != "actually: make it resumable" {
		t.Errorf("a reopened session re-named the destination: %q", back.Objective)
	}
}

// TestSessionLifecycleWithoutAGoal is the top-level opening state end to end: an
// empty map that still works, and a destination that arrives whenever somebody
// names one - the model at creation, or the human at any point.
func TestSessionLifecycleWithoutAGoal(t *testing.T) {
	t.Run("no goal, a task: empty, and the tool says so", func(t *testing.T) {
		l, sess := ledgerLoop(t, "")
		if l.Goal != "" {
			t.Fatal("test setup: this loop has a goal")
		}
		back, _ := sess.GetLedger()
		if !back.Empty() {
			t.Errorf("opening a session wrote a destination nobody stated: %+v", back)
		}
		res := l.ledgerObservation(ledgerAction(map[string]any{
			"items": []any{map[string]any{"content": "explore", "status": "active"}},
		}))
		if res.ReturnCode != 0 {
			t.Fatalf("a goalless session could not use the map: %s", res.ExceptionInfo)
		}
		if !strings.Contains(res.View, "(none set") {
			t.Errorf("the map did not say it lacks a destination:\n%s", res.View)
		}
	})

	t.Run("the model names it, once", func(t *testing.T) {
		l, sess := ledgerLoop(t, "")
		l.ledgerObservation(ledgerAction(map[string]any{
			"objective": "add a main() guard to a.py",
			"items":     []any{map[string]any{"content": "explore", "status": "active"}},
		}))
		back, _ := sess.GetLedger()
		if back.Objective != "add a main() guard to a.py" || back.SetBy != model.SetByModel {
			t.Errorf("creation write = %q / %q", back.Objective, back.SetBy)
		}
	})

	t.Run("a human goal set later outranks it and locks the field", func(t *testing.T) {
		l, sess := ledgerLoop(t, "")
		l.ledgerObservation(ledgerAction(map[string]any{
			"objective": "the model's guess",
			"items":     []any{map[string]any{"content": "explore", "status": "active"}},
		}))
		if err := l.SetGoal("the human's actual goal"); err != nil {
			t.Fatal(err)
		}
		res := l.ledgerObservation(ledgerAction(map[string]any{
			"objective": "back to the guess",
			"items":     []any{map[string]any{"content": "explore", "status": "done"}},
		}))
		back, _ := sess.GetLedger()
		if back.Objective != "the human's actual goal" || back.SetBy != model.SetByHuman {
			t.Errorf("a settled destination moved: %q / %q", back.Objective, back.SetBy)
		}
		if !strings.Contains(res.View, "cannot be amended") {
			t.Errorf("the model was not told the destination is settled:\n%s", res.View)
		}
	})
}

// deliverAndCountNotices runs a real boundary delivery and counts the destination
// notices now in history. Delivery rather than a peek is what these tests need:
// reading the queue does not retire a row, claiming does, so a test that drained
// without claiming would be asserting a thing the loop never does.
func deliverAndCountNotices(l *Loop) int {
	l.deliverQueued()
	return len(goalNoticeOf(l.Messages()))
}

// goalNoticeOf returns the messages among these that the harness sent about the
// destination.
func goalNoticeOf(msgs []model.Message) []model.Message {
	var out []model.Message
	for _, m := range msgs {
		extra, _ := m["extra"].(map[string]any)
		if kind, _ := extra["interrupt_type"].(string); kind == model.KindGoalUpdate {
			out = append(out, m)
		}
	}
	return out
}

// TestSettingAGoalSendsTheModelToReadTheMap is the point of the notice: a
// destination written on the UI goroutine lands in the store, and nothing in the
// live context carries it - so the act of setting it has to put it in front of the
// model, at a boundary, exactly once.
func TestSettingAGoalSendsTheModelToReadTheMap(t *testing.T) {
	l, _ := ledgerLoop(t, "")
	if got := deliverAndCountNotices(l); got != 0 {
		t.Errorf("a session nobody has changed the goal of is owed a notice: %d", got)
	}
	if err := l.SetGoal("stop the nightly export from timing out"); err != nil {
		t.Fatal(err)
	}
	if got := deliverAndCountNotices(l); got != 1 {
		t.Fatalf("one change owes exactly one notice in history, got %d", got)
	}
	content, _ := goalNoticeOf(l.Messages())[0]["content"].(string)
	for _, want := range []string{
		"<system-notice id=", "has just set this session", "call `ledger`",
		"not yours to re-scope",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("the notice never tells the model to go and read the map: missing %q\n%s", want, content)
		}
	}
	// It names the event and points at the map; it does not copy the goal. Two
	// places holding the destination is a destination that can disagree.
	if strings.Contains(content, "stop the nightly export") {
		t.Errorf("the notice copied the destination into the transcript:\n%s", content)
	}
	extra, _ := goalNoticeOf(l.Messages())[0]["extra"].(map[string]any)
	if extra["interrupt_type"] != model.KindGoalUpdate {
		t.Errorf("notice kind = %v", extra["interrupt_type"])
	}
	if extra[model.GoalUpdateSetKey] != true {
		t.Errorf("a set was reported as a clear: %v", extra)
	}
	// Consumed once. A run that lasts fifty turns gets one pointer, not a nag.
	for i := 0; i < 5; i++ {
		if again := deliverAndCountNotices(l); again != 1 {
			t.Fatalf("the notice repeated itself at redelivery %d: %d copies", i, again)
		}
	}
}

// TestClearingAGoalAlsoSendsTheModelToTheMap: withdrawing a destination is the
// change most likely to leave a session working toward something nobody wants, so
// it arms the same way and says the opposite thing.
func TestClearingAGoalAlsoSendsTheModelToTheMap(t *testing.T) {
	l, _ := ledgerLoop(t, "")
	if err := l.SetGoal("a goal"); err != nil {
		t.Fatal(err)
	}
	deliverAndCountNotices(l)
	if err := l.SetGoal(""); err != nil {
		t.Fatal(err)
	}
	if got := deliverAndCountNotices(l); got != 2 {
		t.Fatalf("a clear owes a second notice, got %d in history", got)
	}
	msgs := goalNoticeOf(l.Messages())
	content, _ := msgs[len(msgs)-1]["content"].(string)
	if !strings.Contains(content, "cleared") || !strings.Contains(content, "`ledger`") {
		t.Errorf("the clear notice does not say what happened and where to look:\n%s", content)
	}
	extra, _ := msgs[len(msgs)-1]["extra"].(map[string]any)
	if extra[model.GoalUpdateSetKey] != false {
		t.Errorf("a clear was reported as a set: %v", extra)
	}
}

// TestTwoGoalEditsInOneTurnAreOneNotice is the cheap half of the design: the
// notice carries no state but the fact that the map moved, and the map already
// holds the latest words.
func TestTwoGoalEditsInOneTurnAreOneNotice(t *testing.T) {
	l, _ := ledgerLoop(t, "")
	for _, g := range []string{"first", "actually, second"} {
		if err := l.SetGoal(g); err != nil {
			t.Fatal(err)
		}
	}
	if got := deliverAndCountNotices(l); got != 1 {
		t.Fatalf("two edits sent %d notices, want one", got)
	}
}

// TestGoalNoticeReachesHistoryAtABoundary is the same promise through Run rather
// than through the method: the message has to arrive in the history the model is
// actually queried from, appended before the turn that answers it. A pending flag
// nobody drains is a goal that is still invisible.
func TestGoalNoticeReachesHistoryAtABoundary(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		done("Understood; carrying on under that destination."),
	}}
	l, jm, _ := newJobLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Sess = jm.Session
	l.Goal = "make the report reproducible"

	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	notices := goalNoticeOf(l.messages)
	if len(notices) != 1 {
		t.Fatalf("a startup goal reached the store but not the conversation: %d notices in %d messages",
			len(notices), len(l.messages))
	}
	firstAssistant, noticeAt := -1, -1
	for i, m := range l.messages {
		if m["role"] == "assistant" && firstAssistant < 0 {
			firstAssistant = i
		}
		extra, _ := m["extra"].(map[string]any)
		if kind, _ := extra["interrupt_type"].(string); kind == model.KindGoalUpdate && noticeAt < 0 {
			noticeAt = i
		}
	}
	if noticeAt > firstAssistant {
		t.Errorf("the notice arrived after the model had already answered: notice %d, first assistant %d",
			noticeAt, firstAssistant)
	}
}

// TestPlainRunSendsNoGoalNotice: a session nobody set a goal for must not be told
// to read a map that says nothing has changed. This is the assertion that keeps
// the notice from becoming per-turn noise.
func TestPlainRunSendsNoGoalNotice(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		done("Nothing to do."),
	}}
	l, jm, _ := newJobLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Sess = jm.Session
	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	if got := goalNoticeOf(l.messages); len(got) != 0 {
		t.Errorf("a session with no goal was sent %d goal notices", len(got))
	}
}

// TestGoalNoticeSurvivesAWindowStorm is the race this feature actually has: the
// window calls SetGoal on the UI goroutine whenever the human uses the pane, and
// deliverQueued drains it on the agent goroutine at every boundary. The pending
// flag is shared state, so this is a `go test -race` assertion with two
// behavioural ones beside it - the notice cannot be swallowed by the storm, and
// the destination cannot be lost in it.
func TestGoalNoticeSurvivesAWindowStorm(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	var fired int
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 300; i++ {
			if err := l.SetGoal("goal written by the window"); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 300; i++ {
			l.deliverQueued()
		}
	}()
	wg.Wait()
	fired = len(goalNoticeOf(l.Messages()))
	if fired == 0 {
		t.Error("600 crossed calls never delivered the notice")
	}
	if back, err := sess.GetLedger(); err != nil || back.Objective != "goal written by the window" {
		t.Errorf("the map lost the destination under concurrent writes: %+v / %v", back, err)
	}
}

// closedMapAction is a `ledger` call that reports the whole route closed.
func closedMapAction(condition string) model.Action {
	return model.Action{Tool: model.ToolLedger, Args: map[string]any{
		"condition": condition,
		"items":     []any{map[string]any{"content": "print it", "status": "done"}},
	}}
}

func lookBackAsks(l *Loop) []string {
	var out []string
	for _, m := range l.messages {
		extra, _ := m["extra"].(map[string]any)
		if kind, _ := extra["interrupt_type"].(string); kind == model.KindLookBack {
			if c, _ := m["content"].(string); c != "" {
				out = append(out, c)
			}
		}
	}
	return out
}

// TestLookBackAskedOnceThenTheStopStands is the whole look-back contract in one
// run: it fires when a session that changed something stops with its route
// closed, it names the condition that was recorded rather than generic prose, and
// it asks exactly once - after which the stop is the stop.
//
// The "never gates" half is the load-bearing one. Every peer that can block a
// finish had to budget for it (zero's three nudges, qwen's two attempts,
// oh-my-pi's reminder cap and its 120-line prose detector), and the failure mode
// they are all paying for is a model that stops by lying about the bookkeeping.
// mini's answer is to ask once and let the second stop through whatever the
// model said.
func TestLookBackAskedOnceThenTheStopStands(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("work", model.Action{Command: "echo hi"}),
		turnActions("close it", closedMapAction("the greeting is printed to stdout")),
		done("all set"),
		done("checked: PASS, ran `go run .` and saw the line"),
	}}
	l, jm, _ := newJobLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Sess = jm.Session
	info, err := run(t, l, "print a greeting")
	if err != nil {
		t.Fatal(err)
	}
	asks := lookBackAsks(l)
	if len(asks) != 1 {
		t.Fatalf("look-back asked %d times, want exactly once", len(asks))
	}
	if !strings.Contains(asks[0], "the greeting is printed to stdout") {
		t.Errorf("the question did not quote the recorded condition:\n%s", asks[0])
	}
	for _, want := range []string{"shape or wording of your output", "scope of the claim", "asked once per session"} {
		if !strings.Contains(asks[0], want) {
			t.Errorf("look-back lost %q - the negations and the exit ramp are the substance", want)
		}
	}
	if info["exit_status"] != model.KindSubmitted {
		t.Errorf("exit_status = %v; a look-back must not gate the stop", info["exit_status"])
	}
	back, err := jm.Session.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if !back.Looked {
		t.Error("the asking was not recorded on the map, so a resumed session would be asked again")
	}
}

// TestLookBackStaysSilentWhenNothingIsClosed: a session that stops mid-route is
// reporting where it got to or asking something, and neither wants a "did you
// examine the result" prompt on top of it.
func TestLookBackStaysSilentWhenNothingIsClosed(t *testing.T) {
	cases := map[string][]model.Message{
		"route still open": {
			turnActions("work", model.Action{Command: "echo hi"}),
			turnActions("mark it", model.Action{Tool: model.ToolLedger, Args: map[string]any{
				"condition": "done when the suite passes",
				"items": []any{
					map[string]any{"content": "one", "status": "done"},
					map[string]any{"content": "two", "status": "pending"},
				},
			}}),
			done("stopping here"),
		},
	}
	for name, outputs := range cases {
		t.Run(name, func(t *testing.T) {
			m := &model.Deterministic{CostPerCall: 1, Outputs: outputs}
			l, jm, _ := newJobLoop(t, m, &env.Local{Timeout: 5 * time.Second})
			l.Sess = jm.Session
			if _, err := run(t, l, "t"); err != nil {
				t.Fatal(err)
			}
			if n := len(lookBackAsks(l)); n != 0 {
				t.Errorf("%s: %d look-back questions, want none", name, n)
			}
			_ = jm
		})
	}
}

// Any `bash` call counts as mutating, because the loop cannot know what a command
// wrote; a read-only session is therefore the only one that must never be asked.
func TestLookBackSilentWhenTheSessionNeverActed(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("read only", model.Action{Tool: model.ToolRead, Args: map[string]any{"path": "nope"}}),
		turnActions("close it", closedMapAction("nothing was needed")),
		done("answered"),
	}}
	l, jm, _ := newJobLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Sess = jm.Session
	if _, err := run(t, l, "answer a question"); err != nil {
		t.Fatal(err)
	}
	if n := len(lookBackAsks(l)); n != 0 {
		t.Errorf("a session that changed nothing was asked to examine a result: %d times", n)
	}
}

// TestLookBackWithoutAConditionSaysWhichThingIsMissing: the map can close a route
// with no recorded criterion, and that is exactly when the question is worth
// asking - the note has to name the gap rather than check against nothing.
func TestLookBackWithoutAConditionSaysWhichThingIsMissing(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	l.mu.Lock()
	l.mutated = true
	l.mu.Unlock()
	l.ledgerObservation(ledgerAction(map[string]any{
		"items": []any{map[string]any{"content": "fix it", "status": "done"}},
	}))
	note, ok := l.lookBackNote()
	if !ok {
		t.Fatal("a closed route with a mutating run should be asked")
	}
	content, _ := note["content"].(string)
	if !strings.Contains(content, "no condition was recorded") {
		t.Errorf("the note invented a criterion instead of naming its absence:\n%s", content)
	}
	if back, _ := sess.GetLedger(); !back.Looked {
		t.Error("asking the question was not recorded on the map")
	}
	if _, again := l.lookBackNote(); again {
		t.Error("the look-back fired twice from the loop alone")
	}
}

// TestSubagentIsNeverAskedToLookBack is the ruling that replaced a wording fix: the
// look-back is meant for a session that can pick the work back up, and a subagent cannot -
// its final turn is its deliverable, so an injected "examine the result before you stop"
// competes with the artifact for the same text. Three reviews were lost that way.
//
// Asserted from both ends, because the interesting failure is the gate applying to
// everybody: a top-level session with the same closed route and the same mutating run must
// still be asked.
//
// Red if: the kind check is dropped, or inverted, or the note moves off the shared path.
func TestSubagentIsNeverAskedToLookBack(t *testing.T) {
	asked := func(t *testing.T, kind string) int {
		t.Helper()
		l, _ := ledgerLoopKind(t, "the work is shipped", kind)
		l.mu.Lock()
		l.mutated = true
		l.mu.Unlock()
		l.ledgerObservation(ledgerAction(map[string]any{
			"items": []any{map[string]any{"content": "build it", "status": "done"}},
		}))
		_, ok := l.lookBackNote()
		if ok {
			return 1
		}
		return 0
	}
	if n := asked(t, session.KindSubagent); n != 0 {
		t.Error("a subagent was asked to look back; its final turn is its deliverable")
	}
	if n := asked(t, session.KindTop); n != 1 {
		t.Error("a top-level session was not asked; the gate must not silence everyone")
	}
}

// TestSetGoalReplacesAndStaysAttributedToTheHuman is the window's write path
// (Session ▸ Set goal…), and the case `--goal` cannot cover: a goal set halfway
// through, after the map already holds one. One-shot constrains the tool and not
// the author, so a human restating their own destination must always land - and it must
// land in the loop's cached copy too, or the status line keeps showing progress
// against a goal that no longer exists.
func TestSetGoalReplacesAndStaysAttributedToTheHuman(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	if err := l.SetGoal("actually: make it resumable"); err != nil {
		t.Fatal(err)
	}
	back, _ := sess.GetLedger()
	if back.Objective != "actually: make it resumable" || back.SetBy != "human" {
		t.Errorf("stored = %q / %q", back.Objective, back.SetBy)
	}
	if l.GoalText() != "actually: make it resumable" {
		t.Errorf("the cached copy still says %q", l.GoalText())
	}
	// The route is untouched: naming the destination is not clearing the map.
	if len(back.Items) != 0 && back.Items[0].Content == "" {
		t.Error("setting the goal blanked a route line")
	}
}

// TestSetGoalClearsBothFieldsTogether: a destination with an author and no words
// is a claim about who decided nothing.
func TestSetGoalClearsBothFieldsTogether(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	l.ledgerObservation(ledgerAction(map[string]any{
		"items": []any{map[string]any{"content": "a step", "status": "pending"}},
	}))
	if err := l.SetGoal(""); err != nil {
		t.Fatal(err)
	}
	back, _ := sess.GetLedger()
	if back.Objective != "" || back.SetBy != "" {
		t.Errorf("clearing left %q / %q", back.Objective, back.SetBy)
	}
	if len(back.Items) != 1 {
		t.Errorf("clearing the goal disturbed the route: %+v", back.Items)
	}
}

// TestSetGoalRefusesOversize: rejected, never truncated - the same rule as the
// seeded objective, and the window has to show why nothing happened.
func TestSetGoalRefusesOversize(t *testing.T) {
	l, _ := ledgerLoop(t, "")
	err := l.SetGoal(strings.Repeat("z", model.LedgerMaxObjective+1))
	if err == nil {
		t.Fatal("an over-long goal was accepted")
	}
	if !strings.Contains(err.Error(), "characters") {
		t.Errorf("the error does not name the limit: %v", err)
	}
}

func TestSetGoalWithoutAStoreSaysSo(t *testing.T) {
	l := &Loop{}
	if err := l.SetGoal("x"); err == nil {
		t.Error("SetGoal on a loop with no store must report it, not pretend")
	}
}

// TestDeliveryCarriesTheFloorNote is the test for the collision the floor exists
// to settle. A turn with no tool call already meant three things - finished,
// waiting on background work, asking the human - and a delivery resumed the run
// for the second, so a job finishing could answer the model's own question out
// from under it. `agent.go:1959-1965` had already separated "the model has
// nothing to do" from "nothing remains to be done" for jobs; this is the same
// separation applied to the human.
//
// It exercises jobWake directly rather than a whole run, and that is deliberate:
// the exit branch is only reached when a firing is still unclaimed at the moment
// the model stops, which is a race with the step boundary that drains first. The
// drain order was found *by* writing the run-level version of this test, and it
// is the reason the label lives in the single builder - three paths produce a
// wake (step boundary, exit branch, interrupt handover), and annotating one of
// them is annotating two less than needed.
func TestDeliveryCarriesTheFloorNote(t *testing.T) {
	for _, tc := range []struct {
		floor    string
		wantNote bool
		why      string
	}{
		{model.FloorHuman, true, "a report is not an answer"},
		{model.FloorWork, false, "the model said it was waiting on this, so say nothing extra"},
		{"", false, "no floor declared, nothing to correct"},
	} {
		t.Run(tc.why, func(t *testing.T) {
			m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("idle")}}
			l, jm, _ := newJobLoop(t, m, &env.Local{Timeout: 5 * time.Second})
			l.Sess = jm.Session
			l.ledgerObservation(ledgerAction(map[string]any{
				"floor": tc.floor,
				"items": []any{map[string]any{"content": "a step", "status": model.LedgerPending}},
			}))
			r, err := jm.Start(jobSpecFor("echo already-done"))
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-r.Done():
			case <-time.After(20 * time.Second):
				t.Fatal("the job never ended")
			}
			w, eventIDs := l.jobWake()
			if len(w) != 1 {
				t.Fatalf("wake messages = %d, want 1", len(w))
			}
			text, _ := w[0]["content"].(string)
			if !strings.Contains(text, "job "+r.ID()+" ended") {
				t.Fatalf("the wake does not report the job:\n%s", text)
			}
			if got := strings.Contains(text, "not an answer to your question"); got != tc.wantNote {
				t.Errorf("floor note present = %v, want %v:\n%s", got, tc.wantNote, text)
			}
			if err := l.Jobs.AckFirings(eventIDs); err != nil {
				t.Fatal(err)
			}
			// Claimed once: a delivery that could be drained twice is a second
			// interruption for the same ending.
			if again, _ := l.jobWake(); again != nil {
				t.Errorf("the same firing was offered twice")
			}
		})
	}
}

// TestHumanMessageRetiresAHumanFloor is the display half of §5. The tool tells the
// model to bring the floor back itself, but the ordinary case is the human simply
// answering: the model takes the next step, the window is visibly working, and the
// field that exists to say whose move it is still says "awaiting you".
func TestHumanMessageRetiresAHumanFloor(t *testing.T) {
	l, _ := ledgerLoop(t, "")
	l.ledgerObservation(ledgerAction(map[string]any{
		"floor": "human",
		"items": []any{map[string]any{"content": "await the answer", "status": "pending"}},
	}))
	if f := l.LedgerFloor(); f != model.FloorHuman {
		t.Fatalf("setup: floor = %q, want human", f)
	}
	if s := l.LedgerStatus(); !strings.Contains(s, "awaiting you") {
		t.Fatalf("setup: status = %q, want it to say the human is needed", s)
	}

	l.QueueMessage(model.Message{"role": "user", "content": "yes, do that",
		"extra": map[string]any{"interrupt_type": model.KindUserSteering}})

	if f := l.LedgerFloor(); f != model.FloorNone {
		t.Errorf("a line the human typed left the floor at %q", f)
	}
	if s := l.LedgerStatus(); strings.Contains(s, "awaiting you") {
		t.Errorf("the footer still asks for the human while working on their answer: %q", s)
	}
}

// TestHarnessRowsLeaveTheFloorAlone is the same rule's other side, and the one that
// matters more: conflating a job firing with an answer to a question is what §5 was
// written against, and the loop relies on the floor surviving a delivery in order to
// stop rather than answer itself.
func TestHarnessRowsLeaveTheFloorAlone(t *testing.T) {
	for _, sub := range []string{model.KindGoalUpdate, model.KindParentMessage, "JobUpdate", "SkillRefresh"} {
		l, _ := ledgerLoop(t, "")
		l.ledgerObservation(ledgerAction(map[string]any{
			"floor": "human",
			"items": []any{map[string]any{"content": "one", "status": "pending"}},
		}))
		l.QueueMessage(model.Message{"role": "user", "content": "notice",
			"extra": map[string]any{"interrupt_type": sub}})
		if f := l.LedgerFloor(); f != model.FloorHuman {
			t.Errorf("%s cleared a floor the human had not answered (floor = %q)", sub, f)
		}
	}
}

// TestResumedSessionPrimesTheView is the reopen bug: quit mini with a map and a read
// skill, come back, and the rail said "no map yet" and "0 skills read" until a turn
// ran - because Run is what loads the map and installs the transcript, and a resumed
// session sitting at the ready line had neither in memory.
func TestResumedSessionPrimesTheView(t *testing.T) {
	set, root := skillTree(t, "reproduce", "Reproduce a reported bug before touching code.")
	l, sess := ledgerLoop(t, "")
	l.ledgerObservation(ledgerAction(map[string]any{
		"items": []any{map[string]any{"content": "reproduce it first", "status": "done",
			"note": "the flaky test was a fixture race"}},
	}))

	// The same session in a fresh process: resumed, never run.
	reopened := &Loop{
		Cfg: l.Cfg, Model: &model.Deterministic{}, Env: &env.Local{},
		Recorder: sess, Sess: sess, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Skills: set,
	}
	reopened.Resume([]model.Message{{"role": "tool", "content": "ok", "extra": map[string]any{
		"command": "cat " + filepath.Join(root, "reproduce", "SKILL.md")}}})

	if !reopened.LedgerMap().Empty() {
		t.Fatal("setup: a resumed loop should not have the map loaded before PrimeForView")
	}
	if len(reopened.LoadedSkills()) != 0 {
		t.Fatal("setup: a resumed loop should not yet see its own transcript")
	}

	reopened.PrimeForView()

	if doc := reopened.LedgerMap(); doc.Empty() {
		t.Error("the stored map was still invisible after priming")
	} else if !strings.Contains(doc.Render(), "reproduce it first") {
		t.Errorf("primed map is missing the route:\n%s", doc.Render())
	}
	if !reopened.LoadedSkills()["reproduce"] {
		t.Error("the skill read in the stored transcript is still not detected after priming")
	}

	// Priming reads what is stored; it does not invent anything, and it does not
	// install a transcript a session never had. A different session row is the honest
	// way to say "nothing stored" - the row above has a map in it now.
	_, otherSess := ledgerLoop(t, "")
	fresh := &Loop{
		Cfg: l.Cfg, Model: &model.Deterministic{}, Env: &env.Local{},
		Recorder: otherSess, Sess: otherSess,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Skills: set,
	}
	fresh.PrimeForView()
	if !fresh.LedgerMap().Empty() {
		t.Error("priming picked up a map from no session at all")
	}
	if len(fresh.Messages()) != 0 {
		t.Error("priming installed a transcript on a session that has none")
	}

	// Idempotent, and it must not pre-empt Run: loadLedger is still the
	// authoritative path because it also folds a --goal the human set.
	before := reopened.LedgerMap().Render()
	reopened.PrimeForView()
	if reopened.LedgerMap().Render() != before {
		t.Error("a second prime changed the map; Run's loadLedger is the authoritative read")
	}
}

// TestEmptyLedgerCallResetsTheStoredMap is the whole gesture: one call with an
// empty argument object clears the destination the human set, the route, the
// condition, the floor and the look-back flag. items:[] only clears the route,
// so this is the one way a long session can start over without the objective
// one-shot rule turning into a trap.
func TestEmptyLedgerCallResetsTheStoredMap(t *testing.T) {
	l, sess := ledgerLoop(t, "")
	if err := l.SetGoal("the old destination"); err != nil {
		t.Fatal(err)
	}
	write := l.ledgerObservation(ledgerAction(map[string]any{
		"condition": "the old condition",
		"items": []any{
			map[string]any{"content": "the old step", "status": "done"},
		},
		"floor": "human",
	}))
	if write.ReturnCode != 0 {
		t.Fatalf("seed the map: %s %s", write.View, write.ExceptionInfo)
	}

	reset := l.ledgerObservation(ledgerAction(map[string]any{}))
	if reset.ReturnCode != 0 {
		t.Fatalf("empty ledger call: %s %s", reset.View, reset.ExceptionInfo)
	}
	if !strings.Contains(reset.View, "reset") {
		t.Errorf("the reset was not reported:\n%s", reset.View)
	}
	back, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if !back.Empty() || back.Objective != "" || back.SetBy != "" ||
		back.Condition != "" || back.Floor != "" || back.Looked {
		t.Errorf("the stored map survived the reset: %+v", back)
	}
	if l.LedgerFloor() != "" {
		t.Errorf("the loop's cached floor survived: %q", l.LedgerFloor())
	}
	// The loop also caches the human's goal. If that survived, the next run's
	// load would re-seed the destination and the reset would last one turn.
	l.loadLedger()
	back, err = sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if back.Objective != "" {
		t.Errorf("the old destination was re-seeded on the next load: %+v", back)
	}
	// And the reason for the reset: a finished task's destination no longer
	// occupies the one-shot slot, so the next task can name its own.
	fresh := l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "the new destination",
		"items":     []any{map[string]any{"content": "the new step", "status": "pending"}},
	}))
	if fresh.ReturnCode != 0 {
		t.Fatalf("name the new destination: %s %s", fresh.View, fresh.ExceptionInfo)
	}
	back, err = sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if back.Objective != "the new destination" || back.SetBy != model.SetByModel {
		t.Errorf("the new destination was not accepted: %+v", back)
	}
}
