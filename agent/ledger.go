package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
)

// The ledger tool: the session's map. docs/polya-rewrite.md is the design; this
// file is only the part that touches the loop.
//
// It is the second self-contained tool after `read`, for the same reason: the
// whole answer is a rendered list computed in-process, so giving it a result file
// would create an inode to hold bytes the process is already holding
// (agent/read.go:13-27). The map is bounded by its own size targets, which is
// what makes that true here as well.

// loadLedger reads the stored map at the start of a run, and is the only place
// the human's --goal reaches it.
//
// It seeds nothing, in either kind of session. A top-level map starts with no
// destination because its opening message is an initial human input rather than a
// goal, and it can take a round or two of interaction to know what the deliverable
// is; a seed made whatever the human happened to type first into a destination they
// never agreed to, and attributed it to them. A child's opening prompt genuinely is
// its destination, and seeding was still the wrong mechanism there: it spent the
// one-shot `objective` field on a copy of bytes already in the child's context, so
// the child could never record its own reading. The guidance now rides in the
// subagent's prompt and the child writes the line. See docs/polya-rewrite.md §2.5
// and §1, as amended.
func (l *Loop) loadLedger() {
	if l.Sess == nil {
		return
	}
	if l.loadLedgerLocked() {
		// Announced after the map lock is released: QueueMessage tells the front
		// ends, and the window answers by reading the map's status line back
		// through this same loop.
		l.armGoalNotice(true)
	}
}

// loadLedgerLocked reads and maybe writes the stored map, reporting whether --goal
// just named a destination. Callers hold nothing.
func (l *Loop) loadLedgerLocked() bool {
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
	if l.Goal != "" && doc.Objective != l.Goal {
		// An explicit --goal always lands, even over an objective the map
		// already holds. One-shot is a rule about the tool, not about the human:
		// they may change their mind, and a resume that restates the goal means
		// exactly that. Silently keeping the older words would make the flag a
		// no-op on the one path where it is most likely to be used.
		doc.Objective = l.Goal
		doc.SetBy = model.SetByHuman
		l.saveLedgerLocked(doc)
		return true
	}
	l.ledger = doc
	return false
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

	args := model.LedgerArgsOf(action.Args)
	next, notes := stored.Apply(args)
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
	if args.Reset {
		// The loop holds the human's goal as well as the map. Left behind, it
		// would be re-seeded at the next run's load and the reset would last
		// exactly one observation. Clear it only after the write succeeded.
		l.Goal = ""
	}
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
	// "awaiting you" is the one thing here that a running turn contradicts: the
	// model owns the declaration and can leave it standing after the question is
	// moot, and a footer asking for the human while the session is mid-step is a
	// footer that gets ignored. Behaviour is unaffected - the loop still honours the
	// declared floor when it decides whether to resume (LedgerFloor).
	if pending > 0 && l.ledger.Floor == model.FloorHuman && !l.Running() {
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
// Subagents are excluded, and not because they do less work. The note is aimed at a
// session that is about to stop and can still pick the work back up; a subagent has no
// such option, because its final turn *is* its deliverable and there is nobody downstream
// of it but the parent's parser. So an injection that says "examine the result before you
// stop" lands on the one boundary where the text it displaces is the artifact: three
// reviews this session came back as "I'll print my full report verbatim" and an
// enumeration of findings withheld from a reply that never arrived, because the note
// invited a status report about the work at the exact moment the work had to be written
// out. A subagent's acceptance check is its report; the parent's look-back, which does
// get this note, is where the pair is examined.
// The note stays a verification prompt, by ruling: what the map has earned its keep on is
// being a better todo list, and the check against `condition` is the half that makes it one
// rather than a scratchpad. Whether a finished session should also *harvest* anything from
// itself - a memory to write, a learned skill to author - is a separate and open question,
// and it is deliberately not bolted on here. Doing so would make the one injected
// interruption in the loop carry two purposes, one of which has a better home: see
// agent/memory.go, which consolidates without touching any session's context at all.
func (l *Loop) lookBackNote() (model.Message, bool) {
	l.mu.Lock()
	mutated := l.mutated
	l.mu.Unlock()
	if !mutated || l.Sess == nil || l.Sess.Row.Kind == session.KindSubagent {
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
// An existing objective is replaced, by whoever wrote it and whatever the map
// holds: one-shot constrains the tool, not the author, and a human restating what
// they want is the reason the rule exists rather than something it protects
// against. Clearing it also frees the field for the model to name again, which is
// the right outcome - an empty destination is a question, not a locked door.
// Over-long text is refused rather than truncated, for the reason in §2.5: half a
// destination is a different destination.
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
	doc := l.ledger
	if objective == "" {
		doc.Objective, doc.SetBy = "", ""
	} else {
		doc.Objective, doc.SetBy = objective, model.SetByHuman
	}
	l.Goal = objective
	l.saveLedgerLocked(doc)
	l.ledgerMu.Unlock()

	// Arm the notice with the map released. The model has to be sent to read it,
	// because the destination it is working toward just changed and nothing in its
	// own context says so - and a clear arms the same way as a set, since carrying
	// on toward a destination the human has just withdrawn is the worse failure.
	l.armGoalNotice(objective != "")
	return nil
}

// armGoalNotice queues the message that sends the model to read the map.
//
// It is a queue row rather than a flag on the loop, which is what makes the change
// survive a restart: the destination moved, and if this process dies before the
// model is told, the next one still owes it the same sentence. The row supersedes
// its own group, so two edits inside one turn arrive as one notice.
func (l *Loop) armGoalNotice(set bool) {
	text := goalClearedNotice
	if set {
		text = goalSetNotice
	}
	// Harness-authored, like a job update or a skill refresh, so a front end puts
	// it on the waiting side where it cannot be mistaken for something the human
	// typed - and a resumed run can tell the two apart without reading prose.
	l.QueueMessage(model.Message{
		"role":    "user",
		"content": text,
		"extra": map[string]any{
			"interrupt_type":       model.KindGoalUpdate,
			model.GoalUpdateSetKey: set,
		},
	})
}

// The two shapes of the notice. They quote nothing from the map on purpose: a
// destination written twice is a destination that can disagree with itself, and the
// tool echo is where the model reads the words. The backticks are why these are
// interpreted strings rather than raw ones.
var goalSetNotice = "<system-notice id=\"goal\">\n" +
	"The human has just set this session's destination from the window. Their words are in " +
	"the map and nowhere else in this conversation, so call `ledger` before your next step: " +
	"the whole map comes back, with the objective, who set it, and the condition recorded " +
	"against it.\n\n" +
	"The destination is not yours to re-scope - `objective` is accepted only on the call " +
	"that creates the map, so a write from you now is refused. If what you read is not what " +
	"you understand the work to be, say so and ask: only the human can change it.\n" +
	"</system-notice>"

var goalClearedNotice = "<system-notice id=\"goal\">\n" +
	"The human has just cleared this session's destination. Call `ledger` before your next " +
	"step to read the map as it now stands: it holds no objective, and the field is open " +
	"again to whoever names the destination next.\n\n" +
	"Say what you believe the work is for, and ask whether it continues, rather than " +
	"carrying on toward a destination they have just withdrawn.\n" +
	"</system-notice>"

// GoalText is the destination as the map holds it, for a form that prefills the
// current words so editing them is visibly an edit.
func (l *Loop) GoalText() string {
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	return l.ledger.Objective
}

// LedgerMap is the map as it stands, for a front end that shows it live rather
// than as the record of one call. It answers from the copy the loop already holds
// under its own lock, which is the same reason LedgerStatus does: the paint path
// may not run a statement with a disk behind it (see GUI.liveJobs).
//
// The result shares its item slice with the loop's copy. That is deliberate and it
// is a read-only promise: Apply builds a whole new slice per write, so a reader
// that never writes cannot see a half-applied map, and a front end that sorted or
// edited what it got would be editing the session's map. Render, Summary and
// CardLine are the ways to say something about it.
func (l *Loop) LedgerMap() model.Ledger {
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	return l.ledger
}

// ClearHumanFloor retires a declared wait on the human, because the human has just
// moved.
//
// The `ledger` tool tells the model to bring the floor back to `none` itself when its
// question no longer needs asking, and that stays the right default - the model owns
// the claim. But relying on it alone leaves the map lying in the ordinary case where
// the human simply answered: the model takes the next step, the window is visibly
// working, and the one field that exists to say whose move it is still says
// "awaiting you". A field that contradicts what is on screen is worse than no field,
// and this needs no inference to fix: a message the human typed is the human moving.
//
// Only that clears it. A job firing, a goal notice, a skill refresh and a parent's
// message to a child all arrive with role user and none of them is an answer to a
// question - conflating the two is the failure docs/polya-rewrite.md §5 exists to
// prevent, and it is why the harness stops rather than resumes when the floor is the
// human's. So the discriminator is model.TypedByHuman, the same rule the window uses
// to decide which side of the transcript a card belongs on.
//
// The read goes to the store rather than to the loop's cached copy, as
// ledgerObservation's does: the map has two authors, and writing a stale copy back
// here would overwrite whatever the model changed in between.
func (l *Loop) ClearHumanFloor() {
	if l.Sess == nil {
		return
	}
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	doc, err := l.Sess.GetLedger()
	if err != nil {
		return // an unreadable map is left as its author left it
	}
	if doc.Floor != model.FloorHuman {
		return // nothing to retire, and no write to make
	}
	doc.Floor = model.FloorNone
	l.saveLedgerLocked(doc)
}

func runLedger(l *Loop, _ context.Context, action model.Action, _ model.ToolCall, _ io.Writer) callRun {
	return callRun{res: l.ledgerObservation(action)}
}
