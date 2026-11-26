package agent

import (
	"io"
	"log/slog"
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
func ledgerLoop(t *testing.T, task string, origin string) (*Loop, *session.Session) {
	t.Helper()
	st, _ := openParallelStore(t)
	t.Cleanup(func() { st.Close() })
	sess, err := st.Create(session.Row{
		ID: uuid.NewV7(), Kind: session.KindTop, Workdir: t.TempDir(),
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
	if task != "" {
		l.loadLedger(task)
	}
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
	l, sess := ledgerLoop(t, "make the ingest job resumable", "")

	res := l.ledgerObservation(ledgerAction(map[string]any{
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
		"objective (human): make the ingest job resumable",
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

// TestLedgerObjectiveIsNotWritableThroughTheTool is the structural half of
// "clarification only". A model that tries to move the destination - the cheapest
// way out of a hard loop, which oh-my-pi can only forbid in prose - finds no
// field to write it into.
func TestLedgerObjectiveIsNotWritableThroughTheTool(t *testing.T) {
	l, sess := ledgerLoop(t, "stop the nightly export from timing out", "")

	res := l.ledgerObservation(ledgerAction(map[string]any{
		"objective": "make the export print a nice summary instead",
		"items":     []any{map[string]any{"content": "one", "status": "done"}},
	}))
	if res.ReturnCode != 0 {
		t.Fatalf("unexpected failure: %s", res.ExceptionInfo)
	}
	got, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if got.Objective != "stop the nightly export from timing out" {
		t.Errorf("the tool rewrote the destination: %q", got.Objective)
	}
	// Same for the harness's own look-back fact.
	if _, err := sess.SetLedgerLooked(true); err != nil {
		t.Fatal(err)
	}
	l.loadLedger("")
	l.ledgerObservation(ledgerAction(map[string]any{
		"looked": true,
		"items":  []any{map[string]any{"content": "two", "status": "pending"}},
	}))
	got, _ = sess.GetLedger()
	if !got.Looked {
		t.Error("looked was cleared by a model write")
	}
}

// TestLedgerPicksUpAGoalTheHumanSetMidConversation is why the observation
// re-reads the row instead of trusting the loop's own copy: the map has two
// authors, and a cached copy held across turns would let the next model write
// silently overwrite a destination set between turns.
func TestLedgerPicksUpAGoalTheHumanSetMidConversation(t *testing.T) {
	l, sess := ledgerLoop(t, "", "")
	l.ledgerObservation(ledgerAction(map[string]any{
		"items": []any{map[string]any{"content": "start", "status": "active"}},
	}))
	if _, err := sess.SetLedgerObjective("actually, make it resumable", "human"); err != nil {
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
	l, sess := ledgerLoop(t, "goal", "")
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
	l2, _ := ledgerLoop(t, "goal", "")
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

// TestLoadLedgerSeedsAndRefusesToTruncate: the objective cap exists because half a
// destination is a different destination, so an over-long task leaves the map
// without one rather than storing a mangled goal.
func TestLoadLedgerSeedsAndRefusesToTruncate(t *testing.T) {
	long := strings.Repeat("x", model.LedgerMaxObjective+10)
	l, sess := ledgerLoop(t, long, "")
	got, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if got.Objective != "" {
		t.Errorf("a too-long task was truncated into the objective (%d chars)", len(got.Objective))
	}
	if !strings.Contains(l.ledger.Render(), "(none set") {
		t.Errorf("a map without a destination should say so:\n%s", l.ledger.Render())
	}
	// A session that goes on to set a shorter goal afterwards is the normal
	// recovery, and the map must accept it.
	if _, err := sess.SetLedgerObjective("make it resumable", "human"); err != nil {
		t.Fatal(err)
	}
	l.loadLedger(long)
	if back, _ := sess.GetLedger(); back.Objective != "make it resumable" {
		t.Errorf("a human goal set after seeding was overwritten: %q", back.Objective)
	}
}

// TestLedgerChildSeedingCreditsTheParent: a parent's scoping must not read as a
// human's ask, which is the same authorship rule the opening transcript row uses
// (agent.go:1781-1800).
func TestLedgerChildSeedingCreditsTheParent(t *testing.T) {
	l, sess := ledgerLoop(t, "quantise the 70b model", "quantise-70b")
	// The seed happens in loadLedger, which the child path calls with Origin set.
	l.loadLedger("quantise the 70b model")
	back, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if back.SetBy != "parent" {
		t.Errorf("a delegated objective was attributed to %q, want parent", back.SetBy)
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
	l, _ := ledgerLoop(t, "", "")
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
	l2, _ := ledgerLoop(t, "goal", "")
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
	l, _ := ledgerLoop(t, "goal", "")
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
	l, _ := ledgerLoop(t, "goal", "")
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

// TestExplicitGoalOutranksTheOpeningTask: a goal typed on purpose is not the same
// thing as whatever the first message happened to say, and `--goal` would be
// pointless if the two were equal.
func TestExplicitGoalOutranksTheOpeningTask(t *testing.T) {
	l, sess := ledgerLoop(t, "", "")
	l.Goal = "make the nightly export resumable"
	l.loadLedger("survey the repo and tell me what it holds")
	back, err := sess.GetLedger()
	if err != nil {
		t.Fatal(err)
	}
	if back.Objective != "make the nightly export resumable" {
		t.Errorf("objective = %q, want the stated goal", back.Objective)
	}
	if back.SetBy != "human" {
		t.Errorf("a --goal was attributed to %q", back.SetBy)
	}
}

// TestGoalReplacesAnObjectiveOnResume, and the task seed deliberately does not.
// The single-author rule constrains the model, not the author: a resume that
// passes --goal is the human restating their own destination, and ignoring it
// would make the flag a no-op on the one path where someone is most likely to
// reach for it. The opening task is the opposite case - it is the older turn's
// text arriving again, and must not clobber what the map holds.
func TestGoalReplacesAnObjectiveOnResume(t *testing.T) {
	l, sess := ledgerLoop(t, "the original ask", "")
	first, _ := sess.GetLedger()
	if first.Objective != "the original ask" {
		t.Fatalf("seed did not land: %q", first.Objective)
	}

	l.Goal = "actually: make it resumable"
	l.loadLedger("the original ask")
	if back, _ := sess.GetLedger(); back.Objective != "actually: make it resumable" {
		t.Errorf("an explicit --goal on a session that already had one was ignored: %q", back.Objective)
	}

	// Same session, no --goal, another turn's task text: the objective holds.
	l2, _ := ledgerLoop(t, "", "")
	l2.Sess = sess
	l2.loadLedger("and then run the suite")
	if back, _ := sess.GetLedger(); back.Objective != "actually: make it resumable" {
		t.Errorf("a later task re-seeded the destination: %q", back.Objective)
	}
}

func TestSessionLifecycleWithoutAGoal(t *testing.T) {
	t.Run("no goal, a task: seeded from the human's own words", func(t *testing.T) {
		l, sess := ledgerLoop(t, "add a main() guard to a.py", "")
		if l.Goal != "" {
			t.Fatal("test setup: this loop has a goal")
		}
		back, _ := sess.GetLedger()
		if back.Objective != "add a main() guard to a.py" || back.SetBy != "human" {
			t.Errorf("seed = %q / %q", back.Objective, back.SetBy)
		}
	})

	t.Run("no goal, no task: an empty map that still works", func(t *testing.T) {
		l, sess := ledgerLoop(t, "", "")
		back, err := sess.GetLedger()
		if err != nil || !back.Empty() {
			t.Fatalf("expected an empty map, got %+v / %v", back, err)
		}
		if got := l.LedgerStatus(); got != "" {
			t.Errorf("an absent map should add nothing to the footer, got %q", got)
		}
		// The tool still works: a route can be drawn with no destination yet.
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

	t.Run("no goal, a too-long task: no objective rather than a mangled one", func(t *testing.T) {
		l, sess := ledgerLoop(t, strings.Repeat("y", 5000), "")
		_ = l
		back, _ := sess.GetLedger()
		if back.Objective != "" {
			t.Errorf("an over-long task was truncated into the destination")
		}
	})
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
	l, sess := ledgerLoop(t, "fix the flaky test", "")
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

// TestSetGoalReplacesAndStaysAttributedToTheHuman is the window's write path
// (Session ▸ Set goal…), and the case `--goal` cannot cover: a goal set halfway
// through, after the map already holds one. The single-author rule constrains the
// model, so a human restating their own destination must always land - and it must
// land in the loop's cached copy too, or the status line keeps showing progress
// against a goal that no longer exists.
func TestSetGoalReplacesAndStaysAttributedToTheHuman(t *testing.T) {
	l, sess := ledgerLoop(t, "the first ask", "")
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
	l, sess := ledgerLoop(t, "an ask", "")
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
	l, _ := ledgerLoop(t, "", "")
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
			w := l.jobWake()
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
			// Claimed once: a delivery that could be drained twice is a second
			// interruption for the same ending.
			if again := l.jobWake(); again != nil {
				t.Errorf("the same firing was offered twice")
			}
		})
	}
}
