package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// The ledger is the session's map: where the destination is, where the route
// currently stands, which trails dead-ended, and whose move it is. The
// transcript is the territory - everything actually walked, in order, with
// evidence - and the map exists so that a session does not have to re-read the
// territory to know where it is. docs/polya-rewrite.md is the design; this file
// is the part of it that has no opinions about storage or prompts.
//
// Two of its fields are not writable by the model, and that is the whole
// enforcement of "clarification only": `objective` is the human's own words and
// the tool schema does not offer it, so a re-scoped destination has to be said
// out loud rather than slipped into a map update (§2.5). `looked` is owned by
// the harness for the parallel reason (§6): a check the model can mark done is a
// claim, not a check, which is why no harness in the peer survey has a `verified`
// status value.

// Item statuses. `abandoned` is the one the peer set mostly lacks: crush and
// qwen-code can only delete an item, which reads identical to never having
// considered it, so a long session re-walks a dead trail after every
// compaction (docs/ledger-survey.md §1.2, docs/polya-rewrite.md §7).
const (
	LedgerPending   = "pending"
	LedgerActive    = "active"
	LedgerDone      = "done"
	LedgerAbandoned = "abandoned"
)

// Who wrote the destination. Authorship is carried rather than inferred, for the
// same reason the opening transcript row carries it (agent/agent.go:1781-1800):
// a map that cannot say who named its goal cannot be trusted about it.
//
// SetByParent is RETIRED, not deleted. Rows written while the objective was
// seeded from the opening prompt carry it, and a resumed session must still be
// able to say who set its goal - the rule for a stored value is docs/polya-rewrite.md
// section 9's: retire, do not delete. Nothing writes it since the seed went away.
const (
	SetByHuman  = "human"
	SetByModel  = "model"
	SetByParent = "parent"
)

// Whose move it is. This exists because a turn with no tool call is the only way
// the model can ask a question, and that one signal currently also means
// "finished" - so a background job finishing can answer the model's own question
// out from under it (docs/polya-rewrite.md §5, and the conflation recorded at
// agent/agent.go:1959-1965).
const (
	FloorNone  = "none"  // nobody is waiting; the run simply stopped
	FloorHuman = "human" // a question is outstanding; only the human can move
	FloorWork  = "work"  // waiting on jobs or subagents to report
)

// Size targets. Every one of these is SOFT: an over-large map is written and the
// warning rides in the observation, because a rejected map update leaves the
// stale map standing, which is worse than a big one, and because the eventual
// hard cap should be picked from the recorded peaks rather than from this number
// (docs/polya-rewrite.md §2.8, §13).
const (
	LedgerMaxItems = 24
	LedgerMaxBytes = 8 * 1024
	// LedgerMaxNote is a warning threshold, never a cut. Ledger text is the
	// session's own words and the harness does not get to decide which of them
	// are wasted space: an over-long note is stored whole and reported, which is
	// §2.8's rule applied to a field instead of the map as a whole.
	LedgerMaxNote      = 240
	LedgerMaxCondition = 2000
	// LedgerMaxObjective bounds the destination, whoever wrote it. 4000 is the number zero
	// (sessions/goal.go:10) and codex (protocol.rs:4587) arrived at separately,
	// and both *reject* oversize rather than truncating - which is right for the
	// objective in particular, because half a goal statement is a different goal.
	LedgerMaxObjective = 4000
)

// LedgerItem is one line of the route.
type LedgerItem struct {
	Content string `json:"content"`
	Status  string `json:"status"`
	// Note carries two duties and nothing else: on `abandoned`, why the trail is
	// dead; on `done`, the fact you would otherwise have to go and look up again.
	// Both exist because of the same constraint - every fact the map drops has to
	// be recovered by re-reading territory that has left the window (§4).
	Note string `json:"note,omitempty"`
}

// Ledger is the map. Its zero value is an empty map, which is what a session
// that has never called the tool holds.
type Ledger struct {
	// Objective is the destination, stated once and never amended, and SetBy
	// names who stated it: the human through --goal or Session > Set goal, or the
	// model on the call that creates the map. Whoever wrote it, the second write
	// is refused (Apply, and docs/polya-rewrite.md section 2.5) - the field is
	// writable so that a session whose human never named a goal can still hold
	// one, and one-shot so that a destination cannot drift.
	Objective string       `json:"objective,omitempty"`
	SetBy     string       `json:"set_by,omitempty"`
	Condition string       `json:"condition,omitempty"`
	Items     []LedgerItem `json:"items,omitempty"`
	Floor     string       `json:"floor,omitempty"`
	// Looked is the harness's record that this session has been asked to examine
	// its result and has answered. Nothing in the peer set distinguishes done
	// from done-and-checked, because a model-writable `verified` is bookkeeping;
	// so this field is written by the loop and only read here (§6).
	Looked bool `json:"looked,omitempty"`
}

// ParseLedger decodes a stored map. An empty document is not an error: it is
// what every session begins with, and a decode failure on a real body is
// reported rather than swallowed, because a map the harness cannot read is a
// session that silently lost its place.
func ParseLedger(raw string) (Ledger, error) {
	if strings.TrimSpace(raw) == "" {
		return Ledger{}, nil
	}
	var l Ledger
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		return Ledger{}, fmt.Errorf("ledger: unreadable map: %w", err)
	}
	return l, nil
}

// Bytes marshals the map for storage.
func (l Ledger) Bytes() ([]byte, error) {
	return json.Marshal(l)
}

// Empty reports whether the map holds nothing at all. A map with an objective
// but no route is not empty - the destination is the part a resumed session
// needs most.
func (l Ledger) Empty() bool {
	return l.Objective == "" && l.Condition == "" && len(l.Items) == 0
}

// Counts returns items by status, in the order the summary line prints them.
func (l Ledger) Counts() (done, active, pending, abandoned int) {
	for _, it := range l.Items {
		switch it.Status {
		case LedgerDone:
			done++
		case LedgerActive:
			active++
		case LedgerAbandoned:
			abandoned++
		default:
			pending++
		}
	}
	return
}

// Remaining is the work still on the map. `abandoned` is excluded on purpose:
// zero's planStatusRemaining does the same (guardrails.go:144) so that a
// strategy the model gave up on never counts as unfinished work, and a map that
// counted it would argue with the model forever about a trail it closed.
func (l Ledger) Remaining() int {
	done, active, pending, _ := l.Counts()
	_ = done
	return active + pending
}

// Coerce repairs what the model sent into something the map can hold, and
// returns one line per repair so the observation can report them. Nothing here
// rejects a call: an unparseable status is not worth losing the map update over,
// and the reported repair is what lets the model correct it next turn. That is
// zero's rule for a rejected update freezing the panel on the previous plan
// (update_plan.go:128-132), and mini's own for timeout_s (actions.go:151-156).
func (l *Ledger) Coerce() []string {
	var notes []string
	// Reported, never cut. Section 2.5 refuses a truncated objective outright,
	// and this branch was the inconsistency it warns about ("do not copy zero's
	// inconsistency of truncating the objective to 512 bytes on the compaction
	// path only") while claiming the rule elsewhere. A write can no longer reach
	// here oversize - Apply refuses one before Coerce runs - so this can only
	// fire on a stored row, and losing half a destination is not a repair.
	if len(l.Objective) > LedgerMaxObjective {
		notes = append(notes, fmt.Sprintf(
			"the stored objective is %d characters, over the %d limit",
			len(l.Objective), LedgerMaxObjective))
	}
	if len(l.Condition) > LedgerMaxCondition {
		// The bound is in bytes but a cut must not leave half a rune in the
		// map the model reads back. Back off to the start of the rune that
		// straddles the bound and report the length actually kept.
		cut := LedgerMaxCondition
		for cut > 0 && !utf8.RuneStart(l.Condition[cut]) {
			cut--
		}
		l.Condition = l.Condition[:cut]
		notes = append(notes, fmt.Sprintf(
			"condition truncated to %d characters", len(l.Condition)))
	}

	// Drop blank lines rather than refusing the write: a model that emitted an
	// empty item meant no line, not a broken map.
	kept := l.Items[:0]
	for _, it := range l.Items {
		// Folded for the table, then left alone. There is no length target here
		// at all: §2.8 sets one for the note, the item count and the marshalled
		// map, and never one for content, so this cap was code nobody had asked
		// for - and a silently shortened route line is the worst of the three
		// options, since the map's job is to say what the session concluded.
		content := foldText(it.Content)
		if content == "" {
			notes = append(notes, "dropped an item with no content")
			continue
		}
		status, repaired := coerceStatus(it.Status)
		if repaired != "" {
			notes = append(notes, fmt.Sprintf(
				"item %q had status %q, treated as %s", shorten(content, 40), repaired, status))
		}
		// Folded to one line so the map still renders as a table, and then left
		// alone. The cap above is a target the model is told about, not a limit
		// the harness enforces: §4.2 makes the note the whole reason a `done`
		// line carries information into a rebuilt context, so trimming one is
		// how a map loses the fact it exists to hold. §4.3 says auto-trimming is
		// off the table permanently, and this was auto-trimming.
		note := foldText(it.Note)
		if len(note) > LedgerMaxNote {
			notes = append(notes, fmt.Sprintf(
				"the note on item %q is %d characters, over the %d it is meant to stay under; it is stored whole, so condense it yourself if the map has outgrown its value - the whole map is re-injected at every compaction",
				shorten(content, 40), len(note), LedgerMaxNote))
		}
		kept = append(kept, LedgerItem{Content: content, Status: status, Note: note})
	}
	l.Items = kept

	if n := len(l.Items); n > LedgerMaxItems {
		notes = append(notes, fmt.Sprintf(
			"the map holds %d items, over the %d it is meant to stay under; condense it - the whole map is re-injected at every compaction, so every line is paid for by the rest of the session",
			n, LedgerMaxItems))
	}
	if demoted := singleActive(l.Items); demoted > 0 {
		notes = append(notes, fmt.Sprintf(
			"only one item may be active, so the earlier %d %s marked done",
			demoted, map[bool]string{true: "was", false: "were"}[demoted == 1]))
	}
	floor, repaired := coerceFloor(l.Floor)
	if repaired != "" {
		notes = append(notes, fmt.Sprintf("floor %q is not one of human|work|none, treated as %s", repaired, floor))
	}
	l.Floor = floor
	return notes
}

// singleActive keeps the LAST claim in progress and closes the ones before it,
// which is zero's choice (update_plan.go:170-187) rather than oh-my-pi's
// demotion to pending (todo.ts:125-141): a model holding two open items has
// usually finished the first and forgotten to tick it. The demotion is reported
// in the observation, so if that guess is wrong the model sees it and says so.
func singleActive(items []LedgerItem) int {
	last := -1
	count := 0
	for i, it := range items {
		if it.Status == LedgerActive {
			count++
			last = i
		}
	}
	if count <= 1 {
		return 0
	}
	demoted := 0
	for i := range items {
		if i != last && items[i].Status == LedgerActive {
			items[i].Status = LedgerDone
			demoted++
		}
	}
	return demoted
}

// coerceStatus maps the words a model actually reaches for onto the four
// statuses. The table is zero's synonym list (update_plan.go:152-168) with one
// deliberate split: `blocked` does NOT become abandoned. In zero the same word
// means "gave up" in a plan and "waiting on the user" in a goal; mini has one
// document, so it needs one meaning, and waiting on the user is the floor's job,
// not an item's.
func coerceStatus(s string) (status, rejected string) {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "", LedgerPending:
		return LedgerPending, ""
	case LedgerActive, "in_progress", "in progress", "doing", "working",
		"current", "ongoing", "started", "wip":
		return LedgerActive, ""
	case LedgerDone, "completed", "complete", "finished", "closed", "resolved", "ok", "passed":
		return LedgerDone, ""
	case LedgerAbandoned, "failed", "fail", "error", "errored", "cancelled",
		"canceled", "dropped", "skipped", "aborted", "dead end", "deadend":
		return LedgerAbandoned, ""
	}
	// An unrecognized status is reported with the word the model used, so the
	// repair is actionable rather than mysterious.
	return LedgerPending, strings.TrimSpace(s)
}

func coerceFloor(s string) (floor, rejected string) {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case FloorNone, "nothing", "self", "unknown":
		return FloorNone, ""
	case FloorHuman, "user", "waiting on the user", "waiting on you", "you":
		return FloorHuman, ""
	case FloorWork, "jobs", "job", "background", "subagent", "children", "async":
		return FloorWork, ""
	}
	if strings.TrimSpace(s) == "" {
		return FloorNone, ""
	}
	return FloorNone, strings.TrimSpace(s)
}

// WarnSize reports the byte target being exceeded, once the map has been
// marshalled. Kept out of Coerce so the caller measures the bytes it actually
// intends to store.
func (l Ledger) WarnSize(raw []byte) []string {
	if n := len(raw); n > LedgerMaxBytes {
		return []string{fmt.Sprintf(
			"the map is %s, over the %d KiB it is meant to stay under; condense it - notes and old completed lines are the cheapest thing to shorten",
			humanBytes(n), LedgerMaxBytes/1024)}
	}
	return nil
}

// Render is the map as text: the observation the model gets back, and what the
// front end shows. The echo is the whole read-back path - mini does not
// re-inject the map per turn, because the live context's prefix is byte-identical
// by design (model/compaction.go:18,44), and codex's 12-byte "Plan updated" ack
// beside a full list for the human is the failure this avoids (§1.5).
func (l Ledger) Render() string {
	var b strings.Builder
	if l.Objective != "" {
		by := l.SetBy
		if by == "" {
			by = "unattributed"
		}
		fmt.Fprintf(&b, "objective (%s): %s\n", by, l.Objective)
	} else {
		b.WriteString("objective: (none set - ask the human what the destination is, then name it in `objective`; the map accepts it only on the call that creates the route, so make it the line the session can be measured against)\n")
	}
	if l.Condition != "" {
		fmt.Fprintf(&b, "condition: %s\n", l.Condition)
	}
	if len(l.Items) == 0 {
		b.WriteString("\n(no route yet)\n")
	} else {
		b.WriteString("\n")
		for i, it := range l.Items {
			fmt.Fprintf(&b, "%2d %-9s %s", i+1, "["+it.Status+"]", it.Content)
			if it.Note != "" {
				fmt.Fprintf(&b, " — %s", it.Note)
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("\n" + l.Summary())
	return strings.TrimRight(b.String(), "\n")
}

// Summary is the one-line footer: counts, floor, and the size the map has grown
// to. The size is here because the soft cap only works if the model can see it
// moving (docs/polya-rewrite.md §13).
func (l Ledger) Summary() string { return l.summary(false) }

// SummaryWhen is the footer with the floor clause dropped while a turn is in
// flight.
//
// A human floor means "only the human can move", and a session that is generating a
// step, running a command or waiting on a model call is visibly not that. The model
// owns the declaration and the tool tells it to retire the floor when the question no
// longer needs asking, but a model that declares a wait and then carries on is not
// going to correct itself on the same turn it got it wrong - and a rail that says
// "waiting on the human" over a transcript of work in progress is a rail nobody
// believes afterwards. So the front end that can see the loop prefers what it can
// see. Summary keeps the clause for the observation, where the model is being shown
// its own declaration back and needs to see it stand.
//
// This is display only. The loop's use of Floor - stopping rather than letting a job
// delivery answer a question (docs/polya-rewrite.md §5) - reads the field itself and is
// deliberately untouched, so retiring a stale claim from the screen never changes
// whether a run resumes.
func (l Ledger) SummaryWhen(turnActive bool) string { return l.summary(turnActive) }

func (l Ledger) summary(turnActive bool) string {
	done, active, pending, abandoned := l.Counts()
	parts := []string{}
	if n := len(l.Items); n > 0 {
		parts = append(parts, fmt.Sprintf("%d/%d done", done, n))
	} else {
		parts = append(parts, "empty map")
	}
	if active > 0 {
		parts = append(parts, fmt.Sprintf("%d active", active))
	}
	if pending > 0 {
		parts = append(parts, fmt.Sprintf("%d pending", pending))
	}
	if abandoned > 0 {
		parts = append(parts, fmt.Sprintf("%d abandoned", abandoned))
	}
	if !turnActive {
		switch l.Floor {
		case FloorHuman:
			parts = append(parts, "waiting on the human")
		case FloorWork:
			parts = append(parts, "waiting on running work")
		}
	}
	if l.Looked {
		parts = append(parts, "result examined")
	}
	raw, _ := l.Bytes()
	parts = append(parts, "map "+humanBytes(len(raw)))
	return strings.Join(parts, " · ")
}

// CardLine is the collapsed transcript card: the event, not the body, matching
// what a read card shows (model.ReadResult.CardLine) for the same reason.
func (l Ledger) CardLine() string {
	done, active, pending, abandoned := l.Counts()
	_ = abandoned
	if len(l.Items) == 0 {
		return "map cleared"
	}
	line := fmt.Sprintf("%d/%d done", done, len(l.Items))
	switch {
	case active > 0:
		line += " · " + shorten(l.Items[activeIndex(l.Items)].Content, 60)
	case pending > 0:
		line += " · next: " + shorten(l.Items[nextPendingIndex(l.Items)].Content, 60)
	}
	return line
}

func activeIndex(items []LedgerItem) int {
	for i, it := range items {
		if it.Status == LedgerActive {
			return i
		}
	}
	return -1
}

func nextPendingIndex(items []LedgerItem) int {
	for i, it := range items {
		if it.Status == LedgerPending {
			return i
		}
	}
	return -1
}

// LedgerArgs is what the `ledger` tool call carries. `condition` is special:
// absent means "unchanged" and an explicit "" means "cleared", because a routine
// status tick must not be able to erase the destination by forgetting it. That is
// the one departure from full-replace in this design, and it is the part of it
// that protects §12.2's "clarification only".
type LedgerArgs struct {
	// Reset is set by an empty argument object and by nothing else. It clears
	// the whole map, including the fields a normal write cannot reach: the
	// destination, the look-back flag and the floor. A partial call that merely
	// forgot its keys must never look like this.
	Reset bool
	// Objective is writable but not amendable: Apply takes it only while the
	// map holds none, so HasObjective means "this call is trying to name the
	// destination", which is a different act from every other field here.
	Objective    string
	HasObjective bool
	Items        []LedgerItem
	HasItems     bool
	Condition    string
	HasCond      bool
	Floor        string
	HasFloor     bool
}

// LedgerArgsOf reads the map's model-writable half out of a tool call's
// arguments.
func LedgerArgsOf(args map[string]any) LedgerArgs {
	var out LedgerArgs
	out.Reset = len(args) == 0
	if raw, ok := args["objective"]; ok {
		out.HasObjective = true
		if s, ok := raw.(string); ok {
			out.Objective = s
		}
	}
	if raw, ok := args["items"]; ok {
		out.HasItems = true
		out.Items = ledgerItemsOf(raw)
	}
	if raw, ok := args["condition"]; ok {
		out.HasCond = true
		if s, ok := raw.(string); ok {
			out.Condition = s
		}
	}
	if raw, ok := args["floor"]; ok {
		out.HasFloor = true
		if s, ok := raw.(string); ok {
			out.Floor = s
		}
	}
	return out
}

// Line is the map write as one column of text: what this call asked to be true.
// It is built from the arguments and not from the stored map, because the row is
// written when the call is issued, before anything is merged.
func (a LedgerArgs) Line() string {
	if a.Reset {
		return "map reset"
	}
	parts := []string{fmt.Sprintf("%d items", len(a.Items))}
	if a.HasObjective {
		if strings.TrimSpace(a.Objective) == "" {
			parts = append(parts, "objective cleared?")
		} else {
			parts = append(parts, "objective set")
		}
	}
	if a.HasCond {
		if strings.TrimSpace(a.Condition) == "" {
			parts = append(parts, "condition cleared")
		} else {
			parts = append(parts, "condition set")
		}
	}
	if a.HasFloor && a.Floor != "" {
		parts = append(parts, "floor="+a.Floor)
	}
	return strings.Join(parts, " \u00b7 ")
}

func ledgerItemsOf(raw any) []LedgerItem {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]LedgerItem, 0, len(list))
	for _, v := range list {
		switch e := v.(type) {
		case map[string]any:
			it := LedgerItem{}
			it.Content, _ = e["content"].(string)
			it.Status, _ = e["status"].(string)
			it.Note, _ = e["note"].(string)
			out = append(out, it)
		case string:
			// A bare string is a pending line. Models do this when they are
			// sketching a route, and refusing the call loses the route.
			out = append(out, LedgerItem{Content: e, Status: LedgerPending})
		}
	}
	return out
}

// Apply folds one tool call's arguments into the stored map and returns the
// result plus the repairs worth reporting. `looked` is not in LedgerArgs at all,
// so it survives every model write by construction rather than by being re-sent.
//
// The objective is in LedgerArgs and is still protected, which is the part of
// the old "no path to the field" enforcement that has to be done by hand now
// (docs/polya-rewrite.md section 2.5, as amended): it is taken only while the map
// holds none, so it is writable at creation and immutable afterwards. The rule
// lives here rather than in the schema because the schema cannot see the stored
// map - `objective` is advertised on every call, and Apply is the only place that
// knows whether the slot is still free.
func (l Ledger) Apply(a LedgerArgs) (Ledger, []string) {
	if a.Reset {
		// A reset is a fresh start, not an amendment: it clears what the
		// one-shot rule protects and what the harness owns, so the next
		// compaction cannot carry a withdrawn destination forward. Saying so
		// in the observation is what keeps it from being an accident.
		return Ledger{}, []string{"the map was reset: destination, route, condition, floor and look-back cleared"}
	}
	next := l
	var notes []string
	next.Items = append([]LedgerItem(nil), l.Items...)
	if a.HasObjective {
		obj := strings.TrimSpace(a.Objective)
		switch {
		case obj == "":
			// Clearing is the human's act, in both directions: an empty
			// objective from the tool is a mistake, not a reset, and honouring it
			// would make "I forgot to include the field" the way to lose the
			// destination.
			notes = append(notes, "an empty objective does not clear the destination: it holds whatever is already set")
		case l.Objective != "":
			notes = append(notes, fmt.Sprintf(
				"the objective is already set (%s) and cannot be amended through this tool; only the human can change or clear it, with --goal or Session > Set goal",
				oneLine(l.Objective, 120)))
		case len(obj) > LedgerMaxObjective:
			// Refused, not truncated: half a destination is a different
			// destination (section 2.5).
			notes = append(notes, fmt.Sprintf(
				"the objective was not stored: %d characters, over the %d limit - name it in fewer words",
				len(obj), LedgerMaxObjective))
		default:
			next.Objective, next.SetBy = obj, SetByModel
		}
	}
	if a.HasItems {
		next.Items = a.Items
		if len(next.Items) == 0 && len(l.Items) > 0 {
			// Clearing the route is legal - the work changed shape - but it is
			// also the most likely accident in a full-replace design, so it is
			// said out loud rather than silently redrawing the map.
			notes = append(notes, "the map now has no items: the route was cleared")
		}
	}
	if a.HasCond {
		next.Condition = a.Condition
	}
	if a.HasFloor {
		next.Floor = a.Floor
	}
	extra := next.Coerce()
	return next, append(notes, extra...)
}

// IsWorkPending reports whether the map still holds open route lines. The loop
// uses it to decide whether a look-back check is owed (§6) - never to gate a
// stop, which the design rules out: the moment a map can block the model from
// finishing, lying about the map becomes the cheap way out.
func (l Ledger) IsWorkPending() bool { return l.Remaining() > 0 }

func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// foldText flattens a field for storage. The map renders as a table - one row per
// item, columns aligned - so a newline would break the row and a run of spaces the
// columns. That is the only thing done to ledger text: nothing is ever cut, which is
// why this does not take a length and is not oneLine.
func foldText(s string) string { return strings.Join(strings.Fields(s), " ") }

// oneLine flattens a field and cuts it to a length. It survives only for quoting
// ledger text inside another message - the objective quoted back in a refusal, a
// command in a job line - where the full text is on screen beside the quote. It is
// not used to store anything.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	return shorten(s, max)
}
