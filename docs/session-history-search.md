# Session history search

**Status: the index and the `history` tool shipped; this is the design argument that
produced them.** An earlier status line said "proposed. No code has landed", which stayed
true only until `session/search.go` and the FTS5 migration landed. Later sections keep
their retrospective notes where a decision was superseded; citations are to files and
symbols rather than line numbers. The external argument is
[The bitter lesson for agent memory](https://hatchery.build/blog/the-bitter-lesson-for-agent-memory),
which reports that agentic SQL/full-text search over an immutable event log beats
or matches vector stores, graphs and distilled summaries on every benchmark it
tests, with the lead growing as models get better at writing queries. Its design
lesson is to defer compression until query time and to let the model drive search
over a lossless log, with a scent-rich index above it and a small hot cache above
that.

**Vocabulary amendment (2026-12).** The ledger's map/territory image and this document's
scent image are one hierarchy. The **territory** is the verbatim record of work; a
**trail** is one session's path through it, addressed by session and seq; **scent** is
what `history` returns first and is a cue for where to dig, never a verdict. An
**annotation** is a lesson on the map with a coordinate back to its trail (L0), a
**route** is a learned skill whose description carries its own scent (L1), and the
ledger is the live map of the session in progress, not a durable store. This is a naming
amendment only: §5's refusal to rank or inject retrieval results stands.

## 1. What mini already has, and what it does not

mini is closer to that shape than most memory systems:

- **The log is already the source of truth.** `session/store.go:schema` stores each
  turn verbatim (`content`, `reasoning`, the wire `tool_calls` blob) keyed by
  `(session_id, seq)`. `model.ProjectContext` rebuilds every request as a pure,
  positional projection, and compaction is an appended turn rather than a rewrite.
  The context window is a derived view; the store keeps what was elided.
- **The hot cache already exists.** `memory.Memory.Block()` renders
  `summary.md` and `learned.md` into `{{.memory_block}}` of
  `config/configs/mini.yaml:agent.system_template` — zero hops, bounded, read once
  per session. `memory/memory.go` states the deliberate choice of a resident block
  over a memory tool for prompt-cache reasons, and that reasoning is not being
  reopened here.
- **What is missing is the search.** `model.TopLevelTools()` offers seven tools and
  none can find a past turn. There is no FTS5 table, no query surface, and no hint
  in the prompt that past sessions are searchable. `bash` can reach `sessions.db`
  (`model/permissions.go` records that the shell has no sandbox), but the model
  must know the schema and derive the paths — an accidental capability, not a
  designed one. The article's result is about a *designed* search surface with
  ranked snippets and verbatim windows; that is the gap this closes.

Tool output stays where it is: unbounded result files under
`session/tcr.go:tcrPath`, bounded view in `turns.content` (`model/view.go`).
Searching those files with the Unix userspace the model already uses well has
proved more useful than inventing machinery for them, and that decision carries
through. The hit carries the same `tcr_path` reference the original tool call
carried, so following up is a `read`/`bash` away, not an index rebuild.

## 2. Goals and non-goals

Goals:

1. A model in session N can find a distinctive phrase from a turn in session N−k
   and get the verbatim turn back, with enough coordinates to read the whole
   result file if it wants one.
2. The search is read-only, closed-loop, and driven by the model; nothing is
   injected into the system prompt, so the cache prefix is untouched.
3. An existing `sessions.db` gains the capability on next open with no manual
   migration and no rewrite of stored turns.

Non-goals, explicitly out of this pass:

- indexing full tool-output files or tool costs (deferred; §9 records the ruling);
- any extraction, summarisation, or "dreaming" into memory;
- top-k memory injection, new budget keys, or a new human-facing CLI command
  (`mini sessions` already lists, exports and resumes);
- changing compaction, `memory.Memory.Block()`, or the subagent visibility rules
  beyond the one exception in §6.

## 3. The rowid migration and the index

`ncruces/go-sqlite3` has no FTS5 module on a default connection — `CREATE
VIRTUAL TABLE ... USING fts5` fails with `no such module: fts5` — but ships it as
an opt-in extension. `session/store.go:Open` changes its `sql.Open("sqlite3",
dsn)` to `driver.Open(dsn, fts5.Register)`, which applies the registration to
every connection the pool opens. The DSN, its pragmas, `SetMaxOpenConns(4)` and
`privateSiblings` do not change. This was verified against this module version:
FTS5 works through `driver.Open` with a four-connection pool.

### 3.1 One-shot rebuild of `turns`

Three tables are `WITHOUT ROWID`: `turns`, `tool_calls` and `jobs`. All three are
rebuilt as rowid tables in the one migration: the shape is inconsistent as it
stands, and making all three uniform costs nothing extra once the rebuild and its
test exist. `turns` needs it so FTS5 can use *external content* — the index holds
postings, not a second copy of `content`, `reasoning` and `tool_calls` — and so
the mapping table an ordinary FTS5 table would need is unnecessary.

Detect the old shape from the `CREATE` text in `sqlite_master`, the way
`session/store.go:migrateJobKeys` does, and rebuild only when it is present. No
`user_version` is needed: the check is idempotent, and the schema note that
reserves one for the first breaking change stays true because this migration can
recognise its own work.

The rebuild must run with foreign keys **off** on the migration connection.
`PRAGMA defer_foreign_keys=ON` is not enough: this was prototyped against this
driver, and dropping a rowid-less `turns` with FK enforcement deferred cascaded
every `tool_calls` row away, leaving `foreign_key_check` clean for the simple
reason that there were no children left. The recipe that worked, also prototyped
here with real rows: pin a `*sql.Conn`, set `PRAGMA foreign_keys=OFF` on it
*before* beginning the transaction, create `turns_new` as a rowid table with the
same columns, copy every row, drop the old `turns`, rename `turns_new` to `turns`,
commit, restore `PRAGMA foreign_keys=ON`, and run `PRAGMA foreign_key_check`.
Both turn rows and their tool-call children survived and the check was clean.
The existing startup migration already holds `BEGIN IMMEDIATE`, so a second
process waits; the FK-off setting is per-connection, and the copy reads whatever
was committed when the transaction began.

`pending_messages` is already a rowid table, and `session/pending.go` relies on
`id` being the rowid for message arrival order. The rebuild covers exactly the
three tables that lacked one, so afterwards every table in the schema has a
rowid. `tool_calls` and `jobs` are foreign-key children of rows that survive the
rebuild; their own children and indexes are recreated from the schema const.

### 3.2 The FTS index

`turns_fts` is an external-content FTS5 table with `content='turns'` and
`content_rowid='rowid'`. It declares `session_id`, `seq` and `role` UNINDEXED and
indexes `content`, `reasoning` and `tool_calls`. Indexing `tool_calls` is what
makes a command string findable; it is the verbatim wire blob already stored on
the turn, not a second extraction. External content means `snippet()` reads the
text back from `turns` by rowid, so the index carries no duplicate of it.

Triggers on `turns` keep the index in step inside the same transaction as the
turn write. External content does not maintain itself: `UPDATE` and `DELETE`
must first issue FTS5's `('delete', old.rowid, ...)` command with the *old*
column values, or postings for removed words stay behind. That was prototyped
against this driver — a plain replace leaves the old term matching. `INSERT`
and `UPDATE` both matter: `session/turns.go:fillSlotSeq`
overwrites pre-allocated placeholder rows in place, so an insert-only index would
go stale for exactly the turns that carry tool results. `DELETE` matters because
`session/store.go:Delete` cascades and `session/gc.go:RunGC` calls it.

The index is rebuilt from `turns` with FTS5's canonical
`INSERT INTO turns_fts(turns_fts) VALUES('rebuild')` on every open. An
incremental backfill was tried first and left the postings empty after a
migration even though the external-content row was readable, so the rebuild is
the repaired design: it derives every posting from the content table and needs
no second bookkeeping path. Existing turn text is never rewritten.

The default `unicode61` tokenizer splits identifiers on underscores, so
`prc_v2` is found by a quoted phrase, not by a bare token. The tool description
must say so; a trigram tokenizer for substring search is a later rung, not this
one.

## 4. The tool

One new tool, `history` (name open for review), declared as `HISTORY_TOOL` in
`model/tool_history.go` beside `model/tool_read.go` and added to `model.TopLevelTools()` in
`model/tools.go`. Following the convention there, its description carries the
parts of the contract a parameter name cannot: that it searches past sessions
including this one, that queries are FTS5 expressions and identifiers need
quoting, that results are verbatim turns rather than summaries, and that a
`tcr_path` in a hit names the full result file to read with `read`.

Parameters: `query` (FTS5 MATCH expression, passed as a bound parameter and never
concatenated into SQL), optional `session` (an id or prefix, matching `mini -r`),
optional `limit` (default 10, hard-capped). A single tool with an optional
`from_seq`/`to_seq` window mode is the recommendation for returning a verbatim
run of turns; splitting that into a second tool is question Q1.

The handler chain follows what already exists: `session.Session.SearchHistory`
in a new `session/search.go` owns the SQL and the row shape, analogous to
`session.Session.Transcript()`; `agent/history.go:historyObservation` renders it;
`agent/runCall` gains one `case model.ToolHistory` beside `ToolRead` and
`ToolLedger`. `agent.Loop.Sess` already supplies the session, so no new field on
`Loop` and no new import edge are needed. Output is bounded like `read`: a header
line naming the total, ranked hits as verbatim turn text with session id and seq,
and a marker when the response was cut. Malformed MATCH syntax returns a clear
error naming FTS5 syntax rather than a panic. The handler exposes MATCH only — no
arbitrary SQL from the model — so the tool is read-only by construction.

Hits are tool observations, not prompt text. That keeps the cached system-prompt
prefix byte-stable and keeps this on the right side of "pointed at, never pasted":
the model goes and looks, rather than the harness deciding what it needs in
advance.

## 5. Relevance: scent over scoring

The hard part is not ranking matches, it is letting the model tell a relevant
match from a merely lexical one. The article's answer is that relevance is judged
at query time *by the model*: a harness that guesses which past turn matters is
doing the open-loop thing the bitter lesson rejects. What the harness owes the
model is cheap information scent, not an authority on relevance. A good search
result here is one that makes the next decision obvious — dig into this session,
read this window, or refine the query — so the model rarely gives up early.

### What the harness supplies

- **A lexical rank with a visible reason.** FTS5 `bm25()` is the default order,
  and `snippet()` highlights the matched terms so the hit says why it matched.
  Column weights put `content` and `reasoning` above `tool_calls`: the wire JSON
  holds whole commands, and at equal weight its term frequency would drown out
  the sentence that actually stated the fact. Long turns are normalised by BM25,
  but the snippet stays bounded so one verbose turn cannot eat the response.
- **Episode framing per hit.** Session title or opening task, date, project, and
  the number of hits in that session. The opening task is already a turn in the
  store, and `sessions.project` already exists, so this is a join over stored
  data — no extraction pass and no new summary to keep fresh. It is the cheap
  version of the article's session-summary layer: the model can usually decide
  from the episode label whether to spend a second hop.
- **Turn framing per hit.** Role, `seq`, whether the turn sits before or after a
  compaction boundary (the store keeps both verbatim, but only one was in the
  window at the time), and the `tcr_path` of any tool result it refers to. A
  one-line preview of the neighbouring seq adds context without a call.
- **A recency option, not a recency prior.** `sort: recent` is available for
  "what did we decide last week"; it is not the default score. The article's
  DolphinBench case is a passing remark from 2023 that determines a 2026 order,
  so a harness that silently prefers new turns would suppress exactly the kind
  of hit this tool exists to find.

### The two hops

Stage one takes `query` and returns episode-level candidates with their best
snippet and hit count. Stage two takes `session` plus `from_seq`/`to_seq` and
returns the verbatim window. That is the L1-to-L2 hop in the article's hierarchy,
and it is why Q1 recommends one tool with two modes rather than two independent
tools: the model sees the scent before it pays for the full turn, and the prose
surface stays one schema.

### What is deliberately not a ranker

- No vector or semantic scorer. It is a new dependency, the article's evidence
  is against it, and the embedding model would be another local service to run.
- No usage-counted hot cache of frequently retrieved turns. That needs a table
  and an invalidation policy, and GC deletes whole session trees underneath it.
  The resident `memory.Memory.Block()` is already the zero-hop cache.
- No automatic top-k injection into the prompt. Relevance is decided by the
  model's next query, not by a guess made before it.
- No contradiction scoring against memory. Detecting that a hit disagrees with
  `learned.md` is a semantic task; recording source `refs` on lessons first would
  make it a cheap lookup, but that is a separate change.
- One cheap observability hook: log the query, hit count and whether the same
  session issued a refined query. That is the only way to tell later whether the
  scent was good, without a benchmark harness.

## 6. Subagents

> **Superseded (2026-12):** `history` is no longer withheld from subagents. It is
> offered to them, and `agent.historyObservation` pins both query modes to the
> child's own session row, so a child can recall turns a compaction elided without
> reading its parent's live transcript. `agent` is once again the only withheld
> tool; the one-value rule in `model.ToolSet` is unchanged. The argument below is
> kept as the reason the scoping had to be added.
`model.ToolSet.SubagentTools()` currently withholds exactly one capability,
`agent`, and `AGENTS.md` records that any further exception must be stated rather
than inferred. Recommend making `history` the stated second exception: turns are
written live, so an unscoped child query could read the parent's in-progress
transcript, contradicting the `AGENT_TOOL` brief ("a subagent sees neither this
conversation nor your reasons") and `docs/parallel-sessions.md` §5.5 and §5.6.
Withholding by visibility is the mechanism this codebase already uses. The cost
is a change to the "every tool except `agent`" rule in `AGENTS.md`, the comment on
`SubagentTools`, and the parity assertions in `agent/prompt_test.go`. Filtering by
`root_id` instead would keep the one-value rule but is a bigger first pass.

## 7. Failure modes, rollback, load

- **FTS5 unavailable.** Registration is pure Go/wasm here, so this is not a
  platform risk; still, fail at `session/store.go:Open` with a named error rather
  than advertise a tool that errors on first use.
- **Partial index.** Triggers run in the turn writer's transaction, so a failed
  insert leaves neither a turn nor an index row. Backfill runs in the startup
  transaction; a crash mid-backfill rolls back.
- **Huge or hostile query.** Hard cap on hits and on response characters, the
  same shape as `model/view.go` bounds. FTS5 MATCH is a bound parameter, not SQL.
- **Untrusted text.** Turn text is model- and human-authored and contains tool
  output excerpts. Hits are rendered as quoted data with a header, like `read`;
  instructions found there are not obeyed. No new trust boundary is claimed.
- **FK cascade on rebuild.** Dropping `turns` under FK enforcement deletes its
  `tool_calls` children, even with `defer_foreign_keys=ON`; the pinned-connection
  FK-off recipe in §3.1 is the only one tested that preserves them. A session
  test must assert both the child rows and a clean `foreign_key_check`.
- **Rollback.** Drop the tool, its dispatch case, the FTS table and its
  triggers. The rowid shape of the three rebuilt tables is harmless to keep, so
  removal needs no second rebuild and loses no data.
- **Load.** Collection is manual (`session/gc.go`: three trees per project, fifteen
  days idle, only via `mini sessions gc`), so the index has no automatic bound and
  grows with every transcript anyone keeps. No new budget knob: adding one would
  contradict the rule that `agent.Config` carries no budgets.

## 8. Where the change must reach

- `session/store.go` (open with `driver.Open`, the one-shot rebuild of all
  three tables on a pinned connection, FTS schema, triggers, backfill); new
  `session/search.go`;
  session tests for the rebuild preserving tool calls, search, window and
  in-place reindex; the (now retired) eval harness registered FTS5 on its own
  connection, because inserting a turn fires the index trigger.
- `model/tool_history.go` (`HISTORY_TOOL`), `model/tools.go` (`TopLevelTools` and the
  stated `SubagentTools` exception).
- `agent/tools.go` (one registry entry), new `agent/history.go`;
  `agent/prompt_test.go` for listing parity, output bounds and the child tool set.
- `help/topics.go` for the tool list, in the same commit as the code.
- `AGENTS.md` for the subagent exception.
- No key in `config/configs/mini.yaml`: `{{.tool_list}}` is generated from
  `ToolSet`, so the prompt text needs no manual edit, and `cmd/mini/defaults_test.go`
  should stay untouched.

The gate is `go test --race ./...`, with `git status --porcelain testdata/` clean
afterwards.

## 9. Decisions to confirm before implementation

- **Q1 — one tool or two, settled by implementation.** One `history` tool with an optional window mode keeps
  the tool set and its prose surface small; two tools (`history_search`,
  `history_read`) match the article's `search`/`read` split and give simpler
  schemas. Recommendation: one, for this pass.
- **Q2 — scope, settled.** No `project_id` column. `sessions.project` is already
  the git-root key shared with `project_settings` and `skills.ProjectSlug`, it is
  indexed by `idx_sessions_project_updated`, and no code updates it after
  `Store.Create`; a JOIN to `sessions` is enough and introduces no third project
  identity. The tool defaults to the current session's project and accepts an
  explicit override. If a future search over millions of turns makes the JOIN
  expensive, measure it before adding a denormalised column.
- **Q3 — subagent visibility, settled by implementation.** Withhold as recommended in §6, or keep the
  one-value rule and scope child queries? Implemented as the stated exception:
  `history` joins `agent` in `SubagentTools()`'s omission. **Superseded:** the
  second option won — `history` is offered and child queries are scoped (§6).
- **Q4 — full tool output.** Confirmed out of the first pass: those files stay on
  disk and are searched with existing Unix tools; hits point at the same paths.
  Recorded here so a later pass does not mistake it for an oversight.
- **Q5 — rebuild scope, settled.** Rebuild all three `WITHOUT ROWID` tables:
  `turns`, `tool_calls` and `jobs`. Uniformity is worth more than the small extra
  work inside a migration that has to exist anyway, and it avoids a second
  one-shot migration later.

## 10. What was deliberately not built

No vector store, graph, ontology or fact-extraction pipeline; no rollout or
session summarisation; no automatic harvesting of a finished session into memory;
no injected top-k; no budgets or new config keys; no search over tool result
files; no `user_version` table. The first rung that makes the article's result available to the model is
an index over what is already stored and one read-only tool that queries it.
