package agent

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// The ledger tool: the session's map. docs/polya-rewrite.md is the design; this
// file is only the part that touches the loop.
//
// It is the second self-contained tool after `read`, for the same reason: the
// whole answer is a rendered list computed in-process, so giving it a result file
// would create an inode to hold bytes the process is already holding
// (agent/read.go:13-27). The map is bounded by its own size targets, which is
// what makes that true here as well.

// loadLedger reads the stored map at the start of a run and seeds the
// destination from this session's own opening task if nobody has set one.
//
// Seeding is a harness write, and that is the whole point: the human's words
// become the objective without the model ever being handed a field it could
// rewrite. A task too long to fit the objective cap is not seeded at all rather
// than truncated - half a destination is a different destination (§2.5) - and the
// map then renders "no objective set", which is the prompt's cue to ask.
func (l *Loop) loadLedger(task string) {
	if l.Sess == nil {
		return
	}
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	doc, err := l.Sess.GetLedger()
	if err != nil {
		// A map the store cannot read is reported to the log and the run goes on
		// without one: the transcript still carries every call, so an unreadable
		// map costs the session its summary, not its work.
		l.logger().Error("ledger: could not read the stored map", "err", err)
		doc = model.Ledger{}
	}
	switch {
	case l.Goal != "" && doc.Objective != l.Goal:
		// An explicit --goal always lands, even over an objective the map
		// already holds. The single-author rule is about who may write the
		// destination, not about writing it once: the human is allowed to change
		// their mind, and a resume that restates the goal means exactly that.
		// Silently keeping the older words would make the flag a no-op on the
		// one path where it is most likely to be used.
		doc.Objective = l.Goal
		doc.SetBy = "human"
		l.saveLedgerLocked(doc)
		return
	case doc.Objective != "":
		l.ledger = doc
		return
	}
	if doc.Objective == "" {
		seed := task
		if seeded := seedObjective(seed, l.Origin); seeded != "" {
			doc.Objective = seeded
			// A child's destination was written by its parent, and the map says
			// so rather than letting a parent's scoping read as the human's ask.
			if l.Origin != "" {
				doc.SetBy = "parent"
			} else {
				doc.SetBy = "human"
			}
			l.saveLedgerLocked(doc)
			return
		}
	}
	l.ledger = doc
}

// saveLedgerLocked stores the map and refreshes the cached copy the status line
// reads. Callers hold ledgerMu.
func (l *Loop) saveLedgerLocked(doc model.Ledger) {
	st, err := l.Sess.PutLedger(doc)
	if err != nil {
		l.logger().Error("ledger: could not store the map", "err", err)
		l.ledger = doc
		return
	}
	l.ledger, l.ledgerStats = doc, st
}

// seedObjective is a human's words as a destination, or "" when they are too
// long or absent. Trailing whitespace is the only thing trimmed: the human's
// words go in as written.
func seedObjective(task, origin string) string {
	task = strings.TrimSpace(task)
	if task == "" || len(task) > model.LedgerMaxObjective {
		return ""
	}
	return task
}

// ledgerObservation answers a `ledger` call: read the stored map, fold this
// call's arguments into it, save it, and hand the whole map back.
//
// The read is from the store on every call rather than from the loop's own copy,
// and that ordering is load-bearing. The map has two authors - the model through
// this tool, the human through a window command - and a cached copy held across
// turns would let a model write quietly overwrite a destination the human set
// between turns. The mutex is what makes a *turn* safe: a loop's calls run
// concurrently (agent.go:2613-2641), so without it two `ledger` calls in one
// batch would each read-modify-write the same document and one update would
// vanish. crush's identical design is safe only because its runner serialises
// non-parallel tools (fantasy/agent.go:1705-1726); mini's does not.
func (l *Loop) ledgerObservation(action model.Action) env.Result {
	if l.Sess == nil {
		return env.Result{
			ReturnCode:    1,
			View:          "this session has no store, so the map has nowhere to be kept\n",
			ExceptionInfo: "ledger without a session store",
			Extra:         map[string]any{"exception_type": "LedgerUnwired"},
		}
	}
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()

	stored, err := l.Sess.GetLedger()
	if err != nil {
		return env.Result{
			ReturnCode:    1,
			View:          "the stored map could not be read: " + err.Error() + "\n",
			ExceptionInfo: err.Error(),
			Extra:         map[string]any{"exception_type": "LedgerUnreadable"},
		}
	}

	next, notes := stored.Apply(model.LedgerArgsOf(action.Args))
	raw, err := next.Bytes()
	if err != nil {
		return env.Result{ReturnCode: 1, View: "the map could not be stored: " + err.Error() + "\n",
			ExceptionInfo: err.Error()}
	}
	stats, err := l.Sess.PutLedger(next)
	if err != nil {
		// Nothing is reported as success here. A map the model believes it wrote
		// and that was not stored is the one failure mode that makes every later
		// turn's reasoning wrong, so the observation has to say so plainly.
		return env.Result{
			ReturnCode:    1,
			View:          "the map was NOT saved: " + err.Error() + "\n",
			ExceptionInfo: err.Error(),
			Extra:         map[string]any{"exception_type": "LedgerWriteFailed"},
		}
	}
	l.ledger, l.ledgerStats = next, stats
	notes = append(notes, next.WarnSize(raw)...)

	// The repairs and the size warnings go under the map, not above it: the map
	// is the thing the model came to read, and it is already the length it has to
	// budget for. This is also the only channel by which a coerced status or a
	// demoted `active` reaches the model, so it is not optional decoration.
	view := next.Render()
	if len(notes) > 0 {
		view += "\n\n" + strings.Join(notes, "\n")
	}
	return env.Result{
		ReturnCode: 0,
		View:       view + "\n",
		Extra:      map[string]any{model.LedgerCardKey: next.CardLine()},
	}
}

// LedgerCardLine is the map's collapsed card line as last seen by this loop. It
// is read off the cache rather than the store because the UI reads it on the
// paint path, where a statement with a disk behind it is not allowed - the same
// constraint that makes liveJobs() a cached read (fyneui.go:1031-1036).
//
// yagni: the cache refreshes at run start and on every map write, so a goal set
// from the window while a run is idle shows on the next turn rather than at
// once. Polling the store per repaint to close that gap is the wrong trade.
func (l *Loop) LedgerCardLine() string {
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	if l.ledger.Empty() {
		return ""
	}
	return l.ledger.CardLine()
}

// LedgerStatus is the footer fragment for the status line: progress, size, and
// whether the map says it is waiting on the human. "" when there is no map, so a
// session that never used the tool keeps the footer it has always had.
func (l *Loop) LedgerStatus() string {
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	if l.ledger.Empty() {
		return ""
	}
	done, _, pending, _ := l.ledger.Counts()
	parts := []string{}
	switch n := len(l.ledger.Items); {
	case n > 0:
		parts = append(parts, fmt.Sprintf("%d/%d done", done, n))
	case l.ledger.Objective != "":
		// A destination with no route is the map's opening state, and printing
		// only a byte count for it would read like a stalled counter.
		parts = append(parts, "no route yet")
	}
	if pending > 0 && l.ledger.Floor == model.FloorHuman {
		parts = append(parts, "awaiting you")
	}
	// The size the map is *now*, not its peak: the peak is what the row's counters
	// collect for §13, and what a human glancing at the footer wants is whether
	// the thing in front of them has grown.
	raw, _ := l.ledger.Bytes()
	parts = append(parts, humanBytes(int64(len(raw))))
	return "· " + strings.Join(parts, " · ")
}

// LedgerFloor reports who the map says has to move next. The loop asks this
// before it resumes itself on a delivery, which is what keeps a job finishing
// from answering a question that was actually put to the human (§5).
func (l *Loop) LedgerFloor() string {
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	return l.ledger.Floor
}

// MarkLooked records the harness's own fact that this session has been asked to
// examine its result. It is a loop method rather than a tool argument so the
// model cannot write it (§6): every peer that does real work at the finish
// boundary keeps the check outside the model-writable state, and none of them
// ships a `verified` status.
func (l *Loop) MarkLooked() {
	if l.Sess == nil {
		return
	}
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	doc := l.ledger
	doc.Looked = true
	st, err := l.Sess.PutLedger(doc)
	if err != nil {
		l.logger().Error("ledger: could not record the look-back", "err", err)
		return
	}
	l.ledger, l.ledgerStats = doc, st
}

// lookBackNote is the session's one look-back question, and it consumes the
// asking. Polya's fourth phase is "examine the result you have got", and the peer
// set is nearly unanimous in not modelling it: the closest thing to the real
// thing anywhere in the survey is zero's `acceptanceVerificationNudge`
// (guardrails.go:324-336), which is quoted structurally below - the negations are
// the substance, because "verify your work" without them is satisfied by a
// successful `go build` of code that does not do what was asked.
//
// Two differences from zero. It quotes the map's own `condition` rather than the
// raw objective, which is the one thing `condition` is for (§12.6) - no peer
// stores a criterion to check against, which is why their verification text has to
// be generic prose about tests. And it always leaves an exit ramp: without the
// "or stop anyway" sentence the note reads as a demand to keep working, which is
// how a look-back prompt becomes a continuation loop.
func (l *Loop) lookBackNote() (model.Message, bool) {
	l.mu.Lock()
	mutated := l.mutated
	l.mu.Unlock()
	if !mutated || l.Sess == nil {
		return model.Message{}, false
	}
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	doc := l.ledger
	if doc.Looked || len(doc.Items) == 0 {
		return model.Message{}, false
	}
	done, active, pending, _ := doc.Counts()
	// Only once the route is actually closed. A model that stops mid-route is
	// reporting where it got to, or asking something, and neither wants a
	// "did you check your result" prompt on top of it.
	if done == 0 || active > 0 || pending > 0 {
		return model.Message{}, false
	}
	doc.Looked = true
	if st, err := l.Sess.PutLedger(doc); err == nil {
		l.ledgerStats = st
	} else {
		l.logger().Error("ledger: could not record the look-back", "err", err)
	}
	l.ledger = doc

	condition := doc.Condition
	if condition == "" {
		condition = "(no condition was recorded - say what you took as done, and check that)"
	}
	return model.Message{
		"role": "user",
		"content": "The map says all " + strconv.Itoa(done) + " closed steps are done, so before this " +
			"session stops, examine the result rather than the report of it.\n\n" +
			"Check against the recorded condition: " + condition + "\n\n" +
			"That is the whole test. Not the shape or wording of your output, not that " +
			"pre-existing checks already passed, not that a number merely moved in the " +
			"direction you were asked to move it. Run one concrete check that exercises the " +
			"condition as written, and keep the scope of the check equal to the scope of the " +
			"claim - one file passing does not prove the feature works. If the check passes, " +
			"say so and cite what you ran. If it does not, or you cannot run such a check, " +
			"say that plainly and leave the condition unmet.\n\n" +
			"If the work genuinely is finished and examined, or you are stopping to report " +
			"where it stands, reply and stop; this is asked once per session.",
		"extra": map[string]any{"interrupt_type": model.KindLookBack},
	}, true
}

// SetGoal names the destination while the session is running, from the human's
// side - the window's Session ▸ Set goal… command, and the same write --goal makes
// at startup. It is a loop method rather than a store call because the loop holds a
// cached copy of the map for the status line, and a goal that reached the row but
// not the cache would show stale progress until the next turn.
//
// An existing objective is replaced: the single-author rule constrains the model,
// not the author, and a human restating what they want is the reason the rule
// exists. Over-long text is refused rather than truncated, for the reason in
// §2.5 - half a destination is a different destination.
func (l *Loop) SetGoal(objective string) error {
	if l.Sess == nil {
		return errors.New("this session has no store, so the goal has nowhere to be kept")
	}
	objective = strings.TrimSpace(objective)
	if len(objective) > model.LedgerMaxObjective {
		return fmt.Errorf("a goal must be at most %d characters; this is %d",
			model.LedgerMaxObjective, len(objective))
	}
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	doc := l.ledger
	if objective == "" {
		doc.Objective, doc.SetBy = "", ""
	} else {
		doc.Objective, doc.SetBy = objective, "human"
	}
	l.Goal = objective
	l.saveLedgerLocked(doc)
	return nil
}

// GoalText is the destination as the map holds it, for a form that prefills the
// current words so editing them is visibly an edit.
func (l *Loop) GoalText() string {
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	return l.ledger.Objective
}
