# mini

A Go port of [mini-swe-agent](https://github.com/SWE-agent/mini-swe-agent)'s
`mini-swe-agent-internal` linear bash-agent loop (see the single commit:
"Port mini-swe-agent's linear bash agent loop to Go"). It is an LLM agent that
iteratively issues bash commands against a local environment to solve a task
and then submits its result. The model is served by a local OpenAI-compatible
"sushi" server streaming SSE responses.

Notably, the system/instance prompts in `config/configs/mini.yaml` are the very
prompts driving agents like the one reading this file.

## Layout

| Package | Contents |
|---|---|
| `cmd/mini` | The `mini` CLI: flag parsing, config resolution, `mini config` and `mini sessions` subcommands, trajectory output. |
| `cmd/bubblemock` | Dev-only: opens one card of every transcript kind through `ui`'s real rendering path, with outline weight, outline strength, light/dark and the pre-outline tinted fills on knobs, so an interface change can be looked at. `go run ./cmd/bubblemock`. It is a command and not a test because a Fyne window must be built on the process's main thread — see the comment on `ui.ShowMockup`. |
| `agent` | The linear query–execute loop (port of `agents/default.py` + interactive control flow): step/cost/wall-time limits, format-error retries, trajectory JSON dumping, and session compaction (`compaction.go`): a rare, cache-reading summary event near the window edge - the live context is otherwise append-only. See `docs/compaction-research.md`. A turn's tool calls are a **batch and run concurrently** — sound because `env.Local` is stateless by contract (one fresh shell per action, so no call can depend on a sibling), and confined to the waiting: opening a call, announcing it to the front end, completing its row and appending to the transcript all stay on the agent goroutine, in issue order. `agent.max_parallel_calls` sizes the fan-out (0 = `agent.DefaultMaxParallelCalls`, negative = the whole batch at once); results are always reported in the order they were issued, whatever order they finished in. |
| `env` | Command execution. `Local` interprets bash in-process via `mvdan.cc/sh` (so `[[ ]]`, arrays, heredocs behave identically everywhere); `exec_*.go` handle process plumbing per-OS. |
| `model` | HTTP/SSE client for the sushi server: streaming (`stream.go`), tool-call → action parsing (`actions.go`), cost stats (`stats.go`), the transcript→context projection and token estimation (`compaction.go`), the startup model-info lookup that decides the context window (`info.go`: what `GET /v1/models` reports for this model, else `agent.context_window`, else `model.DefaultContextWindow`), and a scriptable `testmodel`. |
| `tpl` | Prompt rendering: a `text/template` engine for the prompt templates in `mini.yaml`, plus the custom filters they use (`toJSON`, `head`/`tail`/`charlen`, arithmetic). |
| `config` | The config layer: recursive merge with an UNSET sentinel, `key=value` overrides, and the built-in defaults in `config/configs/mini.yaml` — the only configuration text the program reads, and the single source of defaults. `Resolve`'s file search is gone (a `configs/` directory in the working directory used to replace the system config wholesale); what mini remembers lives in the session database instead. See `docs/config-inventory.md` §10–§11. |
| `skills` | Discovery and the catalog. `Roots()` is the precedence ladder - project ancestors, `~/.agents/skills`, configured dirs, the two agent-written roots, then the shipped ones - and first wins, which is the whole §7.10 Rule 1 enforcement: a skill the agent authored can never take a name a human's file already holds, so the loser is hidden and reported rather than run. `Catalog()` renders the `<available_skills>` block, `Diff`/`Notice` are the append-only mid-session delta, and `Loaded` answers "was it actually read" from the transcript's own commands. `learned.go` is the authorship marker, `promote.go` step 12, `aging.go` the disuse sweep, which renames into a per-root `skills-archived/` sibling and never deletes. |
| `context` | `AGENTS.md` and `CLAUDE.md` (§7.5). No mini-only name: a repo that wants to say how to drive mini says it in `AGENTS.md`. Walks git-root to cwd inclusive, concatenates every match general-to-specific under a user file, reads each one whole (no token cap; 1 MiB is a read guard, not a budget, and a file over 64 KiB is reported in the log), truncates on a rune boundary if the guard ever bites, and labels each block with the path it came from. With no agent-specific instructions in the
repository it falls back to top-level documentation (README, CONTRIBUTING, BUILDING and
peers, root only, never a `docs/` crawl) and labels it as description rather than
instruction. Read once per session like the catalog; the staleness is the point, because the prompt it lands in is the cache prefix. No `@import`, no directory-walked `context_paths`. |
| `memory` | What a project remembers between sessions (§7.8), ported from oh-my-pi's `local` backend minus its 578-line queue. `learned.md` is append-mostly and never regenerated; `summary.md` is generated and disposable. Protection is on the read path, not the write path: every line goes through neutralise, redact, bound, because the contents come back inside the system prompt and mini has no sandbox to make a write boundary mean anything. Consolidation is a subagent task, adopted only through `WriteSummary`, which is fail-closed: an empty, failed or oversized result leaves the old file untouched. |
| `internal/testenv` | Test-only: scrubs `MINI_*` from the process environment and redirects the state directories, so a test cannot pass by inheriting the developer's shell or write into their real settings store. Standard operation sets no environment variables; the tests hold that as the baseline. |
| `session` | The SQLite session store: sessions, turns, per-call tool records, job records and the pending-message queue in `$HOME/.mini`; `mini -r` resumes from it, and `mini sessions export` rebuilds a trajectory document from it, and `mini sessions gc` (also run at every startup) collects session trees idle past the retention policy — running a session writes no trajectory file of its own. Its `settings` table is the global half — one row per key of interface state (thinking visibility, window size) that must outlive every session. |
| `ui` | The human end. The interactive UI is the Fyne desktop GUI (`fyneui.go`/`fyneview.go`); `print.go` is the headless `--print` front end. `blocks.go` is the transcript model both render from — the `block` type and the one `messageBlock` mapping every message-to-card conversion passes through, so live and resumed turns cannot drift — `slash.go` carries the terminal's command words (`/y`, `/compact`, `/quit`), which print mode reads and the window does not — `SlashUser` is the seam that says which, and the window's commands live in `shell.go`'s menus and chords (Run ▸ Mode for the three confirmation modes); `interactive.go` holds the modes and `Interactive`, which adapts a UI to `agent.Hooks` (confirm/yolo/human, whitelists) `prefs.go` is the sticky interface state both front ends share (thinking, window size), read and written through a two-method seam so the UI never imports `session`. The GUI mutes the process logger (`logtarget.go`) while a run is in flight, because nobody reads a terminal the window has superseded. See `docs/ledger-ui-survey.md` for how non-chat state (plan, skills, jobs, status) is drawn and why, surveyed against nine peer harnesses. |
| `testdata` | Offline fixtures: hand-written SSE scripts and `fakesushi`, an HTTP replay server for GPU-free testing. See `testdata/README.md`. |

## Usage

```bash
go build ./cmd/mini
./mini -t "add a main() guard to a.py, then submit"        # desktop window
./mini -p -y -t "run 'echo hi' then submit" -o traj.json   # headless yolo run
./mini -c model.max_tokens=2048                            # override one value, keep the rest
./mini -cpuprofile cpu.pprof -memprofile heap.pprof -r     # profile the whole run
./mini sessions export -o traj.json                        # write a stored session out
./mini help                                                # the guide: commands and topics
./mini help modes                                          # one topic in detail
```

Running a session saves nothing but the store: no trajectory file appears unless
you asked for one with `-o` (written after every step, so a crash still leaves the
last complete one) or exported it afterwards with `mini sessions export` / the
GUI's `/export`. An export carries what the store kept — the session's own facts
and its full message list — and no `config` block, because the configuration a
session ran under was never recorded.

`mini help` is the user's documentation: an index of the subcommands and of topics like `modes`, `jobs`, `subagents`, `compaction`, `skills`, `gui` and `printing`. It lives in the `help` package rather than in `cmd/mini` so that the window's Help ▸ *Using mini…* reader shows the same text, and the `flags`, `environment` and `settings` topics are generated from the tables that implement them — the flag set, the environment tier, and mini.yaml's own commented keys — so help cannot describe a setting or a flag the binary does not have.
Both Help menu items open the same **tab** in the strip rather than a dialog —
documentation you have to read is the last thing that should be sized to fit over
the window, and a chord list in a scroll box a few hundred pixels high is how this
started. The tab is closable like any other, `Help ▸ Menus and keyboard shortcuts…`
moves the open reader to that topic instead of stacking a second copy, and a help
tab is not a session: nothing counts it as a live conversation, takes the window
title from it, or sends typing to it.

The embedded `mini.yaml` is the source of the defaults and is always the base layer:
`-c` overrides a value over it rather than replacing the file, so naming `mini` first
is no longer required. (It used to be — `-c` replaced the whole file, which meant one
`key=value` discarded the prompt templates along with everything else.) Point
`-m`/`--url` at a sushi server (default `http://127.0.0.1:1234`), and give it a
credential with `model.api_key` / `MINI_API_KEY` if the server asks for one — it is
sent as `Authorization: Bearer …`, kept out of trajectories, prompt templates and the
log, and stripped from the environment of every command the model runs — a `MINI_`
variable never reaches a tool call, whatever its value.

What mini remembers lives in the settings table of the session database, which
`mini config path` prints. `mini config list|get|set|unset` read and write it, and a
setting is named by the same dotted path it has in the defaults — `model.base_url`,
`agent.mode`, `agent.compact_keep_tokens`. Run `mini config setup` in a terminal, or let
the desktop window ask you: endpoint first, then the models that endpoint lists, then a
one-word test prompt against the model you chose. Nothing is saved until the model
answers.

Precedence runs command-line flags, then environment variables, then per-session
settings, then the stored settings, then the defaults compiled into the binary — so an
exported `MINI_MODEL_NAME` or a `-c model.max_tokens=2048` overrides what is remembered
for that run without rewriting it, and `-c` layers over the defaults rather than
replacing them. The global `.env` this used to live in is retired: its settings migrate
into the database on the first start and the file is left beside it as
`.env.migrated`, with anything mini never owned (an `EDITOR`, say) still in it.

The GUI is compiled into every build, so the toolchain always needs CGO and
the platform's OpenGL/Metal headers (on linux: `libgl1-mesa-dev xorg-dev`).
When stdout is not a terminal — or with `-p` — `mini` skips the window and
runs headless on plain stdout with prompts on stdin, which is what scripts and
the test suite use.

### Starting

A bare `mini` on a desktop opens a window containing **no conversation**. It does not
write a session row, claim one, or fetch a context window in whichever directory happened
to be current before you said what you wanted; the tabs you quit with come back if there
were any, the setup pane appears if the provider is not configured yet, and otherwise you
get the form that starts a session wherever you name. `mini -t "…"` and `mini -r` each
name a conversation, and each still gets one built immediately.

### The window

The transcript is a series of interleaved text areas, one per message type,
each a rounded speech bubble outlined in its kind's colour — the outline is
what says which kind a card is, and the interior stays the plain theme surface.
`user` for text the human typed (right-justified, chat-app style, blue) — the
first task, steering, a comment after an interrupt, and whatever they ask for
next, each sent exactly as typed;
`harness` for feedback the harness authored *about* an exchange (rejections, a
cancellation with no comment, format-error prompts, job updates —
left-justified and amber, so the two never read alike), `thinking` (slate),
`tool call` (green, fixed-width command grid), and `LLM output` (violet,
markdown). Notes, errors and the exit marker take the neutral frame.

A tool card is specialized on the tool it answers, because what a human needs from
each is not the same: a `bash` call still shows its transcript, a `read` shows the
file and the window it returned (`read go.mod, 1-40 / 210 lines`), an `agent`
launch shows the job it started (`job j3 · running`), and a `job_kill` names the
job it ended. Harness cards collapse the same way — a skill refresh is one line, a
job ending is its ids. **Expand** in a collapsed card's header brings back the body
the summary stood in for; the whole render stays on the block either way. None of
it changes what the model is shown: the summaries are built from message `extra`,
which is stripped before the request, and print mode - which has no control to
press - still prints every card whole.

Each
area's header uses the body's own font and names its kind plus the message's
generated token count, generation time, and cost when non-zero (`LLM output ·
254 tok · 3.1s · $0.02`). The input box stays live whenever the harness is
waiting — including at the "Agent is ready" prompt, where the next thing typed
continues the conversation. The window has **no command line**: the slash words print mode still accepts are menu items and chords here, so a line beginning `/` is a sentence about a path and nothing else. The ways to leave are Session ▸ *End this session* (agree the run is over at the ready prompt), Session ▸ *Close session* (⌘W, or the × on the tab in front — a × on a tab behind it brings that one forward instead of ending a session you were not reading), and the native quit hotkey (⌘Q / Ctrl+Q, or Run ▸ Quit). Enter sends, Shift+Enter (or ⌥Enter on macOS) adds a newline — multi-line input is a keystroke, not a mode.
Thinking toggles with ⌃⌘T on macOS (plain ⌘T stays free for future tabs) and
Ctrl+T elsewhere.

Session ▸ **Reopen sessions…** lists the conversations this window is not showing —
top-level only, since a helper is found through the conversation that made it — as four
columns: a checkbox, the name, the checkout, and when that session's *tree* last moved
(the same `MAX(updated_at)` the collector uses, so a parent whose helper is still working
is not listed as idle). Check as many as you like and Restore takes back each one *with*
the helper tabs that were open beside it. Session ▸ **Delete sessions…** is the same list
with the other verb: what goes is the session, its subagents, their transcripts and their
result files, and the first press only arms it. Session ▸ **Set up the model server…**
reopens the wizard. Session ▸ **Settings…** opens the remembered configuration as
a tab beside the conversations — a tab rather than a dialog, because a setting worth
changing is usually worth changing while something is running. The scope picker
defaults to **Global** and lists every project the store has seen; a checkout that has
never been opened can be typed in. Each row shows the shipped default it would fall
back to, and **Revert** forgets the key at that scope and only that scope. Save writes
what changed and forgets what was cleared, in one transaction, and an untouched form
saves nothing at all — a checkbox and a dropdown have no blank state, so a pane that
compared their display against "nothing stored" would rewrite every default on the
machine and quietly freeze them there. A credential is never shown, only reported as
set and how long it is; clearing its box means nothing, and its Revert button is the
only way to forget it.

Every pane lives in one slot in the strip, scrolls, and keeps its buttons pinned to the
bottom of the pane the way a session keeps its input box.

Two pieces of interface state are sticky, kept in the session database's global
`settings` table rather than in the config file, which is run configuration that
scripts and `-c` overrides depend on and `--print` should not silently rewrite:
the thinking toggle (`/t` works headlessly too, and both front ends read and
write one key) and the window's size, applied before the window is first shown.
A key that was never written is not `false` — mini keeps its default and
writes nothing, so a preference is stored only once a human expresses it. Placement is deliberately *not* remembered: Fyne
2.8's public `Window` interface has no position getter and no move callback, and
its one write-side call (`desktop.Window.RequestPosition`) may be ignored and
has no coordinate contract across monitors, so a stored position could be
applied but never observed — and a stale one can park the window past an
unplugged display. To see what is remembered, `mini config list` (credentials come
back redacted); to forget one, `mini config unset KEY`, or **Revert** in the settings
pane, which also does it for one project's scope. `mini config get/set/unset` and the
pane read and write the same rows — the command is the scriptable mirror of the
window, not a second configuration.

## Testing

Everything is offline and read-only against `testdata/`, and the GUI suite
runs headless against an injected test app — no display needed:

```bash
go test ./...
```

The bubble mockup is the one thing that does need a display, since it opens a
real window on purpose:

```bash
go run ./cmd/bubblemock
```
