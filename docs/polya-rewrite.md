# The Map and the Territory: the `ledger` Tool, and the Pólya Rewrite

> **Status 2026-12-16 (GUI-only).** The one-shot CLI (`-p/--print`, `-y/--yolo`,
> `-t/--task`, `-r/--resume`, `-o/--output` at run time, `--exit-immediately`, `--goal`),
> the print front end and its slash commands were retired. `mini` now opens the desktop
> window; actions live in its menus and chords (Run ▸ Mode with Alt+1/2/3, View ▸ Show
> thinking, Help ▸ Menus and keyboard shortcuts with ⌘/, Session ▸ Memory, Run ▸ Compact
> now with Alt+4, the platform's shortcut modifier + Enter (⌘ on macOS, Ctrl elsewhere) for a newline, Run ▸ Quit / Session ▸ End session) and are
> documented by `mini help` (`help/topics.go`) and `README.md`. Terminal `mini config`
> and `mini sessions` remain for maintenance, including `mini sessions export -o FILE`.
> Passages below that describe printing, headless runs, typed command words or the old
> flags are historical design rationale, not behaviour that ships; the specific ones
> are marked where they occur.
> In particular §§7 and 10 cite headless runs as if they were still a mode.

Design doc, 2026-11-25. Groundwork: `docs/ledger-survey.md` (the checklist half of the
peer set) and three follow-up surveys of the halves that doc did not cover — how peers
hold a *problem statement*, how they model *verification and finishing*, and how they
detect *non-progress*. Peer citations below were re-opened in this session; the survey's
§9 records what was checked and the slips found there.

**Premise.** `mini`'s system prompt is a coding agent's prompt with an episode's shape
underneath it, both inherited from mini-swe-agent. A census of the 261-line system
template says it plainly: `command` 19, `file` 17, `task` 17, `bash` 9, `issue` 4,
`edit` 3, `plan` 1 — and `problem` **0**, `goal` **0**, `progress` **0**, `outline` **0**.
There is no noun in it for the thing problem-solving is about.

**The organizing image, which settles most of the design.** *The ledger is the map; the
session is the territory currently being explored.* The transcript, the result files and
the job registry are the territory — everything that was actually walked, in order, with
evidence. The ledger is the map drawn over it: where the destination is, where the route
currently stands, which trails dead-ended, and whose hands are on the wheel.

That single distinction answers the questions the survey left open. A map is *small,
editable, and re-readable at a glance*; a territory is none of those. It is also why a
checklist tool is the wrong object: a checklist records intentions, a map records
position.

**Amended 2026-12.** The same image now names the durable layers above a session: a
trail is a session's verbatim path in the territory, scent is the cheap cue that leads
back to it, an annotation is a lesson on the map carrying a trail coordinate, and a
route is a learned skill worth walking again. The ledger remains the *live* map of one
expedition; annotations and routes are the durable ones and are loaded at session start.
Nothing here makes the ledger a cross-session memory store.

---

## 1. Scope of the MVP

The human sets the destination when they have one; the model draws and redraws the route.
That was deliberately the smaller system: no approval protocol, no revision counter, no
`planId` foreign key, and no trust split - and it is the shape that lets the bugs be found
in the map rather than in the permission model.

**Amended the same day.** "The human says what the destination is" described a session that
has already been clarified, and most sessions have not been. An opening message is a
starting point, and it can take a round or two of interaction before there is something
actionable to write down. Seeding the objective from that first message therefore recorded a
destination nobody had agreed to, under the human's name, and - because the field had exactly
one legal author - left the model no way to record what the session was for at all. The seed
is gone: the map starts empty, and takes its destination from whoever names one first (§2.5).

A child is the case where the opening prompt genuinely *is* the goal - goal plus constraints
plus seed information plus suggested avenues of attack, with its authorship carried and never
inferred (`agent/agent.go:1781-1800`). Seeding was still the wrong mechanism there: it spent
the one-shot field on a copy of bytes already in the child's context, so the child could not
record its own reading of the task it had been given. The child's prompt now tells it to write
that line itself, and `set_by` says who wrote it.

Everything gated on autonomy — budgets, continuation limits, self-continuation, verifier
subagents, model escalation — is out of scope, and §11 says why that is a design position
rather than a deferral.

---

## 2. The ledger's schema

One document per session, held on the session row: `ledger TEXT` beside the columns
`sessions` already carries. Not a table (it is one document, never queried by item), not
a sidecar file (qwen-code's `todos/<sessionId>.json` is written and **never read back by
production code** — `readTodosForSession` at `todoWrite.ts:643` has zero non-test
callers, so a resumed session only "has" its todos because the transcript still echoes
them), and not transcript-only (codex's plan is a *transient, non-durable event* —
`policy.rs:162` — and its compaction eats it with nothing noticing).

```jsonc
{
  "objective": "string, ≤4000 — the human's own words. Not writable by the model.",
  "condition": "string, ≤2000 — what would count as having solved it",
  "items": [ { "content": "string", "status": "pending|active|done|abandoned",
               "note": "string, ≤240" } ],
  "floor":   "human|work|none",
  "looked":  false
}
```

Rulings, each one a peer finding rather than an invention:

1. **Full replace, one call, one verb.** Five of six peers do it; qwen-code pins it with
   a test asserting the schema has no `properties.merge` (`todoWrite.test.ts:1013-1021`).
   Patch verbs are how oh-my-pi arrived at 736 + 543 + 802 + 469 lines across ~40 files.
2. **No ids.** Identity is position and text, as in codex (`plan.rs` has none, so a
   full-replace feature is 199 lines and race-free by construction). zero re-mints ids
   from the index every call, which makes them useless, and its TUI matches steps by
   *content* anyway (`plan_panel.go:38-45`).
3. **Four statuses.** The three everyone converges on, plus `abandoned`. `done` rather
   than `completed` and `active` rather than `in_progress` because the map metaphor wants
   short words, but the peer-set names are fine if consistency is valued. **`abandoned`
   is not optional here**: it is the state the metacognition requirement needs, and it is
   the one thing crush (`todos.go:59`) and qwen (`todoWrite.ts:53`) cannot express —
   there, deleting an item is indistinguishable from never having considered it.
4. **`note` carries two duties, and it is free text the harness never parses.** On an
   `abandoned` item it is *why the trail is dead*; on a `done` item it is *the fact you
   would otherwise have to go and look up again* — the file, the flag, the number, the
   shape of the fix. Both exist for the same reason, which is §4: a session runs through
   several compaction cycles, and every fact the map does not carry has to be recovered by
   re-reading territory that is no longer in the window. zero is the only peer that
   survives a rebuild still saying either thing: `extractLatestPlan` emits
   `- [failed] <content>` plus `Notes: <notes>` inside the block frozen under
   `## Preserved state (active plan + loaded skills; carried across compaction)`
   (`compaction_preserve.go:86-93`, `:46-53`). oh-my-pi has `abandoned` but no reason, so
   a dropped trail re-reads as noise (`todo.ts:667` renders `(dropped)` and the summary
   counts only open tasks). **The note is never a validation requirement** — absence is
   corrected by the prompt, not by a rejected call (§3).
5. **`objective` is writable once, by whoever gets there first, and immutable after that;
   `condition` is the model's clarification of it.** The first draft enforced the destination
   by *absence* - the schema had no field that means it, so a re-scoped goal had to be said
   out loud and could not be slipped into the map. Absence is a better guarantee than a check,
   but it held only while the harness was the field's sole other writer, and the harness wrote
   it from the opening message (§1). So the rule is one-shot rather than human-only, and it is
   enforced in `Ledger.Apply`: taken while the map holds no objective, refused with a note
   afterwards, never cleared by the tool, never truncated. A re-scope still has to be said out
   loud, because moving a settled destination takes the human's own write - `--goal` or
   Session > Set goal - and the refusal names it. The cap is 4000 and oversize is **rejected,
   not truncated** - three codebases chose that number independently (zero
   `sessions/goal.go:10`, codex `protocol.rs:4587`, oh-my-pi inherited it) - and `Coerce` no
   longer cuts an objective either, which was this section warning against zero's
   inconsistency while shipping the same one.

**Amended 2026-12-11.** An empty-object `ledger` call resets the whole map,
including a destination the human set. That is a fresh start, not an amendment:
leaving the old destination behind would carry a withdrawn goal into the next
compaction, which is the exact failure this section was written to prevent. The
loop clears its cached `Goal` in the same successful write, so the next run's
`loadLedger` cannot re-seed what was just reset. `items: []` still clears only
the route; a call that forgets `items` remains refused, so a reset has to be
said rather than implied.

6. **`condition` is the target the look-back check is aimed at, which is why it exists.**
   No peer stores an unknown/data/condition triple; the nearest are oh-my-pi's interview
   demanding *"Binary/deterministic success criteria — evaluator-verifiable without
   judgment: tests pass, command exits 0, score ≥ N, file exists with property X. Reject
   subjective 'works well / clean / done'"* (`guided-goal-interview.md:21` — structure
   enforced by prompt, storage left a string) and qwen's four ranked `proofKind`s. That is
   the pattern to follow: **the store holds the text, the prompt holds the shape.** Its
   payoff is in §6 — mini can generate the look-back nudge by quoting the map's own
   condition back, where zero has to splice in the raw objective
   (`acceptanceVerificationNudge(objective string)`, `guardrails.go:324`).
7. **No `active_form`.** crush's present-continuous field (`"Running tests"`) is nice for
   a spinner and is exactly the kind of second string that has to be kept in sync. The
   `active` item's own content renders in the status bar. Revisit if it reads badly.
8. **A soft cap, reported rather than refused — and nothing is ever auto-trimmed.** The
   targets are ≤24 items, ≤8 KiB marshalled, ≤240 chars per note. **Overrun never blocks
   the write**: it lands, and the observation names the size so the model can condense on a
   later turn if it agrees the map has outgrown its value. There is no target for an item's `content`, and there never was one in this list: a
200-character cap existed in the code alone and cut route lines silently, which is the one
option worse than the other two - a `done` line that cannot state the fact it exists to
record is not a short map, it is a wrong one. Refusal was the first draft and
   is wrong for the same reason zero rejects nothing in `update_plan` — a rejected map
   update leaves the *stale* map standing, which is worse than a large one — and it is
   against the survey's own finding on counters, which earn their keep by delivering a
   message and not by halting (§7). Auto-trimming stays off the table permanently,
   though: trimming is how a rebuilt map loses the abandoned trail that was its whole
   point (§4.3).
   It is soft because it is unmeasured. No peer validates list length *at all* (codex
   accepts a 500-step plan and tests 7 KiB strings, `compact_tests.rs:60`), goose's
   50,000-char `GOOSE_TODO_MAX_CHARS` (`todo.rs:69-79`) is the only size guard anywhere in
   the set, and none of those numbers was arrived at from observation. So the cap ships as
   a target with an instrument attached: the running size is painted in the status bar and
   the peak is recorded per session (§5, §13), and the hard cap becomes a decision made
   against a distribution instead of a guess.

---

## 3. Semantics

- **Coerce, never reject.** An unknown status maps to the nearest of the four — zero's
  synonym table (`update_plan.go:152-168`, which swallows `blocked|cancelled|abandoned|
  skipped` into `failed`) is the model, minus its one ambiguity: `blocked` must **not**
  coerce to `abandoned`, because in zero's goal half "blocked" means *waiting on the
  user* and in its plan half it means *gave up*. mini has one document, so it needs one
  meaning; `blocked` belongs to the floor, not to an item.
  The reason to coerce is zero's, stated in its code: *"a rejected call leaves the stored
  plan unchanged, which freezes the plan panel on its previous state"* (`:128-132`) — a
  rejected map update is not a no-op, it is a stale map. This is already mini's rule for
  `timeout_s` (`model/actions.go:151-156`) and jobs-research §4 decision 2.
- **One `active` item, enforced by demotion, and the demotion is reported.** Keep the
  *last* claim and mark earlier ones `done` (zero, `update_plan.go:170-187`), then say so
  in the observation. Reporting is what makes it safe: the echo is the model's ground
  truth, so a wrong coercion is visible and correctable next turn rather than silent.
- **An `abandoned` item is never derived by the harness and never counts as remaining
  work.** zero's `planStatusRemaining` returns `false` for `failed` (`guardrails.go:144`)
  precisely so the completion machinery does not fight a strategy change; mini has no
  completion gate, but the *status bar* must not count it either or the map reads as
  unfinished forever.
- **`SelfContained: true`.** The whole result is the rendered map, bounded by construction
  — `read`'s exact case (`agent/read.go:13-27`): writing it to a file would create an
  inode to store bytes the process already holds. Add it to `TopLevelTools()`
  (`model/tools.go:53-62`) and the request array, the parser's set and the generated
  `## Your tools` listing all pick it up, which is what `ToolSet` exists to guarantee.
- **The observation is the map, rendered.** Not an ack. codex returns the 12-byte constant
  `"Plan updated"` (`plan.rs:22`) and goose returns `"Updated ({} chars)"` (`todo.rs:85-89`)
  while the human sees the list — the asymmetry §1.5 of the survey calls the trap.
  `zero`/`crush`/`qwen`/`omp` all echo a snapshot; mini should too, since the model's only
  copy is whatever came back.
- **Concurrency: serialize behind a mutex, write with a scoped `UPDATE`.** A turn's calls
  run concurrently (`agent/agent.go:2613-2641`), so crush's `Get → overwrite → Save` is
  unsafe here; crush only gets away with it because its runner serialises non-parallel
  tools (`fantasy/agent.go:1705-1726`). zero carries the same mutex for the same reason —
  the TUI reads `CurrentPlan()` while the agent writes (`update_plan.go:18-21`). mini's
  session updates are already column-scoped (`session/turns.go:404`), so
  `UPDATE sessions SET ledger = ? WHERE id = ?` avoids crush's whole-row hazard by
  construction.

---

## 4. The map is the resumption vehicle

This is the load-bearing requirement, and it is a cost argument before it is a feature:
sessions run for **several compaction cycles even against a 1M-token window**, and every
fact the map does not hold has to be recovered by re-reading or re-summarizing transcript
entries that have already fallen out of context. Re-reading the territory is the expensive
operation; the map is what avoids it. So the map is not a convenience that happens to
survive — it is the thing that makes a long session affordable.

Three consequences, in order of how much they constrain the design:

1. **Re-injected whole and verbatim, at every compaction.** Under a frozen, parseable
   label (zero's pattern, `compaction_preserve.go:46-53`), never as prose the summariser
   is invited to paraphrase, and never truncated to save the block room. The live context
   is append-only with a byte-identical prefix so the server's prompt cache survives every
   step that does not compact (`model/compaction.go:18,44`), which rules out the two
   peers' continuous designs — goose re-shows its todo every turn through MOIM, qwen
   re-pushes an 800-char digest every three turns — and leaves compaction as mini's only
   injection point. Bounded, because it is injected once per rebuild and not once per turn.
2. **The map has to be *sufficient*, which is what §2's `note` is for.** A `done` line
   without a note says work happened; with one it says what is now true. The prompt
   teaches the difference by naming the failure, in oh-my-pi's vocabulary — *"Inspect actual
   current state: read files; run commands/tests. NEVER rely on earlier-session memory —
   repo may have changed"* (`goal-continuation.md:21`) is the same warning aimed at the
   other direction, and qwen's debugging skill states the cost
   of not doing it: *"you start forgetting what you already tried and what you ruled
   out… you re-check things, go in circles"* (`SKILL.md:154`).
3. **Size discipline is a warning, never a refusal and never an automatic trim** (§2.8):
   the map lands whatever its size, the observation says how big it got, and the peak is
   recorded so the eventual threshold is picked from evidence.

Then retire the duties that existed because there was no map. `### Done / ### In Progress
/ ### Blocked` in the compaction directive (`agent/compaction.go:37-50`) currently asks a
model to *invent*, at the worst possible moment, what the ledger will now *hold*; part of
`outputLedger` (`:381-415`) is the same duty for files. Those sections go, replaced by one
instruction — do not restate the map, it is carried intact, spend the summary's budget on
what the map cannot hold. The sentence marking the current position is
*"mini keeps no plan tool, so the summary itself is the state document"* (`:36`), and it
becomes: the summary continues the work; **the map is where it resumes from.**

`looked` and `floor` ride in the map, so both survive a rebuild too — which matters most
for `floor`, since a session that asked the human a question and then compacted would
otherwise lose the fact that a question is outstanding.

**Amended: the goal pane arms a pointer.** Compaction stays the only place the map's bytes
are injected, and that is still the whole cache argument. What it does not solve is the
destination the human sets from the window mid-conversation: that write lands in the store on
another goroutine, and nothing in the live context quotes it or ever mentions it - the
feature's own author discovered this by failing to answer the goal he had set. So
`Loop.SetGoal` - and `--goal`, the same act at startup, and a clear, which is the change most
likely to leave a session working toward something just withdrawn - queues one notice. At the
next boundary the harness appends it as a harness-authored message (`KindGoalUpdate`, beside
`KindSkillsUpdate` and `KindLookBack`) saying the destination changed and that the model
should call `ledger` to read it.

It is a row in `pending_messages`, the same table that holds steering typed during a turn in
flight, because it is the same object: something the next model call is owed. The queue used to
be a slice on the Loop, so quitting between the keystroke and the boundary deleted the human's
words without a trace in the resumed transcript; a job firing never had that problem because it
was a row. Rows are claimed after they reach `turns`, never before, so the crash between the
two costs a repeated line rather than a lost one.

It quotes nothing: the objective has one home, and a model that reads the map learns the
authorship, the condition and the route in the same call. And it is consumed once per change,
so it is a pointer and not a nag - two edits inside one turn are one notice, because the map
already holds the latest words. This is why the destination reaches a session through the tool
that owns it rather than through the prompt.

---

## 5. The floor: how a question survives an interruption

**The problem, on one line.** A turn with no tool call writes `role:"exit"`, and then:

```go
if l.deliverOwed() { continue }      // agent/agent.go:1966
```

`deliverOwed()` (`:2008-2019`) answers an owed job wake by appending it and resuming the
loop. The comment at `:1959-1965` already separates *"the model saying it has nothing to
do"* from *"nothing remains to be done"* — that conflation was fixed for jobs. It has not
been fixed for the human. Right now three intentions share one signal and one label
(`KindSubmitted`, `model/model.go:201`): a report, a question, and a wait-for-work. The
front end is ahead of the loop: `working()` insists *"Parked on the human is idle…
waiting on the human, which is a clean termination point"* (`ui/fyneui.go:951-983`), and
`KindUserNewTask`'s comment already says the ready line is *"the session going on, not a
discrete task, whatever the sentence handed to the model calls it"*
(`ui/fyneview.go:1593`). But `ui/ui.go:13-21` has five question kinds and **all five are
harness-authored** — the model has no way to ask except by stopping, and stopping does not
record that a question is outstanding.

**The fix is a declared field, not a detector.** The alternative is what the peer set
shows does not work: oh-my-pi spends ~120 lines of regex plus a ranked `closingAsk` of
`"cue"|"request"|"question"|"none"` deciding whether a paragraph was a question
(`todo-tracker.ts:494`), and needs a fallback anyway. mini should not parse its own
model's prose. So:

- `floor: human|work|none` is written by the model, in the same call that updates the map.
- When the loop is about to `continue` on a delivery and `floor == "human"`, it still
  discharges the obligation — never lose an owed report, that invariant is correct — but
  the delivery says what it is, and the run stops again rather than inviting a turn that
  answers its own question. The label goes on `jobWake`, not on `deliverOwed`: three
  paths produce a wake - the step boundary, the exit branch, and an interrupt
  handover - and draining at the boundary usually beats the exit branch to the
  firing, so annotating only the exit path labels the delivery that almost never
  happens. Found by trying to test the exit path.
- The note is the whole mechanism. In the existing idiom (`repeatedFailureNote`,
  `agent/agent.go:2102-2123`, which is worded for four different readers including a
  child nobody can ask):

  > `job 3 ended: completed after 4m12s … — this is the harness reporting work that
  > finished, not an answer to your question. The human still has the floor; say nothing
  > as if you had been replied to.`

- A child whose floor is `human` is a deadlock, and `host/spawn.go:99-104` already
  describes that shape ("a deadlock with a prompt on it: the loop never returns, the
  agent row never goes terminal, and the parent waits on a wake that can never fire").
  `endingOf` (`:481-495`) should name it, because a child that ran out of *questions* is
  a different re-delegation than a child that ran out of budget.

**Payoff: the floor is what makes *stopping to ask* a viable instruction.** codex's plan
template gets the first half exactly right — *"Eliminate unknowns in the prompt by
discovering facts, not by asking the user"* — and the split it draws between *discoverable
facts* (explore) and *preferences/tradeoffs* (ask early) is Pólya's data/condition
distinction done epistemically (`collaboration-mode-templates/templates/plan.md:43`).
**Its second half is rejected here.** codex continues: *"If unanswered, proceed with the
recommended option and record it as an assumption in the final plan."* That is the model
substituting its own judgment for the human's at precisely the point where the
human's judgment *is* the missing information; a recorded assumption is a decision the
human never made, laundered into a plan they are asked to approve. In mini the
preference/tradeoff branch terminates in a floor change and a stop, not in a choice.

This is a real cost and it should be stated rather than hidden: **the model will stop more
often, and more of those stops will be the correct behaviour.** It is affordable only
because asking is cheap now — a map write and the end of a turn, and the delivery note
above ensures a background report cannot answer the question on the human's behalf.
Note that every peer cited here is built for autonomy: zero's `maxContinueNudges`,
qwen's *"Do not ask the user whether to continue"* (`Session.ts:674`), and oh-my-pi's
120-line detector whose entire job is deciding whether to let a stop stand. None of them
can afford to stop and wait, which is why all of them route around the human instead.
mini's ongoing conversation can afford it, so it should.

**Progress needs no new surface, and neither does the size readout.** `RunStats()` already
appends `· paused` and `· N jobs` (`ui/fyneui.go:1018-1029`), so `· 3/7 · 1.2k` and
`· awaiting you` are the same few lines. The constraint recorded there still governs:
`liveJobs()` reads a *cached* count because the paint path must not run a statement with a
disk behind it, so the item counts and the marshalled byte length are both held in memory
and refreshed on write — the length for free, since it is the `len()` of the blob the write
just produced.

And because a soft cap only becomes a hard one with evidence behind it, **the peak is
durable rather than merely painted**: `ledger_peak INTEGER` and `ledger_peak_items
INTEGER` on the session row, written as `max(old, len(ledger))` and `max(old, len(items))`
in the same statement that saves the map. A status bar is visible only while a window is
open; the numbers that decide a threshold are the two distributions of peaks across every
session, and they cost two columns and two `max()` calls.

---

## 6. Looking back

**The survey's most useful result is a null one: no harness in the set has a `verified`
status.** Every harness that does real work at the finish boundary puts the check
*outside* the map, in state the harness writes — because `status: "checked"` is a claim
the model can write for free, which is not verification but more bookkeeping. zero tried
the obvious thing and walked it back: *"a pending plan is only weak evidence because
bookkeeping can be stale"* (`completion_policy.go:49-51`), with
`TestPendingPlanAloneDoesNotForceIncomplete` (`acceptance_gate_test.go:133`) as the
regression. crush is the mirror image: `HasIncompleteTodos` exists and its only non-test
caller is the progress pill (`pills.go:35`).

So `looked` is **harness-owned**, and the four peers that have anything equivalent
converge on the same shape independently — a durable fact that a check was asked for,
consumed once. goose's is the one to copy, because it is re-derived rather than counted:

```rust
fn goal_was_nudged(&self, messages: &[Message]) -> bool {
    messages.iter().any(|m| self.message_meta(m, NUDGED).is_some())
}                                              // ops_retry.rs:63-67, gated at :213
```

with the trait contract stating the principle: *"Notes record past actions only —
anything an operation would have to compute again does not belong here,"* so *"a pipeline
rebuilt from the persisted conversation reaches the same conclusion"*
(`operation.rs:96-102`). A resumed or compacted session inherits the one-shot guarantee
for free, and there is a transcript line a human can read.

Rules that follow:

1. **Budget 1 for checking, and stop.** The peers split cleanly: nudges aimed at
   *continuing work* fire up to 3 (zero `maxContinueNudges = 3`, `guardrails.go:79`;
   oh-my-pi 3), nudges aimed at *checking* fire **once** (goose deletes the goal after
   nudging, `ops_retry.rs:241-243`; zero's semantic check is
   *"requested at most once per run; the next locally complete turn is accepted without
   another model call"*).
2. **Never gate the stop.** mini gates nothing and self-continues nothing; keep both.
   The map is a claim, not evidence, and the moment it can block a stop the model's
   cheapest move is to lie about the map.
3. **Say what a look-back is, in zero's words**, which are the only Pólya-shaped ones in
   the survey (`guardrails.go:324-336`): verify against the *stated success criterion* —
   *"NOT the shape or format of your output, NOT that pre-existing tests pass, and NOT
   that your result merely matches a baseline you were asked to beat or improve. Re-read
   the original task, then run a concrete check that exercises the actual requirement…
   If that check passes, reply PASS and cite the evidence. If it does not pass — or you
   cannot run such a check — say so plainly and keep working; do not claim success."*
   Generalize "run a concrete check" to *any* check, since most of mini's sessions are
   not builds. And quote the map back: where zero splices the raw objective
   (`acceptanceVerificationNudge(objective string)`, `guardrails.go:324`), mini's nudge
   names the stored `condition`, so the thing being checked against is the thing the model
   itself committed to and the human saw. Oh-my-pi's three lines finish the job (`goal-continuation.md:22-24`):
   *"Verification scope = claim scope"*, *"Uncertainty = not achieved"*, *"Budget
   exhaustion ≠ completion."*
4. **Always leave an exit ramp.** zero pairs its nudge with *"If you are genuinely
   finished, first mark the plan complete with `update_plan`, then give your final
   summary"* (`:89-93`). Without that second sentence a nudge reads as a demand to keep
   working, which is the failure mode crush's silent loop-breaker and goose's write-only
   list both illustrate from opposite directions.
5. **Do not delegate verification.** codex's `/review` task and qwen's sharded
   verifier-with-reverse-audit are pipelines with worktrees and budgets, and neither
   writes back into plan state. zero's cheaper version is a deterministic checker whose
   report lands in the conversation so the model still has to *say* what it concluded.

---

## 7. Recognising that a trail is dead

This is the requirement that broke the survey's earlier verdicts, so it gets stated
bluntly: **every non-progress detector in all six harnesses is a predicate on form.**
Identical arguments, identical error strings, identical n-grams, same tool name,
alternating pairs, low vocabulary novelty. A model making eight genuinely different calls
against a doomed strategy trips nothing anywhere in the set.

What the detectors are good at, and what mini already does:

- mini has two breakers, and both are content-keyed rather than path-keyed: the
  repeat-read counter, tripping on the third byte-identical *shown* body, capped at 64
  entries (`agent/read.go:116-175`, threshold following oh-my-pi's measured "29 bare
  re-reads of one file, ~645k tokens"), and the consecutive-format-error breaker that
  stops and hands the session over (`repeatedFailureNote`).
> **Historical:** the "headless run" cited in the next bullet is a peer-harness
> incident, not a mode mini still offers; the pairing argument is what survives.

- **The pairing is the finding: a counter earns its keep only by delivering a message.**
  qwen-code's shipped default is `warn`, where all nine detectors run and the run never
  halts (`DEFAULT_LOOP_PROTECTION = 'warn'`, `loop-protection.ts:14,22`) — it just talks,
  in sentences that name the consequence: *"…so its result will not change. Use the
  result you already have, or change the approach."* zero hints at 2 (`toolFailureHintAt`,
  `guardrails.go:45-48`) and halts only at 6. And zero raised that halt once already,
  then added a content-blind bound of 12, because *"A headless run made 384 denied calls
  over 26 minutes without tripping a halt set to 6, because each denial named a different
  path"* (`:58-72`) — real convergence is repetitive-looking, which is strong evidence
  that stopping a productive-looking run is not solvable from outside.
- The two harnesses that broke the pairing show both failure modes: crush has the
  *best* detector in the set (SHA-256 over tool name **and** input **and** result, so a
  call that returns something new never counts — `loop_detection.go:63-69`) and responds
  with silence, a bare `StopCondition` that tells neither the model nor the human that it
  looped; goose ships one that **cannot fire**, constructed `RepetitionInspector::new(None)`
  (`services.rs:746`) which short-circuits at `tool_monitor.rs:59-63`, and whose check
  runs on a throwaway clone whose incremented count is never written back (`:110-114`).
- codex, the most-used harness of the six, has **no notion of non-progress at all**: a
  grep for `repetiti|stuck|no_progress|stagnat` across `codex-rs/**/*.rs` returns a test
  name about a stuck websocket worker and regex internals in a credential broker.

**Therefore, for mini:**

1. A streak that can only ever **nudge, never halt** — over *attempt identity*, which the
   store already holds: `tool_calls` records `command` and `returncode` per session and
   turn (`session/store.go:150-172`), so "you have run this and it failed twice" is a
   query, not a new mechanism. Nothing reads that table by content today
   (`session/calls.go` only opens and completes rows).
2. The corrective is **one message, bounded per streak, in the existing idiom** — a user-role
   message with an `interrupt_type`, so every front end renders the harness speaking and
   no second copy is painted on screen.
3. On the second offence, **stop and tell the human**, following oh-my-pi's asymmetry
   (redirect, then `abort` with a reason: *"Advisor repeated ${tool} after a loop
   redirect"*) rather than crush's silence or goose's write-only list.
4. The durable half is the map: `abandoned` + `why`, **never dropped from a rebuilt
   prompt**. An abandoned trail is the only item whose entire purpose is to be re-read, so
   it is exempt from any compaction trimming. qwen's own debugging skill states the
   problem this solves better than any code in the set (`.qwen/skills/structured-debugging/SKILL.md:154`):
   *"After several debugging rounds, you start forgetting what you already tried and what
   you ruled out. You re-check things, go in circles, or abandon a promising line of
   investigation because you lost track of where it was heading. This is why the side note
   file exists… When you start a new round, re-read it first."*
5. **A model-initiated strategy switch is the ledger rewrite, not a new tool.** zero does
   have `escalate_model` — a pure control tool, `SideEffectNone` + `PermissionAllow`
   (`escalate_model.go:55-56`), no human confirmation at call time, gated one level
   earlier by `--allow-escalation` (`cli/exec.go:750`). It swaps the model, not the
   approach. Out of scope for MVP; note that its gating is the right instinct — the
   affordance is switched on by the human who set the destination.

Oh-my-pi's unit of staleness is worth stealing wholesale: not turns, not seconds, but
**"N successful mutating tool results without a map update"** (`todo-tracker.ts:24,34-40`:
threshold 12, `MUTATING_TOOLS = bash|eval|edit|write|ast_edit`, re-armed only by a real
write so that *looking* cannot silence it).

---

## 8. The system prompt rewrite

The prompt is the reason the tool exists, so it is written last — after the affordances
it will describe. Section-by-section, against the current template's line numbers:

| Current (`config/configs/mini.yaml`) | Disposition |
|---|---|
| `:61-64` *"You can run bash commands, read files and edit files to accomplish user provided tasks."* | **Replace.** This is the worldview in two sentences: bash, files, and tasks handed to you. Opens instead on the problem, the map, and the fact that the human is in the loop. |
| `:66-73` `## Your tools` + generated `{{ .tool_list }}` | **Keep.** Generated from `ToolSet`; adding `ledger` updates it automatically. |
| `:74-133` subagent working / waiting sections | **Keep.** Well-loved, load-bearing, and true regardless of episode shape. |
| `:135-156` `## Skills` | **Keep.** |
| `:158-168` `## Recommended Workflow` — analyze the codebase / reproduce the issue / edit / verify / test edge cases / summarize | **Replace.** This is a bug-fix loop for a general-purpose agent, and it is the single most coding-specific block in the file. In its place, Pólya's four phases as a *loop over the map*, at roughly the same length: **Understand** (the unknown, the data, the condition — write `condition` as the model's own clarified reading of the human's words, never as a restatement of them; eliminate by *exploration* every unknown exploration can answer; and for the remainder — preferences and tradeoffs, which are not discoverable — **ask and hold the floor. Do not pick, and do not record an assumption in place of an answer**, because choosing for the human exactly where their judgment is the missing information is the failure mode this design refuses. Deliberate departure from codex's template, which says "if unanswered, proceed with the recommended option and record it as an assumption" — see §5), **Devise** (write the map; one `active`; a short route, not one item per file — and keep it short because the whole map is re-injected at every compaction, so every line is paid for by the remainder of the session), **Carry out** (act; update the map when the route changes, not every turn), **Look back** (re-read the condition, run a check that exercises it, mark it `abandoned` and say why when a trail is dead). |
| `:170-208` `## Command Execution Rules` | **Keep almost all of it**, under a mechanics heading. It is honest, load-bearing bash semantics and mini is still a bash-first harness. Cut only the episode framing in it — *"If the task is finished, that is your submission"* (`:187`) and the `final response` example's assumption that ending is a delivery. |
| `:209-213` examples | **Update** the final-response example to show the two ways a turn ends now: handing the map plus a question, and handing a result. |
| `:414-437` `format_error_template` | **Rewrite.** It currently teaches bash-only calling (`"Call the bash tool with your command as the argument"`), which has been false since `read`. Enumerate from `ToolSet` instead — the same drift `ToolSet` exists to prevent. |
| `:383-413` `observation_template` | **Keep.** |

Three prose rules every peer converged on independently, so include them and stop:
use this for multi-step work and not for single-step work (codex `default.md:56`, qwen
`todoWrite.ts:80-86`, zero `system_prompt.md:33-37`); do not restate the map in prose
(codex `:58`, qwen `prompts.ts:537-540`); a map update is not the work (codex
`goals/continuation.md:24`, crush `coder.md.tpl:336` — *"Responding with only a plan,
outline, or TODO list… is failure"*). Plus mini's free one, which oh-my-pi had to write
because it cannot batch: *update the map in the same response as the calls it describes*
(`todo.md:1`). mini runs a batch concurrently, so obeying it costs nothing.

**Budget the rewrite like the peers ended up doing.** crush's tool description went from
a 90-line, 2,985-byte document with `<when_to_use>`/`<task_states>` blocks to **184
bytes on one line** (`git show efb3b033^:…/todos.md` → now; `f78baed0`, *"drastically
reduce tool call description lengths"*), and goose deleted its checklist template and its
"immediately update your todo" nag in a single commit and turned the extension off
(`f9c01e905`). Write the phases once, short, and expect to cut them. The bar is already in
the repo: *"every extra tool is prompt text the model reads on every turn of every
session"* (`help/topics.go:235-241`).

One housekeeping item, because it is the drift this doc keeps citing: `help/topics.go:229-251`
already says *"the five tools the model is offered"*, lists five, omits `read`, and claims
a subagent's set omits `agent` **and `job_send`** when `SubagentTools` withholds only
`agent`. The ledger section should either say something the code cannot generate, or fix
that topic rather than adding a third stale copy.

---

## 9. Vocabulary to retire

The episode is gone; the nouns are not.

- **`KindSubmitted`** (`model/model.go:201`) → `KindEnded` / `KindYielded`, with the floor
  recorded alongside it. Follow the precedent already set for `KindLimitsExceeded` and
  `KindTimeExceeded` (`:207-208`): **retire, do not delete** — old transcripts and
  trajectories carry those strings and a resumed run must still say what ended one.
- **`submission`** as the key for the last message, and `role: "exit"`, and
  `Hooks.OnSubmit` — all fine mechanically, all wrong in the ear. Rename in one pass.
- **`-t "add a main() guard to a.py, then submit"`** in `cmd/mini/main.go:60-61` — the
  usage examples are how the idiom gets taught to humans.
- **`endingOf`**'s whole report is currently *"did it submit"* (`host/spawn.go:481-495`),
  which becomes *"what did it leave open"*.

---

## 10. Build order

Status as of 2026-11-26: **1-8 are built**, and step 4's seeding was reversed the same day (§1, §2.5, §12.2) - the map no longer takes a destination from the opening task, and the tool may name one on the call that creates it. 9 (the streak over identical failed
commands) is unbuilt and stays unbuilt until the look-back and the map have earned
it - §7's own advice is that a counter earns its keep by delivering a message, and
there is no evidence yet about which message would help.

Step 6 finished with one real gap closed on the way: `observation.summary` had no
`ledger` case, so despite the loop recording `LedgerCardKey` every map card was
rendering the whole map on every status tick - exactly the noise the card key
exists to prevent, and silently, since nothing fails to compile when a switch case
is missing. Pinned by mutation now: deleting the case fails
`TestLedgerCardCollapsesToProgressLine`.

Step 4's window half is `Session ▸ Set goal…` (`setGoalPane`), a pane rather than a
dialog because that is how this window already takes a line of text from a human,
and because a Cancel that is not "press escape and hope" needs somewhere to live.
It writes through `Loop.SetGoal`, which is a loop method rather than a bare store
call so the cached copy the status line reads moves with the row. Clearing the goal
clears its authorship with it.

Measured cost of step 8: the system template went from 17,173 to 19,739 characters
(+14.9%) after trimming the parts that duplicated `LEDGER_TOOL`'s description, which
is the "one home" rule applied to the prompt and the schema.

> **Historical:** "usable headless" in step 2 below referred to the retired one-shot
> front end; the tool is now used from the window.

1. **The document type + three columns + tests** — `ledger TEXT`, `ledger_peak INTEGER`,
   `ledger_peak_items INTEGER` (§5). No tool, no UI. Marshal, coerce, render. This is where
   the schema arguments get falsified.
2. **The `ledger` tool**: schema block, one line in `TopLevelTools()`, one `case` in
   `runCall` (`agent/agent.go:2652-2661`), `ledgerObservation`, `SelfContained: true`.
   Usable headless from here.
3. **The compaction block**, plus the directive and `outputLedger` duties it retires
   (`outputLedger` has since been removed; `history` covers recall).
   This is the step that proves the map survives, and the first place the design can lie.
4. **Goals: a human write that always lands, and a model write that lands once.** `Session >
   Set goal…` (`setGoalPane`) and `--goal` are the human's and replace whatever the map holds;
   the `ledger` tool may name the destination only on the call that creates the map. A pane
   rather than a dialog because that is how this window already takes a line of text from a
   human, and because a Cancel that is not "press escape and hope" needs somewhere to live.
   `Loop.SetGoal` is a loop method rather than a bare store call so the cached copy the status
   line reads moves with the row. Clearing a goal clears its authorship with it, and frees the
   field for the model to name again.
5. **The floor**, with the `deliverOwed` annotation, the status bar's
   `· 3/7 · 1.2k · awaiting you`, and the peak write. Small code, and
   it changes how a session *feels*, so it goes before the prompt rewrite.
6. **The card kind** in `ui/blocks.go` + one entry in `cmd/bubblemock`, which exists so an
   interface change can be looked at.
7. **`looked` + the one look-back nudge**, transcript-stamped and consumed once.
8. **The prompt rewrite**, last, in its own pass with the whole toolset on the
   table. Done: `## Recommended Workflow` is gone, `## How to work` carries the four
   phases plus the change-of-approach rule, the intro no longer says the job is
   running bash against tasks, and the repair template lists the real toolset.
   Pinned by `TestShippedPromptWorksProblemsNotCodebases`, which asserts the bug-fix
   loop stays gone and that the word "problem" appears at all - the census that
   opened this doc counted it zero times.
9. Optional, once the streak machinery earns it: the identical-failed-command nudge over
   `tool_calls`.

---

## 11. Deliberately not built

Autonomous continuation, token budgets, `budget_limited`/`usage_limited` statuses
(`zero`'s `sessions/goal.go` + `goal.go` = 609 lines, whose only purpose is metering a
loop mini does not run). Dependency edges and cycle checks (`qwen`'s `blockedBy` + Kahn —
the reason that file is 696 lines). Priority, owners, due dates, nesting, phases below
one list. Approval revision pinning and `todo_id`-typed delegation. Human *editing* of
the map (oh-my-pi's `/todo edit` + fuzzy matching ≈ 470 lines). Sticky panels, HUDs,
pills. Reminders beyond the one look-back nudge. Prose question-detection. Subagent
inheritance of the parent's map beyond seeding its objective from its own opening bytes.
A `verified` status, for the reason in §6. A `wait` tool, retired already — see the
comment at `agent/agent.go:1959-1965`.

And one item that is a **design position rather than a deferral**: proceeding past an
unanswered question. Every peer that can run unattended has to route around the human —
pick the recommended option, record an assumption, nudge through, self-continue — because
stopping costs them an episode. mini's sessions are conversations, so it can afford the
opposite, and §5's floor is the mechanism that makes "ask, then stop" a step forward rather
than a surrender.

A **hard** cap on the map is the opposite kind of item — a genuine deferral, and §13 is the
instrument that ends it.

---

## 12. Settled at review

The six that were open when this was drafted, answered 2026-11-25. Two changed earlier
sections; where they did, the section was rewritten rather than annotated.

1. **The map is live, and it is preserved — it is the resumption vehicle.** Rewrote §4:
   sessions go through several compaction cycles even against the current window, and every
   fact the map drops has to be recovered by re-reading territory that has already fallen
   out of context. So it is re-injected whole and verbatim at every rebuild, never
   paraphrased, and never trimmed to fit by the harness — §2.8 warns instead of refusing. "What
   did the map look like at step 12" stays a transcript question; the map's job is *now*,
   and it carries `abandoned` precisely so that the dead trails are the part that never
   gets dropped.
2. **Clarification only; visibility is enough.** Rewritten, because the guarantee was right
   and the premise was not. The answer was "no writable field that means *the destination*",
   on the argument that a goal the model cannot write cannot be quietly re-scoped - and that
   guarantee is worth exactly what it was when it was written. What was wrong is that a
   top-level opening message is not a stated destination, so the harness seed made the
   field's author a fiction and the model's one legitimate act, recording what the session is
   actually for, impossible. `objective` is now writable once and immutable after: a session
   whose human never named a goal can hold one, and a re-scope still has to be said out loud.
   If drift turns out to matter in practice, a version counter is the cheapest thing here to
   add later.
3. **`done` carries a note too.** The answer with the widest reach: it is what makes
   answer 1 work, since a bare `done` records that work happened and says nothing about what
   is now true. Hence `note`'s two duties (§2.4) and sufficiency as an explicit requirement
   (§4.2). Still not validated — a `done` with no note is a prompt problem, not a rejected
   call (§3).
4. **One map per session.** A subagent's opening prompt already carries its goal,
   constraints, seed information and suggested avenues of attack - so the child reads its
   destination out of those bytes and writes it itself, on the call that creates its map,
   with the authorship saying the child wrote it (§1). No parent→child copy, and no child
   session per objective. `parent_id` and `root_id` stay unused by this feature. A long
   conversation containing several problems is one map with items added and abandoned, and
   the human is the one who notices when the destination stops matching the route.
5. **A parent does not see a child's map.** The join is about three lines in
   `jobsObservation`, and what it buys is micromanagement: an always-visible child outline
   is a standing invitation to re-check, redirect and re-delegate, which is the exact
   behaviour the delegation contract forbids (`model/tools.go:64-88`; the agent
   description's "launch it, then stop"). No sharing until there is evidence it is
   desirable rather than merely available. The child's report remains its final turn, and
   `endingOf` (§5) still names how it ended.
6. **`condition` stays.** It is part of the look-back design rather than an extra field: §6
   has the nudge quote the stored `condition` back, where zero can only splice in the raw
   objective (`guardrails.go:324`). Its absence is the gap the whole peer set shares, and
   it is why every one of their verification texts has to be generic prose about running
   the tests instead of a check against a stated criterion.

---

## 13. The instrument: what the soft cap is measuring for

The soft cap is a measurement rig wearing a guardrail's clothes, so it is worth stating
what it collects. The two peak columns answer four questions that no harness in the peer
set has data on:

1. **What is the distribution?** Peak bytes and peak item count per session, read against
   the session's turn count and its cost. A threshold nothing crosses is a threshold nobody
   needs; one that most sessions cross is a prompt problem, not a validation problem, and
   the fix is teaching density rather than refusing writes.
2. **Does the model condense unaided?** Count the writes where the map *shrinks* after a
   warning line. That is the soft cap working, and it is the only real evidence that a
   warning can stand in for a limit.
3. **What does it drop when it condenses?** The honest cost of refusing to auto-trim:
   trimming still happens, it is just done by the model instead of the harness. If
   `abandoned` lines are the first casualties of condensation, the map needs a rule that
   such a line may be dropped only in favour of a note that supersedes it — §4 says that
   class of line is exactly what a rebuild must not lose.
4. **When does the map stop being a map?** Past some item count the rendered echo costs
   more than the re-reading it prevents. That would argue for something other than a cap —
   sub-lists, or one child session per objective, which §12.4 declined for now.

The status-bar number is part of the rig rather than a courtesy: it has to be readable by
the person driving the session *at the moment the map grows*, because that is the only time
its usefulness is legible. The durable peak is what makes the judgement afterwards.
