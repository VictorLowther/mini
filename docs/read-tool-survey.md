# Reading Files: the Peer Harnesses, and the `read` Tool mini Should Add

Surveyed 2026-11-25, as the groundwork for giving `mini` a first-class file-read
tool. Subjects: `zero` (Go), `crush` (Go), `qwen-code` (TS), `oh-my-pi`/omp
(TS+Rust), `codex` (Rust), `goose` (Rust+TS), `sushi` (Zig, mini's server),
`little-coder` (pi extensions) and `mini-swe-agent` (Python, mini's ancestor).

**Requirements this doc is written against.** A `read` tool that (a) reads a range
by lines *and* by bytes, (b) defaults to the first 100 lines of whatever it is
pointed at, (c) is integrated with the permission system so files and resources can
be whitelisted and blacklisted, and (d) stops producing one file on disk per read.

**Method, and the correction it needed.** Four subagents surveyed the peer set in
parallel, then every number and file path quoted below was re-opened in this session
with `grep -n`, `sed -n` and `git show`. That was not busywork. **Three of the four
reports were accurate on everything re-checked** — codex/goose (including a removal
verified in git history), qwen-code/oh-my-pi, and sushi/little-coder/mini-swe-agent.
The fourth, on zero and crush, fabricated in both of its passes: a 50 KiB output cap,
the constants `readFileMaxOutputBytes`/`readFileBinaryProbeBytes`, an `isBinary`
function, an `internal/permission` package, a `ReadFirst` permission mode and a
`permission_rules.go` file that does not exist (the real numbers are
`readOutputBudgetBytes = 128 * 1024`, `internal/tools/output_budget.go:11`, and zero's
`read_file` has **no** binary detection); plus, for crush, `cat -n` output against the
code's `NNNNNN|text` (`view.go:293-300`), a 256 KB cap against `MaxViewSize = 200 * 1024`
(`:76`), an `isBinaryData` sniff that is not in the tool, and a whole
`internal/permissions` rule-engine layer that is not in the repo. The same report also
asserted that **mini already ships a `session.PermissionManager` with `can_use_tool`
hooks** — no such symbol exists anywhere in this codebase. Every one of those is
recorded in §9 rather than quietly corrected, because the plausible-looking citation is
the failure mode this doc had to defend against, and because two of the fabrications
(`ReadFirst`, the rule engine) were exactly what §6.5 would have designed around.


---

## 1. Verdict

Short version, argued in §6:

1. **Build `read` as an in-process tool that returns content and writes nothing to
   disk.** Every surveyed harness that has one (`zero`, `crush`, `qwen-code`,
   `oh-my-pi`) computes the range in-process and hands back a string; the ones that
   spill do it for *oversized* results only. `codex` and `goose` are the
   counterexamples and they are not evidence against it — see §4.1.
2. **Two address modes, one parameter set: lines by default, bytes on request.**
   `zero` is the only harness in the set with real byte ranges (`byte_offset` +
   `byte_limit`) and its exclusivity rule is copied; its **rune-boundary repair is
   not** (§10.2). A byte range must return the bytes named, for any file, including
   the UTF-16, Latin-1 and genuinely binary ones where it is the only mode that
   works - so mini reports "this body is not valid UTF-8" instead of refusing to
   answer.
3. **No line numbers in the body; range and total on one header line.** The file's own
   text comes back byte-exact under `read {from}-{to} / {total} {lines|bytes}`. Every
   surveyed harness prints a gutter because its edit tool quotes numbers back; mini edits
   through bash, and zero measured the decoration at ~19 % of every read (§4.2). Ruling
   (§8, item 2).
4. **Default 100 lines, and say so in the header.** mini's view window is already
   100 lines / 10 000 chars (`model/view.go:17-18`), so the default is not a new
   number: it is the window, which means a whole `read` result always fits one
   observation. The peers default to 200 (crush), 300 (omp), 1000 (qwen) or
   unbounded (`zero`); mini's smaller default is defensible precisely because the
   window is small, and §5.4 shows why bigger is not automatically better.
5. **Permissions: path lists with carve-out semantics, not command regexes.**
   mini's `whitelist_actions` matches *text*, which is the right shape for a shell
   and the wrong shape for a path. `zero`'s `AllowRead`/`DenyRead` (§4.2) and
   `qwen-code`'s `Read(<glob>)` rules with `deny > ask > default > allow` (§4.4) are
   the two models worth taking from, and they solve different halves: `zero` has the
   right precedence and nested-reinclusion semantics, `qwen-code` has the right rule
   grammar and the right refusal to let a *grant* widen past a canonicalised path.
6. **The disk saving is real and it is mostly an inode story, not a byte story.**
   Measured on this machine today: 52 MB across 11 306 result files whose apparent
   size is 22 MB (§2).
7. **A read tool is the only place the harness can learn what was actually seen.** zero
   records which lines each read returned and refuses an edit that depends on lines the
   model never saw (§4.2) — impossible while reads are `sed -n`, because the harness sees
   a command rather than a range. mini defers adopting the record until it has an `edit`
   tool to gate (§8, item 5), but the *capability* lands with the tool, and it is a
   stronger answer to §4.1 than the disk is.
8. **`agent` is the only tool withheld from subagents**, so `read` is advertised to them
   — and so is `job_send`, which has no valid target for a subagent yet (§8, item 4).
9. **Two things are explicitly out of scope:** the shell's share of the path policy
   (§8, item 3, waiting on bash sandboxing) and anything that is not a file — web fetches,
   structured-file targeting, live configuration (§8, item 6).

---

## 2. What reads cost mini today (measured before the change, 2026-11-25)

Both numbers below are measured, not inherited. The earlier survey
(`docs/skills-memory-survey.md:1129-1143`) recorded 43 MB / 9 478 files on
2026-11-21; re-measured 2026-11-25:

| measured | value |
|---|---|
| `~/.mini/tcr`, allocated | **52 MB** |
| `~/.mini/tcr`, apparent (`du -A`) | **22 MB** |
| result files | **11 306** |
| result files ≤ 8 KB | **11 096 (98.1 %)** |
| recorded tool calls (`tool_calls`) | **11 382** |
| recorded output bytes | **20.35 MB** |
| calls that are read-only shell commands | **7 385 (64.9 %)** |
| their output bytes | **15.45 MB (75.9 %)** |
| calls whose whole output fits the view window (≤ 10 000 B) | **11 282 (99.1 %)** |
| calls that produced an *empty* result file | **260** |

Read-only shell commands = first word in {`sed`, `grep`, `cat`, `awk`, `nl`, `wc`,
`head`, `tail`, `ls`, `rg`}, with the `cd <dir> && ` prefix mini stamps on every
command stripped first. Their distribution is what you would expect from an agent
with no read tool - and these are pre-change numbers, taken the morning the tool
landed (§10): `sed` 2 854 calls (8.0 MB) — almost all of them `sed -n
'A,Bp'`, i.e. the model hand-rolling a line range — then `grep` 2 841, `cat` 664,
`nl` 339, `ls` 352.

Three things follow from that table.

**The cost is 4 KB × N, not the bytes.** Apparent 22 MB against allocated 52 MB is
the APFS block floor doing the damage: 11 306 inodes, ~2 KB of real content each.
Deleting the file per read is worth roughly 30 MB on this machine today and grows
per call, not per byte. This is the same conclusion
`docs/skills-memory-survey.md:1130-1133` reached from the other direction.

**Two thirds of the churn is reads.** A `read` tool does not remove the result file
for `go test`, which is the case where a durable file is genuinely right. It removes
the case where the file is a copy of a string the harness already had.

**99.1 % of calls never exceeded the window.** So for all but 100 of 11 382 calls,
the result file holds nothing that `turns.content` does not already hold. The
exception is the trajectory export, which is the one real consumer of the whole
file: `agent/agent.go:2593` `withRawOutputs` reads each result file back to fill
`extra["raw_output"]`, and its own comment says it is "the only reason anything
reads a whole result file".

## 3. How a read happens in mini today, and where the file comes from

The machinery matters because the fix is not "add a tool" — it is "let a tool
finish without leaving a file", and today the loop is not built to allow that.

1. **The set is one value with three renderings.** `model.ToolSet`
   (`model/tools.go:25-48`) is the source of truth; `TopLevelTools()` lists the five
   tools, `SubagentTools()` (`:71`) removes the two that need children, and the
   array, the parser's accept-list (`model/actions.go:82`, `allowed.accepts(name)`)
   and the prompt's `{{ .tool_list }}` are all generated from it. A sixth tool
   appears in all three for free.
2. **A call becomes an `Action`.** `parseToolCallActions`
   (`model/actions.go:82-160`) checks per-tool arguments by name and then fills
   `Action`: bash sets `Command` from `args["command"]`; the `default:` branch
   (`:152`) sets `action.Command = action.Str("id")` because "the job tools carry one
   addressing argument, and Command is where the ledger and the panels already know
   to look". A `read` call's `Command` should be its path, for the same reason.
3. **The gate asks only about two tools.** `Action.NeedsConfirmation()`
   (`model/model.go:134-148`) is literally `ToolName() == ToolBash || ToolName() ==
   ToolAgent`. `ui/interactive.go:77` (`BeforeExecute`) loops the batch, skips
   anything that does not need confirmation, and for the rest calls
   `shouldAskConfirmation(a.Command)` (`:64`), which runs `whitelistChecks`
   (`ui/whitelist.go:62-86`): the command is parsed with `env.Decompose` and
   **every** resulting simple command must match a whole-command regex from
   `agent.whitelist_actions` (`compileWhitelist`, `:32`, anchored at both ends — the
   A-1 fix in `docs/whitelist-gate-hardening.md`). Mode `yolo`/`human` skips all of
   it (`:65-68`). There is no path-shaped rule anywhere in this design, and no
   runtime grant: the patterns are compiled once at `ui/interactive.go:31`.
4. **Phase 1 opens a file before anything runs.** `agent/agent.go:2313-2337`: for
   each action in the batch, `Recorder.OpenToolCall` (`session/calls.go:38-96`)
   allocates or finds the `tcno`, inserts the `tool_calls` row, then
   `os.OpenFile(tcrPath(tcno), O_CREATE|O_WRONLY|O_TRUNC, 0600)`. The path is
   derived, not stored — `<tcrBase>/<uuid>/<tcno>.log` (`session/tcr.go:12-16`). If
   there is no recorder at all, `scratchToolCall` (`agent/agent.go:353-359`) makes an
   `os.CreateTemp` file instead. So **every** call gets an fd, and the fd exists
   before the tool has run and therefore before anyone knows whether the tool needed
   it.
5. **Dispatch is one switch.** `runCall` (`agent/agent.go:2529-2545`) sends
   `jobs`/`job_kill`/`agent`/`job_send` to an observation function taking `(action,
   sink)` and everything else to `runCommand`, which goes through the job manager so
   a slow command can be handed off rather than killed. The non-shell tools write
   their observation with `io.WriteString(sink, …)` and return `env.Result{…}` —
   `jobsObservation` (`:536`) even documents the choice: "writing the registry
   listing into the call's own result file … is deliberate", because it inherits the
   truncate-and-spill treatment for free.
6. **The file is then read back to build what the model sees.** Phase 3
   (`agent/agent.go:2375-2387`) closes/syncs the file, sets `OutputBytes` from
   `sizeOf`, and calls `model.ViewOf(tc.Path)` to get the tail view plus the byte
   offset and elided-line count. `ViewStart` (`model/view.go:32-63`) is the one
   piece of tail arithmetic: last 100 lines, then ≤ 10 000 runes aligned to the next
   newline. `CompleteToolCall` (`session/calls.go:105`) stores
   `output_bytes/view_offset/view_elided` on the row, and the extra gains `tcno`,
   `tcr_offset`, `tcr_bytes`, `elided_lines` (`agent/agent.go:2422-2427`).
7. **The observation the model reads is a template over `Result.AsMap()`**
   (`env/env.go:53-69`), rendered by `observation_template`
   (`config/configs/mini.yaml:352-382`) with three branches: `pending`,
   `truncated` (which prints `output_tail`, `elided_lines`, `output_bytes`,
   `output_path` and the warning telling the model to `sed -n` the path), and plain
   (which prints `output` and, **if `.output.bytes` is nonzero**, `output_bytes` and
   `output_path`).
8. **The UI reads the same files.** `ui/transcript.go:59` expands a call card with
   `model.ReadView(o.Path, o.Offset, o.End)`, and `ui/jobs.go:147` uses
   `model.LiveView(path)` for a running job. Both take a path, so a call with no
   file must degrade to the text already in the transcript.

So the file is not a side effect: it is the transport (step 5's `sink`), the
canonical record (`session/store.go:4-9`: "Tool output never enters the database;
the call row only names the byte range the model was shown"), the UI's full text
(step 8) and the trajectory's raw output (`withRawOutputs`). A `read` tool that
"writes no file" has to answer all four of those, which is §6.4.

One asymmetry makes this tractable, and it is the reason a `read` tool can do what
`bash` cannot: `bash` needs the fd at spawn time because the child writes into it,
so the file exists before the outcome does. A `read` runs in-process and knows the
whole answer before anything is written, so it can decide *after* the read whether
anything durable is needed at all. `docs/skills-memory-survey.md:1134-1139` makes
exactly this argument, and §4.6 shows `qwen-code` arriving at the same split from
the opposite direction.

## 4. The peer designs

### 4.1 codex and goose deleted the tool — the argument to answer first

Two of the nine harnesses went the other way, inside four weeks of each other, and
the doc that pretends otherwise is useless.

**codex removed `read_file` outright**: `2b0cb03172 "chore: remove read_file handler
(#15773)"` (2026-03-25, 489 lines of handler plus 120 lines of spec deleted). HEAD
has no file-read tool at all — the registry (`core/src/tools/spec_plan.rs`) carries
exec, apply_patch, `view_image`, the MCP-resource trio and the multi-agent tools. The
removed handler had `offset` (1-based, default 1), `limit` (default **2000**), a
`mode` discriminator (`Slice` | `Indentation`, the latter expanding a block around an
anchor line with `max_levels`/`include_siblings`/`include_header`), `MAX_LINE_LENGTH =
500`, `TAB_WIDTH = 4`, and printed bare `L{n}: {text}` with no header and no
truncation marker (`String::from_utf8_lossy`, i.e. no binary detection whatsoever).

What replaced it is the interesting part: `codex-rs/shell-command/src/parse_command.rs`
spends ~2 000 lines recognising `cat`, `less`, `head`, `tail`, `sed` and PowerShell
`Get-Content` and parsing them into `ParsedCommand::Read { cmd, name, path }` with a
doc comment calling the field "(Best effort) Path to the file being read by the
command" — and it uses that **only for UI labels and telemetry**, never for
authorisation (`registry.rs` tags OTel `command_category="read"`; the TUI renders
"Reading"). So codex decided a read tool was not worth a tool, and simultaneously
decided the harness should still *know* which calls are reads.

**goose deleted a shipped one**: `ced5c1b10 "feat: simplify developer extension
(#7466)"` removed the 1 083-line `text_editor` (whose `view` took `view_range:
Option<[i64; -1]>`, 1-based, `-1` = EOF, `LINE_READ_LIMIT = 2000`, `MAX_FILE_SIZE =
400*1024`, and emitted `### {path} (lines {s}-{e})` inside a language fence), and
`f2ad0a852` removed the orphan handler. HEAD asserts the smaller set — `developer/mod.rs:272`:
`assert_eq!(names, vec!["write", "edit", "shell", "tree", "read_image"])` — and the
prompt tells the model to read with the shell (`mod.rs:67-69`): "…then use `cat` or
`sed` to gather the context you need, always reading before editing."

The counter-argument is on disk in an unmerged branch: `de5101f21 "BRAINROT P6: wire
developer.read with default 2000-line cap"` restores the tool because *"Non-ACP
sessions were left without a structured read tool, forcing the model into
`shell({command:'cat …'})` which has no line/limit knobs."* And the repo's own
`BRAINROT.md` (added `a1e995c26`, dropped in review) measured a real 51-message
session and found tool_result bodies were **385 804 characters, 86.5 % of context**,
concluding the rot is "the absence of a context-hygiene layer" and noting that the
same model in pi "does not do this because pi caps and dedupes aggressively".

Both deletion stories are consistent with mini's situation in one way and
inconsistent in the other. Consistent: a read tool is a *capability* the shell
already has, so if the sandbox is the security boundary the tool adds attack surface
for nothing. Inconsistent: codex and goose can make the shell cheap because their
exec path has a head+tail output buffer and a token budget (codex `DEFAULT_MAX_OUTPUT_TOKENS
= 10_000`, `UNIFIED_EXEC_OUTPUT_MAX_BYTES = 1 MiB`; goose `OUTPUT_LIMIT_LINES = 2000` /
`OUTPUT_LIMIT_BYTES = 50_000`, `developer/shell.rs:161-162`). mini's bash path has no
buffer at all — the child writes straight to a file (`§3, item 4`), which is exactly the
thing that produces 11 306 inodes and 65 % of the read traffic. goose's overflow
handling is the cautionary tale in full: on overflow it **writes the full output to a
file** and tells the model (`shell.rs:732`) "[… Full output saved to {path}. Read it
with {commands} up to {limit} lines at a time.]" — so an oversized read costs a file
*plus* a follow-up `cat`, which is mini's status quo, not an alternative to it.

The conclusion for §6 is not "ignore the two that deleted it" but "**the tool has to
be cheaper than the shell in a way the shell's own knobs cannot be**": in-process
range selection, no file, and a truncation marker that names the knobs. goose's marker
is the best of the six observed and is worth stealing whole:

> `[goose: showing lines {start}-{end} of {total} ({omitted} more lines not shown). Pass `line` and/or `limit` to read a different range.]`

### 4.2 zero — the closest thing to what mini needs

Go, in-process, and the only harness in the set with **real byte ranges**. All quotes
below were re-read from the files.

**Schema** (`internal/tools/read_file.go:33-58`): `path`, `offset` ("Optional **1-based**
source line to start from", `Minimum: 1`), `limit`, `start_line`/`end_line`/`max_lines`
(the "old Codex names", mutually exclusive with `offset`/`limit` — mixing them is an
error, `:78-83`), and `byte_offset` ("Optional **zero-based** offset for exact byte
reads") + `byte_limit` (`Maximum: readFileByteChunkMax`). Two constants only:
`readFileByteChunkMax = 64 * 1024` (`:15`) and `readFileLinePrefixSeparator = "→"`
(`:18`). **There is no line-count default at all** — `limit` defaults to 0, meaning
"not given", and an unbounded range reads to EOF.

Byte mode is **exclusive**: `byteMode := (hasByteOffset || hasByteLimit) && !hasLineRange`
(`:91`). Asking for a line range and a byte range at once silently gets the line range.
Byte mode reads with `ReadAt`, then repairs the rune boundary at both ends (`:233-244`):

```go
for len(data) > 0 && data[0]&0xc0 == 0x80 { data = data[1:]; start++ }        // skip leading continuation bytes
for trim := 0; !utf8.Valid(data) && trim < utf8.UTFMax && len(data) > 0; trim++ { data = data[:len(data)-1] }
if !utf8.Valid(data) { return errorResult("… exact byte mode requires UTF-8 text") }
```

…which is the complete correct answer to "what does `byte_offset=12345` mean in a UTF-8
file", and mini needs the same four lines. Byte output is `File: {rel} (bytes {start}-{end} of {total})`,
raw bytes with no numbering and no trailing newline, `offset >= total` is a **success**
reading "(byte_offset N is past the end of the file, which has M bytes)", and paging is
both a footer `[continue with byte_offset=%d]` and machine-readable `Meta["next_byte_offset"]`.

Line output is `File: {rel} ({N} lines)` or `(lines {A}-{B} of {N})`, then `N→text`
with no padding, streamed through a 64 KiB `bufio` window (`line_reader.go:15`) so a
big offset never loads the file. The format is a measured choice
(`read_file.go:384-388`):

> Compact "N→" prefix: the padded "  N | " form cost ~19% of every read (about 1.5k
> tokens per 800-line file) and was re-sent on each later call; no consumer parses it,
> and models read "N→" natively.

There is **no binary detection in `read_file`** (the word "binary" in its output is the
`read_minified_file` hint), no MIME sniff, no image path, and no rejection of
FIFOs/devices — `ReadFile` on a FIFO blocks with no timeout.
Truncation is a **head-and-tail** budget, `readOutputBudgetBytes = 128 * 1024`
(`internal/tools/output_budget.go:11`), split in half with `utf8Prefix`/`utf8Suffix`
around a stable notice (`:151-153`, `defaultSemanticTruncationNotice = "\n[zero] output
truncated\n"` at `:95`), and the read path asks for it with a hint attached:
`newHeadTailOutputBudgetBuilder(readOutputBudgetBytes, "use offset/limit to request a
smaller line range")` (`read_file.go:239-241`).

**Permissions** (`internal/sandbox/types.go:158-195`) — this is the part mini wants:

```go
AllowRead  []string `json:"allowRead,omitempty"`
DenyRead   []string `json:"denyRead,omitempty"`
AllowWrite []string `json:"allowWrite,omitempty"`
DenyWrite  []string `json:"denyWrite,omitempty"`
```

documented as layered **on top of** the workspace guard and never bypassing it, each
entry home-expanded, made absolute and symlink-resolved, and **an entry that does not
exist is dropped**. The read rule is a carve-out model, not a precedence race
(`:180-183`): a path readable under the base guard is denied if it falls under a
`DenyRead` entry **unless a more-specific `AllowRead` entry nested inside that deny
re-includes it**, and `AllowRead` "never extends reads beyond the workspace". Writes
differ: `DenyWrite` wins over everything, otherwise in-workspace, otherwise under an
`AllowWrite` root.

Enforcement is at three layers, which is the design point: (a) every tool call is
classified by `SideEffect` — `SideEffectRead`, `SideEffectWrite`, `SideEffectShell`,
`SideEffectNetwork`, `SideEffectOutOfWorkspace`, `SideEffectNone` (`types.go:49-62`) —
and the tool declares it in code (`read_file` is `EffectReadOnly` + `ThreadSafe` +
`ResourceKeys: fileResourceKeys`, `read_file.go:51-53`); (b) the policy is compiled
into the **OS sandbox profile** (`internal/sandbox/runner.go:809,828-829`, where
`DenyRead` is joined with `DenyReadIfExists` and narrowed by
`credentialCarveoutPaths(… , fs.DenyReadCarveouts)`), so `cat /secret` fails in the
kernel, not in Go; (c) the search tools
*respect it internally so denials are invisible* — `internal/tools/read_exclusions.go:5-14`
builds a `readExcluder` from `DenyRead` and `grep.go:295` / `glob.go:167` "skip a
read-denied subtree wholesale", with the invariant "the exclusions are opt-in and only
ever REMOVE results, never add them".

The tool-side gate is containment, not rules: `resolveScopedReadPath`
(`internal/tools/workspace.go:257-300`) sends a relative path to the workspace check,
and an absolute one through `scopedReadRoots` with containment verified **after symlink
resolution**. One exception is worth noticing because mini will need it too: spill
files stay readable regardless of scope, because "the truncation notice tells the model
to read_file/grep them, which must actually work" (`:265-272`) — and containment is
still re-checked, so it is a widened root rather than a bypass.

Interactive approval is grant-shaped (`internal/sandbox/grants.go:25-33`):
`{ToolName, Scope (absolute path | host | ""), ScopeKind: file|dir|host|tool-wide,
Decision, ApprovedAt, Reason, Session bool}`, stored in one JSON file whose path comes
from the environment (`ResolveGrantPath`, `:81`) behind an interprocess lock, with
`Grant`/`Lookup`/`Revoke`/`RevokePath`/`Clear` and a separate
`GrantCommandPrefix`/`LookupCommandPrefix` pair for shell prefixes. The matching rule is
the one mini should copy (`lookupGrantBucket`, `:309-329`): a covering **deny returns
immediately**, and among covering allows the **most specific** wins
(`moreSpecific`) — one pass, no precedence table to get wrong.

**Read-before-edit is enforced in code, and it is the strongest argument for building
`read` rather than telling the model to `sed`.** Every successful read records what the
model actually saw — `RecordSeenRange` / `RecordSeenBytes`
(`file_tracker.go:108,143`), driven from `read_file.go:170` and from the deferred
observation at `registry.go:310`, with `write_file` recording a whole-file observation
(`write_file.go:177`) and `structured_patch.go:1096` doing the same — and `edit_file`
refuses when the edit depends on lines that were never seen:
`SeenRange`/`SeenBytes`/`SeenWhole` (`:473,491,504`) are consulted at
`edit_file.go:87` and `:148`, and the failure is the actionable
`fileUnseenMessage` (`:629-630`):

> Error writing {path}: the intended change depends on content that has not been read
> exactly in this session. Read the affected lines with read_file using offset/limit
> (or byte_offset/byte_limit for a very long line), then retry the edit.

A separate hash check (`CheckConflict`, `:602-613`, against `HashContent` = SHA-256)
catches the file having moved under the model since that read, and its message says so:
"… (it may have been edited outside Zero). Re-read it with read_file, then re-apply
your change so you do not overwrite the newer content."

**Disk**: the read result is a Go string and `read_file` creates nothing. Spilling
exists in zero but **only for shell output**, never for reads —
`spillTruncatedOutput` is called from `exec_command.go:651`, `bash.go:515`,
`shell_output_reducer.go:39` and `output_boundary.go:200`, and never from
`read_file.go`. Its shape is worth noting because it is the disciplined version of what
mini does indiscriminately (`internal/tools/spill.go`): one shared per-uid directory
`$TMPDIR/zero-tool-output-<uid>` (`:28-35`), `os.CreateTemp(dir, toolName+"-*.txt")`
(`:113`), the content **credential-scrubbed before writing** because "without the scan
here a spilled file would hold pattern-matched credentials in cleartext that the
transcript hides" (`:96-98`, `:127`), an opportunistic sweep on every new spill against
`spillRetention = 7 * 24 * time.Hour` (`:22-24`, `:102`), and a read path that
recognises its own spill files so the model can actually page through them (§4.2
`resolveScopedReadPath`).

### 4.3 crush — the shape mini already has, plus the escape hatch

`view` (`internal/agent/tools/view.go:74-79`: `ViewToolName = "view"`,
`DefaultReadLimit = 200`, `MaxLineLength = 2000`, `MaxViewSize = 200 * 1024`), params
`file_path`, `offset` (**0-based**, and the display numbering is `params.Offset+1`, so
the argument and the printed gutter use different bases — `:250`), `limit` (default
200). Text output is `<file>` … `</file>` with `%6d|%s` numbers (`addLineNumbers`,
`:293-300`) and, when the window stopped early,
`(File has more lines. Use 'offset' parameter to read beyond line %d)` (`:252-254`).
There is **no binary sniff**: the guard is a whole-content `utf8.ValidString(content)`
returning `File content is not valid UTF-8` (`:241-243`), which is correct but O(file)
and arrives only after the read. Over-long lines are cut at `MaxLineLength` on a rune
boundary with `strings.ToValidUTF8(…) + "..."` (`:336-339`). Reads are **not**
size-rejected up front: a 2 GB file is streamed line-by-line and only fails at the
200 KB content budget, as an error rather than a partial read (`contentTooLargeError`,
`:236-239`). Images are the same tool, gated by extension (`getImageMimeType`) then
corrected by magic bytes — `sniffImageMimeType` exists because "providers like
Anthropic strictly validate the media type against the base64 magic bytes and 400 on
mismatch" (`:216-222`) — capped at the *same* `MaxViewSize` 200 KB (`:204-208`) and
answered with `UnsupportedMediaResponse(modelName)` when the model cannot see images
(`:209-211`). There is no PDF path and no `.ipynb` renderer in the tool.

Two things in that flow are cautionary rather than exemplary for mini. `maxContentSize
= 0` and `params.Limit = 1000000` are both keyed on `isSkillFile` (`:196-201`,
`:229-232`) — a magic number standing in for a policy decision, discussed in §7 (item 4). And a *read*
calls `openInLSPs` and `waitForLSPDiagnostics(…, 300*time.Millisecond)` before
returning (`:245-247`), so the read-only tool has a side effect (the file is now open
in the language server) and a 300 ms floor on its latency, plus `getDiagnostics` pasted
into the model's text. mini's `read` must be read-only in fact as well as in name.

crush is the harness that most resembles mini's tool set, and it hits mini's problem
in the same place: a read that must not be capped by the model's view window. Its fix
is an exemption by path predicate (`view.go:194-201` and `:457-459`): if the path is
under a skill root, `params.Limit = 1000000` — "Effectively no limit for skill files".
The precedent mini should take from that is the *diagnosis*, not the magic number:
capping is a windowing concern and a tool that loads a document needs to say so.

Permissions: `view` asks only for a file **outside the working directory**, and not
even then if it is a skill file (`view.go:136-150`), via
`permission.CreatePermissionRequest{SessionID, ToolCallID, ToolName, Description,
Action: "read", Params, Path, Danger, GrantKey}` (`internal/permission/permission.go:59-72`).
The real design is in that last field and it is the most useful thing crush has:

```go
// GrantKey narrows what "allow for this session" covers. Leave it empty
// when Path already says what is being acted on; set it when it does
// not, as for a shell command, where Path is only the directory.
GrantKey string `json:"grant_key,omitempty"`
```

…because a grant is keyed `PermissionKey{SessionID, ToolName, Action, Path, Grant}` and
the comment spells out the alternative: "without this, approving `ls` for the session
would approve every later command run in the same directory, `sudo` included"
(`:154-167`). Resolution is three methods — `Grant` (this call), `GrantPersistent`
(records into the service's `sessionPermissions` map) and `Deny` — and `GrantPersistent`
only records if it wins the pending-request race, "otherwise a losing
GrantPersistent that lost to a Deny would still leave an auto-approve entry behind,
silently flipping later denied calls to allowed" (`:265-273`). Requests short-circuit
when `mode.SkipsPrompts()` (`:288`). **There are no path globs, no `allow`/`deny` rule
lists and no persistence past the service lifetime anywhere in `internal/permission`** —
`grep -rn` for a rule engine in that package finds none, and there is no
`internal/permissions` package at all. A pending request also keeps the whole
`PermissionRequest` rather than just its reply channel, because "a resolution [must] be
recorded against what the server actually asked, not against whatever the answering
client says it was answering. Those are the same thing when the client is honest and the
difference matters when it is not" (`:170-175`) — directly relevant to mini routing a
subagent's confirmations through its parent's `Interactive`.

Disk: `view` returns a string and creates nothing per call. One detail worth taking
because mini will meet the same question: `readTextFile` returns
`(string, bool, error)` where the bool is "more lines exist", computed by peeking one
line past the window (`view.go:356-360`) — cheaper than counting, and the only way to
know `hasMore` without a second pass. mini's `ViewStart` answers the same question by
counting newlines in the bytes it already read (`model/view.go:33-41`), which is right
for a tail window and wrong for a range read of a large file — so `read` should return
`HasMore` from a peek and reserve `TotalLines` for when the scan actually counted,
which is the invariant behind omp's "only when the read reached EOF *and* the count is
exact" (§4.5).

### 4.4 qwen-code — the permission grammar, and the precedent for "no file"

`read_file` (`packages/core/src/tools/read-file.ts`): `file_path` (**absolute paths
only** — "Relative paths are not supported", enforced at `:741-812`), `offset`
(**0-based**, and note it "Requires 'limit' to be set"), `limit`, `pages` for PDFs
(**1-indexed**, `PDF_MAX_PAGES_PER_READ = 20`, open-ended `3-` rejected). No byte
ranges: `byteOffset`/`maxLength` exist only inside `fs/readFileRange.ts` for streaming
a prefix. Defaults come from config: `DEFAULT_TRUNCATE_TOOL_OUTPUT_LINES = 1000` and
`DEFAULT_TRUNCATE_TOOL_OUTPUT_THRESHOLD = 25_000` (`packages/core/src/config/config.ts:1031-1032`),
plus an internal, non-selectable `max(25_000, 100_000)`-byte range ceiling.
Truncation is head-only (tail is kept for *errors*), the header appears **only when
truncated** (`Showing lines A-B of {N|at least N} total lines.\n\n---\n\n`), out-of-range
offset is clamped rather than an error (`fileUtils.ts:422-427`), empty file returns
`llmContent: ''`, and a directory is rejected outright ("the provided path is a
directory, not a file"). Binary detection is two-pronged: NUL ⇒ binary, else >30 %
non-printable in a 4 KiB head sample.

Two things here matter more to mini than the schema.

**The permission grammar.** `packages/core/src/permissions/rule-parser.ts`: rules are
`ToolName(specifier)`, aliases normalise to canonical (`:78-81`), and specifier kind
comes from a tool-class table — `READ_TOOLS = {read_file, zoom_image, grep_search,
glob, list_directory}` (`:343-349`) — so a `Read(...)` rule is a **meta-category**
covering all five (`:438-442`). Path specifiers are gitignore-style globs matched with
picomatch, with a prefix table that is the single most important detail in this section:

| prefix | means | |
|---|---|---|
| `//path` | absolute from FS root | `//Users/alice/secrets/**` |
| `~/path` | home-relative | `~/Documents/*.pdf` |
| `/path` | **project-root relative, NOT absolute** | `/src/**/*.ts` |
| `./path` | cwd-relative | `./secrets/**` |
| `path` | cwd-relative | `*.env` |

with the code itself carrying the warning ("`/Users/alice/file` is NOT an absolute
path — it's relative to the project root", `:1444-1445`). Precedence is
`deny(3) > ask(2) > default(1) > allow(0)` (`permission-manager.ts:71-76`), evaluated
deny → ask → allow → default with session rules before persistent ones, and malformed
rules never match. Matching runs twice: lexically for grants, and in a **canonical**
mode for deny/ask that also tests the realpath destination and the nearest existing
ancestor — with the comment that this "belongs only to deny/ask/blocklist matching,
never grants" (`:1937`). Line terminators are replaced by a length-preserving
placeholder on **both** pattern and path, because picomatch compiles `**` to a
`.`-based body and a newline would let a deny be evaded and an allow over-match. And
an "always allow" on a file is deliberately **widened to the parent directory**,
emitted as `Read(<dir>/**)` (`:672-684, :720-735`) — the opposite of zero's
`ScopeKind: file` grant, and worth rejecting explicitly (see §7).

**The precedent for the no-file result.** qwen-code has the same structural problem
mini has, and solved it the way §6 proposes. Its generic result persister,
`tools/truncation.ts:644-735` `persistAndTruncateToolResult`, writes every oversized
tool result to `<toolResultsDir>/<safeCallId>.txt` (`O_EXCL`, mode `0600`, capped at
50 MB per file and 500 MB per session) and hands the model an envelope naming the path
— i.e. goose's design, one file per big call. `read_file` opts out deliberately:
`override get maxOutputChars() { return Number.POSITIVE_INFINITY }`
(`read-file.ts:689`) plus `truncatedByProducer: true` and `rawOutputSize: null`
(`:419-423`), so the read bounds *itself* and the persister never sees a reason to
write. Four guards in that code are worth copying wherever they land: the truncated
prefix doubles as an **idempotency sentinel** (`startsWith`, so a bounded body is never
truncated twice); the sha256 of the *full* pre-truncation output is embedded so
loop-detection fingerprints content rather than the per-call unique path; a
token-aware fallback returns the original untouched if the wrapped message would be
longer than the content; and if the spill fails, the note says so
("[Note: Full output could not be saved: <reason>]") rather than lying about a path.

**Read state.** `services/fileReadCache.ts` keys entries by `` `${stats.dev}:${stats.ino}` ``,
not by path, with a `(mtimeMs, sizeBytes)` fingerprint that its own comment calls
"best-effort, not a hash", `MAX_ENTRIES = 4096`, and two **independent** per-entry
flags: `cacheable` (content is plain text; gates edit enforcement) and `full` (the
model saw every byte; gates only the unchanged fast path). That split earns its keep in
`read-file.ts:616-628`: a repeat *full* read of an unmodified resident file returns a
placeholder instead of bytes —

> `[File {rel} unchanged since last read in this session — the full content was provided
> earlier in this conversation. If you cannot retrieve that prior content (e.g. after
> context compaction) or you suspect the file was modified outside the read/edit tools
> (shell command, MCP tool, another process), re-read with explicit offset/limit to
> fetch current content.]`

— and `readResidentInHistory` is flipped off by microcompaction precisely so the
placeholder cannot become a lie. `priorReadEnforcement.ts` then refuses an edit of a
file that was never read, with a `ToolErrorType` per state
(`EDIT_REQUIRES_PRIOR_READ`, `FILE_CHANGED_SINCE_READ`, `PRIOR_READ_VERIFICATION_FAILED`,
`TARGET_IS_DIRECTORY`…) and verb-specific guidance in the prose: for edit, "a partial
read with offset / limit is fine — you only need to have seen the bytes you intend to
edit"; for overwrite, "read the full file — overwriting replaces every byte, so any
unseen bytes would be discarded". Notably **`shell.ts:2954` calls the same check**, so
a shell `sed -i` is gated too — which is the honest answer to the objection in §4.1,
and the reason a read-permission system that only covers `read` is theatre. And
`grepReadTracking.ts:17-56` records every grep-hit path as a read with `full: false`,
so `grep` then `edit` is legal while `grep` never satisfies the unchanged path.

### 4.5 oh-my-pi — one parameter, selectors in the path, and measured economics

`read` takes **exactly one parameter** (`packages/coding-agent/src/tools/read.ts:900-903`):
`path: "Local path, internal URI, or URL; selectors inline."` Everything else is
syntax in the string (`packages/tui/src/tools/line-ranges.ts`, grammar
`L?(\d+)(?:(\.\.|[-+])L?(\d+)?)?`): `:N`, `:A-B`, `:A..B` (forgiving alias), `:A+C`,
`:-N` (**last N lines**, resolved late and un-sliceable by the type system), comma
lists `:5-16,960-973` (sorted and merged), `:raw` (verbatim: no prefixes, no summary),
`:img` (rasterise SVG), `:conflicts`, and the same colon syntax addressing non-file
sources — `archive.zip:inner/x.json`, `db.sqlite:table:key?limit=`, `video.mp4:1h5m42s`,
`a.zip:folder/x.pdf:page2.png`. 1-based; `:0` throws "Line selector 0 is invalid; lines
are 1-indexed. Use :1." **No byte ranges for files** (`maxBytes` is an internal budget).
Literal paths win over selector parsing, and an unknown `:...` deliberately falls
through as part of the path — a bad-selector error lists the valid forms verbatim.

Limits (`packages/tui/src/tools/streaming-output.ts:11-15`, verified):
`DEFAULT_MAX_LINES = 3000`, `DEFAULT_MAX_BYTES = 50*1024`, `DEFAULT_MAX_COLUMN = 512`;
`read.defaultLimit = 300` clamped to `[1, 3000]` for a bare read
(`docs/settings.md:820`, `read.ts:1307-1308`); `SNAPSHOT_MAX_BYTES = 4 MiB`
buffered-vs-streamed threshold; artifact spill at 50 KB. Directory listings are the
same tool (`buildDirectoryTree({maxDepth: 2, perDirLimit: 12})`), and the display default
is **hashline**: `[src/foo.ts#0A1B]` then `41:def alpha():`, where the four hex
characters are a content hash of the normalised file that the model copies back into
an `edit` (`crates/pi-edit/src/modes/hashline/format.rs:110-125`). Footers are bracketed
and numerous (`Showing lines A-B of N`, `Showing X of N lines`, `Showing {head} and
{tail} of {total}; {elided} middle lines ({bytes}) elided`, `… (50.0KB limit)`,
`. Use :{next} to continue`). Non-regular targets are refused outright, with the
reason in prose: "Reads run in-process, so reading `/dev/stdin` or a FIFO would block,
and `/dev/zero` would never finish, on a native thread that no timeout or abort can
cancel."

The reason to study omp is that it **instrumented the read tax instead of guessing**.
Four scripts over `~/.omp/stats.db` (tiktoken `o200k_base`):
`plot_read_summarizer.py` is an A/B of the read summarizer's ship date, normalising
daily volume to share-of-all-tokens "that removes the 'I worked harder that day'
effect"; `analyze_selector_reads.py` builds per-`(session, file)` coverage maps and
classifies each follow-up as `forward / backward / inside / gap-above / gap-below`;
`read_optimizer.py` does counterfactual replay over past read calls sweeping
`(defaultLimit, maxLines, leadingContext, trailingContext)` with the objective
`minimize tokens + 250*calls + 100_000*extra_truncations` subject to `truncations <=
current` and `tokens <= current*1.02` — one avoided read call is worth ~250 tokens of
ergonomics — and `optimize_read_config.py` recovers each historical result's actual
range and the file's total line count by **parsing the truncation footer**, after
first requiring the simulator to reproduce observed spend within ~5 %.

The conclusion they landed in code is the one that changes mini's defaults
(`read-format.ts:274-288`): most follow-up reads are **disjoint hops, not adjacent
extensions**, so symmetric padding rarely pays for itself; they keep leading=1 and
trailing=3 and no more.

And the loop-breaker, measured (`read.ts:1023-1028`): "Weak models re-issue an
unchanged read dozens of times (observed: 29 bare re-reads of one file, **~645k
tokens**); naming the repetition breaks the loop." From `REPEAT_READ_HINT_THRESHOLD = 3`
(`:1019`) it appends (`:1068`) `[You have received this identical output {N} times.
Re-reading '{path}' will not change it — {use a narrower selector / proceed} with the
edit.]`, tracked per path with wyhash over the content, cap 64 entries.

Two more mechanisms are directly on point for mini. `compaction.supersedeReads`
(default **true**) prunes older read results each turn to
`[Superseded by a newer read of this file]`, keyed by `base` for selector-free reads
and `base+selector` for ranges, with `isCompleteReadResult` demanding **positive
proof** of completeness (`details.totalLines !== undefined` and no
`summary`/`truncation`/`columnTruncated`) — and it only fires when the provider cache
is already cold or the suffix is small, because otherwise pruning costs the cache.
And `read` has an explicit **opt-out of the spill**: `spillLargeResultToArtifact`
returns early when `existingMeta?.pagedSource` is set, because "a bounded page its
source re-reads with `:N-M` is already recoverable" — spilling would either
middle-elide a page that already names its own continuation, or duplicate an
artifact's page into another artifact, repeatedly (`output-meta.ts:594-598`).
Permissions here are tier + grant based (`ToolTier = "read" | "write" | "exec"`,
`packages/agent/src/types.ts:1084`): grants cover a file, its **immediate folder and
never subfolders**, or a whole tree; "a write grant also covers reads of the same
target; a read grant never covers a write or exec call"; precedence is tool-policy
deny → user deny → tool allow/prompt → user policy → mode-by-tier.

### 4.6 sushi, pi/little-coder, mini-swe-agent — the minority positions

**mini-swe-agent, mini's ancestor, has no read tool and no per-call file.** One tool
exists in the whole harness (`BASH_TOOL`, `models/utils/actions_toolcall.py:11-27`) and
any other name is a hard format error (`:61-62`). Reading is taught in the prompt as a
pipeline — `config/mini.yaml:89-94`: "View specific lines with numbers:
`nl -ba filename.py | sed -n '10,20p'`" — and that is the only read instruction in the
config. Capture is **in-memory**: `Popen(stdout=PIPE, stderr=STDOUT)`
(`environments/local.py:72-92`), and truncation is not code at all but a Jinja template
(`config/mini.yaml:112-128`): under 10 000 chars print `output`; over it print
`output_head[:5000]` + `output_tail[-5000:]` + `elided_chars`. `default.yaml:120-141`
adds the advice that became mini's own warning: "Please try a different command that
produces less output… you can redirect output to a file and then search in that file."
One file is written per **run** (`last_mini_run.traj.json`), and the un-truncated text
survives in `messages[].extra.raw_output` (`actions_toolcall.py:98`) — which is exactly
where mini's `withRawOutputs` came from.

That is the lineage fact worth sitting with: mini inherited the 10 000-char window and
the head/tail shape, and *added* the per-call result file. Ancestor: in-memory capture,
template truncation, churn delegated to the model. mini: an fd per call whether or not
anything needed it. And mini-swe-agent's `whitelist_actions` is `re.match` on the raw
command (`agents/interactive.py:162-163`) — the prefix-anchored bug mini closed as A-1.

**pi 0.83.0 (what little-coder runs) is the strongest argument that the marker, not the
cap, is the feature.** `read` takes `path`/`offset` (1-indexed)/`limit`
(`dist/core/tools/read.js:16-20`), no byte range, and clamps to `DEFAULT_MAX_LINES =
2000` **or** `DEFAULT_MAX_BYTES = 50 KB`, whichever bites first
(`dist/core/tools/truncate.js:10-11`), never returning a partial line. Every truncation
emits a runnable continuation — `[Showing lines A-B of N. Use offset=X to continue.]`
(`read.js:226,229`), `[N more lines in file. Use offset=…]` (`:237`) and, for the
awkward case of one enormous line, an actual shell command
(`:217`): `[Line 5 is 3.2MB, exceeds 50KB limit. Use bash: sed -n '5p' f | head -c 51200]`.
Its prompt guidance is one sentence and is the whole feature request:
`"Use read to examine files instead of cat or sed."` (`read.js:138`). Out-of-range
offset **throws** (`:198`) and an empty file yields `""` with no marker.

little-coder then wraps it with two extensions that are the best cheap additions in the
survey. `read-guard` bounds the *result* against the model's live window
(`currentTokens + ceil(chars/3.5) > contextWindow - RESERVE`), trims the read to the
first 30 lines, and ends with: **"Do NOT re-read this file in full — it will be trimmed
again."** — the clause that actually stops the loop. `read-guard-edit` keeps a
`Set<string>` of read paths and blocks `edit` on any path not in it, with a refusal that
tells the model how to fix it ("… include enough surrounding context (2-3 lines) to make
`oldText` unique … Do NOT guess the file's contents"), and records a path as read on a
successful `write` too, because "a write means the model authored the file's contents".
Its shell gate is the honest version of a path policy: `cat`, `head`, `tail`, `wc`,
`sed `, `grep `, `rg `, `find ` are `BUILTIN_SAFE_PREFIXES`
(`.pi/extensions/permission-gate/index.ts:21-30`) — and it names the bypass it is
pre-empting (`:351-361`): "Do NOT try to reach the same effect another way — re-running
it through `python3 -c`, `node -e`, `env`, `sh`, or an `-exec` flag defeats a limit the
user set on purpose". Note issue #70 in the same file: the gate "used to match only
`bash`/`Bash`, so a model that hit a refusal could re-run the same thing through the
`ShellSession` tool" — the exact failure mode §6.5.3 is written against.

**sushi has a read tool and no shell**, which is the other end of the design space:
`src/repl_tools.zig:1-2` advertises "web search, page fetch, confined file reads, image
viewing", eight tools, `grep -c 'bash\|shell'` → 0. So `read_file` takes **only a path**
(`:868`) — no offset, no limit, no range — and returns the whole file up to
`max_read_bytes = 256 * 1024` (`:831`), raw bytes, no header and no line numbers, with
`[truncated: showing the first 262144 bytes of 263144]` offering **no continuation
offset** (`:1209`). Two things to take anyway. Its cap is symmetrical by design:
`max_write_bytes = max_read_bytes`, because "nothing gets written that the same tools
could not read back whole" (`:832-833`). And its refusal strings are written to stop
path-guessing (`:74-79`): `"refused: that path is outside the folder the file tools are
fixed to; the user can move it by typing /cd <folder> in the chat, so suggest that
instead of trying other paths"`. Every refusal names the limit, the human action that
lifts it, and the behaviour to stop doing.

**A doc-drift finding worth treating as a warning about our own prompt.**
little-coder's injected guidance card `skills/tools/read.md:13,18` tells the model
`offset (start line, 0-indexed)` and `Returns format: "N\tline_content" (tab-separated
line number + content)`. pi 0.83.0's schema says **1-indexed** and its `read` emits **no
line numbers at all** on the model-visible path (`read.js:213-241`; numbering is a TUI
renderer concern, `:100-127`). The extension's own comment repeats the wrong premise
("preserving pi's `cat -n` line-number prefixes", `read-guard/index.ts:47-48`). A wrong
`read` description in mini would produce off-by-one offsets and phantom number parsing
for as long as the file was shipped — which is the same argument
`model/tools.go:141-145` already makes about hand-written tool lists, now with a
measured example.

## 5. The comparison

### 5.1 Does it have a read tool, and why

| harness | tool | line range | byte range | default | why it has/hasn't one |
|---|---|---|---|---|---|
| **zero** | `read_file` | `offset`/`limit`, `start_line`/`end_line`/`max_lines`, 1-based | **yes**, `byte_offset`(0-based)+`byte_limit` ≤64 KiB, exclusive of line mode | EOF, 128 KiB head+tail budget | in-process tool, OS sandbox enforces the same paths as the shell |
| **crush** | `view` | `offset` 0-based, `limit` | no (line *length* cap only) | 200 lines / 200 KB | skill files must load whole → `Limit = 1000000` escape hatch |
| **qwen-code** | `read_file` | `offset` **0-based** + `limit`; `pages` **1-based** | no (internal `readFileRange` only) | 1000 lines / 25 000 chars | absolute paths only; opts out of the generic spill with `maxOutputChars = Infinity` |
| **oh-my-pi** | `read` | inline selectors `:A-B`, `:A+C`, `:-N`, comma lists, 1-based | no for files (internal budget only) | 300 lines (config) | one parameter; everything else is path syntax, incl. archives/SQLite/video |
| **codex** | **none** (removed `2b0cb03172`) | — | internal 1 MiB blocks only | — | sandbox makes reads safe; but 2 000 lines of code still *recognise* reads for UI/telemetry |
| **goose** | **none** at HEAD (`ced5c1b10`) | was `view_range [start, -1]` | no | was 2000 lines / 400 KB | "shell driven" bet; restoring on an unmerged branch because `cat` "has no line/limit knobs" |
| **pi** (little-coder) | `read` | `offset` 1-based + `limit` | no (50 KB cap) | EOF clamped to 2000 lines/50 KB | `"Use read to examine files instead of cat or sed."` |
| **sushi** | `read_file` | **none** | none (whole file, byte cap) | 256 KiB | no shell tool exists, so reads must be a tool |
| **mini-swe-agent** | **none** | prompt-taught `nl -ba f \| sed -n 'A,Bp'` | no | whatever prints | one tool by design; 10 KB window in the template |

Seven of nine have one; the two that deleted it both kept the *classification*
(codex's `ParsedCommand::Read`, goose's `ToolCategory::Read` → `BeforeReadFile` hook).

### 5.2 Output format — no consensus, which is itself the finding

Numbering: `N→` (zero, unpadded, measured 19 % saving), `L{n}: ` (codex, historical),
`NNNNNN|` (crush, padded to 6), `N:TEXT` + `[path#HASH]` (omp hashline, feedable to
`edit`), `%d\t` (pi's `read` **when numbered by the TUI only**), and **none at all** for
qwen, omp's `:raw`, sushi and msa. Bases: zero 1-based lines + 0-based bytes; crush
0-based; qwen 0-based lines + 1-based pages; omp/codex/goose/pi 1-based.
mini takes none of them: §8 item 2 rules the gutter out entirely in favour of one
header line, which settles the base question as a side effect — there is exactly one
number the model can pass, and `from` is 1-based lines while `byte_offset` is
0-based bytes, each named for its unit.
the gutter out entirely in favour of one header line, which settles the base question as
a side effect — there is exactly one number the model can pass, and `from` is 1-based
lines while `byte_offset` is 0-based bytes, each named for its unit.

### 5.3 Permissions — five ways to authorise a read, and only two that reach below the tool

| harness | rule shape | precedence | enforced where | persisted |
|---|---|---|---|---|
| **zero** | `AllowRead`/`DenyRead` path lists, home-expanded + symlink-resolved, missing entries dropped | deny → ask → allow; allow only re-includes *inside* a deny; never widens past workspace | tool **and** OS profile (`runner.go:809`), search tools exclude silently | JSON grant file, `{tool, scope, scopeKind: file\|dir\|host, decision, session}`; only terminal decisions |
| **qwen-code** | `Read(<gitignore-glob>)` with `//`/`~/`/`/`/`./` prefixes; `Read` is a meta-category over 5 tools | `deny(3) > ask(2) > default(1) > allow(0)`; deny/ask matched canonically, grants lexically | tool-level `defaultPermission` (workspace + 8 extra roots) + rule engine | settings rule lists; "always allow" **widens to `dir/**`** |
| **crush** | no path rules at all: a grant is keyed `(session, tool, action, path, grantKey)` | mode short-circuits, else ask | inside the tool (`view.go:136`) | in-memory `sessionPermissions` map, nothing on disk |
| **codex** | `[permissions.filesystem] "/x" = "read"\|"write"\|"deny"` + globs; `deny_read` | specificity, then `deny > write > read`; `deny_read` **additive across admin layers** | seatbelt/bwrap profile — the kernel | admin requirements layers |
| **goose** | tool *names* only (`permission.yaml`: `always_allow/ask_before/never_allow`) | user map beats LLM cache | pre-exec hook; MCP `read_only_hint`; an **LLM** decides what counts as read-only | YAML + cached non-readonly decisions |
| **oh-my-pi** | tier (`read\|write\|exec`) + grants: file, immediate folder (never subfolders), or tree | tool deny → user deny → tool allow/prompt → user policy → mode | approval cache in SQLite | `approval-cache.db` |
| **sushi** | hardcoded: root confinement via realpath + `.ssh`/`.aws`/`.gnupg` + any dotfile | n/a | inside path resolution | n/a |
| **mini today** | whole-command **regex** over shell text (`whitelist_actions`) | every command in a pipeline must match | `BeforeExecute` hook, one front end | config file only, compiled once at startup |

The split that matters: **zero and codex put the path policy in the OS sandbox**, so the
shell obeys it too. qwen-code gets closest from the other side by running its
prior-read check on shell writes as well (`shell.ts:2954`). crush, goose, omp and pi
gate the *tool* and leave `cat` free, which is a UX affordance rather than a control.
mini today has neither a sandbox nor a path vocabulary, so §6.5 says what it can build
now and what it must not claim.

### 5.4 One number: what a read costs

| | lines | bytes | note |
|---|---|---|---|
| mini's view today | 100 | 10 000 chars | and a file, always |
| sushi | ∞ (256 KiB) | 256 KiB | no paging at all |
| pi | 2 000 | 50 KB | first hit wins |
| goose (deleted) | 2 000 | 400 KB | |
| crush | 200 | 200 KB | |
| omp | 300 default / 3 000 max | 50 KB | spill to artifact at 50 KB, opted out for pages |
| qwen | 1 000 | 25 000 chars | spills to `<callId>.txt` unless it self-bounds |
| zero | ∞ | 128 KiB head+tail | no line cap |

There is no consensus, but there is a shape: **the cap belongs on the thing the model
can see, not on the file** — every harness that caps by bytes has to explain bytes to a
model that thinks in lines, and the two that cap by both (`pi`, omp) say "whichever is
hit first" in the message. mini's 100 lines / 10 000 chars is the smallest default in
the table and the only one already enforced twice per call; making it the tool's default
too is what turns "truncated, go read the file" into "here it is, plus whether there is
more".

### 5.5 Files per read, and per oversized result

| harness | file per read | file per oversized command | cleanup |
|---|---|---|---|
| zero | no | no (128 KiB budget, in-band) | n/a |
| crush | no | no | n/a |
| pi | **no** | **yes**, `pi-bash-<16hex>.log` in `$TMPDIR`, path shown to model | **none** (no `unlink`/`rmSync` in `output-accumulator.js` or `bash-executor.js`) |
| qwen-code | no, by explicit opt-out | yes for other tools (`<callId>.txt`, `O_EXCL`, 50 MB/500 MB caps) | session-scoped caps |
| omp | no | artifact store at 50 KB, and `read` opts out via `pagedSource` | artifact lifecycle |
| goose | n/a (no tool) | yes (`save_full_output`, `shell.rs:732`) | not found |
| sushi | no | n/a (no shell) | n/a |
| msa | no | only if the model redirects | none |
| **mini today** | **yes — one per call, always** | yes, the same file | tree-based GC after idle days |

mini is the only harness in the set that writes a file for a read that fits in one
message. That is the anomaly to remove, and the six "no"s above are the evidence it is
removable without losing anything.

## 6. Recommended implementation for mini

Six tools becomes seven. Everything below is stated at the level of the files that
change, because the interesting decisions are all in the seams.

### 6.1 Shape

**Subagents get it, and that is a general rule rather than a `read` decision.** Decided
(§8, item 4): unless a future tool specifies otherwise, **`agent` is the only tool
withheld from a subagent.** So `SubagentTools()` (`model/tools.go:71-83`) stops dropping
two names and drops one — and the name it stops dropping is `job_send`, whose current
omission carries a comment arguing it is "a tool with no possible target" while asking, in
the same breath, that the omission be "re-decided rather than inherited" the day a
subagent has anything left to send to. That re-decision is the ruling above:

```go
for _, t := range TopLevelTools() {
        if t.Name == ToolAgent { // the only exception, and the only one allowed to be
                continue
        }
        set = append(set, t)
}
```

The honest consequence belongs in the same commit: for a subagent, `job_send` still has
no valid target today, so the tool will be advertised and the call will come back
refused. That is the failure mode `docs/parallel-sessions.md` §5.6 exists to prevent —
"a tool hidden from the array but left in the prose is a tool the model is told about and
then refused for wanting" — and it is worth accepting anyway, because the target-less
state is temporary: the day a background command grows a readable stdin, a subagent's own
jobs become legal targets and the *withheld* tool becomes the bug. The `job_send`
description is already written about jobs rather than about subagents
(`model/tools.go:228-233`) precisely so this is a one-line change and not a rewrite.

Two addressing modes on one flat schema, lines by default, and **no** inline selector
syntax. omp's `path:5-16,960-973:raw` is the most expressive thing surveyed and it is
the wrong pick for mini: mini's tool arguments arrive through
`parseToolCallActions` (`model/actions.go:82`) where every argument is already typed
JSON and `Action.Str/Bool` forgive the string spellings a model produces, a selector
string moves validation from the schema to a parser with its own error grammar, and a
colon-suffixed argument is ambiguous on the paths mini actually sees (`C:\`, `file:64`,
`archive.zip:inner`). zero's flat parameters cost one extra schema key and buy
`intArg` bounds checking for free.

```go
// model/model.go, beside ToolBash (:29-33)
ToolRead = "read"

// model/tools.go, in TopLevelTools() (:41-48). It reaches SubagentTools() by the
// rule below, not by being listed twice.
Tool{Name: ToolRead,
        Brief:  "read a file's text by line or byte range; first 100 lines by default",
        Schema: READ_TOOL},
```

```jsonc
// READ_TOOL.parameters
{ "type": "object",
  "properties": {
    "path":        {"type": "string",  "description": "File to read. Relative paths resolve against the session's working directory."},
    "from":        {"type": "integer", "minimum": 1, "description": "1-based line to start at. Default 1."},
    "count":       {"type": "integer", "minimum": 1, "description": "Lines to return. Default 100."},
    "tail":        {"type": "boolean", "description": "Return the last `count` lines instead of the first. For logs, where the interesting end is the end."},
    "byte_offset": {"type": "integer", "minimum": 0, "description": "0-based byte offset. Use instead of from/count, never with them."},
    "byte_count":  {"type": "integer", "minimum": 1, "maximum": 65536, "description": "Bytes to return. Default 10000."} },
  "required": ["path"], "additionalProperties": false }
```

Three deliberate choices in that block:

- **Defaults are mini's existing window, not a new constant.** `count` defaults to
  `model.MaxViewLines` (100) and `byte_count` to `model.MaxViewChars` (10 000)
  (`model/view.go:17-18`). The reason is not symmetry: it is that a read result which
  fits the window needs no second truncation pass, so `read` never produces an
  observation with an `output_path` the model has to go and page through. The peers
  default to 200 (crush), 300 (omp), 1000 (qwen) or nothing (`zero`); mini's window is
  100 lines, so a 100-line default is the only value that makes one call one
  complete, self-describing result.
- **Line and byte mode are mutually exclusive, and the conflict is an error.** zero
  silently prefers lines (`read_file.go:91`); mini should refuse the call with the
  sentence "read takes either a line range or a byte range, not both", because a
  silently ignored argument is the failure mode this repo has already twice decided to
  design out (the A-2 mode typo, `docs/whitelist-gate-hardening.md`).
- **`tail` is the one argument beyond the stated requirement**, and it earns its place
  because mini currently tells the model to do exactly that in two places: the jobs
  observation prints "Read a log with `tail -n 100 <path>`"
  (`agent/agent.go:581`) and `model/view.go`'s whole tail arithmetic exists to serve
  the same shape of question. Without `tail`, `read` replaces `sed -n` and `cat` and
  leaves `tail` on the shell — and the measurement in §2 is one third of the way there
  already. It costs the existing `countNewlines` helper (`model/view.go:154`) plus one
  offset computation.

`parseToolCallActions` gains a `case ToolRead:` that validates `path` is non-empty and
sets `action.Command = action.Str("path")`, reusing the `default:` branch's reasoning
("Command is where the ledger and the panels already know to look", `model/actions.go:152`)
so `tool_calls.command` (`session/store.go:157`) holds the path with no schema change.

### 6.2 The engine

New file `model/read.go` (or `env/read.go`; `model` already owns `view.go`, and the
line math belongs beside it), ~120 lines, no new dependency:

```go
func ReadFile(path string, req ReadRequest) (ReadResult, error)

type ReadResult struct {
    Text       string    // the file's own bytes, unaltered (§8, item 2)
    From, To   int       // 1-based lines, or 0-based bytes; To < From means empty
    TotalLines int       // exact - the file is counted, not estimated
    TotalBytes int64
    HasMore    bool      // lines past the window, from arithmetic not a guess
    NotUTF8    bool      // the transport will replace bytes with U+FFFD (§10.1.1)
    Cut        bool      // the window bound split a line: a different fact
    Mode       RangeMode // Lines | Bytes
}

// Header is the one line before the body: `read 200-299 / 1234 lines`.
// Header() + Text + at most one marker is the whole observation, so the model
// gets the total, the window and the knob without a JSON field each.
func (r ReadResult) Header() string

// Action.ReadRequestOf turns parsed arguments into a range, refusing a request
// that names both a line range and a byte range rather than picking one.
func (a Action) ReadRequestOf() (ReadRequest, error)
```

Rules, each taken from a harness that shipped it:

1. **Open, `Stat`, then never read more than the window — and do not reject on size.**
   Stream from the head with a 64 KiB `bufio.Reader` exactly like zero's
   `readFileLineReader` (`line_reader.go:15`), and for `tail` use the existing
   `countNewlines` + `ReadView` byte-range machinery rather than a new reverse scan.
   Never `os.ReadFile` a whole file. No hard size ceiling: crush's `view` streams a
   2 GB file and fails only at its content budget, and zero has no size check either —
   a cap on the *file* would refuse work the window can already do. The one thing that
   does need bounding is the **count**, because `tail` and `total_lines` want the line
   count of the whole file: bound that scan the way qwen bounds its own and report
   `at least N` when it is cut short (`fileUtils.ts:1741`, rendered at
   `read-file.ts:369-371`) rather than claiming a total the harness did not compute.
2. **Refuse anything that is not a regular file, before reading it.** omp's rule and
   reasoning (`docs/tools/read.md`; §4.5): `/dev/stdin`, a FIFO or `/dev/zero` would
   block or never finish **in-process**, where bash's child at least has a deadline and
   a job row. `Stat` → `Mode().IsRegular()` or refuse. This is the one place mini must
   *not* copy zero, which has no such check.
3. **Byte mode returns the bytes named. No repair, no decoding, no refusal.**
   The first draft of this line said to copy zero's four-line endpoint repair and
   error out on a window that still would not decode (§4.2). That is wrong, and it
   is wrong in the worst available way: it makes the one mode that can address raw
   bytes **the one mode that refuses non-UTF-8 files**. UTF-16 and every legacy
   8-bit codepage are text to a model and invalid UTF-8 to `utf8.Valid`, so the
   check would turn a Latin-1 changelog into an error - while the offset a model
   picks at byte 12345 of a UTF-16 file is exactly the thing the check exists to
   reject. It also breaks paging: if the mode moves the caller's `byte_offset`, the
   marker's "continue with byte_offset=N" no longer names the offset asked for.

   What was really being defended is real but belongs elsewhere: `encoding/json`
   replaces each invalid byte with U+FFFD, so a non-UTF-8 body arrives partly
   rewritten. `ReadResult.NotUTF8` reports that on the result instead of preventing
   it, and the marker says what it means - treat stray `\ufffd` as lost bytes, and
   reach for `iconv`, `od -c` or `base64` through bash when the exact bytes matter.
   A model that is told it lost information can react to it; one that is not told
   will edit the damage in.

4. **Binary: NUL in the first 8 KiB, one error, one way out.** sushi's
   `looksBinary` is the whole implementation and it is the right size
   (`repl_tools.zig:1182-1184`): `indexOfScalar(bytes[0..min(len, 8192)], 0)`. The
   sample bound is the point — O(1) on a 2 GB file — and qwen-code agrees on the
   predicate while adding two refinements worth taking (`fileUtils.ts:590-598`): a BOM
   in the first 4 bytes forces *text*, and >30 % non-printable bytes in the sample also
   means binary. sushi's error is the model to copy because it names the escape hatch
   the sniff discovered (`:1204-1206`): `"error: {path} is not a text file; use
   view_image"` when the magic matches an image. mini has no image path, so its version
   must name a route the model can actually take — `od -c`, `strings`, or `base64`
   through bash — rather than a dead end, and must not pretend a MIME sniff exists here. Note that crush ships **no** binary detection in `view` (§4.3) and
   therefore puts UTF-16 and ELF bytes straight into context; that is the failure this
   rule exists to prevent, not a style choice.
5. **No per-line numbering. One header line, and then the file's own bytes.** Decided
   (§8, item 2). This goes further than any surveyed harness: zero prints `N→` on every
   line and crush `NNNNNN|`, both because their `edit` tools quote line numbers back.
   mini edits through bash, so a gutter is decoration — and zero's own measurement
   (§4.2) is the cost side of that decoration: the padded `"  N | "` form was ~19 % of
   every read, ~1.5k tokens per 800-line file, "re-sent on each later call", which is
   why it shrank to `N→` rather than why it exists. Removing it entirely buys the whole
   19 % back and one more thing that matters more than tokens: **the body stays
   byte-exact**, so what the model sees is what `grep -n`, `sed` and any future edit
   will match. omp protects exactly that property for its `:raw` mode and moves every
   descriptive notice out of the body rather than polluting it (`read-format.ts:46-52`,
   §4.5); mini's default becomes what omp reserves for raw reads.

   The header carries everything the gutter was for, on one line:

   ```
   read {from}-{to} / {total} {lines|bytes}
   ```

   `1-100 / 1234 lines`, `101-200 / 1234 lines`, `0-9999 / 48213 bytes`. It names the
   window, the total, and the unit, which is all three of the things a model needs to
   decide whether to page — and unlike a footer it is read before the content, so a
   truncated body cannot hide the fact. The rest of the rule is zero's (`read_file.go:227`)
   "header only when the read is a window": a bare whole-file read prints
   `read 1-1234 / 1234 lines`, and the harness should suppress even that only if the
   total equals the window and no `from` was given. Strip `\r` per line for the *count*
   but never for the body: CRLF is the file's business, and omp's refusal to rewrite
   what it read is the right rule (crush strips `\r` at `:335`; mini should not).
6. **A range past EOF is an answer, not an error, and it is said in the header.** Both
   peers that got this right made it a *success* with the total named: zero's
   `"(offset %d is past the end of the file, which has %d lines)"` (`read_file.go:191`)
   and omp's `"… Use :1 to read from the start, or :{N} to read the last line."` —
   whereas pi 0.83 **throws** (`read.js:198`), which turns an off-by-one into a retry
   turn. mini's version, keeping the header's shape intact:

   ```
   read {from}-0 / {total} lines ({from} is past the end of the file)
   ```

   An empty file is `read 0-0 / 0 lines` with an empty body. Neither is ever an error,
   because an agent that cannot tell "empty" from "denied" invents a reason, and a
   denial already has its own distinct shape (§6.5.2).
7. **Long lines are bounded by the window, never cut per line.** crush truncates each
   line at `MaxLineLength = 2000` (`:336-339`) and codex at 500 bytes **with no marker at
   all**; both can, because both already rewrote the line with a gutter. Ruling §8 item
   2's byte-exact body forbids it: mini returns file bytes, so the only bound is the
   window, and a 40 KB line simply fills it. When the *first* line alone exceeds the
   budget, omp's notice is the model to follow — say the size, say the limit, and offer
   the byte mode that can reach inside it:
   `[line 1 is {n} bytes; showing the first {budget}. Re-read with byte_offset/byte_count
   to page through it]`.

### 6.3 Observation and prompt

`runCall` (`agent/agent.go:2529`) gains `case model.ToolRead: run.res = l.readObservation(ctx, action)`.
The result reuses `env.Result` unchanged — `View` carries the text, `ReturnCode`
stays 0 and errors go through `ExceptionInfo`, which is what `refusedObservation`
already does for a job that could not start, so no new rendering concept is needed.

The observation grows **no keys**. The range and the total are the first line of
`Result.View` (§6.2, rule 5), inside `output` like every other command's first line, so
`observation_template` (`config/configs/mini.yaml:375-381`) needs no new branch and the
model sees one shape for every tool. The alternative — `"total_lines": 1234,
"showing": "200-299", "next_line": 300` on `Result.Extra` (`env/env.go:65-67`) — was the
first draft of this section and is the worse choice for three reasons: it splits one fact
across two places the model has to correlate, it makes the JSON body longer than the
header line by more than the header line costs, and it means the *stored* transcript
text and the *displayed* text differ, which is what `withRawOutputs`
(`agent/agent.go:2593`) then has to reconcile. One exception: `next_line` has no
peers-only equivalent, but the header's `{to}` already implies it (`to + 1`), and omp
ships the same inference in its `[…; re-read needed ranges, e.g. path:5-16]` markers
rather than a field.

The template's path guard still changes from `{{ if .output.bytes }}` to
`{{ if .output.path }}` — see §6.4, item 3, for why the current guard would otherwise
advertise an empty `output_path` on every read.

Prompt side, four edits, all of them required for the tool to actually be used:

- `config/configs/mini.yaml:189-190` currently teaches "Every command's complete
  output is saved to a file… read `output_path` with `sed -n`, `tail`, or `grep`" and
  "Read at most 100 short lines at a time (`sed -n '1,100p' <path>`)". Those two
  sentences are the reason `sed` is the most-used command in §2 with 2 854 calls. They
  must say: use `read` for a file or a range of one; `bash` still owns search,
  pipelines and everything that is not "the text of this file".
- `agent/agent.go:581` closes the jobs listing with **"Read a log with `tail -n %d
  <path>`; end one with `job_kill`."** Decided (§8, item 1): job logs are read with
  `read`, so that sentence becomes a `read` with `tail: true` on the path `jobs` already
  prints. It is the highest-value prompt edit here because it converts the harness's own
  *instruction* from a bash call into the new tool, and because a job log is where `read`
  is strictly better than `tail`: `countNewlines` (`model/view.go:154`) can put the total
  in the header, which a `tail` gives no hint of. The same re-routing applies to the
  truncated branch's advice (`config/configs/mini.yaml:369`, "read `output_path` with
  `sed -n '1,{{ .view_lines }}p'`"): the harness already recorded a `tcr_offset`, which is
  a **byte** offset, so the honest sentence is "`read` it with `byte_offset=N`" — a number
  the store has already computed and the model currently has to rediscover with `wc -c`.
- `format_error_template` (`:395`) asserts "Every working response must use the
  'bash' tool at least once". With a second usable tool that sentence is now false,
  and a false instruction in the error path is how a harness keeps getting bash calls
  it does not need. Change it to "at least one tool call".
- `agent/agent.go:1675-1678` publishes `has_jobs`/`has_agent` to the template; add
  `has_read` so the system prompt can branch on the set it was actually given, the
  same reason `ToolSet.Listing()` exists at all ("a hand-written list of tools is a
  list that will one day name a tool the model was not given", `model/tools.go:141-145`).

### 6.4 Not writing a file — the actual change

This is the part the requirement is really about, and it is a loop change, not a tool
change. Today phase 1 hands *every* call an fd before the tool has run
(`agent/agent.go:2313-2337`), which is unavoidable for `bash` (the child needs the fd
at spawn) and unnecessary for `read` (the answer is a string the harness is holding).

Four coordinated edits:

1. **Let a call be file-less.** `ToolSet` gains one bit per tool —
   `Tool.SelfContained bool` — because "does this tool need a sink" is a property of
   the tool, not a branch on its name; `runCall`'s switch would otherwise be the place
   that knows, and phase 1 runs before it. `Session.OpenToolCall`
   (`session/calls.go:38`) splits into the row and the file: keep the row allocation
   exactly as it is (the ledger, the transcript slot and `tcno` all stay — see item 2)
   and skip only the `os.OpenFile` step, returning `ToolCall{Number, Action}` with
   `File: nil, Path: ""`. `scratchToolCall` (`agent/agent.go:353`) does the same
   `os.CreateTemp`-skip for a session with no recorder, which also means a read in a
   scratch loop creates nothing at all.
2. **Keep the ledger row.** The temptation is to skip recording entirely, and it is
   wrong for two reasons specific to this codebase. The row is what makes a turn's
   calls addressable (`tool_calls` PK is `(session_id, turn, idx)`, `session/store.go:167`),
   and `session/calls.go` already allocates row and transcript slot together — dropping
   one means the other is a slot pointing at nothing. And the `name` column exists for
   precisely this: "the ledger stays readable when a turn's rows are a mix, and nothing
   has to guess from the command text" (`session/calls.go:66-70`). A read that leaves
   no row is a read the UI cannot show and the transcript cannot order.
3. **Make the two consumers of the file tolerate its absence.**
   - *Observation*: phase 3's window computation is already behind `if tc.File != nil`
     (`agent/agent.go:2375`), so setting `res.View` in `readObservation` is sufficient
     — but `res.OutputBytes` must be set from `len(view)` by the tool, because the
     template's non-truncated branch prints `output_bytes` and `output_path` on
     `if .output.bytes` (`config/configs/mini.yaml:378`) and would otherwise claim a
     path of `""`. Guard on the path, not the byte count.
   - *Trajectory*: `withRawOutputs` (`agent/agent.go:2593`) fills
     `extra["raw_output"]` from the file and already documents that turns with no file
     get `""`. That is correct here rather than lossy: for a read the raw output *is*
     the view, so the alternative is storing the same text twice in one document — the
     exact duplication §2 measured at 99.1 % of calls.
   - *UI*: `ui/transcript.go:59` expands a card with `model.ReadView(o.Path, …)`; when
     `Path == ""` it must fall back to the stored content and hide the affordance.
     `CallOpener` is already guarded on `tc.Path != ""` (`agent/agent.go:2336`).
4. **Record the range on the row instead of the bytes.** `CompleteToolCall`
   (`session/calls.go:105`) writes `output_bytes/view_offset/view_elided`; for a read,
   `view_offset = 0`, `view_elided = 0`, and `output_bytes = len(view)`. Do not add a
   column: `tool_calls` has no room for a range today and the range is already in the
   call's `command` + the result message's `extra`. If a future feature needs the
   range queryable, that is the moment for `PRAGMA user_version`, which
   `session/store.go:41-43` already defers to "the first breaking change".

The payoff, from §2's numbers: the 7 385 read-shaped calls (65 %) stop creating files;
so does everything else that fits the window, if `jobsObservation`-style tools opt in
later — 99.1 % of calls today. Inodes are the currency: 11 306 files holding 22 MB
apparent occupy 52 MB.

### 6.5 Permissions

**What this is and is not.** mini has no OS sandbox (`grep -i sandbox` finds only
`internal/testenv`, a test helper), so a `read` allowlist is a **policy and
attention-surfacing mechanism, not a security boundary**. Say that in the config
comment and in `help`, because the alternative is a user who believes `deny` means
cannot. The proof that this is the honest framing is codex: it has a real seatbelt
(`sandboxing/src/seatbelt.rs:881`, `(allow file-read*)`) and its `SandboxPolicy`
answers `has_full_disk_read_access(&self) -> bool { true }`
(`protocol/src/protocol.rs:1439-41`) — reads are unrestricted *by design* and the
sandbox constrains write plus network. A `read`-only deny list in mini is bypassable
by one `cat`, and §6.5.3 says what to do about that.

**6.5.1 Rule model.** Take zero's, because it is the only surveyed model that answers
the nested case without a precedence race. Shipped config gains:

```yaml
agent:
  # Paths `read` may open, in addition to the workspace, the state directory
  # (whose result files the jobs listing tells the model to read) and the skill
  # roots. Unlike zero's AllowRead, this one DOES widen: it is a whitelist, not
  # only a carve-out, because the requirement was to whitelist files and
  # resources. (§10.2 records the divergence.)
  read_allow: []          # e.g. ["~/Documents/specs", "/srv/shared"]
  # Paths `read` may not open. Always wins over read_allow, except for a
  # read_allow entry nested inside it.
  read_deny:  []          # e.g. ["~/.ssh", "vendor"]
  # What to do with a file in none of the above: allow | ask | deny.
  # yolo and human modes never ask, whatever this says.
  read_outside_workspace: ask
```

Matching, in order: clean to an absolute path (`filepath.Abs` + `Clean`), then
**`filepath.EvalSymlinks` on the nearest existing ancestor** before matching, then
test `read_deny`, then any `read_allow` entry *nested inside* a matching deny entry
(zero's rule: allow re-includes within a carve-out and nothing else). Two precedents
agree on the canonicalisation and one of them states the asymmetry, which is why it
goes here: qwen-code matches deny/ask canonically but grants lexically, with the
comment that the fallback "belongs only to deny/ask/blocklist matching, never grants"
(`rule-parser.ts:1937`) — a symlink must not be able to relocate an allowed root.

Syntax: directory-prefix containment plus `path.Match`-style `*` within one segment,
`**` for any depth, `~` expansion. **Not regex.** The peers that do have a path
grammar have all had to document around it — qwen-code must neutralise newlines in both
pattern and path before its glob engine sees them, and must explain that `dir/*` matches
the directory itself (§4.4) — and crush, which one report claimed runs paths through a
`^(?:p)$` rule engine, turns out to have **no path vocabulary at all** (§4.3, §9). mini's `whitelist_actions` needs regexes because it matches *command text* against
what a human typed; a path has one obvious grammar and it is not that one. Note also
qwen's newline hazard (§4.4): a glob engine that matches `.` against a path containing
`\n` over-matches, so reject or escape control characters in the path before matching.

**6.5.2 Where the check runs.** Inside `readObservation`, not only in
`BeforeExecute` — `ui/interactive.go:77` is one front end's hook and `host/spawn.go:96`
routes a child's confirmations through the parent's `Interactive`
(`bubblingHooks`), but print mode and a session with `Hooks: nil` have no hook at all
(`host/host.go:289-292`), and a policy that only exists when a UI is attached is not a
policy. crush, zero and qwen all check in the tool for the same reason.

Three verdicts from one function:

```go
// model/permissions.go (new, ~80 lines)
type PathVerdict int
const (PathAllow PathVerdict = iota; PathAsk; PathDeny)
func (p *PathPolicy) Check(path string) (PathVerdict, string) // reason text, always
```

- `PathDeny` → return `refusedObservation(err)` (`agent/agent.go` already has this
  shape for a job that would not start), whose `ExceptionInfo` the model reads in its
  own observation. Phrasing matters and this repo already decided it: name the reason
  the human can act on ("`~/.ssh` is on the read deny list"), never a bare "denied".
- `PathAsk` → ask, by returning the verdict so `BeforeExecute` prompts with
  `Question{Kind: AskConfirm, Actions: …}`; extend `shouldAskConfirmation`
  (`ui/interactive.go:64`) to switch on `a.ToolName()` and call `PathPolicy.Check`
  for `ToolRead` instead of `whitelistChecks`. `Action.NeedsConfirmation()`
  (`model/model.go:134`) stays as it is — it answers "does this begin work", which is
  a different question from "is this path authorized", and collapsing them is how
  `job_kill` would start prompting.
- `PathAllow` → read.

Deny is **hard**, not prompt-and-allow: zero's `deny > ask > allow` and its
"never persists an `ask`" rule, and goose's `never_allow` all converge here. An
`allow` list that a human can prompt past is just a different deny list.

**6.5.3 The bash hole, and what it is allowed to claim.** A `read` deny list that `cat`
walks through is worse than none, because it reports a protection that does not exist.
Decided (§8, item 3): closing that gap is **out of scope** — bash sandboxing is its own
future piece of work. So the rule for this section is that `read_deny` must be honest
about its own reach, in three concrete places:

- The config comment and `mini help modes` say what the list does: *`read` refuses
  these paths, and the shell is not covered yet.* Not "protected", not "restricted".
- The refusal text the model gets says it too. This matters for more than tidiness:
  little-coder's shell gate had to learn that a refusal the model reads as a challenge
  gets routed around, so its message names the bypass and forbids it — "Do NOT try to
  reach the same effect another way — re-running it through `python3 -c`, `node -e`,
  `env`, `sh`, or an `-exec` flag defeats a limit the user set on purpose"
  (`.pi/extensions/permission-gate/index.ts:351-361`). mini's `read` denial should carry
  the same sentence, because mini's model has bash *in the same turn* and will use it.
- The rule value is built so the sandbox can consume it later without a redesign: the
  deny/allow lists are one structure that `PathPolicy` reads today and a
  seatbelt/landlock profile can read later, which is where zero lands (`runner.go:809`
  compiles `DenyRead` into the OS profile so `cat` is denied in the kernel, not in Go).

Deferred with it, and belonging in that same future change: **static analysis of the
read-shaped commands**, using the parse mini already has. `env.Decompose` returns the
same `*syntax.File` the interpreter executes (`env/decompose.go:12-33`), and its own
header says a blacklist was always the next consumer: "A blacklist has to see node
kinds the whitelist ignores (a Redirect whose word is a CmdSubst; a ProcCmd; a
TestClause)" (`:22-27`). Recognising `cat`/`head`/`tail`/`sed -n`/`nl`/`less` and
running the same `PathPolicy.Check` on the path argument is how qwen-code makes its
policy real on both doors (`shell.ts:2954` runs the prior-read check on shell writes as
well as edit-tool writes), and codex already parses those exact commands into
`ParsedCommand::Read{path}` — for display only, because its sandbox does the enforcing
(§4.1). mini can do it at a fraction of codex's size because it only has to decide the
path, not label it.

**6.5.4 Persistence.** No new store: the settings tiers already do this and already
have the right precedence ("command line, environment, per-project settings, global
settings, and this file", `config/guide.go:74-75`), with
`Store.SetProjectSettingValues` (`session/project_settings.go:67`) writing several keys
in one transaction. So "always allow" for one project is one
`project_settings` row `read_allow = ["~/Documents/specs"]`. Two rules taken from zero:
persist only **terminal** decisions (an `ask` that was answered once is not a rule —
`grants.go:149-163`), and offer the human a **scope choice** rather than inventing one.
omp's "files, the immediate folder, never subfolders, or a tree" (`docs/approval-mode.md`)
and zero's `ScopeKind: file | dir | host` are the same three-button answer; qwen's
silent widening of a file grant to `Read(<dir>/**)` is what not to do (§7, item 1).

**6.5.5 Skill roots, and what "resource" means here.** `skills.Roots`
(`skills/skills.go:113`) already knows every directory a skill may live in; those become
`read_allow` entries at startup, which is crush's `isInSkillsPath` exemption minus its
magic-number limit, and it is what finally lets the skills catalog say "read this path"
instead of "cat this path" (`docs/skills-memory-survey.md:938`).

Beyond files, **"resource" is this design's stand-in word for any read-shaped entity the
tool might one day address** — a web fetch, a targeted read inside a structured file
(SQLite rows, archive members, PDF pages), the running configuration of a live session.
Decided (§8, item 6): all of it is **out of scope now**. So there is no
`Resource{Scheme, Path}` type, no URI parsing, no scheme registry, and the schema's
argument stays `path` — a string that is a filesystem path and nothing else. An earlier
draft of this section proposed a tagged identifier as a cheap seam; it is withdrawn, on
the evidence of the peer set: codex and goose both ended up with resource reading as a
**separate tool** (`read_mcp_resource{server, uri}`, `read_resource{uri,
extension_name}`) with its own caps and no range knobs whatsoever (§4.1, §4.2 of the
survey tables), so the seam was never "one tool, two schemes" — it was "one enum nobody
uses until the day a second scheme arrives carrying its own truncation policy, its own
caching, and its own idea of what a range means". When that day comes the answer is a
new tool and a new rule kind, and `PathPolicy` gains a sibling rather than a field.

### 6.6 Land it in this order

1. `model/read.go` + table-driven engine tests, no wiring — the range and boundary
   semantics are the risky half and they need no harness to prove.
2. `ToolRead` in the ToolSet, `READ_TOOL`, its validation case, `readObservation`, the
   template and prompt edits. Reads still write a file here; nothing else changes.
3. The file-less call (§6.4). Test with a count of files under the session's tcr
   directory before and after a read — that assertion is the requirement.
4. `PathPolicy` + config keys + gate + `project_settings` persistence + help text,
   and the `SubagentTools()` change (§6.1) — same "what is this session offered"
   question, and one `has_read` template var covers both.

Step 5 is **not in this change**: applying the path policy to read-shaped shell commands
(§6.5.3) waits for the bash sandboxing work, and until then the config comment and the
refusal text carry the limitation instead of an enforcement claim.

Steps 1-4 ship together, ordered so each is testable alone: 1-3 are ~350 lines including
tests, 4 is ~150. Two assertions are worth writing before any of them, because they are
the two requirements a later refactor can quietly undo — a `read` leaves **no new file**
in the session's tcr directory, and `read` of `/dev/stdin` **returns** rather than
hanging the turn.

### 6.7 What this buys, estimated

Applying §2's measurement to the design: 7 385 of 11 382 recorded calls are read-shaped,
and 99.1 % of all calls fit the window. If `read` covers even the `sed`/`cat`/`nl`
share (3 857 calls, 34 % of all calls, 9.7 MB of output), mini stops creating roughly a
third of its result files and the associated ~4 KB blocks — call it a third of 52 MB
today — and those turns get an answer with no `output_path`, no "read it with `sed -n`"
round trip, and a header naming where to resume instead of an off-by-one guess at it.
The 260 empty-output files (§2, mostly `mkdir`/`cd`) are a smaller win from the same
mechanism and are worth taking once `SelfContained` exists.

## 7. What mini should not copy

1. **qwen-code's widening of a file grant to `Read(<dir>/**)`** (`rule-parser.ts:672-684`).
   One yes becomes read-everything-here, silently. omp's three scopes (file / immediate
   folder / tree) and zero's `ScopeKind` are the same decision made with the human
   present, and mini should make it a choice in the prompt rather than an inference.
2. **omp's inline selectors.** Expressive, and they move validation out of the schema
   into a parser whose error messages must enumerate every valid form (§4.5). mini's
   `Action.Str/Bool/Int` + JSON-schema bounds give the same safety for two more keys.
3. **zero's silent preference of line mode over byte mode** (`read_file.go:91`) and
   codex's **silent 500-byte line cut with no marker**. Both hide a fact the model needs.
4. **crush's `Limit = 1000000` skill escape hatch.** Solve the window problem by making
   the window an argument of the call, not a special case keyed on the path.
5. **qwen's stacked truncation budgets** — 1 000 lines, 25 000 chars, 100 000 range
   bytes, 10 MiB media, only one of which the model is told about.
6. **codex's "absolute paths only"** (and qwen's identical rule). mini's bash already
   runs with a `cd` prefix, its tcr paths are derived, and its skills catalog prints
   absolute paths it did not choose; requiring absolutes would make every read of a
   repo file a path-construction task for the model.
7. **sushi's no-range, no-marker `read_file`.** Fine when there is no shell; wrong when
   the model can and will `sed` instead.
8. **goose's LLM permission judge** (`permission_judge.rs`): one extra model call per
   ambiguous batch to decide whether a call is read-only, with an injection warning
   bolted on. mini *knows* which tools are read-only; it declares them in `ToolSet`.
9. **A `skill` tool alongside `read`.** `docs/skills-memory-survey.md:1160-1168` already
   ruled this out and the reasoning holds: skills are a *consumer* of the read tool, and
   two tools doing one job is the outcome that section warns about.

## 8. The six questions, and the rulings

All six were open when §6 was drafted. Ruled on 2026-11-25, and §6 has been rewritten to
match; what follows is the decision plus the part of the design it moved.

**1. Does `read` subsume job-log reading? Yes — and the LLM is guided to it.**
The jobs listing's closing instruction (`agent/agent.go:581`, "Read a log with
`tail -n 100 <path>`") and the truncated-observation advice
(`config/configs/mini.yaml:369`, "`sed -n '1,100p' <path>`") both become `read` calls.
This is what makes `tail: true` a required argument rather than an extra (§6.1), and it is
the highest-leverage prompt edit in the change: the harness currently *instructs* the
model into the bash path, so leaving those two sentences alone would mean shipping a tool
and then telling the model not to use it. The byte form matters here too — the store
records `tcr_offset`, which is a byte offset, so `read` with `byte_offset` resumes a log at
precisely the number mini already computed.

**2. No `nl`-style line numbering.**
The body of a read is the file's own text; range and total go on one header line,
`read {from}-{to} / {total} {lines|bytes}` (§6.2 rule 5). Every harness in the survey
prints a gutter — `N→` (zero), `NNNNNN|` (crush), `L{n}: ` (codex), `N:TEXT` (omp) — and
all of them do it because their edit tools quote numbers back. mini edits through bash, so
the gutter is decoration, and zero measured what it costs: ~19 % of every read, ~1.5k
tokens per 800-line file, re-sent on every later call. Dropping it also buys the property
omp reserves for `:raw`: the returned bytes are byte-exact, so what the model saw is what
`grep -n` and `sed` will match. If a future `edit` tool needs addresses, the header and
`grep -n` cover it; a gutter can come back as an argument, not a default.

**3. Bash-side enforcement: out of scope.**
The read path gets the policy; the shell does not, and does not pretend to. §6.5.3 is now
about honesty rather than coverage — the config comment, `mini help modes`, and the
refusal text all say the shell is not covered, and little-coder's anti-bypass sentence is
worth copying verbatim in spirit because mini's model holds `bash` in the same turn. The
`env.Decompose`-based static analysis of read-shaped commands, and the OS-sandbox layer
that would make `deny` mean cannot, both belong to the sandboxing work.

**4. `agent` is the only tool withheld from subagents.**
A general rule, not a `read` decision, so `read` and `job_send` both get advertised
(§6.1). The consequence is stated rather than smoothed over: `job_send` has no valid
target for a subagent today, so the tool is offered and the call is refused — the exact
shape `docs/parallel-sessions.md` §5.6 warns about, accepted because the target-less state
is temporary and because `SubagentTools()` filtering per-kind is the drift `ToolSet` was
built to stop. The existing comment already asked for this to be re-decided rather than
inherited (`model/tools.go:64-70`); this is that re-decision.

**5. Recording what the model saw: not now.**
Deferred as contingent — it becomes worth doing when mini has an `edit` tool, because a
seen-range record only pays for itself when something can be gated on it. mini's edits go
through `sed` and `patch` in bash, so recording ranges today would gate the tool while
leaving the behaviour free, which is the §6.5.3 problem one level down. Nothing in §6
depends on this, and the shape it would take is already surveyed: zero's
`FileTracker.SeenRange` / `SeenBytes` / `SeenWhole` feeding an actionable refusal at
`edit_file.go:87,148` (§4.2).

**6. "Resource" is the word for read-shaped things that are not files. Out of scope.**
Web fetches, targeted reads inside structured files (SQLite rows, archive members, PDF
pages), and reading live configuration are all future considerations. So the tool takes a
filesystem path and nothing else — no `Resource` type, no URI scheme, no scheme enum
waiting for a second implementation (§6.5.5, where the earlier seam proposal is
withdrawn). The peer evidence for leaving it out is that codex and goose both landed on a
*separate* resource tool with no range knobs at all; the abstraction they share turned out
to be "reads text" and nothing more, which is not worth a type in a harness that has no
MCP, no web fetch, and one path-shaped permission rule.

## 9. Appendix: method, and the corrections

Four subagents surveyed the peer set with the same brief (schema, format, limits,
encoding, permissions, disk, steal/skip). Every citation that carries a number or a
design decision in §§4-7 was then re-opened in this session — with `git show` for
historical tools, and `grep -n`/`sed -n` against the working trees for live ones. The
measurements in §2 are from this machine on 2026-11-25 (`du`, `find … -size`, and SQL
over `~/.mini/sessions.db`'s `tool_calls` table, whose `output_bytes` column is written
from `sizeOf` at call completion).

**Claims that did not survive checking**, kept because the failure mode is instructive:

| claim | finding |
|---|---|
| mini already ships a `session.PermissionManager` with `can_use_tool` / `permission_request` hooks | **does not exist**; `grep` over the repo returns nothing. mini's gate is `Action.NeedsConfirmation()` + a whole-command regex. |
| zero caps output at 50 KiB via `readFileMaxOutputBytes`, with `readFileMinCompleteLineBudget` and an 8 KiB binary probe | none of those constants exist. The real numbers are `readOutputBudgetBytes = 128 * 1024` (`output_budget.go:11`) and `readFileByteChunkMax = 64 * 1024` (`read_file.go:15`), and `read_file` has **no binary detection**. |
| zero is line-addressed only, `%d\t` format, `ReadFirst` permission mode in `internal/permission` | zero *does* have byte ranges (`byte_offset`/`byte_limit`), uses `N→`, and has no `internal/permission` package; the code is in `internal/sandbox` and `internal/agent`. |
| crush emits `cat -n` output, caps views at 256 KB, sniffs binary with `isBinaryData`, and rules on paths through an `internal/permissions` engine with `^(?:p)$` globs, `!` deny prefixes and `external_directory > file > all` tiers | format is `%6d\|%s` (`view.go:293-300`) and `MaxViewSize = 200 * 1024` (`:76`); there is **no `isBinaryData` and no binary sniff** (the guard is a whole-content `utf8.ValidString`, `:241-243`); and there is **no `internal/permissions` package** — `internal/permission` has no rule engine, only the `(tool, action, path, grant)` key of §4.3. |
| qwen-code's unchanged-read placeholder, rule grammar and `deny > ask > default > allow` ordering | **verified** (`read-file.ts:621`, `rule-parser.ts:343-349/1444-1452`, `permission-manager.ts:71-76`). |
| codex removed `read_file` in `2b0cb03172`; `has_full_disk_read_access() → true`; seatbelt allows all reads | **verified**, including the 489-line deletion and the historical 2 000-line default. |
| goose deleted a shipped read tool and is re-litigating it; `BRAINROT.md` measured 86.5 % tool_result share | **verified** (`git show`, `developer/mod.rs:272`, `shell.rs:161-162,732`). |
| crush keeps an opt-in per-session trace via `CRUSH_ENABLE_MESSAGE_TRACE_JSONL` (`internal/messages/store.go:458-465`) | there is no `internal/messages` package in this checkout and no such variable anywhere in `internal/` |
| pi 0.83 emits numbered output at 0-based offsets, per little-coder's own guidance card | **the card is wrong**: the schema is 1-based and the model-visible text has no numbers. Documented in §4.6 as a warning about prompt text drifting from the schema. |
| omp's 29-re-read / 645k-token loop story, `REPEAT_READ_HINT_THRESHOLD = 3`, `supersedeReads`, `DEFAULT_MAX_LINES = 3000` / 50 KB, `read.defaultLimit = 300` | **verified** (`read.ts:1019-1026,1068`, `session-maintenance.ts:811-820`, `streaming-output.ts:11-13`, `docs/settings.md:820`). |

Two things were reported and left unverified, and neither is load-bearing: goose's
`permission.yaml` shape beyond the constants read here, and little-coder's
`docs/architecture.md` `max_output = 32000` figure, which describes a Python reference
implementation not present in that repo.

## 10. Implementation status

Implemented 2026-11-25, steps 1-4 of §6.6. The tool is live, the result file is
gone for reads, and the path policy is enforced in the tool and prompted by the
gate.

**What exists now:**

| piece | file | notes |
|---|---|---|
| engine | `model/read.go` | `ReadRequest`/`ReadResult`/`ReadFile`, `Header`, `Observation`, `Action.ReadRequestOf` |
| schema + advertisement | `model/tool_read.go` (`ToolRead`, `READ_TOOL`), `model/tools.go` | sixth tool; `SelfContained` bit on `Tool` |
| parsing | `model/actions.go` | `path` required, becomes `Action.Command` |
| dispatch + policy | `agent/read.go` | `readObservation`, `Loop.ResolvePath`, deny enforced here |
| no result file | `session/calls.go`, `agent/agent.go` | row without a file; settle loop keeps the tool's own view |
| gate | `ui/interactive.go` | `shouldAsk` per tool; ask prompted, deny never |
| path policy | `model/permissions.go` | `PathPolicy`, `NewPathPolicy`, `Check`, `canonical`, `covers` |
| config + help | `config/configs/mini.yaml`, `help/topics.go` | three new keys; the modes topic explains both |
| env seam | `env/env.go`, `env/local.go` | `WorkingDir()` on the interface |
| ledger naming | `session/turns.go` | `commandArg` so a read's row says `read`/`data.txt` |

**Verified against the real binary**, not only the suite - a scripted `read`
through `testdata/fakesushi` with `MINI_STATE_DIR` pointed at a temp tree:
`0` files created under `tcr/`, ledger row `1|read|data.txt|54`, and the
transcript rendering `read 1-2 / 4 lines / alpha / bravo / [continue with from=3]`.
With `-c agent.read_deny=["secret.txt"]` the same run refuses by resolved path,
names the bash bypass it does not cover, and leaks nothing.

That live run is also how two bugs the unit tests had missed were found and
fixed: the pre-allocated ledger row took its `command` from `args["command"]`
only, so every read row was born with an empty command column; and
`ui/transcript.go` had no path for a call with no result file, so a successful
read displayed as `(no output)` to the human while the model had the text. Both
are now pinned by tests (`session.TestPreallocatedRowNamesThePathOfARead`,
`ui.TestTranscriptShowsAFileLessResult`).

**10.1 Deviations from the design above**, each one a decision rather than an oversight:

1. **Byte mode does not repair rune boundaries or refuse invalid UTF-8.** §6.2 rule
   3 as written came from zero, and it was wrong: it made the raw-byte mode refuse
   the UTF-16 and Latin-1 files where raw bytes are the only way in. Now the bytes
   asked for are the bytes returned, and `NotUTF8` says when the JSON transport will
   have replaced some of them. The binary sniff survives, but only on **line** mode -
   a byte range of a binary file is a legitimate request.
2. **`read_allow` widens past the workspace.** zero's `AllowRead` never does
   (§4.2); mini's has to, because the requirement is to whitelist resources, and a
   whitelist that can only subtract is a deny list with extra syntax. `read_deny`
   still always wins, with the nested-carve-out exception.
3. **Both sides of a match are canonicalised, not just the denied ones.** §6.5.1
   recommended qwen-code's asymmetry (deny canonically, grant lexically). Shipping
   it produced a policy that denied nothing on macOS: `/var/folders/…` resolves to
   `/private/var/folders/…`, so the unresolved workspace failed to cover its own
   files and every path looked "outside". Resolving one side and not the other is
   how a permission system becomes decorative; the asymmetry is noted in the code
   as a known, deliberate trade.
4. **`extra["view"]` carries a file-less result's text** so the human transcript can
   show it. §6.4 listed the four consumers of the result file and the transcript was
   right - the fix is one bounded field, not a file.
5. **The header always prints**, whole-file reads included. §6.2 suggested copying
   zero's "only when windowed"; but the header is now the only place the total
   lives, and a whole-file read is exactly when knowing `1-4 / 4 lines` (as opposed
   to `1-4 / 4000 lines`) matters most.
6. **No per-call metadata keys.** An earlier cut put `read_path`/`read_mode`/`read_from`
   on `Result.Extra`; nothing renders them, the header already carries the window and
   the total, and the ledger carries the path - three places for one fact.
7. **Line totals are always exact**, so there is no `TotalExact`/"at least N" case:
   the file is streamed once and counted while the window is extracted. The count
   pass is the one full read a `read` performs, noted as a `yagni:` ceiling in
   `model/read.go`.

**10.2 Not built, on purpose:**

- **Applying the path policy to read-shaped bash commands** (`cat`, `sed -n`, `tail`
  with a path argument), via the parse `env.Decompose` already returns. Deferred with
  the sandboxing work (§8, item 3). Until then the denial text and `mini help modes`
  state the limitation, which is the honest half of the design.
- **A seen-range record for read-before-edit** (§8, item 5) - waits for an `edit` tool
  worth gating.
- **Anything that is not a file** (§8, item 6) - no `Resource` type, no URI scheme.
- **Persistence of a prompt grant.** `/a` and `/f` at the confirm prompt now grant a
  directory or a file for the rest of the session (`PathPolicy.Grant`, §10.6), but they
  write nothing, and the prompt says so and names `agent.read_allow` as the way to make
  it stand. It stopped there for a specific reason: the settings table stores one string
  per key and `config.StringSlice` reads a bare string as ONE element
  (`config/get.go:131`), so persisting a *list* of grants needs an encoding decision -
  its own small design, not a `json.Marshal` slipped into a prompt handler. That is also
  the unresolved problem `docs/config-inventory.md` §6 already flags for
  `whitelist_actions`, and the two should be decided together.

**10.3 The engine as actually built, and why it differs from §6.2's sketch.**

§6.2 described streaming the file with a `bufio.Reader`. The shipped engine
(`model/read.go`) makes **one forward pass that counts newlines and locates the
window**, keeps a ring of `count+1` byte offsets, and then reads at most
`maxKeptBytes` from the offset it found. Three reasons the sketch changed:

- **Bounded memory was not optional.** `ReadString('\n')` materialises each line it
  steps over, so `read from=4500` of a file with one 2 GB line would have allocated
  2 GB to answer 40 KB. The pass now allocates a 64 KiB buffer, a small ring, and
  the window itself - nothing proportional to the file or to its longest line.
- **The ring is `count+1`, not `count`.** A tail window of N lines starts *after* the
  newline N lines back, so the offset it needs is one older than every line it
  contains - the first entry a count-wide ring evicts. Off by one here reads the
  wrong half of the file, and `TestReadFileWindowOffsetsAtScale` over 5 000 lines
  is what pins it.
- **`more` has to be computed, not inferred.** When the byte bound falls inside a
  line, a reader that treats "no newline in what I have" as "end of file" reports a
  40 KB fragment of a 2 GB line as the file's complete last line. The engine
  compares its read length against the file size and sets `Cut`, which is why
  `Cut` and `HasMore` stayed as two fields: they mean different things and the
  marker each produces tells the model to do a different next thing.

Two consequences worth stating plainly, both noted at the point they apply:

- **A line-mode read scans the whole file once**, so its cost is O(file) time even
  for a 100-line answer. That is the price of an exact total in the header, and the
  header is the reason the tool beats `tail -n`. `readFileLines` carries the
  `yagni:` note; if the scan ever dominates, the fix is a bounded count with
  qwen-code's `at least N` phrasing (§4.4), not dropping the total.
- **`byte_offset` reads are O(1)** - one `ReadAt` of ≤ 64 KiB with no scan at all,
  which is what makes byte mode the right answer for files too big to count
  quickly and the reason it is not merely a fallback for long lines.

**10.4 Two follow-ups shipped with it.**

The skills catalog told the model to read a `SKILL.md` with `cat`
(`config/configs/mini.yaml:143`) because there was nothing else to read with -
`docs/skills-memory-survey.md:938` records exactly that reason. It now names `read`
when the session was given one and `cat` when it was not, and the paging sentence
follows the same branch, because with a header the model can tell a short skill from
a window onto a long one. This was the survey's stated consumer for the tool, and
leaving the instruction stale would have meant shipping `read` and then telling the
model not to use it for the one file type the other doc already argued about.

The skill-change notice also stopped naming a tool at all ("read at the path shown",
`skills/skills.go:496`). It had said "with the bash tool", which went stale the day
the tool arrived - a second place holding one fact, the thing `ToolSet.Listing()`
exists to prevent (`model/tools.go:141-145`).

The repeat-read hint (`agent/read.go`) is omp's mechanism (§4.5) and the cheapest
thing in this survey to steal: from the third byte-identical result for the same path
it appends `[You have been given this exact output N times. Re-reading "x" will not
change it: …]`. It is keyed on a hash of the body the model was shown, not on
`(mtime, size)` - qwen-code calls its own fingerprint "best-effort, not a hash"
(`fileReadCache.ts:311-312`), and a false "this will not change" about a file that
did change talks the model out of the re-read it needs. Failures are not counted for
the same reason.

**10.5 Every instruction that sent the model to bash for a file now names `read`.**

Adding the tool is half of it; the harness also *tells* the model how to look at
files, in five places that had no reason to agree:

- the truncated-output warning in `observation_template` (`config/configs/mini.yaml`),
  the single most frequent piece of prose in a session - it printed `wc -l <path>` and
  `sed -n '1,100p' <path>`;
- the "View file content" example in the system prompt, which was the inherited
  mini-swe-agent idiom `nl -ba filename.py | sed -n '10,20p'` (§4.6);
- the job handoff note ("still running after 30s… read it with: tail -n 100");
- the wake/delivery guidance (`jobReadGuidance`, which distinguishes a log that ends
  with its answer from a subagent report that leads with it);
- the jobs listing (§8, item 1).

All five now pick the `read` call when the session was given the tool and keep the
shell recipe when it was not - which is why `jobReadGuidance` and `jobDelivery` became
methods on the loop: the answer depends on the advertised set, and a free function
cannot ask. The tests assert **both** branches, because "recommend a tool the request
array does not carry" is the §5.6 failure expressed in prose rather than in a parser,
and a test that only ever renders the default set cannot see the difference.

**Five more sentences in the system prompt were still bash-only**, and these mattered
more than the tool descriptions, because they are the ones that decide what the model
does on its next turn rather than what it may call:

- the opening capability line read "You can execute bash commands and edit files",
  which never mentioned reading at all;
- the turn-discipline rule demanded "at least one **bash** tool call" while work
  remained - a standing instruction to reach for the shell for every next step,
  including a step whose entire content is one file;
- the response checklist said "At least one tool call with your command";
- the loop description ("You issue at least one command / the system executes the
  command(s) / you write your next command(s)");
- the worked example, which showed only a bash call.

Each of these first landed behind `{{- if .has_read}}`, on the §5.6 principle that a
prompt must not name a tool the request array does not carry. **Those conditionals have
since been removed** - see §10.8 - because `read` is in `TopLevelTools` and survives
`SubagentTools`, so no session this harness can build lacks it, and every branch was a
second way to page a file that the model could be shown.

One integration that needed no change and is now pinned anyway: the Session menu's
"which skills did this conversation actually open" is derived from the `command` column
of every turn (`Set.Loaded`, `skills/skills.go:557`), and a read's `command` *is* its
path - so reading a `SKILL.md` the recommended way still counts as engaging it. That
holds by accident of the parser's choice to put the path there (§6.1), which is exactly
the sort of thing worth a test rather than a comment.

**10.6 `/a` and `/f` at the prompt.**

A read that asks can now be answered with a grant instead of a yes: `/a` allows the
directory, `/f` the file, for the rest of the session. Three things about it are
deliberate.

The keys appear **only when the prompt is about a read** - the title is built after the
loop finds the asking action, and a command confirmation still offers nothing but Enter
or a comment. An affordance that cannot be honoured is worse in a prompt than in a menu,
because the human presses it once and then stops trusting the text beside it.

They are **session-scoped, and say so in the prompt line itself**
("for the rest of this session; Enter runs once. To make it stand, put the path in
`agent.read_allow`"). A grant that silently persisted would be a permission the human
believes they deleted by closing the window; a grant that silently vanished next run is
at least visible while it is in force.

Scope is **the human's choice, not an inference**. qwen-code widens an allowed file to
`Read(<dir>/**)` without asking (§7, item 1); here `/a` and `/f` are two different keys
with two different effects, mirroring zero's `ScopeKind: file | dir` and omp's "the
immediate folder, never subfolders". Tested both ways: after `/f`, a sibling in the same
directory is still refused.

`PathPolicy.Grant` returns the canonical path it stored, so the message names what was
agreed to rather than echoing the caller's spelling - which on macOS is a different
string (`/var/...` vs `/private/var/...`), and an assertion written the lazy way would
have caught that as a bug in the grant rather than in the test.

The lock that guards `Allow` is not decorative: tool calls in a batch run concurrently,
so the grant arrives on the human's goroutine while an agent goroutine is mid-`Check`.
`TestPathPolicyGrantIsSafeUnderReads` drives both under `-race`.

**10.7 The result file had a fifth consumer, and only a resumed session met it.**

§6.4 named four: the sink, the ledger, the trajectory's `raw_output`, and the
transcript. It missed that `Session.Transcript` does not *store* the result path - it
derives it from the `tcno` (`session/turns.go`), because result paths are derived and
never written down so that a rewrite can't invalidate them. So on resume every completed
call got a `tcr_path` stamped on it, including a `read`, which has no file: the
transcript took its file branch, `ReadView` failed on a nonexistent path, and the card
rendered `(tool result unreadable: …/3.log)` over content that was sitting in the row's
own `view`.

The live session never showed this, which is exactly why it survived the unit tests and
the scripted end-to-end run: the loop holds the observation in memory and only the
resume path reconstructs it from the row. A change whose whole contract is "this call has
no file" has to be checked against the code that assumes every call has one, and that
assumption was in a different package from all four consumers listed above.

Fixed by gating the derivation on the same `model.SelfContained` predicate
`session/calls.go` used to skip opening the file in the first place - one predicate, two
places, so they cannot drift - and pinned by `TestTranscriptDoesNotInventAPathForARead`,
which was confirmed to fail with the guard removed. `agent/compaction.go:389` turns out
to need no change: its ledger of "outputs you can still go and read" already skips an
empty path, which is right, since a read's content is inline and there is nothing to
point at.

**10.8 The conditionals came out, and the Skills section is always there.**

Two rulings after §10.5, both simplifications:

- **No `{{- if .has_read}}` anywhere.** The guard protected against naming a tool a
  session might not have, but `read` is in `TopLevelTools` and survives
  `SubagentTools`, so the fallback branch was for a configuration the harness cannot
  produce - while each one left a second recipe for reading a file still in the prompt.
  The bash idioms (`wc -l <path>`, `sed -n '1,100p' <path>`, `nl -ba f | sed -n
  '10,20p'`) are now deleted rather than hidden, and the tests assert their absence: a
  prompt that starts teaching them again should fail loudly. `has_read` left
  `TemplateVars` and the format-error context entirely; `has_jobs` and `has_agent`
  remain, because a session can genuinely lack those two.
- **No `{{- if .skill_list}}` either.** `skill_list` renders `skills.NoSkillsLine`
  ("No skills loaded.") when discovery finds nothing, so the Skills section is always in
  the prompt.

The second change had a real cost and it is recorded rather than glossed:
`agent/skills_test.go` used to assert a byte-identical guarantee - a skill-less install
saw exactly the pre-feature prompt, which kept trajectory comparisons across the skills
change clean. The gate's failure mode was worse. A session that started with an empty
skills directory and gained a skill mid-run was told about the arrival by a **notice
describing a capability its system prompt had never mentioned**, and a
`skills_enabled: false` run or a hand-built loop got no skills guidance at all. Absence
is now a stated value in the catalog slot instead of the absence of a section, and the
test asserts the new property: the section is present, says nothing is loaded, and
carries no fabricated entry.

`tpl`'s fixture keeps `skill_list` as a literal - `tpl` is the lower package and its
test has no business importing a feature package to spell one string - with
`agent/skills_test.go` rendering the real catalog end to end. The comment there first
claimed `tpl` *cannot* import `skills`; it can, and the reason not to is layering, not
a cycle.

---

## Addendum: skill files read whole

Sections 4 and 6.1 fixed the default window at the observation window - 100 lines,
10 000 chars - on the argument that one read should be one complete observation.
That reasoning is right for source files and wrong for skills, and the tool is now
aware of the difference: **a file under a known skill location defaults to 5000 lines
and up to 64 KiB** (`model/read.go`'s `SkillMaxViewLines` and `skillKeepBytes`).

A SKILL.md is not source. Its header is a table of contents the harness wrote, its
body is a procedure that only works in sequence, and its `references/*.md` are named
by that body and read next. A model holding 100 of 435 lines is holding half a
procedure, and mini's own guidance to that model says *"a skill read halfway is worse
than one not read at all"* - a rule the default window made expensive to obey. This
costs a `read` call nothing but a field: `ReadRequest.SkillFile`, set in
`agent/readObservation` from `skills.Set.IsSkillPath` on the already-resolved path.

Three properties the change preserves:

- **The model cannot ask for it.** `SkillFile` is not a tool argument. It is decided
  from the path, so there is no way to buy a 64 KiB read of an arbitrary file, and
  `TestSkillBudgetIsReachableOnlyThroughTheCaller` asserts the schema exposes no
  spelling of it.
- **The 64 KiB is the number that already existed.** `skillKeepBytes` is
  `readChunkBytes`, the same constant as `MaxByteChunk`, so a skill read has one
  ceiling rather than two that differ. 5000 lines sits above every skill in the trees
  mini ships and discovers, which means the byte bound is the one that bites and the
  line bound is the promise rather than the limit.
- **Markers still tell the truth.** The "window capped at N bytes" marker printed the
  package constant, which would have named 40 000 for a bound of 65 536 and sent the
  model to re-read with a size that gets cut again. `ReadResult.KeepBytes` carries the
  bound that applied.

The accepted ceiling: a skill past 64 KiB pages, and `references/` files past
5000 lines page. A larger bound was not taken because 64 KiB is already the largest
single tool result worth putting in a context window, and because the self-contained
path bypasses the view machinery that keeps everything else bounded.
