# Working on mini

This is `mini`: a Go port of mini-swe-agent's linear bash agent loop, driving a local
OpenAI-compatible ("sushi") server. `README.md` describes the program to the person
using it; **this file is for whoever is changing it.**

## Two things to know first

1. **`go test --race ./...` is the whole gate.** No Makefile, no CI, no linter config, no
   `-short` lane. 17 packages, ~1050 tests, ~55s wall with the race detector on, all
   offline, and the tree is still clean afterwards. A data race fails the gate like any
   other test; a plain `go test ./...` is not a substitute. It needs CGO plus GL/Metal
   headers because the GUI is compiled into every build. Green on macOS is not green on
   linux: 16 skips are platform- or filesystem-conditional.
2. **Many tests assert that prose matches code.** `cmd/mini/defaults_test.go` fails
   when a key the code reads has no default in `config/configs/mini.yaml` unless it is
   named in `deliberatelyAbsent` with a reason; `cmd/mini/help_test.go` checks the tool
   list in `help/topics.go` against `model.TopLevelTools()`; `agent/prompt_test.go`
   checks the rendered prompt. Adding a tool, a setting or a help topic means updating
   the text that describes it **in the same commit**. When one of those fails, fix the
   prose — do not loosen the assertion. The test exists to catch documentation that
   quietly became a lie, which this repo calls out as the failure it designs against.

## Commands

```bash
go build ./cmd/mini && ./mini                          # opens the desktop window
go test --race ./...                   # or one package: go test --race -count=1 -v ./agent/
go run ./testdata/fakesushi -addr :8009 -delay 150ms -keepalive     # offline model server
go run ./cmd/bubblemock                                             # every card, real renderer
./eval/run.sh                         # skill trigger-rate eval: HOURS of inference, not in ./...
```

- Use `-count=1` when checking fixture freshness; package results otherwise cache.
- `testdata/sushi/*.sse` are read by **relative path**, so a test resolves them only
  with cwd = its own package dir. `testdata/fakesushi` is `package main` under
  `testdata/`, invisible to `./...`: a manual dev server, driven by no test.
- `cmd/bubblemock` is a command rather than a test because a Fyne window must be built
  on the process's main thread. The GUI suite needs no display (`test.NewApp()`).
- Window smoke test: with `go run ./testdata/fakesushi -addr :8009 -delay 150ms
  -keepalive` running, launch `./mini --url http://127.0.0.1:8009 -m test-model`,
  start a session from the form, and check Run ▸ Mode (Alt+1/2/3), Run ▸ Compact now
  (Alt+4), View ▸ Show thinking, Help ▸ Menus and keyboard shortcuts (⌘/), Shift+Enter
  for a newline, Session ▸ Memory, Session ▸ Export, and Run ▸ Quit / Session ▸ End session.
- `./mini` and `debug.log` at the root are gitignored artifacts. Rebuild before
  trusting `./mini --help` to describe the flags.

## Architecture

One funnel assembles every session — window tabs and subagents alike:
`cmd/mini/main.go:buildRun` opens the store, merges config, then calls
`host.Process.Open(Spec)`, which returns a `host.Session` holding `Loop`, `Sess`,
`Jobs`, `Env`, `Model`. **Change that if you want to change how a session is built.**
`host` exists specifically to retire the old one-session-per-process assumptions.

Imports point upward (verified with `go list -f '{{.Imports}}' ./...`):

```
leaves, no internal imports: config  env  help  instructions  skills  tpl  internal/testenv
  model   -> config env tpl                     memory -> skills
  session -> model                              job    -> env session
  agent   -> config env instructions job memory model session skills tpl
  host    -> agent ... session skills           (never the reverse)
  ui      -> agent config env help memory model skills    (NOT session, NOT host)
  cmd/mini-> everything
```

Three edges are load-bearing:

- **`ui` imports neither `session` nor `host`.** Stored state reaches the window through
  the small seams `ui.Settings` (`ui/prefs.go`) and `ui.Displayed` (`ui/ui.go`), which
  `*session.Store` satisfies and `cmd/mini` wires up. Keep it that way; only `ui`'s
  *tests* import `session`.
- **`session` imports `model`, never the reverse.** A transcript type the model has to
  see belongs in `model`, or the build fails on a cycle.
- **`agent.Spawner` is declared in `agent`, implemented in `host`.** The loop can start
  a child without knowing a process exists.

`agent.Hooks` is how a front end confirms an action, interrupts, and asks the human:
implemented by `ui.Interactive`, wrapped by `host.childHooks` / `host.bubblingHooks` so
a child's question reaches the parent's UI. Tool calls reach the shell through
`Loop.ExecuteActions` → `runCallsConcurrently` → `runCall` → `env.Local.Execute`.
Prompt rendering is `tpl`, fed from each message's `extra` map; `model/view.go` decides
what the model gets to see of a transcript.

## Rules the design has already settled

Each of these is argued in `docs/`; breaking one is a design change, not a bug fix.

- **`env.Local` is stateless by contract: every action is a fresh shell.** A turn's tool
  calls are a concurrent batch (`agent.max_parallel_calls`; 0 = `DefaultMaxParallelCalls`
  = 256, negative = the whole batch at once), and that is only sound because no call can
  depend on a sibling. Never introduce cross-call state — no carried cwd, no `export`
  that persists. Only the waiting is parallel: opening a call, announcing it to the front
  end, completing its row and appending to the transcript all stay on the agent
  goroutine, in issue order.
- **`agent.max_parallel_calls` only sizes the fan-out; it is not a mode switch.**
  `parallelBound` clamps the worker count and nothing else — the batch never gets more
  workers than it has actions. Do not hang any other behaviour off it: a command that
  runs one-at-a-time is still backgrounded exactly as it would be at 256, and code that
  reads this setting as "is this a job?" invents a coupling the config does not have.
- **The system prompt is written once per session and never rewritten.** It is the
  prompt-cache prefix, so a mid-life change costs every later request its prefill; a
  resumed session replays the copy the store kept (`prompt_version` records which
  revision it began under). What may change mid-session is a *notice* appended at a step
  boundary about something that genuinely moved underneath the session — the skills it
  can see, its tools, its instruction files — and it has to be idempotent.
- **Instruction files are pointed at, never pasted.** `instructions` lists paths and names
  their origin; it does not read them, and there is no size cap on that block because
  nothing is injected from it. Likewise `skills` keeps no aggregate budget over the
  catalog (`docs/skills-memory-survey.md` §7.3.4) — the number of installed skills is
  meant to be nearly free.
- **Compaction is positional, idempotent, and cache-shaped.** `model.ProjectContext`
  rebuilds a call's context from the raw transcript: each compaction row replaces the
  turns it elided with its summary, so a compaction can never resurrect turns an earlier
  one elided, and projecting a projection is a no-op. `prefixEnd` is the floor — the
  system prompt and the opening task are the leading turns a compaction may never elide.
  `summaryHead` is a constant *on purpose*: the text is fixed so the rebuilt prefix is
  byte-identical across every request after the compaction. Making it dynamic costs the
  session's cache. If you change the projection, check a session with no compaction at
  all stays identical to the raw transcript.
- **`agent.Config` carries no budgets by design.** Step limits, dollar limits and wall
  clocks were dropped as relics of the benchmark harness this was ported from: with a
  human watching a persistent session, the brakes that work are `job_kill`, Quit and
  closing the process, and a budget "became a second, invisible author of the report"
  (`agent/agent.go`, citing `docs/parallel-sessions.md` §5.14). Do not add one back.
- **`model.DefaultMaxConcurrentRequests` bounds chat completions; it is not, and must
  not become, the tool-call bound.** `DefaultMaxParallelCalls` deliberately stopped
  tracking it: these are local shells, and making a model queue behind a GPU semaphore
  to find out whether a file exists restricts the wrong resource.
- **Panics are not recovered**, outside `env.Local`'s single recorded recover. A recover
  that turns a panic into a tidy `failed` job row makes the registry — the parent's
  source of truth — report "the subagent did not work out" when the truth is mini broke.
- **A subagent is offered every tool except `agent`.** Capabilities
  are removed by omitting them from the `ToolSet`, which removes them from the request
  array, the parser's accepted names and the prompt listing at once. That one-value
  rule is the point: an advertised tool the parser rejects, or a tool in the prose but
  not the array, is the bug this prevents. `history` used to be the stated second
  exception, because an unscoped child query could read its parent's in-progress
  transcript. It is offered now: a child that runs long enough to compact needs its
  own elided turns back, and `agent.historyObservation` pins every child query to the
  child's session row. Any further exception has to be stated, not inferred.
- **`api_key`, `MINI_*` and `*_TOKEN` never reach a child process** (`env`, which owns
  the scrub), and credentials are redacted in `mini config list`.
- **Process-wide state is set up once, before any session exists, or not at all.**
  `host.LoadGlobalEnv` used to be the example: it was removed because no production
  caller remained. Apply that rule to anything process-wide you add.

## Tests: how to add one without poisoning the suite

- Nine packages have a `TestMain` (`testmain_test.go`; `host/main_test.go`); only
  `cmd/mini` and `host` also call `testenv.SandboxState()`, which redirects `HOME`,
  `MINI_STATE_DIR` and `MINI_GLOBAL_CONFIG_DIR` into a temp dir. `eval`, `help`,
  `instructions`, `memory`, `skills` have no `TestMain` and isolate per test with
  `t.TempDir`.
- `testenv.Scrub()` unsets the `MINI_*` **config** variables, because standard
  operation sets none — a rule four host tests once passed by accident, with the
  developer's shell exporting `MINI_MODEL_NAME`. `HOME` and the state dirs are
  deliberately *not* scrubbed but redirected: they are locations, not settings.
- So: a new test must not depend on ambient state, and must not need the sandbox to be
  there. Need a variable? `t.Setenv` in that test, where a reader can see it. Only two
  of the packages sandbox real state, so a test elsewhere that resolves a path without
  `t.TempDir` can write the developer's actual `~/.mini/sessions.db` — `host`'s
  "HOME is not sandboxed" test is the tripwire for exactly that failure.
- `git status --porcelain testdata/` must stay clean after a full run. Nothing in the
  suite opens a socket beyond `httptest`, and only `cmd/bubblemock` needs a display.

## Skills

A builtin skill is a directory under `skills/builtin/` with a `SKILL.md` whose
frontmatter carries `name` and `description`. The `name` must match `nameShape`
(`^[a-z0-9]+(-[a-z0-9]+)*$`) and equal its directory; over 64 characters it warns.
Builtins are held to a stricter bar than user skills — a body of at most 150 lines and a
description that says *when* to load the skill without summarising the workflow, since a
summarised workflow gets obeyed instead of read (`skills/builtin/README.md`).

Parsing is **lenient on purpose**: a missing fence, description, name or broken YAML is
"not a skill", and everything else is a warning *and a loaded skill*, because dropping a
skill the user can see on disk is the failure the package exists to avoid. Do not
tighten it into a strict reader.

Precedence is two passes in `skills.Discover`: roots are split into human and learned,
human claims every name first, and learned only gets what is left — so a skill an agent
authored can never take a name a human's file already holds. The loser survives marked
`ShadowedBy` and is reported rather than run. But the catalog is emitted in **scan
order, not claim order**: sorting by class instead would reorder the catalog a prompt
cache is keyed on whenever a learned skill appeared or lost a name. Keep those two
things separate if you touch this.

The disuse sweep renames into a `skills-archived/` sibling and never deletes, and only
touches files carrying the `mini-learned` origin marker. Adding a builtin turns on checks in
`skills/builtin_test.go` and `skills/embed_test.go` that skip when none ship.

## docs/ — the argument, and where it has expired

`docs/` is 1.3 MB across 15 files of design research, cited from ~88 Go files: the
`docs/<name>.md §N` beside a decision is the reason it is that way. So a doc outranks
your reading of the code about *why* — and it is also the most likely thing here to be
out of date. Read the status note at the top of a doc before its body; where a
document keeps a change record, the last row of that record beats the § it describes.
The entry points are `parallel-sessions.md` (subagents, jobs, sessions),
`polya-rewrite.md` (the ledger), `skills-memory-survey.md` (skills, memory,
instruction files), `config-inventory.md` (the settings ladder),
`compaction-research.md`, `jobs-research.md`, `read-tool-survey.md`.

Several older §s are superseded and must not be cited as current: any per-session
limit on job count or lifetime (the caps are gone; `job` imposes no limit and exposes no
knob — see the note atop `parallel-sessions.md` and the one atop `jobs-research.md`);
`agent.step_limit` / `agent.cost_limit` and every other step, dollar and wall-clock
budget, removed in `783f31f`; the `Recorder` seam as a real boundary (see below); the
§12.5 prompt rollout; the `/y /n /e /a /m /t /q` list as a *GUI* feature — slash commands,
the print-mode command list and the one-shot flags were retired, the window deliberately
has no command line, and the same actions are menu items and chords (Run ▸ Mode with
Alt+1/2/3, View ▸ Show thinking, Session ▸ Memory, Run ▸ Compact now with Alt+4);
and `~/.mini/.env` as a settings store: its
provider keys migrate into the settings table once (`migrateDotEnv`), and `MINI_CONFIGURED`
is deliberately left behind. When a doc and the code disagree, the code wins — and the
doc should get a superseded note rather than being silently rewritten.

## Configuration

The ladder, bottom up, is `embedded mini.yaml → stored settings → environment →
-c specs → flags` (`cmd/mini/layers.go`, `docs/config-inventory.md` §10.1). Two
constraints follow from it: the store must be open **before** config is assembled, and a
settings key *is* a config path (`model.base_url` means the same string in the file, the
database, `mini config set`, and the settings pane) — inventing a second vocabulary for
a setting is the thing that was refused, so do not invent one.

The comments in `config/configs/mini.yaml` are also the user-facing `mini help settings`
reference: `config.SettingsGuide` lifts them verbatim. Each one has to say what a key
controls, which values it accepts and what its special values mean without sending the
reader to `docs/` or to an implementation file. `TestHelpNeedsNoDesignDocs` and the
per-key note check in `TestSettingsTopicCoversEveryShippedKey` hold that line.

## Commit and comment style

- Comments carry the *reason*, not the what. A package doc comment states the design and
  cites the doc § that ruled it, and failed attempts and reverts get recorded rather
  than edited out. Roughly a third of non-test lines are comments; match that density.
- Cite files and symbols, not line numbers — this project's own rule is that "a number
  that was true when it was typed is the kind of detail that quietly becomes wrong."
- Commit subjects are complete sentences stating the decision ("Subagents are never
  asked to look back"). The body says why, what was tried and rejected, and what a
  one-sided test would hide. Reverting is normal and the revert gets explained.
- Prefer the change that removes the cause over the one that adds a guard. Several
  rulings here are *removals* — the job caps, the budgets, the gate coupling — made
  because the bound could not bind anything.

## Stale text in the tree — do not trust it, and fix it if you are nearby

- `cmd/mini/main.go`, in `helpEpilog`: says a `-c` spec "replaces that default file, so
  pass `-c mini` first". Wrong since resolution changed — `-c` layers over the embedded
  defaults, as the flag's own help text and the README say.
- `agent/agent.go`, on `Recorder`: "agent never imports session, only model". Wrong —
  `agent` imports `session` and drives `*session.Session` directly, so the interface is
  no longer the boundary it describes.
