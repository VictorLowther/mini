# Tracking Progress: the Peer Harnesses, and the `ledger` Tool mini Should Add

Surveyed 2026-11-25, as the groundwork for giving `mini` a `ledger` tool: a live
outline of work in a session — what has been done, what is being worked on, what
is left. Subjects: `zero` (Go), `crush` (Go), `qwen-code` (TS), `oh-my-pi`/omp
(TS+Rust), `codex` (Rust), `goose` (Rust). Also surveyed for the negative:
`mini-swe-agent` (Python, mini's ancestor), `little-coder` (pi extensions),
`sushi`, `ijah` and `codebase-memory-mcp` have **no** progress tool at all.

**This is a survey, not a spec.** §6 is a recommendation with settled decisions
clearly marked; §8 is the list of forks where the peer set genuinely disagrees and
the right answer depends on what we decide `ledger` is for. Requirements come next.

**Method, and its verification.** Six subagents surveyed the peer set in parallel,
one per harness, against a shared template. `docs/read-tool-survey.md:16-31` records
why that is not enough: one of *its* four reports fabricated constants, functions and
whole packages. Every number and file path quoted below that carries weight was
re-opened in this session with `sed -n`, `wc -l`, `git show` or a direct `grep`;
what was checked and the two slips found are in §9.

---

## 1. Verdict

1. **One tool, one verb, whole list in, whole list back.** Five of the six harnesses
   do full replace on every call (`codex` `plan.rs:93-96`, `crush` `todos.go:65`,
   `zero` `update_plan.go:74-80`, `qwen-code` — which *pins it with a test* asserting
   the schema has no `properties.merge`, `todoWrite.test.ts:1013-1021`, `goose`
   `todo.rs:57-92`). Only `oh-my-pi` has verbs (`init|start|done|rm|drop|append|view`,
   `todo.ts:53`) and its cost is visible: 736 + 543 LOC of tool and tracker before the
   802-line TUI renderer and 469-line slash command. Patch semantics are how a checklist
   becomes a database.
2. **Three states, not five.** The stated intent — done / doing / yet to do — is exactly
   the majority enum (`pending`, `in_progress`, `completed`): `codex`
   `plan_spec.rs:14-19`, `crush` `session.go:20-26`, `qwen-code` `todoWrite.ts:17-21`,
   `zero` plus one terminal `failed`, `omp` plus `abandoned` **and a retired
   `blocked` it still migrates on read** (`todo.ts:209-217`). `blocked` is a bad word to
   own: in `zero` it coerces to `failed` in a plan (`update_plan.go:152-168`) and means
   "waiting on the user" in a goal — same spelling, opposite meaning.
3. **"At most one `in_progress`" is promised by everyone and enforced by two.** It is in
   `codex`'s schema description (`plan_spec.rs:46`) and prompt (`default.md:60`) with
   nothing behind it; in `crush`'s one-line description with a handler that validates
   status *values* and never counts them (`todos.go:57-63`); in `qwen-code` twice
   (`todoWrite.ts:92`, `prompts.ts:537`) and checked nowhere. `zero` (`update_plan.go:170-187`)
   and `omp` (`todo.ts:125-141`) enforce it. A schema line the harness does not check is
   a rule the model is told and never held to — mini should hold it.
4. **Coerce, never reject.** `zero` states the reason outright: *"a rejected call leaves
   the stored plan unchanged, which freezes the plan panel on its previous state"*
   (`update_plan.go:128-132`) — a rejected update is not a no-op, it is a UI that lies.
   That is already mini's rule elsewhere: `timeout_s` that is not a number "falls back to
   'no opinion' rather than failing the call" (`model/actions.go:151-156`), and
   `docs/jobs-research.md` §4 decision 2 — a job that failed to start is worse than one
   missing a knob.
5. **The observation must be the rendered outline.** `codex` returns the constant
   `"Plan updated"` (`plan.rs:22`) while the *human* gets the full list, and its prompt
   says *"Do not repeat the full contents of the plan — the harness already displays it"*
   (`default.md:58`): it displays it to the wrong reader. `goose` returns
   `"Updated ({} chars)"` (`todo.rs:85-89`). `zero`, `crush`, `qwen` and `omp` all echo a
   rendered snapshot (`update_plan.go:77`, `todos.go:104-121`, `todoWrite.ts:605-611`,
   `formatSummary` `todo.ts:612-672`). The model's only ground truth is what came back.
6. **Compaction is the whole problem, and per-turn re-injection is not the answer for
   mini.** Three designs work: `goose` keeps state outside the message window entirely
   (`extension_data.rs:84-92`, a column, immune by construction), `zero` preserves the
   plan **verbatim as one line of JSON under a frozen label** (`compaction_preserve.go:46-53`),
   and `crush` re-injects it once into the summariser's prompt (`agent.go:1548`). Two
   designs lose it: `codex` marks `PlanUpdate` a *transient, non-durable event*
   (`policy.rs:162`) and has no plan-aware compaction at all — a summariser that drops
   tool arguments eats the plan silently; `omp`'s compaction does not carry the list
   either, it re-pushes a reminder. mini's context is **append-only with a byte-identical
   prefix** (`model/compaction.go:18,44`) precisely so the server's prompt cache survives
   every non-compacting step, which rules out the `goose` MoIM and `qwen`-style
   every-N-turns digests. mini has exactly one re-injection point and it is compaction.
7. **Do not build the nag.** `omp` spends ~2,600 of its ~3,200 LOC on four reminder
   layers, including ~180 lines parsing English and CJK prose to decide whether to nag
   (`todo-tracker.ts:411-543`) — and that machinery exists only because `omp`
   auto-continues the agent. `qwen-code`'s stop guard and `zero`'s bounded nudges (3, on
   "weak evidence", `guardrails.go:76-83`, `completion_policy.go:51-53`) exist because
   those harnesses gate completion. mini gates nothing and continues nothing. The one
   transferable idea is `omp`'s *unit* of staleness: not turns, not seconds, but
   "N successful mutating tool calls without a ledger write" (`todo-tracker.ts:24,34-40`).
8. **Advertise it to subagents; give each one its own row.** `crush` omits `todos` from
   the task and plan agent lists (`config.go:1112-1141`), `qwen` excludes it for
   subagents while its sidecar file is *shared* (`subagent-plan-tool-policy.ts:48-51`),
   `omp` strips it as "parent-owned". `codex` and `zero` let children keep their own.
   mini's rule is already the cleanest: **`agent` is the only tool withheld**
   (`model/tools.go:89-100`), and every session is a row — so a session-scoped ledger
   gives each subagent its own for free, with no ownership argument to have.
9. **Start with two lines of prompt and expect to delete them.** `crush`'s tool
   description was a 90-line, 2,985-byte document with `<when_to_use>`,
   `<when_not_to_use>`, `<task_states>` and `<task_management>` blocks
   (`git show efb3b033^:internal/agent/tools/todos.md`); it is now **184 bytes on one
   line** (`f78baed0`, *"drastically reduce tool call description lengths"*). `goose`
   deleted its checklist template and its "immediately update your todo" nag and flipped
   `default_enabled: true → false` in one commit (`f9c01e905`). Both converged on mini's
   own bar (`help/topics.go:235-241`): keep the prompt text short. Not because it is
   re-read at full price each turn — tool descriptions are byte-static in the cached
   prefix (`docs/skills-memory-survey.md` §1.4 and §7.1 constraint 1; `model/sushi.go:cost`
   prices only uncached tokens) — but because a long description competes for the model's
   attention when it picks a tool and is more prose to keep in sync with the code.
   Corrected 2026-12-12: this item used to give per-turn prompt cost as the reason.
10. **Budget: 150–200 lines, and that is the real finding.** `crush` 135, `codex`
    112 + 58 + 29, `zero` 200, `goose` 172 (riding plumbing that already existed). The
    two that are not small — `qwen-code` 696, `omp` 1,279 before its UI — bought
    dependency edges and a reminder state machine. A checklist is small or it is not a
    checklist.

---

## 2. First: does bash already do this?

`help/topics.go:235-241` sets the bar — not *"would be convenient"* but *"cannot be done
with what is already here"* — and a ledger is the first candidate that has to answer it
honestly, because the model can already write a checklist:

```bash
cat > /tmp/plan.md <<'EOF'
- [x] survey peers
- [ ] design the tool
EOF
sed -i '' 's/^\[ \] design/[x] design/' /tmp/plan.md   # then the read tool shows it back
```

Four things that does not give mini, and they are the entire justification:

- **A file in the workspace is project state, not session state.** mini's documented
  invariant is that *"running a session saves nothing but the store"* (README). A
  `plan.md` either dirties the user's tree or the harness manages its location — at
  which point it has built the tool's storage anyway.
- **Nothing can render it.** mini's cards, the session store's `tool_calls` rows and the
  progress a human watches all key off `block.tool` (`ui/blocks.go:84-89`). A bash write
  is a string in a command; the harness cannot tell a plan edit from a `git commit`.
- **Nothing survives compaction as structure.** Prose in a file survives; the *outline*
  does not — the summariser is handed no structured input, and today it is asked to
  invent `### Done / ### In Progress / ### Blocked` from scratch
  (`agent/compaction.go:37-50`).
- **Nothing validates or keys it.** No session scoping, no resume, no lineage.

Note what the survey says about the counter-case: `goose` looked at the same problem and
concluded the *structured* part was not worth it — its todo is one `String` with no items
at all (`todo.rs:22-25`) and its prompt says items *"never need to be checked off, closed
out, or verified"* (`todo.rs:45-46`). That is a scratchpad, and mini's transcript already
is one. What makes `ledger` different from a scratchpad is that it is *rendered and
compacted as a list*, which is the same thing the user asked for.

**Ruling:** the tool clears the bar, but only because of compaction and the front end.
If a later requirement makes it a note-taking surface for the model alone, `goose`'s
verdict applies and mini should ship nothing.

---

## 3. Side by side

| | tool | verb | item | statuses | mutation | state lives in | survives compaction | read-back | 1×in_progress | nag | tool LOC |
|---|---|---|---|---|---|---|---|---|---|---|---|
| **codex** | `update_plan` | 1 | step | 3 | replace | *nowhere* (event only) | **no** — non-durable | 12-byte ack | promised, unenforced | none | 199/3 files |
| **crush** | `todos` | 1 | content, status, active_form | 3 | replace | `sessions.todos` JSON column | re-injected once | counts + boilerplate | prompt-only | none | 135 (+184 B UI) |
| **zero** | `update_plan` (+ `goal`) | 1 (+3) | content, status, notes, id | 4 | replace | transcript **authoritative** + in-memory cache | **verbatim JSON block** | rendered plan | **enforced** (keep last) | 3 bounded nudges | 200 (+187 goal) |
| **qwen-code** | `todo_write` | 1 | content, status, id, blockedBy | 3 | replace (+dep inheritance) | sidecar file `<sid>.json` | transcript echo | full JSON | prompt-only | digest every 3 turns, 800-char cap | 696 |
| **oh-my-pi** | `todo` | **7** | content, status (+vestigial notes) | 4 | **per-op patch** | latest tool result in the branch | **no** — re-pushes a reminder | rendered summary | **enforced** (demote extras) | 4 layers, self-continue | 736 + 543 tracker |
| **goose** | `todo_write` | 1 | **none — one `String`** | — | replace | versioned `extension_data` column | **immune** (outside window) | char count, then MoIM every turn | n/a | **removed on purpose** | 172 |

Three rows are worth dwelling on. `codex` implements the tool as a pure event emitter
with *zero* state, which is why it is 199 lines and race-free by construction — and why
compaction eats the plan. `goose` implements it as a blob with no items, which is why it
is 172 lines, durable across restart, and always visible — and why it is not a checklist.
`zero` is the only one that treats its own tool output as untrusted: the transcript is
authoritative, the struct is a cache, a `taskState` projection is parity-checked against
the transcript (`observePlanParity`, `task_state.go:400-417`) and its mutable fields are
discarded the moment they disagree.

---

## 4. Per-harness notes (the parts that change a decision)

**codex.** Opt-in and default *off* (`resolve_update_plan_enabled`, `config/mod.rs:2950-2956`
— `.is_some_and(...)`, no `unwrap_or(true)`), which is rarer than it looks: `qwen-code`
also defaults off (`config.ts:3275,3744`). Its best idea is not the tool: when disabled,
the *prompt is rewritten* to remove the guidance — `without_update_plan_instructions`
deletes only sections that actually name the tool, so prose about planning survives
(`update_plan_instructions.rs:21-27`). That is exactly mini's `ToolSet.Has` discipline
(`model/tools.go:141-144`), and mini gets it free because the listing is generated. In
Plan mode the tool is rejected *at call time, not unregistered* (`plan.rs:87-91`), so the
model still sees the schema and discovers the rule by trying — mini's rule is the
opposite and better: *"capabilities are hidden, not refused"* (`help/topics.go:249`).
`exec --json` coalesces N snapshots into one stable-id `TodoList` item with
started/updated/completed — incremental-patch UX supplied entirely at the edge.

**crush.** The nearest neighbour: Go, SQLite, one JSON column
(`ALTER TABLE sessions ADD COLUMN todos TEXT`), a 135-line handler. Two warnings from it.
Its `Get → overwrite → Save` is only safe because its runner serialises non-parallel tools
(`fantasy/agent.go:1705-1726`) and `parallel: false` is set by `NewAgentTool`; mini runs a
turn's calls **concurrently** (`agent/agent.go:2613-2641`), so the same shape needs either
a mutex or a scoped single-column write. And its `Save` rewrites seven columns at once,
which can lose a sibling's write — `crush` had to hoist a UI-only flag into memory to
escape it (`session.go:98-100`). mini does not have that problem yet: every session update
in the store is scoped (`UPDATE sessions SET cost = ?, n_calls = ? …`, `session/turns.go:404`).
Its identity-by-`content` diff (`todos.go:52-55`) silently breaks on a rename or a
duplicate, and it still ships an unused `enum` in the generator's reach (`schema.go:159-165`).

**zero.** Ships the checklist *and* a separate `goal` subsystem, and the split is the
lesson: they are two ownership regimes, not two lists. Plan is model-initiated and
side-effect-free (`readOnlySafety`, `update_plan.go:65`) and counts as weak evidence; a
goal is `PermissionPrompt` and needs a human to resume it (`paused/active/edit/clear` are
human-only via `/goal`), with token budgets and an atomic reservation that pauses *before*
another provider request can start. Collapsing both into one tool forces one trust model on
two kinds of promise. mini is being asked for the plan half only, and should say so. Also
transfers nearly verbatim: `parsePlanItems` / `normalizePlanStatus` /
`enforceSingleInProgress` (`update_plan.go:96-187`, ~90 LOC, no dependencies). Do not
transfer its duplicate normalizer (`normalizePlanStatus` in tools and a byte-identical
`normalizeTaskPlanStatus` in agent, kept in sync by a test) — that is drift held down by a
net instead of a shared function.

**qwen-code.** The only one with a real *item contract*: `id` + `blockedBy` dependency
edges, unique-id and no-cycle validation via an iterative Kahn (`todoWrite.ts:221-242`,
non-recursive because a 3,000-deep chain is a test, `todoWrite.test.ts:197`). It keeps
full replace on the wire and quietly restores omitted `blockedBy` for surviving ids
(`preserveTodoDependencies`, `:248-300`), reversing an edge rather than failing a call the
model never sent (`:283-297`). The `isDeepStrictEqual` no-op short-circuit (`:401-428`) is
what makes "resend everything" cheap for UI and hooks. Its `Kind.Think` exclusion from
`CONCURRENCY_SAFE_KINDS` — *"because some Think tools write to disk (e.g. save_memory,
todo_write)"* (`tools.ts:1356-1365`) — is the same conclusion mini will reach, by the same
route. And its cautionary tale: state is a sidecar file that **no production code reads
back** (`readTodosForSession`, `:643`, zero non-test callers), so a resumed session only
"has" its todos because the transcript still echoes them.

**oh-my-pi.** The maximal version, and the most useful to read as a cost. 101 source files
mention `todo`, ~40 hold real logic, spread over 8 packages: registry gate, three
`ToolSession` hooks, six settings, two session event types, a sticky HUD (188 refs in the
interactive mode), an RPC schema, an ACP handler, a Cursor IDE two-way mirror, a web
renderer. Its schema is ~10 lines because identity is the task's verbatim text — no ids at
all — and its description carries a rule mini should copy for free: *"`todo` NEVER takes a
turn of its own: emit it in the same response as your next real tool call… A response whose
only call is `todo` wastes a full model round trip"* (`prompts/tools/todo.md:1`). mini can
obey this at no cost because a turn's calls already run concurrently. Also: all-or-nothing
batches (*"persisting a half-applied batch makes the natural retry hit 'already exists'"*,
`todo.ts:718-724`), a `/todo edit` that opens `$EDITOR` and refuses to commit on a parse
error naming the line, and human edits delivered to the model as a developer message with
*"Do NOT recreate or re-populate it unless the user explicitly asks"*.

**goose.** The minimum, and the only peer that moved *backwards* on purpose. Its `todo` is
one `String` in a versioned per-session column, re-shown to the model every turn through
**MOIM** — Model-Observed Internal Memory, the same channel as the clock and cwd
(`moim.rs:37-133`), tagged agent-visible and user-invisible (`moim.rs:228-247`), with the
prompt simply asserting *"Your todo content is automatically available in your context"*
(`todo.rs:39`). The failure mode is the instructive one: MOIM is skipped entirely below a
32k context window (`MIN_CONTEXT_FOR_MOIM`, `moim.rs:7,105`), so on the small local models
mini cares about, the list becomes **write-only**. And `f9c01e905` removed the structure —
the checklist template, the `- [x] Requirement` example, the "immediately update" nag — and
flipped the extension off by default.

---

## 5. The two real forks

Everything in §1 either has a majority answer or is settled by mini's own code. Two
things do not, and they are what the requirements pass should argue about.

**Fork A — who owns the truth: the model's list, or the harness's record?**
`codex` has no state and the transcript is it; `zero` makes the transcript authoritative
and the struct a cache and *tests that the projection agrees*; `qwen-code` writes a file
nobody reads; `crush` and `goose` put it in the row; `omp` reconstructs from the last
successful tool result by walking the branch backwards. mini already holds a record of
every call, so it is one step from `zero`'s position: the ledger is a *claim by the model*,
useful because it is structured and rendered, and never evidence that work happened.
Everything about it that a human relies on should be re-derivable from the store, and
nothing should be gated on it.

**Fork B — is it read-only to the model?** Everyone except `omp`/`goose` requires the model
to re-send the list to see it. `omp` has a `view` op that is a pure read with no state
write (`todo.ts:715-719`) — and its reminder budget deliberately does not re-arm on a
`view`, so looking cannot silence the nag. mini needs no read verb: the echo is the read
back, and the store can supply the rest.

---

## 6. Recommendation: the shape of `ledger`

Marked **settled** where the peer set and mini's own code agree; **open** where §8 decides.

1. **One tool, `ledger`, one call shape: the whole outline in, the rendered outline back.**
   Full replace. No verbs, no ids, no patch, no merge. Identity is position plus text.
2. **Item = two required strings.** `content` and `status`, plus one optional `note`.
   `crush`'s third field, `active_form` ("Present continuous form, e.g. 'Running tests'"),
   is the one genuinely nice idea in its schema: it is what a collapsed card and a spinner
   render, and it costs nothing because the model was going to say it anyway. Treat it as
   an open question, not a settled field.
3. **`status` ∈ `pending | in_progress | done`** — three words matching the intent. Emit a
   real `enum` in the schema (`crush` left that free provider-side strictness unused).
4. **Validate by coercion.** Unknown status → nearest of the three with the same synonym
   table idea as `zero` (`update_plan.go:152-168`); an empty list clears the ledger and
   says so; unknown keys are ignored, not rejected; never fail the turn for bookkeeping
   (`crush` learned this as `21dd7482`, *"stop tool failures from ending the agent turn"*).
5. **Enforce one `in_progress`, by demotion, and report the coercion in the observation.**
   Keep the last claim and mark earlier ones `done`, then say it: the echo is the
   observation, so the model sees the correction next turn and can override it. That takes
   `zero`'s rule, `omp`'s post-hoc normalisation, and removes the silent assumption both
   make about *why* the earlier step was still open.
6. **`SelfContained: true`.** The result is a bounded rendered list computed in-process,
   exactly `read`'s case — *"re-reading it from disk would create an inode to store bytes
   the process is already holding"* (`agent/read.go:13-27`). Add it beside `read` at
   `model/tools.go:53-62` and it picks up the three renderings, the parser's set and the
   generated prompt listing with no further edits.
7. **Storage: `ledger TEXT` on `sessions`, written by its own scoped `UPDATE`.** Not a
   table (one document per session, nothing to query), not a file (qwen-code's is written
   and never read), not transcript-only (codex loses it to compaction). mini's session
   updates are already column-scoped (`session/turns.go:404`), so it avoids crush's
   whole-row lost-update hazard by construction. Serialize mutations behind a mutex like
   `job.Manager`'s (`update_plan.go:18-21` has the same one for the same reason: the UI
   reads while the agent writes), and let `runCall`'s switch (`agent/agent.go:2652-2661`)
   dispatch `case model.ToolLedger:` to a `ledgerObservation`.
8. **Compaction is the only re-injection.** Append the outline verbatim to the checkpoint,
   as a parseable block rather than prose — `zero`'s frozen-label single-line JSON
   (`compaction_preserve.go:46-53`) is the model to follow — and *then retire the
   corresponding duty in the directive*: `### Done / ### In Progress / ### Blocked`
   (`agent/compaction.go:37-50`) and part of `outputLedger` (`compaction.go:381-415`) are
   today's substitute for this tool, and the comment at `compaction.go:36` (*"mini keeps no
   plan tool, so the summary itself is the state document"*) is the sentence this feature
   edits. No per-turn injection: mini's prefix is byte-identical for cache reasons
   (`model/compaction.go:18,44`) and every injected copy lands in history permanently
   (`qwen-code` says this about its own 800-char digest, `config.ts:486`).
9. **Advertised to subagents**, session-scoped, therefore already isolated by the row
   `host/spawn.go` creates. A child's ledger belongs to the child's session; the parent
   keeps seeing progress through the job card, not by reading through.
10. **Two lines of prompt.** The description carries the schema's contract; the system
    prompt carries only what every peer converged on independently: *use it for multi-step
    work, not for single-step work* (`codex default.md:56`, `qwen todoWrite.ts:80-86`,
    `zero system_prompt.md:33-37`), *do not restate the list in prose* (`codex:58`,
    `qwen prompts.ts:537`), *a ledger update is not the work* (`codex goals/continuation.md:24`,
    `crush coder.md.tpl:336`), and mini's free one: *batch the `ledger` call with the calls
    it describes* (`omp todo.md:1`). `crush`'s 2,985 → 184 bytes and `goose`'s `f9c01e905`
    are the evidence for starting there.
11. **Front end: one card kind, nothing more.** `n/m` collapsed with the current item,
    whole list on expand — which is `crush`'s contract exactly (verbose on create, terse
    per update, `chat/todos.go:78-115`) without its second metadata channel. Add the
    `b.tool` case in `ui/blocks.go:141`'s neighbourhood and one entry in `cmd/bubblemock`,
    which exists so an interface change can be looked at.
12. **`mini help` gets a topic.** Note before writing it: `help/topics.go:229-251` already
    says *"the five tools the model is offered"*, lists five, and omits `read`, and says a
    subagent's set omits `agent` **and `job_send`** when `SubagentTools` now withholds only
    `agent` (`model/tools.go:64-88`). It is hand-written prose about a generated set, and it
    has drifted twice. The ledger topic should not repeat that — say something the code
    cannot generate, or add nothing.

**Rough cost:** a `ledger.go` in `agent` (or `model`, next to `read.go`) with the item
type, the coercion trio and the renderer ≈ 150–200 LOC; one schema block in `model/model.go`;
one line in `TopLevelTools`; one case in `runCall`; one column plus a scoped UPDATE in
`session`; one block in the compaction path; one card kind. That is the `crush`/`zero`/
`codex` budget, and it is the number to hold the design to.

---

## 7. Deliberately not built

Dependency edges (`blockedBy`, cycles, Kahn) — `qwen`-only, and they are why it is 696
lines. Priority, due dates, owners, tags. Nesting below one flat list; `omp`'s phases are
its whole 543-line tracker. Human editing of the list (`omp`'s `/todo edit` + fuzzy
matching + parse-error line numbers = ~470 lines) — revisit only if a human turns out to
need to *change* the model's plan rather than watch it. A sticky panel/HUD/pill
(`crush`, `omp`, `qwen` all have one; mini's window is a card transcript). Reminders,
nags, staleness counters, stop guards, self-continuation — §1.7. Token budgets and
goals-as-authority (`zero`'s `goal.go` + `sessions/goal.go`, 609 lines) — that is a
different trust model (§4, zero). Export/import, ACP/RPC/web mirrors, `todo_id` links to
delegated work. Nothing that makes `ledger` a task system rather than an outline.

---

## 8. Open questions for the requirements pass

1. **Name.** `ledger` is already two things here: the `tool_calls` rows are *"the ledger"*
   (`model/model.go:44`, `model/actions.go:164`, `agent/agent.go:2386`), and
   `outputLedger` (`agent/compaction.go:381`) is the list of result files a post-compaction
   model is handed (**superseded**: that ledger is gone, and recall now goes through
   `history`). The collision is either confusing or the point — §6.8 argues the new
   tool absorbs part of `outputLedger`'s duty. `outline` is the word in the brief and is
   free, though `outline` is also already used for card borders (`ui/fyneview.go:1622-1626`).
2. **Does the ledger gate anything?** Nothing in `codex`/`crush`/`goose`; `zero` nudges up
   to 3 times on "weak evidence"; `qwen`'s daemon can refuse a stop twice. Default: no.
3. **Who may write it?** Model only, everywhere in the survey except `omp`. Should `/`
   commands in the window be able to add or tick a line?
4. **Is it one live outline or an append-only history?** `codex`'s TUI appends a cell per
   update; `crush`/`qwen` render the live list; `omp` keeps both (a per-update transcript
   block *and* a live HUD). mini's transcript already keeps every call, so the live view
   is the only new thing — unless we want "what the plan looked like at step 12".
5. **Should a child's ledger reach the parent?** Cheap (one join in `jobsObservation`) and
   `omp`'s HUD "lights up" a parent task when a running child overlaps it
   (`interactive-mode.ts:5277-5279`). Also the only way §8's answer changes the surface.
6. **`active_form`, or one string doing both jobs?**
7. **How many rows before the card collapses, and what is the size cap?** Nobody in the
   set validates list length at all (`codex` accepts a 500-step plan and tests 7 KiB
   strings, `compact_tests.rs:60`), which is the one class of limit mini's own view window
   already forces elsewhere. `goose`'s 50,000-char cap (`GOOSE_TODO_MAX_CHARS`,
   `todo.rs:69-79`) is the only size guard found anywhere.
8. **When the session ends with items open** — `omp` nags, `zero` force-completes the
   panel (*"weaker models often forget the final update_plan"*, `model.go:2771-2779`),
   everyone else leaves it. An unfinished outline in an exported session is honest; a
   silently completed one is not.

---

## 9. Verification log

Re-checked in this session against the repos, not from the reports:

- **codex** — `PLAN_UPDATED_MESSAGE` (`plan.rs:22`); schema and `strict: false`
  (`plan_spec.rs:43-56`); `PlanUpdate` under *"Transient, non-durable events."* and its
  `None` arm (`policy.rs:162,213`); Plan-mode rejection (`plan.rs:87-91`); default-off
  resolution (`config/mod.rs:2950-2956`); **no** count validation anywhere in the handler
  (only the enum and the description mention `in_progress`); 112 + 58 + 29 LOC.
- **crush** — `TodosToolName = "todos"` and the three-field struct tags (`todos.go:11-25`);
  hand-rolled status validation (`:57-63`); `ALTER TABLE sessions ADD COLUMN todos TEXT`
  (migration file); `"todos"` in the no-prompt list (`config.go:1090`); 135 LOC tool + 192
  LOC TUI; prompt-shrink history (`efb3b033^` = 90 lines / 2,985 bytes → 184 bytes now,
  `f78baed0`).
- **zero** — 200 / 187 / 631 LOC for `update_plan.go` / `goal.go` / `file_tracker.go`;
  `enforceSingleInProgress` keeps the **last** and downgrades earlier to `completed`
  (`:170-187`); `"blocked"` coerces into the `failed` family (`:152-168`); the frozen
  `preservedStateLabel` and its one-line-JSON body (`compaction_preserve.go:46-53`);
  sequential mutators (`parallel_tools.go:36-42`); **`id` is parsed but absent from the
  advertised `properties` under `additionalProperties: false`** (`update_plan.go:37-64`).
- **qwen-code** — schema including `required: [content,status,id]` and
  `additionalProperties: false` (`todoWrite.ts:35-75`); default `false` (`config.ts:3275,3744`);
  `Kind.Think` excluded from `CONCURRENCY_SAFE_KINDS` with the quoted reason
  (`tools/tools.ts:1356-1365`); `readTodosForSession` has **zero non-test callers** (`:643`);
  696 LOC.
- **oh-my-pi** — the 7-op schema verbatim (`todo.ts:53-69`); `todo.ts` 736 / `todo-tracker.ts`
  543 LOC; `MID_RUN_NUDGE_MUTATION_THRESHOLD = 12`, capped at 2 per cycle with 4 backoff
  doublings, and `MUTATING_TOOLS = bash|eval|edit|write|ast_edit` (`todo-tracker.ts:24-40`);
  the wholesale batch-discard comment (`todo.ts:718-724`).
- **goose** — one-`String` params (`todo.rs:22-25`), the instructions block and its
  anti-verification clause (`:39-51`), the 50k cap and the `"Updated ({} chars)"` ack
  (`:66-90`), `get_moim` and both header strings (`:156-171`), `TodoState`/`"todo"`/`"v0"`
  (`extension_data.rs:84-92`), `MIN_CONTEXT_FOR_MOIM = 32_000` (`moim.rs:7,105`),
  **zero** `#[test]`s in `todo.rs`, 172 LOC, and commit `f9c01e905` doing what the report
  said (`default_enabled: true → false`, prompt softened).

Two slips found, both cosmetic and neither load-bearing: the crush report gave
`todos.md` as 208 bytes (it is 184) and cited `config.go` by the Go constant
`TodosToolName` where the config list holds the string literal `"todos"` — a reader
grepping the constant finds nothing. The `read` survey's lesson (`read-tool-survey.md:16-31`)
did not repeat: no invented constants, functions or files appeared in any of the six
reports, and every line number checked landed on the thing it was quoted for.
