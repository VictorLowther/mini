# The map needs a wall

How peer harnesses render auxiliary session state, and where mini's `ledger` map should
be drawn. `docs/ledger-survey.md` is the tool's design and `docs/polya-rewrite.md` is its
spec; this is the front-end half of the same question.

## 0. What was surveyed, and how much to trust it

Six agents, one per harness or harness group, all reading:
`codex` (ratatui, inline-viewport TUI), `crush` (Bubble Tea, altscreen), `goose`
(a rustyline REPL: there is no ratatui dependency anywhere in its tree, and
`ui/text/README.md` deprecates a terminal UI whose source has been removed),
`oh-my-pi` (own TUI framework), `qwen-code` (Ink/React), and `zero`,
`little-coder`, `mini-swe-agent`, `sushi`.

Trust levels differ per report and the claims below carry them:

- `qwen-code`: the todo and panel predicates were **executed** as pure modules under
  Node (19/20 and 17/17 asserts), and 176 citation anchors were machine-checked, 12
  corrected. Rendering claims are read-only.
- `crush`, `zero`, `little-coder`: citation anchors machine-checked (118 pairs, 4
  corrected). No TUI was launched.
- `codex`, `goose`, `oh-my-pi`: source and git history only.

Nothing was run. Every "it repaints per frame" below is read off a code path. The parent
session re-verified the load-bearing anchors directly - codex's compact plan cell
(`plans.rs:264-312`), crush's pill (`pills.go:66-69`, `:101-102`), qwen's sticky gate
(`DefaultAppLayout.tsx:76-80`), oh-my-pi's spine fill (`interactive-mode.ts:5366-5368`) -
and fixed the paths the agents got wrong (the todo surface spans `packages/tui/` *and*
`packages/coding-agent/`, not one package).

### Citation key

Peer paths below are shortened; these are their roots.

| Harness | UI code lives at (relative to `~/src/llm_stuff/`) |
|---|---|
| codex | `codex/codex-rs/tui/src/` |
| crush | `crush/internal/ui/` (`model/`, `chat/`, `styles/`, `dialog/`); tools at `crush/internal/agent/tools/` |
| goose | `goose/crates/goose-cli/src/session/` and `goose/crates/goose/src/`; GUI at `goose/ui/desktop/` |
| oh-my-pi | **spans two packages**: inline card + shared selection in `oh-my-pi/packages/tui/src/`, pinned HUD and status line in `oh-my-pi/packages/coding-agent/src/` |
| qwen-code | `qwen-code/packages/cli/src/ui/` |
| zero | `zero/internal/tui/` |
| little-coder | `little-coder/.pi/extensions/` over the vendored `pi` runtime in `little-coder/vendor/` |
| mini-swe-agent | `mini-swe-agent/src/minisweagent/` |
| sushi | `sushi/src/webui/index.html` (one page) |

The oh-my-pi split is the one to watch: the same todo state is rendered by two packages
that share a selection function, and a citation to `todo.ts` means `packages/tui/` while a
citation to `interactive-mode.ts` means `packages/coding-agent/`.

---

## 1. Verdict

1. **There are exactly four walls, and picking them is the whole design.** Aux state can
   live (a) inline in the transcript, (b) in pinned chrome that costs rows every frame,
   (c) in an on-demand view - overlay, modal, pane, command, or (d) out of band - the
   window title, the tab, OSC sequences, a separate page. Every harness uses two or
   three. Which ones, and what it refuses to pin, *is* the product's opinion about what
   deserves your attention. There is no fifth option, and mini already has all four.
2. **The mature harnesses all run the same split: an immutable event in the transcript
   plus one mutable summary in chrome.** `codex` appends a fresh `PlanUpdateCell` per
   call (`turn_runtime.rs:604-617`) *and* keeps a single mutable `Tasks 2/5` in the
   status line and title (`status_surfaces.rs:1121`); `crush` appends one inline item per
   `todos` call that never mutates its predecessor (`chat/tools.go:296-297`) *and* holds
   the authoritative list in one pinned pill (`pills.go:101-102`). The reason is
   mechanical and it is stated as a trap by codex: **anything in scrollback cannot be
   updated in place.** mini has both halves of this split already and neither is
   authoritative - see §4.
3. **The map as drawn today is a record of the model's last write, not a view of the
   map.** `ledger` renders a collapsed card per call (`ui/transcript.go:164`) and a
   footer fragment (`ui/fyneui.go:1047`). That is right for an event and wrong for a
   state: six updates later the current map is the sixth card up, and the most recent
   one is the only thing a reader can find. This is the gap, and it is a *liveness* gap,
   not a *real-estate* gap - which matters, because the fix is not a new panel.
4. **The highest-value change costs about five lines and is not in the transcript.**
   mini's tab already carries a `⚠ ` prefix meaning "somebody is waiting here"
   (`ui/fyneui.go:462`, `setAttention` at `:499`), raised only by harness-authored
   questions (`:853`). The ledger's `floor` field exists precisely to record the case the
   harness never authors - the model stopped to ask (`docs/polya-rewrite.md` §5:
   "all five [question kinds] are harness-authored... the model has no way to ask except
   by stopping, and stopping does not record that a question is outstanding"). Wiring
   `FloorHuman` to the marker that already exists closes a documented gap with no new
   surface, and it works for sessions nobody is looking at.
5. **Do not pin a band above the input.** mini rejected exactly this and wrote down why
   (`ui/fyneview.go:113-117`: a separate docked region made the viewport height change as
   content grew, "the scrollbar jumps under the reader"). The peers who did it pay for
   it in bug trackers: qwen's #5798 (a stale-too-large reservation making the transcript
   overflow) and #8667 (one child defaulting to wrap, growing the footer mid-turn);
   crush re-scrolls to bottom on every layout change and loses your reading position
   (`pills.go:205-209`). mini's one-scroll-column design is the constraint to keep.
6. **Vanishing on completion is a bug, and three harnesses ship it.** crush's pill
   returns `""` when nothing is incomplete (`pills.go:66-69`); little-coder's job widget
   is unset when idle ("an idle session gets no extra chrome", `bg-shell/index.ts:76-80`);
   oh-my-pi auto-clears its HUD on a 60 s timer (`settings.ts:470`). All three hide the
   map at the moment its destination is most worth reading. mini's finish-check field
   (`looked`, harness-owned, `model/ledger.go`) makes the end state a first-class thing,
   so mini has a reason none of them have to keep it up.
7. **Detail should be gated; the fact never should.** Every harness that keeps aux state
   quiet does it by choosing *which rendering* to show, not whether to show anything:
   qwen's sticky list suppresses itself while a write is pending, fewer than two items
   from the tail (`todoSnapshot.ts:28,123`), after a new user turn, or when all done;
   codex renders the same plan compact (3 items, re-sorted) or full (all, wrapped)
   depending on surface, not toggle. mini's existing expand-on-click is this mechanism
   already.
8. **Oh-my-pi's spine is the best idea in the survey and it costs zero rows.** Instead
   of a progress bar, it colours the tree's own `├─` rail up to row `filled`, where
   `filled = round(closed/total × pathLen)` (`interactive-mode.ts:5366-5368`), each row's
   glyph accent before the fill and dim after (`:5384`). Progress in a structural glyph
   that was already there. mini's cards are already "outlined in its kind's colour"
   (`help/topics.go:342`), so it has the same raw material.
9. **Prefer colour-only status glyphs where rows must not reflow.** crush's LSP/MCP/
   skill rows are always `●` and only the colour changes (`quickstyle.go:1016-1025`), so
   a truncated row can neither reflow nor lose its meaning. mini virtualises by
   estimated height (`fyneview.go:133-152`), so a marker that changes width is a marker
   that changes `blockH` and moves the scrollbar.
10. **Out-of-band is not a gimmick - it is the only channel that reaches a human who is
    not looking.** codex mirrors `Tasks 2/5` into the terminal title and blinks
    `[ ! ] Action Required` (`status_surfaces.rs:23-29`, sanitised at
    `terminal_title.rs:150-160`); crush writes OSC 7501 `blocked/permission` vs `working`
    vs `done` (`program_status.go:18-36`); qwen writes OSC 9;4 tab progress. All cost
    zero rows and all degrade silently. mini's title is already rewritten, diffed, for
    the visible session only (`fyneview.go:2196-2208`).

## 2. Where each harness puts each kind of state

`inline` = in scrollback/transcript · `band` = pinned chrome costing rows · `view` =
on-demand overlay/pane/command · `oob` = title/tab/OSC/out of process.

| State | codex | crush | goose | oh-my-pi | qwen | zero | little-coder | mini-swe |
|---|---|---|---|---|---|---|---|---|
| plan / todo | inline (new cell/call) + band (count) | inline (diff only) + **band (authoritative)** | inline, free-text blob | inline + band (HUD) | inline + band (sticky) | **inline only, deliberately** | none | none |
| goal / stop condition | - | - | inline chip per turn | - | band pill (`/goal`) | band word `◎ goal` + view | - | one error line |
| context / tokens | band + view (`/status`) | band (sidebar) | inline bar above every prompt | band (gauge in status line) | band (%) + view (`/context`) | band gauge `◔ 12.4K/200K · 62%` | notification only | `$X.XX` in a message header |
| cost | band (`~$x.xx`) | band (`$0.42`) | opt-in `eprintln` | band | view only | band | none | inline |
| mode / approval | band (`Plan mode` magenta) | band (`YOLO MODE` badge) + editor glyph | **nothing persistent** | band | band (one exclusive slot) | band (`● auto-approve`) | band badge `◆ PLAN MODE` | echoed on request |
| background work | band row + view (`/ps`) | **inline only, no panel** | inline | band pill + view sheet | band pill + dialog | band line | band line, absent when idle | n/a |
| subagents | band (sidebar ≥100 cols) + view (`/agents`) | band (sidebar, 5-min retention) | inline rows | band (HUD) | **band (LiveAgentPanel)** | view (overlay) | band (widget, 8 rows) | n/a |
| skills | view (`$` popup, `/skills`) | band (sidebar list, names only) | view (`/skills` table) | view (`/skills`, `/context`) | view (`/skills`) + band warning | view (picker) | band (widget) | none |
| "what is loaded" | view (`/status`: `Agents.md: <none>`) | **not in the UI at all** | view | view (`/context` treemap) | view (`/context` per-skill `body loaded`) | view | band | none |

Two columns are load-bearing for mini. **zero** is the only harness that looked at a
pinned plan band and *rejected* it in writing: "Plans therefore remain where they
happened in the work history **instead of occupying a permanent footer slot above the
composer**" (`internal/tui/plan_update_card.go:67-70`) - and it puts the live aggregate
in a `Ctrl+B` overlay capped at 5 rows per section with `… more in transcript`
(`run_details.go:5,67-69`). **mini-swe-agent** is the floor: no pinned chrome of any
kind, output strictly append-only, "scrollback *is* the state", and therefore no
truncation, collapse or resize logic to get wrong. That is a coherent position, and mini
should be able to say why it is not taking it.

## 3. Mechanisms worth taking, with the evidence

**3.1 Row-count keys, not content keys.** qwen's bottom band re-measures only when
*height* changes: `getLiveAgentPanelLayoutKey` hashes focus plus `id:status` for agents
and is provably identical across a clock tick (executed); `getStickyTodosLayoutKey`
hashes width + visible count + visible statuses. Its doc comment names the failure
prevented: a stale reservation means the transcript overflows and "in non-VP mode every
repaint forces the terminal back to the bottom with a flicker". Rule for mini: anything
that can repaint in place must be able to answer "would my height change?" without
being measured.

**3.2 Measure and paint must share one width decision.** codex: `desired_height` and
`render` deliberately call the same `lines(width)` helper
(`status_indicator_widget.rs:223-224`, "Share width decisions between measurement and
rendering"), because divergence shows up as viewport jitter. mini's `blockH` estimate →
actual cycle (`fyneview.go:133-152`) is the same hazard from the other side.

**3.3 A cell that renders pre-wrapped text cannot reflow.** codex stores finished
`HyperlinkLine`s in its streaming plan cells and carries warnings about consolidating
them (`plans.rs:64-72,212-220`), while the proposed-plan cell stores raw markdown + cwd
"specifically so resize reflow can re-render it" (`:107-111`). Rule: store the *source*
in the card, derive the lines. mini's `committed[i].transcript` holds lines, and
`cardLines(i)` re-derives them - keep doing that.

**3.4 Suppress, don't relocate.** qwen keeps the todo list in two places and a small
predicate picks which is live (`todoSnapshot.ts:143-179`, all rules executed): pending
write, fewer than two history items after the snapshot, a newer user turn, all complete,
empty list. A no-op write (`unchanged:true`) does *not* stop the backward search - it
falls through to the previous real snapshot, so a no-op keeps the last live list on
screen instead of blanking it. That last detail is the kind only an executed test finds.

**3.5 Progress in a structural glyph.** oh-my-pi's spine (§1.8). Its history is also
instructive: a bar-collapse animation was added (`5347ff91e8`) and deleted the same day
(`b9cfff73ec`); the spine replaced the bar (`77930e467e`).

**3.6 Keep one row of just-closed context.** `COLLAPSED_CLOSED_CONTEXT = 1`
(`packages/tui/src/tools/todo.ts:201`) with a comment saying why: without it "every
completion silently removes a row, so a plan mid-flight looks untouched". Directly
applicable to mini's collapsed card, which today shows one line
(`model/ledger.go:396`).

**3.7 "Done" must be the same predicate as "hidden".** oh-my-pi counts completed *or*
abandoned everywhere through one `isClosedTodo` (`todo.ts:125`) because counting only
completions makes a phase "read as permanently stuck" once the collapse hides abandoned
rows. mini has the same four states and the same trap: `CardLine()` computes
`abandoned` and discards it (`_ = abandoned`, `model/ledger.go:397`).

**3.8 Key a dismissal to a content fingerprint.** oh-my-pi persists "user dismissed the
HUD" with a `fingerprint` of the list's names, contents and statuses, and returns the
persisted choice *only if the fingerprint still matches*
(`packages/coding-agent/src/tools/todo.ts:220-252`) - so any later edit resurrects it.
"Dismissed" is a statement about *this* content, not about the widget. mini's `expanded
map[int]bool` is keyed by transcript index and reset by nothing
(`fyneview.go:152-160`), which is the weaker version of this.

**3.9 Omit, don't placeholder.** codex: every status segment returns `Option<String>`
and unavailable means absent, "intentional... so the line remains compact and stable"
(`status_controls.rs:111-114`). sushi is the counter-example and does it well in the
other direction: a metric the server never sent is named (`NOT_REPORTED = 'Not reported
by this server'`) rather than shown as `0` (`index.html:5320`). mini's footer already
omits the whole fragment when there is no map (`fyneui.go:1055`).

**3.10 Collapse ladder, not truncation.** codex drops the shortcut hint, then the cycle
hint, then right-side context, keeping the queue hint last (`footer.rs:363-470`), and
its narrow variants are shorter *synonyms* ("IDE context" → "IDE"). crush reserves the
badge's own width from the hints instead of pushing them (`status.go:126-141`). qwen
flips the whole footer to a column under 80 cols (`isNarrowWidth.ts:7-9`).

**3.11 Budget chrome as a fraction, and let it cost nothing.** qwen's caps
(`todoSnapshot.ts:233,257`, executed): non-viewport `clamp(H/5, 1, 5)` items, viewport
`min(that, clamp(H/12, 2, 4))`; panel rows `clamp(H/10, 3, 5)`. crush auto-expands the
pill band only when the terminal is ≥ 40 rows (`pills.go:145-147`). codex's footer gets
`(h+2)/4` clamped 2..4 rows, instruction rows reserved first (`composer_layout.rs:38`),
and a turn tip that returns height **0** rather than clip: "One expendable row...
Drawing records exposure; measuring or clipping the row does not" (`turn_tip.rs:29-32`).

**3.12 Don't gate aux state on the stream.** qwen's sticky todo list renders only while
`streamingState === Responding` (`DefaultAppLayout.tsx:76-80`, verified verbatim), so a
paused or stalled turn with open todos shows *nothing at all*. This is the trap mini must
not copy: the map's most useful moment is exactly when the loop is not running.

**3.13 Keep aux prose out of context, on purpose.** little-coder renders an extension
inventory as a widget rather than a transcript message because "a custom message would be
converted to a user-role message and sent to the model..., spending context on a
diagnostic the model has no use for" (`extensions-info/index.ts:23-26`). mini already has
the mechanism - `LedgerCardKey` carries the card line in `Extra` so the human gets a
summary the model never sees (`model/model.go:299-303`), and the reason it exists is on
record: an earlier version re-rendered the whole map on every tick.

**3.14 A live surface must not move the reader.** sushi auto-scrolls only "if within
24 px of the bottom", measured *before* the text grows (`index.html:3150-3154`). mini's
`pinned`/`following` pair (`fyneview.go:103-112`) is the same rule, already implemented
and better: it is the human's intent, not a geometry reading.

**3.15 Aux surfaces rot if they are second copies.** zero ships a full two-column
context sidebar - divider, hover, token readout, auto-hide - and it is **exercised only
by tests, never by `View`** (`renderContextSidebar`, `joinColumns`, no non-test callers);
`sidebar.go:37-39` says the persistent two-column layout "is intentionally no longer
rendered". The overlay was rebuilt from the sidebar's *section builders* and the column
renderer stayed in the binary. One renderer, or shared builders with one caller.

## 4. What mini already has

One window, `container.DocTabs` across the top (`shell.go:222`), a virtualized single
column of outlined cards, a bottom row of status + prefill + input
(`fyneview.go:213-216`), a panel under the transcript reserved for questions by explicit
decision (`fyneview.go:2272-2275`), panes in the strip for Help/Settings/Set-goal
(`shell.go:801-802`, `goalKind`), menus for anything not worth rows
(`Session ▸ Skills`, `shell.go:2089`), and three out-of-band channels already live: the
`⚠ `/`⏸ ` tab prefix (`fyneui.go:462,484-493`) and the `mini · <mode>` title
(`fyneview.go:2207`).

Two capabilities decide the recommendation:

- **A card can be repainted in place.** `rewriteCardLines` (`fyneview.go:654`) updates an
  on-screen card's text without a rebuild, driven by `block.live()` (`:764`) and
  `markCardRunning` (`:768`), which is how a running command's card already streams its
  log. mini is *not* a terminal: it owns the widget tree, so codex's "nothing in
  scrollback updates in place" trap does not bind here. This is the one thing mini can do
  better than every harness surveyed.
- **The map is already in memory on the paint path.** `Loop` holds it under
  `ledgerMu` and exposes `LedgerStatus()`, `LedgerCardLine()`, `LedgerFloor()`
  (`agent/ledger.go:165-210`), so a live view costs no statement with a disk behind it -
  the constraint that governs `liveJobs()` (`fyneui.go:1063-1080`).

And the design doc already conceded the limit of what exists: "A status bar is visible
only while a window is open" (`docs/polya-rewrite.md` §5).

## 5. Recommendation

Ordered by value per line. None of it needs a new container.

**R1. Make `floor` speak through the tab and the title. (small, do first)**
`FloorHuman` sets the existing `⚠ ` marker via `setAttention`;
`FloorWork` gets a distinct quiet mark (`⏳`, matching the pause `⏸` prefix idiom at
`fyneui.go:486-488`); the title for the visible session gains `· awaiting you` when the
floor is the human's. Keep the existing rule that only the visible session owns the
title, and keep the diff-guard on both writes. No new rows, no layout change, and it
reaches the sessions that are *not* selected - which is where "whose move is it" actually
bites. Grounding: §1.4, §1.10, and the documented gap at `docs/polya-rewrite.md` §5.
Also worth knowing: `working()` already treats "parked on the human" as idle
(`fyneui.go:991-995`), but it decides that from `HasQuestion()` - the *harness*-authored
ask queue. A session whose model stopped to ask, with no harness question pending, is idle
by that test. So `floor == human` is the broader signal R1 wants, and the natural place
to widen it is that same predicate.

**R2. One live map card, not N event cards.**
The first `ledger` call in a session creates the card; every later call repaints that
same row via `rewriteCardLines` instead of appending, and it is marked `live()` so it
repaints when it is on screen. On resume, the card is re-anchored at the row where the
first write happened and re-derives its lines from the stored map, so a resumed session
shows the *current* map at the place the map began. This is the split every mature
harness is forced into by scrollback (§1.2) - but mini can do the mutable half honestly,
so it does not need the count-in-the-status-line workaround.
Sub-detail worth taking whole from codex (`plans.rs:264-312`): the collapsed form sorts
`active → pending → done`, shows the first three, and marks them `▶`/`□`/`✔` with
completed strikethrough and dim. `CardLine()` already emits `N/M done · <item>`
(`model/ledger.go:396`); this turns one line into three and a glance into a route.

**R3. Never let it disappear.**
A completed map stays, settled: spine/outline drained, `✔`, and the finish-check state
(`looked`) shown, because that is the one field the model cannot write and the one thing
a human is asked to confirm. Do not copy crush's `return ""` (`pills.go:66-69`) or
oh-my-pi's 60 s auto-clear. Empty map is the one case that *should* render nothing -
`ledgerStatus()` already returns `""` for that (`fyneui.go:1055`) - and an abandoned
trail must stay visible, since that is the field the peer set mostly lacks and the whole
reason the map exists.

**R4. Draw progress in chrome mini already has.**
Per-item colour in the card's existing kind outline or rail, drained by completion the
way oh-my-pi drains its spine (§3.5): it costs no rows, survives collapse, and cannot
change height - which matters under `blockH` (§1.9, §3.2). Propose one glyph per status,
fixed width: `□` pending / `▶` active / `✔` done / `✕` abandoned (crush and codex both
use a marker set whose *width* never varies; qwen reaches for `○◐●` and has to append
VS15 to every one so CJK terminals agree with its measurer, `constants.ts:30-38` - a
lesson in picking narrow glyphs).

**R5. Full detail stays on demand, in the two forms mini already uses.**
`Session ▸ Map`, beside `Session ▸ Skills`, disabled with a reason when there is no map,
listing objective, condition, every item with its note, and the floor - the skills menu
is the template, including its read/unread derivation and its "this is why there is no
`/skills` command" comment (`shell.go:2074-2089`). Plus a closable **Map pane** in the
strip, built like the Help and Set-goal panes (`newPane`, `guideKind`, `goalKind`),
opened from the card's Expand or from that menu: a single-window harness that wants a
whole-screen reading surface puts it in a tab, not a split, and panes already cost the
transcript nothing. zero's `Ctrl+B` overlay at 5 rows per section with `… more in
transcript` (`run_details.go:67-69`) is the shape; the Help reader is the precedent for
"documentation you have to read should not be sized to fit over the window"
(`help/topics.go`, `gui`).

**R6. Sizing discipline, taken from the bug reports.**
The live card carries a layout key = `f(len(items), any note wrapped?)`-ish, so a clock
or a byte change never triggers a re-measure (§3.1); lines are derived from the map at
paint time, never stored pre-wrapped (§3.3); its row budget is a fraction of the
transcript viewport and it collapses rather than clipping (§3.11); its collapsed form
keeps one row of just-closed context (§3.6) and counts abandoned as done wherever it
prints `N/M` (§3.7).

## 6. Rejected, and why

- **A pinned band above the input specifically** (crush's pill, oh-my-pi's HUD, qwen's
  sticky list): this is the one the evidence really does condemn, and §9 supersedes part
  of it. Note what all those bugs have in common - they are about *height*. A band that
  grows changes the transcript's scroll extent under the reader's thumb, which is exactly
  what mini wrote down when it moved the live area into the column
  (`fyneview.go:113-117`). Horizontal chrome does not do that. See §9.
- **A sidebar or split view** (`DocTabs` + `HSplit`): crush's sidebar needs 32 columns
  and a scrollbar column, a focus model, and a release-on-resize path
  (`sidebar.go:140-144`); codex refuses to draw its agent split below width 100
  (`side_pane.rs:113`); and zero's is dead code. It also breaks the one-column
  transcript that the whole virtualization design assumes.
- **A second renderer for the same state.** §3.15. One function feeds card, menu and
  pane, as mini already does through `messageBlock`.
- **A nag.** The prior survey settled it (`docs/ledger-survey.md` §1.7): oh-my-pi spends
  ~2,600 of ~3,200 LOC on reminders because it auto-continues. mini continues nothing.
  R1 is the non-nag: it reports a declared field instead of inferring one.
- **Re-injecting the map per turn** to keep a card fresh: the byte-identical prefix is
  the cache design (`model/compaction.go:16-18,42-44`). R2 repaints the widget, not the
  context.
- **An animated progress bar.** Deleted within a day by the harness that shipped it
  (§3.5).

## 7. Build order and cost

1. R1 - `statusLabel`/`refreshStatus`/`setAttention`, ~10 lines, no new types. Ships the
   answer to "does anything need me" for every tab at once.
2. R2 - mark the ledger block `live()`, anchor one card per session, repaint on write,
   adopt codex's compact sort. Needs the same care `markCardRunning` already took.
3. R3/R4 - presentation rules on the card, plus outline colour as the fill.
4. R5 - `Session ▸ Map` and a `Map` pane, both rendering `Ledger.Render()` rather than a
   second renderer.
5. R6 - only if a step above actually moves the viewport; do not pre-build a layout-key
   system for one card.

R1+R2 together are the whole feature. Everything else is legibility.

## 8. Open

- Does the map card belong pinned to the *top* of a session's column (visible always,
  scrolls with the transcript) or in reading order where the first write happened?
  Reading order matches mini's "cards are a record" model; top-of-column matches a HUD's
  purpose. R2 as written picks reading order because it survives resume unchanged.
- `abandoned` items carry the notes that stop a session re-walking a dead trail. Should
  the collapsed card show the count only, or one abandoned line? The peers have no
  precedent - none of them has the state.
- Subagent tabs: each child has its own map, and `JobCard` already reports steps and
  tokens (`ui/jobs.go:26-38`). Should a child's tab title carry its own `N/M`? qwen and
  codex both show a roster in chrome; mini's tab label is the only place it could.

---

## 9. Superseding decision: a right-hand rail

The brief changed after §5 was written, and it changed the problem. §5 answered "where
should the map be drawn?" The real complaint is that **every live thing in mini is filed
in a history column**, so jobs, subagents, the map and the skills a session actually read
all require scrolling backwards to check - and the further a session has run, the more
scrolling costs. Card-as-transcript is fine *as history*; it was never a dashboard.

So: a rail on the right with three regions - backgrounded jobs including subagents, the
ledger (up to 8 rows), and the skills this session has read, replacing the menu.

**Why this does not trip the wire §6 said it would.** Every pinned-chrome bug in the survey
is a *height* bug: the region grows, the scroll extent changes under the reader's thumb.
That is the failure mini recorded when it moved the streaming area into the transcript
column (`fyneview.go:113-117`). A rail takes *width*, and mini already owns that path: a
viewport-size change is detected in `virtualLayout.Layout` and defers a recompute
(`fyneview.go:283-287`); row heights are estimates until a row is materialised and are
corrected lazily as rows enter the window (`:136-152`, `estimateBlockHeight` at `:354`);
and the column already gives up a strip of width for its own scrollbar (`scrollbarGutter`,
`:249-251`). Narrowing the transcript is a resize, and resize works today. **The rail is
the cheap half of the design.**

### 9.1 One rail, outside the strip

`shell.go:260` sets the window's content to `sh.tabs`; that becomes an `HSplit` with the
rail as its trailing side, so the divider between them is dragged, not configured. One
rail, not one per tab:

- every source it shows is already `sh.selected()`-scoped - `skillItems` opens with
  exactly that (`shell.go:2090`) - and the rail must say what the *visible* session is
  doing;
- the title already obeys this rule and for the same reason: "a background tab's tick
  retitling the window would make the mode in the title bar belong to a session nobody is
  looking at" (`fyneview.go:2200-2204`);
- N rails would be N live widget trees to keep current, which is the multi-renderer trap
  at §3.15.

**The rail is resizable and never auto-hides.** Its width is whatever the human drags it
to, with a floor expressed as the rail's own `MinSize` rather than a constant: Fyne clamps a
`Split`'s offset between each child's minimum (`computeSplitLengths`,
`container/split.go:189-208`), so a rail that reports a sane `MinSize().Width` simply cannot
be dragged shut or into unreadability, and the transcript cannot be squeezed past the same
clamp. The peers' fixed constants (crush's 32 characters plus a reserved scrollbar column,
`ui.go:4599`; codex's refusal to draw a split under 100 columns, `app/side_pane.rs:113`) are
answers to a constraint mini does not have - see the note below on terminal width. Hiding the
rail entirely stays a deliberate act: a `View` toggle, not a consequence of emptiness.

**The one peer that built this, and why it stopped.** zero had a right rail with exactly
the auto-hide behaviour recommended here: "Auto-hide when the panel has nothing to show
(no sub-agents and no active plan): a fixed-width column of mostly empty space is wasted,
so reclaim it for the full-width chat. The panel returns the moment an agent spawns or a
plan starts" (`sidebar.go:90-96`) - and it then moved the whole surface into the `Ctrl+B`
overlay, leaving the column renderer as dead code kept honest only by tests (§3.15). Take
that as a warning, not a veto: the code gives no reason for the move, and the most likely
one does not transfer. Every harness surveyed is a **terminal**, where the window is
80-120 columns and a 32-column rail is a third of the screen - crush has to reserve 32
characters plus a scrollbar column and still clips, and codex refuses to draw its split
under 100 columns. mini is a desktop window that the human resizes; the argument against
horizontal chrome in that set is largely an argument about terminal width, which is worth
saying plainly because §6's rejection of splits was written from that evidence and should
be read with the discount applied. What *does* transfer from zero is the reason it
auto-hid, which is the same as crush's and little-coder's: a rail that shows nothing when
there is nothing to show is a rail that costs width for a lie about having content.

### 9.2 Region 1 - jobs and subagents

Subagents are already jobs (`JobCard.Kind`, `Steps`, `Tokens`, `Cost` at
`ui/jobs.go:26-38`), so this is **one list with two renderings**, not two panels.

- **Missing today:** the front end can ask about one job (`JobReader.JobCard`) and how
  many are running (`jobCounter`), and nothing more - `ui/jobs.go:46-49`,
  `fyneui.go:1115`. Add a third capability in the same style, `jobLister`, answered in
  `cmd/mini/jobs.go` over `Manager.List()` (`job/job.go:366`) and reusing the existing
  `session.JobRow → ui.JobCard` mapping (`cmd/mini/jobs.go:34-70`) so the rail and the
  card cannot disagree - the exact lesson behind omp sharing one `selectCollapsedTodos`
  across its two viewports (§3.8).
- **Refresh:** off-thread on `sh.tick()`, which already exists for precisely this class of
  work (`shell.go:611-626`) and already refuses to do the work when nothing can have
  changed (`:623`). Two notes: that predicate must learn that the visible session has a
  rail, and the rail must not go near `GetJob`-style reads on the paint path, which is
  the rule `liveJobs()` documents at length (`fyneui.go:1062-1080`).
- **Retire, don't accumulate.** crush keeps finished subagent rows for 5 minutes then
  retires them (`subagents.go:27-31`); qwen holds terminal rows for 8 s
  (`liveAgentPanelVisibility.ts`, executed). Without a rule like this the rail becomes a
  graveyard that has to be cleared by hand. Recommend: running always; finished for a
  bounded window; the whole region absent when there is nothing running (§2's convergence,
  and little-coder's "an idle session gets no extra chrome", `bg-shell/index.ts:76-80`).
  Rows retire; **the region does not** - an empty job region says "nothing is running",
  which is itself the useful fact (§1.6).

### 9.3 Region 2 - the ledger, 8 rows

- **Source:** `Loop` holds the map under `ledgerMu` and already exposes three read-only
  views of it (`agent/ledger.go:165-210`). Add a snapshot getter returning items,
  objective, condition and floor. Because it is in memory, the paint path may read it
  directly - the constraint that forces jobs off-thread does not apply here.
- **8 rows is a viewport, not a cap on the map.** `LedgerMaxItems` is 24
  (`model/ledger.go:67`), so 8 requires the discipline the survey learned from qwen and
  oh-my-pi: order active → pending → done (`plans.rs:284-289`), keep one row of
  just-closed context so progress is visibly happening (§3.6, `todo.ts:201`), print "…N
  more", and make the "done" predicate the same function the window uses to decide what to
  hide - oh-my-pi had to fix that exact bug twice (§3.7).
- **Abandoned rows must survive the window.** No peer has this state at all (the first
  survey's §1.2, and §2 here), so there is no precedent to copy and no excuse for dropping
  it: the notes on abandoned items are the thing that stops a long session re-walking a
  dead trail, which is the map's stated purpose.
- **Header:** objective (one line, with its author - `SetBy` exists precisely so a map can
  say who named its goal) and condition. **Tint:** the region reflects `floor`, since
  "whose move is it" is a property of the whole map, not a row.
- **Empty state must be named, not blank.** In a permanent rail silence reads as breakage;
  sushi's rule is to say `Not reported by this server` rather than show `0`
  (`index.html:5320`). Distinguish the three real cases the menu already distinguishes:
  no map yet, no route yet (`Ledger.Summary()` says "empty map"; `LedgerStatus()` says
  "no route yet", `agent/ledger.go:186-190`), and map cleared.
- **Completed maps stay up** until the session ends. This is §1.6's rule and crush's
  `return ""` (`pills.go:66-69`) is the cautionary case.

### 9.4 Region 3 - skills read

This should be a **re-presentation, not a new derivation**. The menu already has the data:
`loop.SkillsSet()` for the catalog and `loop.LoadedSkills()` for the read set
(`shell.go:2106-2113`), with the header line "N of M read in this session" and the caveat
"A skill shows as read once a command named its files" (`:2123-2125`). Move those two
strings and that count to the rail and keep one function computing read-ness.

What the rail adds over the menu is the thing the menu can't do: it is *visible while the
model is deciding whether to re-read something*, which is when the "did it actually use
the thing, or did it answer from itself?" question (`shell.go:2085-2088`) is worth asking.

### 9.5 Rules that apply to all three regions

1. **A region repaints on content; it re-measures on row count.** Export a row-count key
   per region so a per-second elapsed-time tick can never trigger a transcript reflow -
   qwen's `getLiveAgentPanelLayoutKey` is provably invariant across a clock change
   (§3.1), and that property is the reason its footer does not jitter.
2. **Regions are always present; emptiness is named, never silent.** The rail is the
   human's chosen geometry, so a region collapsing under it would move the divider for a
   reason nobody can see - the same class of bug as §1.5's height problem. Auto-hide is
   explicitly not wanted here (peers do it: crush `sidebar.go:114-117`, zero
   `sidebar.go:90-96`) precisely because it fights a manual layout. Instead every region
   renders a one-line reason when it has nothing, sushi-style (§3.9): no jobs running, no
   map yet vs no route yet vs map cleared, no skills read.
3. **Derive lines at paint time from stored source; never store wrapped text.** codex's
   pre-wrapped plan cells cannot reflow and it carries warnings about it (§3.3).
4. **Fixed-width markers.** `● ○ ✔ ✕ ▶ □`-class glyphs only; crush's rows are one `●`
   recoloured so a truncated row can neither reflow nor lose meaning (§1.9), and qwen has
   to append VS15 to `○◐●` on every row so CJK terminals agree with its measurer
   (`constants.ts:30-38`).
5. **No animation.** §3.5.

### 9.6 What this changes in §5

- **R1 stays, and matters more.** The rail speaks for the selected session only, so the
  `⚠ ` tab marker driven by `floor` is still the *only* thing that can tell you a
  background tab needs you. Cheap, independent, and still the first thing to build.
- **R2's live card loses most of its reason.** Once the map has a permanent home, the
  transcript card should stay exactly what it is now - a record of each write, event
  colour, one line. Don't repaint it; history that mutates is history rewritten.
- **R5's `Session ▸ Map` earns its keep only if 8 rows isn't enough**; the pane is still
  the right shape for reading a 20-item map whole.
- **R4 stands for the rail's own styling**, but the rail now supplies the space the spine
  idea wanted: 8 rows of item text with a coloured rail per row is exactly the
  drain-accent-downward thing, drawn where it no longer costs the transcript anything.

### 9.7 Build order

1. The rail shell: `HSplit` at `shell.go:260`, rail `MinSize` as its own floor, offset
   persisted per §9.9, contents rebuilt on `tabs.OnSelected` (`shell.go:238`), `View ▸
   Sidebar` toggle persisted like the thinking pref.
2. Skills region: pure re-presentation of two existing calls, lowest risk, and it deletes
   the menu rows it replaces.
3. Ledger region: snapshot getter on `Loop`, then the 8-row window with the ordering and
   empty-state rules above.
4. Jobs region: `jobLister` in `ui` + `cmd/mini`, folded into the existing tick pass, with
   a retention window.
5. R1's floor → tab/title wiring, whenever it is convenient; it is independent.

### 9.8 Two dividers, and remembering them

Verified against `fyne.io/fyne/v2@v2.8.3-0.20261115175655-cfb984d35559`.

**Shape.** Two nested splits, orthogonal, and everything that exists today stays inside
them unchanged:

```
window content = HSplit(main, rail)                       // vertical divider
main           = VSplit(aboveInput, editor)               // horizontal divider
aboveInput     = Border(nil, VBox(status, prefill), nil, nil, center)
center         = centerLayout(scroll, questionCard)       // unchanged
```

Today the bottom row is `Border(nil, VBox(status, prefill, editor), nil, nil, center)`
(`fyneview.go:213-216`), so this is a reshuffle of the same objects: `status` stays glued to
the bottom of the transcript's region and `editor` becomes the split's trailing child. The
divider lands exactly where asked - between the status bar and the input.

**"3 lines default and minimum" is close to free.** A multi-line `Entry`'s minimum height is
`charMin.Height*count + innerPadding` where `count` is `multiLineRows`, **whose default is
already 3** (`widget/entry.go:24`, applied at `:1742-1748`, overridable via
`SetMinRowsVisible` at `:525` since 2.2). And because `computeSplitLengths` clamps a
`Split`'s offset so neither side falls below its own `MinSize`
(`container/split.go:189-208`, mins read at `:210-232`), the input cannot be dragged smaller
than its minimum, and the transcript cannot be dragged away entirely either - each side's
floor is the other's ceiling. So the clamp is bought, not written.

One caveat: mini builds `chatInput` as a struct wrapping `widget.Entry` for a documented
renderer-identity reason (`fyneview.go:2448-2467`, "two renderers, two scrolls" is the bug
that comment exists to prevent). So the floor should be stated by overriding `MinSize()` on
`chatInput` - `max(3 rows, entry min)` - in that one place, rather than trusting the inner
entry's min through the wrapper. `ui/input_resize_test.go` already asserts that the painted
scroll follows the widget's width; the split adds a second source of width change, so that
test is the one that will catch a mistake here.

**Ratio persistence *is* the requested scaling.** `Split.Offset` is a fraction of available
length applied on every layout (`split.go:78-88`), not a pixel position. Storing the offset
and re-applying it reproduces proportions, which is precisely "if on restart the window
changes size, the relative sizes of the areas should be scaled accordingly" - no new math.
Store two floats as `ui.rail_offset` and `ui.input_offset` via the existing generic helpers
(`prefFloat`/`putPref`, `prefs.go:142,185`).

**Follow `saveWindowSize`'s rule about defaults.** It refuses to store a size nobody chose -
"storing the default would freeze this version's opening size into every future launch"
(`prefs.go:113-121`) - and both new prefs want the same discipline, from the same single write
point, `saveStickyState` (`shell.go:747-758`). This needs a little care because `Split`
exposes **no drag callback** in this version: the divider is internal and implements
`fyne.Draggable` itself (`split.go:253-306`). The honest detection is the one that costs no
new hook: at save time, compare the live `Offset` with the default and skip the write while
they match. A dragged-to value differs, so it persists; an untouched default stays absent and
can still be changed in a later release.

**Both defaults are one number, and it is not a pixel count.** `computeSplitLengths`
clamps the offset to `1 - trailingMin/available` (`split.go:198-206`), so setting a
divider to **offset 1.0 leaves the trailing side exactly its own `MinSize`** and gives the
rest to the leading side. That single fact supplies both defaults with no measurement and
no first-layout hook: a rail whose `MinSize().Width` is `railPrefWidth` opens at
`railPrefWidth`, and an input whose `MinSize().Height` is three rows opens at three rows -
in a window of any size, before it has ever been laid out. It is also why an untouched
default is recognisable at save time: the live `Offset` is still exactly `1.0`.

**Where an offset may be applied.** A `Split` stores the fraction and re-clamps it at
*every* layout (`split.go:78-88`, `:189-208`), so a value set before the container has a
size is retained and takes effect once it does - it is not lost. `computeSplitLengths`
does return `0, 0` while `available <= 0` (`split.go:191-193`), which means the *pixels*
are meaningless before layout; the *offset* is not. Applying the stored ratios from
`attach` and from the window assembly is therefore correct, and `SetOffset`'s early return
when the value is unchanged (`split.go:79-81`) gives the same diff-guard idiom the window
already uses for the title and the status label.

**Prefill belongs on the input's side of the divider.** `v.prefill` shows and hides itself
(the "waiting for the first chunk" line, `fyneview.go:2255-2270`), and a `VBox` skips
hidden children in both `Layout` and `MinSize` (`layout/boxlayout.go:59-70`, `:113-120`).
While it lived on the *transcript* side, every appearance grew that side and - because the
offset is a fraction - took height off the input without anyone touching the divider.
Joined to the entry, the pair grows together and the divider stays where the human put it.

**No auto-hide anywhere in this design.** The rail is the human's geometry; a region
resizing or collapsing itself is the failure the divider exists to prevent. Regions stay
mounted and say why they are empty (§9.5 rule 2). A `View ▸ Sidebar` toggle remains for
deliberate hiding, persisted the same way as the thinking toggle (`loadThinkingShown`,
`prefs.go:75-90`).

### 9.9 Open

- **Does the rail span the whole window height, or only the transcript?** §9.8 puts the
  `HSplit` at the window, so the rail stands beside the input as well as the conversation,
  which is where "at a glance while typing" is best served. The alternative is splitting
  inside `guiView` so the input keeps full width - and it would also mean one rail per tab,
  which is the multi-renderer trap at §3.15 and fights the title precedent at §9.1.
- **Should the two dividers remember pixels or ratios?** §9.8 argues ratio, because that is
  what `Split.Offset` is and because it gives the scaling you asked for for free. The cost:
  a rail you set to a comfortable 300 px in a wide window is 300 px *of a different
  proportion* next launch in a narrow one, and if that ever annoys you the fix is to store
  the trailing side's pixel width alongside the window size and restore whichever the window
  can honour.
- Does `Session ▸ Skills` survive as an inspector (click a name, read its `SKILL.md` path
  and size), or is the rail enough to retire the menu item?
- Jobs retention in the rail: crush's 5 minutes, qwen's 8 seconds, or "until you have seen
  it"? mini has a third option none of them have - it could hold a finished job until the
  model has been told about it, because `JobCard.Notified` already exists
  (`ui/jobs.go:34-38`).
- Does `Session ▸ Skills` survive as an inspector (click a name, read its `SKILL.md` path
  and size), or is the rail enough to retire the menu item?
- Jobs retention in the rail: crush's 5 minutes, qwen's 8 seconds, or "until you have seen
  it"? mini has a third option none of them have - it could hold a finished job until the
  model has been told about it, because `JobCard.Notified` already exists
  (`ui/jobs.go:34-38`).
- Should any rail region act on click - kill a job from its row, ask the model about a map
  item - or is a read-only glance exactly right? Only codex's agent centre and sushi's
  request table act on rows; note that sushi is the only one where a row has a `Cancel`
  button, and qwen deliberately withholds `[blocking]` from its glance panel because "the
  panel has no cancel surface, so the marker reads as ambient noise"
  (`LiveAgentPanel.tsx:485-491`) - i.e. a panel that shows a thing you cannot act on is
  itself a design statement.

### 9.10 What is built, and where implementing it changed the design

Shipped in this pass: the rail with its three regions, both dividers, ratio
persistence, and the two floors. `ui/rail.go` is the column; `ui/shell.go` assembles it
beside the strip; `guiView.root()` splits the conversation from the input; the two
ratios live beside the window size in the settings table.

Three things the design above got wrong, found by building it:

1. **The eighty-column floor cannot be a `MinSize`.** §9.8 assumed stating the
   transcript's minimum would clamp the divider. It does - and it also propagates to
   the *window's* minimum, and Fyne's glfw driver grows the OS window to meet a
   `MinSize` it cannot fit, which is the exact effect `panelScroll` was introduced to
   prevent. The first attempt made the window demand 1010 points at a 960 default and
   a test caught it. The floor is therefore a cap applied at layout time
   (`railSide`), which limits the drag and leaves the window's minimum alone.
2. **The cap has to sit on the rail's side.** `Container.Resize` returns early when
   the size is unchanged (`container.go:176-183`), and a drag changes a `Split`'s
   *offset*, not the window's size - so a cap wrapped around the conversation never
   runs during the one drag it exists to police. The rail's width does change during
   a drag, so wrapping the rail is the only placement where the clamp fires.
3. **Fyne's own default divider offset is 0.5, not "trailing at minimum"**
   (`newSplitContainer`, `split.go:46-55`). Relying on "leave it unset" gave the input
   half the window and starved the transcript out of its materialized rows - ten
   unrelated tests failed with empty transcripts, while the geometry was fine. An
   untouched divider must be *set* to `defaultSplitOffset` explicitly.

One test-side consequence worth knowing: `transcriptText`, the helper most GUI
assertions read through, is an exhaustive type switch over the object tree, and
`*container.Split` is a widget whose children are fields rather than an `Objects`
slice - so any walker that does not know the type reports an empty transcript rather
than a layout bug. It now has a case for it (`ui/fyneui_test.go`).

Not built, deliberately: the `View ▸ Sidebar` toggle (§9.8 assumed a manual layout and
got one), the `Session ▸ Map` menu and Map pane (R5, worth having if eight rows turns
out not to be enough), a mockup entry for the rail (`cmd/bubblemock` would need the
rail to render from plain data rather than from a live session, which is production
surface added for a preview), and any second click-through on a rail row - the
regions are read-only, matching every peer's glance panel.

### 9.11 Second pass: contrast, header scale, and the rail that resized itself

Looked at on screen, three things needed changing and one of them was a genuine
defect rather than a taste question.

- **Contrast.** The rail's secondary lines used `dimRT`, which paints with
  `theme.ColorNameDisabled`. In the transcript that colour is right - it is the
  second line under a header that carries the meaning - but the rail is nearly all
  such lines, and Disabled on a card's `ColorNameBackground` plate is the
  lowest-contrast pairing in the window. Rail text is `ColorNameForeground` now,
  with hierarchy carried by position instead of colour.
- **Header scale.** `widget.Card` paints its title at `theme.SizeNameHeadingText`
  (`widget/card.go:237`), which quietly introduced a second type scale into a window
  whose transcript headers are explicitly "in the body's own font" (`areaCard`).
  Rail sections now pass an empty `Card.Title` and render their own bold header at
  body size, held in a `railSection` that owns the title string.
- **No reflow in the rail.** Rail text is `TextWrapOff` with `TextTruncateEllipsis`.
  A wrapped map item turns "eight entries visible" into "two and a half", and the
  route stops reading as a route; the transcript keeps wrapping, where a card's
  width is the reader's window and prose is meant to be read whole.

**The defect: populating the rail widened it, and then grew the window.** Measured,
not theorised: one long map row made the rail report `MinSize().Width = 1270`.
The chain is mechanical - an unwrapped `RichText` reports a minimum exactly as wide
as its longest line, a vertical `Scroll` propagates its content's *width* while
ignoring its height (`internal/widget/scroller.go`), a `Card` takes the maximum of
its children, and the split's minimum therefore becomes the window's, where glfw's
`fitContent` grows the OS window to fit. The rail's side of the divider now answers
`MinSize` with its own `railPrefWidth` and refuses to inherit content, so the rail
clips and the window stays put. `TestRailContentNeverMovesTheDivider` guards it.

**The other ratio thief: the eighty-column clamp, applied blindly.** At a width that
cannot fit 80 columns *and* a rail, `transcriptMinWidth / available` saturates to
1.0, so the cap snapped the divider to the rail's minimum on every narrow window -
a chosen 0.600 became 1.000, which is what "the ratios should stay pinned" was
reporting. The cap now returns without touching the offset when the floor does not
fit: the divider stays exactly where it was put. Guarded by
`TestNarrowWindowKeepsTheChosenRatio`.

One graceful case worth knowing: at a window width where 80 columns and a
`railPrefWidth` rail cannot both fit, Fyne's own degenerate branch
(`computeSplitLengths`, `split.go:200-205`) splits the space proportionally and the
transcript lands a few points under the floor. Neither side is starved and nothing
snaps, which is the right outcome for an impossible request.

### 9.12 Third pass: the divider that moved the input instead of growing it

Three more defects, all found by using it.

**Dragging the input divider shifted it upward rather than growing it.** `VBox` is a
`vBoxLayout`, and it resizes every non-spacer child to that child's own `MinSize` and
then **throws the remainder away** (`layout/boxlayout.go:104-107`). The input region was
a VBox of prefill plus entry, so the split happily gave the region more height and the
entry stayed exactly three lines with dead space under it - which on screen is the input
sliding up, not resizing. `inputLayout` is the same stack with the missing half: the last
visible child absorbs the slack. Asserted by measuring that the entry itself grows and
that the region and the entry end up the same height, because a test that only checks
"taller than the minimum" passes trivially - the minimum already includes padding, which
is why the first version of that assertion caught nothing.

**The rail opened empty and filled in a second later.** `attach` built the tab and left
the rail to the first tick. The map and skills sections read the loop straight out of
memory, so one `refresh()` at attach fills them; the job section reads the published list,
which a resumed session has not published yet, so attach also kicks the same off-thread
read the tick performs. The fix belongs at both places, and `refreshLiveJobsSoon` now
repaints the rail when its read lands - otherwise the rail and the footer count disagree
for the length of a tick, which is the two-renderers problem again at §3.15.

**The map said "awaiting you" while the model was visibly working.** `floor` is a field
the model declares, and the tool text tells it to bring the floor back to `none` when its
question no longer needs asking. That leaves the map lying in the ordinary case: the model
asks, the human answers, the model starts working - and the one field whose entire purpose
is saying whose move it is contradicts the window. `Loop.ClearHumanFloor` retires it on
the paths where a human demonstrably moved, and only those. The predicate is
`model.TypedByHuman`, lifted out of the view's own rule for which side of the transcript a
card belongs on, so the window and the ledger cannot drift about who spoke: steering, a
line at the ready prompt, and an unwrapped entry clear the floor, while a goal notice, a
job update, a skill refresh and a parent's message to a child leave it standing. That last
group is the load-bearing half. §5's whole reason for existing is that a job firing must
not be read as an answer to a question, and the loop depends on the floor surviving a
delivery in order to stop instead of answering itself - `TestHarnessRowsLeaveTheFloorAlone`
holds that line, and `TestLedgerDeliveryCarriesTheFloorNote` still passes untouched.

**A second, wider version of the same lie.** Clearing the floor on a typed message fixes
the case where the human answered. It does not fix a model that writes `floor: human` and
then carries on working without one - which is what "the LLM is actively taking steps
while the map says waiting on you" usually is. So both surfaces now prefer what they can
observe: `Ledger.SummaryWhen(turnActive)` drops the floor clause while a step is in
flight, and `LedgerStatus` stops saying "awaiting you" for the same reason. Two things this
deliberately does not do. `Summary()` still echoes the declaration into the observation,
because the model owns the claim and has to see it standing to correct it. And the loop's
*behavioural* read of `Floor` - stopping rather than letting a delivery answer a question -
is untouched, so cleaning the screen can never change whether a run resumes.

### 9.13 Fourth pass: a resumed session showed less than a live one

Both resume complaints - an empty map section and a blank skills section after
quitting and reopening - were one defect with one cause: **`Run` is what primes a
loop.** `loadLedger()`, `setHistory(nil)` and `setHistory(l.resumed)` all sit inside
`Run` (`agent/agent.go:2016-2029`), so a session reopened and left at the ready line
holds no in-memory map and no in-memory transcript. The rail reads those live copies, so
the map section reported "no map yet" for a route sitting in the store, and the skills
section reported nothing read because read-ness is *derived from the commands in the
transcript* (`Loop.LoadedSkills`), which was the one thing not installed. The skills
catalog itself was never the problem: `Process.Open` attaches it for fresh and resumed
sessions alike.

`Loop.PrimeForView` copies the stored map when the loop holds none and installs the
resumed transcript when the history is empty, and `GUI.refreshLiveJobsSoon` calls it on
the same off-thread pass that fetches the job list, then repaints once for both. It is
narrow on purpose: Run's `loadLedger` stays the authoritative read because it also folds
in a `--goal`, and the transcript is only installed when a resumed one is actually
waiting, so a fresh session's empty history stays empty. It reads the store, which is why
it is not called from the rail's own refresh.

`Resume`'s comment already states the principle this violates - a restored conversation
must not show *less* than one that never had to load. The same rule, one screen over.
`TestResumedSessionPrimesTheView` reproduces the old behaviour in its setup assertions,
so it fails if the priming is removed rather than only if the fix is wrong.
