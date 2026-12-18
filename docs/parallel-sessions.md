# Parallel Sessions Research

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
> In particular §§3.7, 8.6, 8.10, 8.12 and 8.21 describe a second front end or a command line that no longer exists.

Status: **built through §7 step 6.** The prerequisite (steps 1-5) and feature 1 -
subagents - are in the tree and tested; what remains is step 7, the multi-session
UI, and the confirmation bubbling it carries (the one thing that makes spawning
from a `confirm`-mode parent refuse rather than over-grant, §5.5). §8 is the
record of what landed and where. §3.7 and decision 13 settle the last structural
seam - how a session asks a person something when it is not in a position to use

> **Superseded 2026-12-11:** §8.12 says the parent→child edge is in-memory
> only, so a child from an earlier process cannot report its live numbers or
> its final turn. The edge now lives in `agent_jobs` in the session store:
> `host.Process.ChildOfJob` falls back to it for a restored child with an open
> handle, and a child run from its own tab turns its final submission into a
> report and firing on the parent's agent job (`Loop.OnRunEnd` →
> `host.Session.reportToParent`). A wrapper-driven run still owns its own
> report; the revived-as-a-new-row ruling in §9.3 is unchanged for `job_send`.
>
> **Superseded 2026-11-29:** §9's "in the same directory" is no longer the whole
> rule. The `agent` tool now takes an optional `workdir`: the child's commands run
> there instead, relative paths resolve against the parent's directory, and the
> path must already exist. Project, configuration, skills and instruction roots
> stay the parent's, and there is still no copy or sandbox of the files. The
> ruling against isolation itself stands; the parameter exists for read-only
> surveys of other checkouts and workers in git worktrees.

> **Superseded 2026-11-18:** four passages here argue from `DefaultMaxJobs = 8`
> - §3.5 item 5 (line ~318), §5's comparison to the job cap (~613), the agent-kind
> exemption (~713), and §8.6's "exempt at **both** cap sites" (~1888). The cap and
> the exemption are both gone: `job` imposes no limit on how many runs may be live
> or how many have ever run, and exposes no knob. The §8.6 bug report about
> `register` counting agent handles was real and is the proximate reason for the
> removal - fixing the accounting would have preserved a bound that cannot bind
> anything. See the note atop `docs/jobs-research.md`.

its own prompt path. The first draft of this document was written
from mini's own source alone, before the survey in §3, and the survey disagreed
with it in eight places. Those are
recorded in §3.5 rather than quietly edited out, because the disagreements are
the useful part. Twenty rulings followed, in five rounds.

Three overrode the survey's own recommendations - no nesting by tool
invisibility, one global concurrency knob, no workspace isolation - and §3.6
keeps that dissent on the record next to each. Two overrode recommendations this
document had itself just made: §5.11's cascade-and-collect-everything removal,
and §5.8's cost model. One retracted a design already written: §9.9's ruling that
panics stay loud and fatal killed §5's session-boundary containment, which the
first draft had copied from zero. And the last round closed §9.10 by declaring
the question malformed - a subagent is simply a job that backgrounds itself once
its session exists, so no top-level loop behavior changes and §5.12's principle
lands entirely inside the agent kind. **Step 6 is now specified end to end**, and
§7's steps 1-4 are built.

mini has always had exactly one of everything per process: one session, one
`env.Local`, one job registry, one loop, one window. No check anywhere enforces
that; it is a property of `buildRun` (`cmd/mini/main.go:419`), which assembles
all six things in one function and returns one `miniRun`, and of `run`, which
drives exactly one front end from it. That property is what two features need
to lose:

1. **Subagents.** A top-level session spawns an *agent job*: a nested session
   created with a prompt that says exactly what to do, whose final step's text
   is the job's report.
2. **Independent top-level sessions.** Several repositories, several complete
   agents, one `mini` process and one UI.

Both are the same capability wearing different clothes, so the prerequisite is
stated once and built once: **nothing in the core may assume it is the only
running session, and session assembly must be callable more than once.**

---

## 1. Deployment facts that decide it

Three facts about how mini is actually run constrain every choice below, and
they are not true of most harnesses surveyed:

- **One GPU.** sushi is a local server on `127.0.0.1:1234` behind one box
  (`model/sushi.go:23`). Parallel agents do not add throughput; they divide it.
  Anything that "just runs N of them concurrently" is a latency story, not a
  capacity story, and the interesting failure is four long-context generations
  interleaving on one model.
- **Long-running work is the point.** The workload is hours-long training and
  quantising runs (docs/jobs-research.md §1), which is why jobs deliver results
  by push at step boundaries instead of costing turns to poll. A subagent is the
  same shape of object: it is slow, it is fire-and-forget, and its interesting
  moment is the end.
- **The transcript is the product.** Every turn is durable in SQLite with its
  output spilled to disk, and `mini -r` continues a conversation. A nested
  session that is *not* durable and addressable is worth much less, because
  "what did that subagent actually do" has to be answerable after the fact.

## 2. The design space

Ten decisions, chosen separately and combining freely:

1. **Process topology.** N sessions in one process (zero's ACP agent,
   `internal/acp/agent.go:86`); one process per session coordinated by a host
   (oh-my-pi's robomp spawns `omp --mode rpc` per issue worktree,
   `python/robomp/AGENTS.md:16`); or N whole runs in one process's threads with
   no shared object at all (mini-swe-agent's benchmark runner,
   `ThreadPoolExecutor(max_workers=workers)` over `process_instance`,
   `src/minisweagent/run/benchmarks/swebench.py:209,257`). Threads-for-batch is
   what mini already descends from, and it is the honest cheap answer for
   feature 2's *independent* case; in-process is the only answer for
   subagents, which must share a job registry and a UI.
2. **Session identity and lineage.** Nothing (mini today), an in-memory parent
   pointer (crush's `dispatchedAgent.ParentSessionID`,
   `internal/agent/agent_dispatch.go:149`), or durable columns for parent,
   root, kind and depth (zero, `internal/sessions/exec_session.go:139-146`).
3. **Is a child session resumable by a human?** zero says no, loudly: a child
   loaded for viewing is `readOnly` because "a prompt would continue the sub-run
   as a standalone conversation, which every other resume path refuses"
   (`internal/acp/agent.go:105-113`).
4. **Where authority comes from.** zero's rule is the clearest: `MemberSpec`'s
   `PermissionMode`/`Model` "carry the orchestrator's policy so the launcher can
   never grant a member more authority than its parent"
   (`internal/swarm/member.go:11-13`). crush adds an access tier and hides the
   tool for a read-only parent (`readOnlyParent`, `resolveSubAgent`,
   `agent_dispatch.go:383-402`); qwen hides it *and* keeps a runtime backstop
   using the same predicate, "so the two layers cannot drift"
   (`tools/agent/agent.ts:2795-2805`).
5. **How a runaway tree is stopped.** Strip the spawn tool from children
   (fragile: it breaks prompt-cache parity, which is exactly why qwen abandoned
   it, `fork-subagent.ts:47-56`), mark the async frame and refuse at dispatch
   (qwen's `AsyncLocalStorage` marker), or bound the depth with a number
   (qwen's `DEFAULT_MAX_SUBAGENT_DEPTH = 5`, hard ceiling 100,
   `config/config.ts:1932-1934`). qwen's refusal is worth quoting because it
   tells the model what to do instead: *"Complete this task directly with your
   own tools instead of spawning another sub-agent."* (`agent.ts:2814-2820`).
6. **Concurrency bound and default.** A global cap on background agents
   (qwen 10, `background-tasks.ts:54`), a per-model cap with slot reservations
   and wait queues *on top* of it (`background-tasks.ts:663-672`), a team-size
   cap (zero 8, `team.go:17`), or a *total* budget for the whole tree divided
   into lead/wave/reserve and executed **serially by default** (little-coder,
   `.pi/extensions/deep-research/budget.ts:1-24`).
7. **Cost rollup.** crush adds a child's spend to the parent incrementally,
   tracking what has already been rolled up because the child's own total is
   cumulative (`rolledUpCost`, `agent_dispatch.go:173-176,586-591`).
8. **Workspace isolation.** omp builds a whole copy-on-write PAL for this
   (`crates/pi-iso/src/lib.rs:1-19`: APFS `clonefile`, Linux overlayfs, Windows
   ProjFS, and `git worktree` as the portable fallback), and robomp states the
   policy flatly: "The container itself is the isolation boundary; per-issue
   isolation is the git worktree" (`AGENTS.md:114`). zero, crush and qwen share
   the tree and instead gate children toward read-only work.
9. **The report contract.** The child's last message (mini's plan), or its last
   message with the scratchpad removed first - qwen strips `<analysis>` blocks
   and keeps `<summary>`, because "Keeps successful subagent scratchpad tags out
   of the parent model context" (`agents/subagent-result.ts:142-154`), and a
   forked worker's output is otherwise the model thinking out loud.
10. **Lifetime across a restart.** Sweep to a terminal state and say so (mini's
    jobs), re-parent the work onto a fresh member (zero's `AdoptOrphans`,
    `lifecycle.go:377`), or reconstruct the child's *report* from the parent's
    transcript so the parent stops waiting on a report that can never arrive
    (crush's `reconcileDispatches`, `agent_dispatch_status.go:196-227`).

Those combine into four recognisable shapes: **batch** (mini-swe-agent: N
independent runs, no shared object), **roster** (crush, qwen: children are
background tasks of one parent session with a UI to watch them), **tree**
(zero: durable parent/root/depth lineage, members with mailboxes, an RPC server
holding N sessions), and **farm** (omp: process per isolated worktree, patched
back). mini lands on **roster over a two-level tree**, sitting on the promoted
registry: the object a subagent is *is* the object `job` already models, feature
2 needs the durable lineage only the store can give, and §5.6 caps the tree at
parent and child so the lineage is a pair of columns rather than a recursion.

## 3. Per-harness profiles

### 3.1 zero — a session tree with durable lineage (Go)

The closest existing answer to both features at once, and the most careful
about what must be persisted.

**N sessions in one process.** `internal/acp/agent.go:86` holds
`sessions map[string]*acpSession` behind `agentMu sync.Mutex`, and each session
carries its own `turnMu`: "concurrent session/prompt calls run one at a time so
they can't interleave history or clobber the single cancel slot"
(`agent.go:98-101`). `session/cancel` deliberately does *not* take `turnMu`, so
cancelling a turn stays responsive while a turn is held (`agent.go:459-462`).

**Lineage.** A child session row gets `SessionKindChild`, `ParentSessionID`,
`RootSessionID` (firstNonEmpty of the parent's root or its own id), `Depth`,
`AgentName`, `TaskID` and `SpawnedFromEventID` = the calling tool-use id
(`internal/sessions/exec_session.go:131-146`). The root is denormalised so
"everything under this run" is one indexed predicate rather than a walk. The
parent link is surfaced to the human as `parent=<id>` in
`mini sessions`' counterpart (`internal/cli/sessions.go:534`), and redacted in
search like any other identifier (`internal/search/search.go:267`).

**The launcher seam.** `MemberLauncher` turns a `MemberSpec` into a
`MemberHandle{ID, Wait}`; production wires two implementations (a direct
executor, and a daemon pool) and tests inject a fake, "which means the swarm
core has no compile-time dependency on either heavy subsystem"
(`member.go:41-46`). `FuncLauncher` runs the work in a goroutine and recovers:
"A panic in a member's Run must fail only that member, never crash the
orchestrator process" (`member.go:70-78`).

**Policy.** `MemberSpec` is fully resolved before it crosses the seam -
`Model string // resolved (never the "inherit" sentinel)` (`member.go:23`) - so
no launcher can guess differently about what "inherit" meant. Permission mode
and model are copied down from the orchestrator for the reason in §2.4.

**Shutdown, carefully.** Lifecycle work is admitted through a counted barrier:
`beginLifecycleAdmission` hands back a release func Close waits for, and the
comment records the deadlock that motivated the shape - "Close needs the write
lock before it can cancel, so a launcher that blocks in Launch until its context
is cancelled would deadlock... Holding the [admission lock across Launch]"
(`lifecycle.go:38-49`). Waits on children are bounded by
`defaultHandoffStopTimeout = 30 * time.Second` (`team.go:22`), used as
"without letting a cancellation-insensitive member wedge a model tool forever",
and when a cancel and a completion become ready together the completed barrier
wins, because "a stopped source can still commit safely"
(`lifecycle.go:345-374`).

**Leases.** Where mini's store note says "No flock/lease machinery"
(`session/store.go:192`), zero does hold one, and its rationale transfers
almost verbatim: a session holds no lock between writes, so "nothing told
`zero sessions prune` in another terminal that a TUI, an exec run or an editor
still had the session open, and an idle open session looked exactly like an
abandoned one" (`internal/sessions/lease.go:23-28`). Hold "never waits and never
fails its caller" - the cost of a missing lease is that prune cannot see you,
which only matters for reads.

### 3.2 crush — detached subagents as background tasks (Go, same interpreter)

crush's `agent_dispatch` tool is mini's feature 1 almost exactly, and it was
built by somebody with the same instinct about jobs: "launches a subagent that
runs detached from this tool call. The tool returns as soon as the subagent
starts; the result is delivered later as a message into the parent session"
(`internal/agent/agent_dispatch.go:378-380`).

- **Detachment is `context.WithCancel(context.Background())`** on the claim
  (`agent_dispatch.go:207`), the same line mini's `Manager.background()`
  (`job/local.go:518`) reaches, for the same reason: "a subagent outlives the
  turn that started it and is stopped only through stop".
- **Subagents get the bash promotion rule.** `backgroundAfter` is "how long a
  blocking subagent runs before it is moved to the background. It mirrors the
  bash tool's threshold" (`coordinator.go:184-187`). One mechanism, two
  consumers - exactly docs/jobs-research.md §4's argument.
- **Generations.** `gen` numbers runs so "a run that is slow to unwind cannot
  mark a newer run as finished" (`agent_dispatch.go:157-160`), which matters
  because crush's subagents are *reopenable* - `agent_send` resumes a stopped
  one with its work in context.
- **Label claims are race-closed on purpose.** "Checking the label and
  registering the entry happen under one lock, so two parallel dispatches cannot
  both take it" (`agent_dispatch.go:433-437`), and naming happens *last*:
  "Named last, so a refused dispatch does not use up a first name"
  (`agent_dispatch.go:431`).
- **Cost rollup** to the parent, incrementally (`rolledUpCost`, §2.7).
- **Restart reconciliation** reads the parent's own messages for dispatches that
  never reported and writes a synthetic failed report, because "without this the
  parent would wait forever on a report that is never coming". It runs once per
  session per process, **only while the session is idle**, "so the report lands
  between turns rather than in the middle of one"
  (`agent_dispatch_status.go:196-227`).
- **Busy accounting is a refcount, not a flag**: `subSessions map[string]int`
  exists "so the busy check sees subagents the main agent is not running itself"
  (`coordinator.go:191-194`), and `settleMu` serializes transcript repair "so
  two readers cannot both settle one orphaned call" (`coordinator.go:196-197`).
- **UI.** The report renders as a *tool item* on the same gutter as tool calls,
  because "a subagent finishing is the same kind of event as a tool returning,
  and the transcript stays legible when every non-prose block shares one shape"
  (`internal/ui/chat/subagent.go:22-27`), and its id carries an
  `atomic.Int64` sequence "even when two subagents share a label across
  sessions" (`subagent.go:17-19`).
- **Model sharing.** One `models` value serves every agent, `rebuildMu`
  serializes rebuilds, `awsRefresh` is a `singleflight.Group` that "shares one
  AWS SSO login among requests that need it", and per-dispatch model overrides
  are cached in `overrideModels` (`coordinator.go:160-177`).

### 3.3 qwen-code — caps, slots, and depth that fails closed (TS)

The most paranoid (i.e. correct) treatment of the nesting question.

- Two-tier concurrency: 10 background agents globally
  (`background-tasks.ts:54`) **and** a per-model cap, both checked by
  `assertCanStartBackgroundAgent(model)` (`:649-672`), with reservations and
  separate background/foreground wait queues and an occupancy getter "so a
  caller can render (`claimed/cap`) rather than only queue depth when a launch is
  blocked behind a running agent, which is the common case the queue-depth text
  alone cannot describe" (`:829-838`). Terminal entries are retained and
  bounded: `MAX_RETAINED_TERMINAL_AGENTS = 32` (`:152`).
- The refusal names the remedy - "maximum concurrent background agents (10)
  reached. Stop an existing agent first." (`:657-661`) - which is independently
  the rule mini's `ErrCap` states (docs/jobs-research.md §4, "the error that
  carries it has to name the remedy").
- Depth: `DEFAULT_MAX_SUBAGENT_DEPTH = 5`, ceiling 100 (`config.ts:1932-1934`),
  and a **corrupt persisted depth fails closed to the limit** rather than open
  (`agents/agent-transcript.ts:378-410`), with the depth restored on resume
  "so a restart-recovered agent retains the nesting budget it had when it was
  created" (`background-agent-resume.ts:638,1488`).
- Forks never spawn, enforced at runtime via an `AsyncLocalStorage` marker
  because tool-stripping would break byte-identical cache parity with the
  parent (`fork-subagent.ts:44-58`), and a detached fork is turn-capped at 200
  because "an unbounded reasoning loop burns tokens silently" (`:41-43`).
- Approvals from a detached child **bubble** to the parent's UI, because "a
  detached fork has no inline UI, so 'default' would auto-deny them"
  (`fork-subagent.ts:34-36`), and on cancel "Reject parked approvals BEFORE
  aborting. Order matters" (`background-tasks.ts:1119-1127`).
- Its registry entry is `kind: 'agent'` (`background-tasks.ts:303`) alongside
  shells and monitors, with `notified` and `outputOffset` for push delivery -
  the same shape as `jobs` + `job_events.delivered_at`.

### 3.4 oh-my-pi — isolation as a platform concern (Rust)

omp does not solve parallel sessions by sharing a process; it solves them by
making the *filesystem* cheap to duplicate. `pi-iso` is a cross-platform PAL
giving "a writable 'merged' view of a read-only 'lower' tree without paying for
a deep copy", with `clonefile(2)` on macOS, kernel overlay (then fuse-overlayfs)
on Linux, ProjFS on Windows, and `git worktree`/recursive copy as the portable
fallback; every backend can also surface the workload's changes as a
`git diff` "byte-identical to what `git apply` consumes downstream"
(`crates/pi-iso/src/lib.rs:1-19`). robomp applies it as one worktree per issue
with a persistent `session_dir` per workspace and tools "scoped to the worktree"
(`AGENTS.md:15-17`).

Its **Agent Hub** (`docs/agent-hub.md`) is the most developed answer to the
fan-in problem feature 2 has: one roster for the subagents of the current
session with status/identity/**parent**/unread count, resolved model, age, task,
cost, active time, request and tool-call counts and tokens; a header
aggregating across agents; `t` toggling a flat roster and a **parent/child
tree**; an inspector with parent and child lineage, output and patch paths and
isolated-worktree branch metadata; steering, revive and kill; `parked` as a
status for children recovered from persisted artifacts on resume; and missing
metrics rendered as `usage —` "rather than an estimate".

### 3.5 Corrections to the first draft

The draft of §5 was written before this survey. Eight things it said are wrong
or missing, and they are the reason the survey was worth doing:

1. It treated the model client as a non-issue ("a throughput question with no
   measurement behind it yet"). qwen built **per-model slot accounting with
   reservations and queues**, and crush shares one model registry with
   singleflight on auth work. On a one-GPU box this is the actual constraint on
   how many sessions may be *querying* at once, and it is a prerequisite
   because a subagent multiplies queries without adding capacity.
2. It had no answer to "what working directory does a subagent get". omp's
   existence proves the question is not hypothetical.
3. It had no recursion rule. Every surveyed harness with subagents has one, and
   the interesting variance is *where* it is enforced (tool list, async frame,
   runtime predicate, persisted depth that fails closed).
4. It had no cost rollup, which makes mini's `cost_limit` decorative the moment
   a subagent exists.
5. It claimed the concurrency cap was settled by `DefaultMaxJobs = 8`. That
   number is right for jobs and wrong for agents: little-coder's is a *total
   tree budget* divided across waves and **serial by default**, and qwen's cap
   is two-level. A model that wants 12 parallel subagents on one GPU wants them
   queued, not refused, and certainly not concurrent.
6. It said nothing about turn serialization, and mini's `Loop.Running()` is
   **advisory only** - the UI checks it to grey out buttons
   (`ui/fyneui.go:560`), but `Loop.Run` itself happily lets a second caller in,
   where both write `l.Messages` and fight over `l.cancelTurn`. zero's
   `turnMu` and crush's `subSessions` refcount exist for exactly this.
7. It proposed nothing about resume safety, and mini has a live bug waiting:
   `findResumable` with no prefix takes `store.List(project, false, 1)` - the
   newest session in the project by `updated_at` (`cmd/mini/main.go:691`, ordered `updated_at DESC` at `session/store.go:568`).
   A finished subagent updates more recently than the parent that spawned it in
   that same directory, so `mini -r` would resume **the subagent's transcript
   instead of the human's**. zero's `IsResumableKind` refusal is the fix, and it
   requires the lineage column §5 adds.
8. It was written as though the design were settled and shipped ("Status:
   implemented"). It is not.

### 3.6 Rulings against the survey

Three of §5's decisions go against what the surveyed harnesses converge on. They
were ruled after this document's design draft, and the dissent is kept intact
here rather than summarized away, because the survey's reasons are good reasons
and the next reader is owed them.

1. **Nesting.** The unanimous surveyed answer is a depth number, enforced twice
   so the layers cannot drift, over a persisted value that fails closed: qwen's
   `DEFAULT_MAX_SUBAGENT_DEPTH = 5` with a hard ceiling of 100
   (`config/config.ts:1932-1934`), the runtime backstop mirroring the tool-hiding
   predicate (`tools/agent/agent.ts:2795-2805`), and a corrupt stored depth
   treated as *at* the limit (`agents/agent-transcript.ts:378-410`).
   **Ruled:** children never spawn, enforced by not telling them the tool exists
   - in the request body and in the prompt's own tools listing (§5.6).
   **What the ruling buys:** the tree is two levels by construction, so `depth`,
   its persistence, its restore-on-resume and its fail-closed parsing all leave
   the schema (§5.3). **What it costs:** the model cannot be told "no" and learn
   to stop, because it never asked; if it *infers* the capability from training
   data it will hallucinate a call rather than hit a documented refusal. The
   mitigating fact is that this path already exists and is tested: the parser's
   name check (`model/actions.go:101-105`) turns an unadvertised tool into
   `Unknown tool 'x'.`, which routes through the same
   `format_error_template` the harness uses for malformed arguments, and
   `actions_test.go:108` asserts it against a foreign harness's tool name
   (`shell_start`). So the failure is legible to the model, not a mystery -
   which is the property §5.6's third consumer has to preserve rather than
   accidentally break.

2. **Concurrency.** The surveyed answer is layered: a global cap *and* a per-model
   cap with reservations and separate wait queues (`background-tasks.ts:649-672`),
   occupancy rendered as `claimed/cap` because queue depth alone cannot describe
   the common blocked case (`:829-838`), a shared model registry with
   `singleflight` on the auth work behind it (`coordinator.go:165-177`), or a cap
   reinterpreted as a *total tree budget* divided into lead/waves/reserve and run
   serially by default (`budget.ts:1-24`).
   **Ruled:** one global knob - maximum in-flight chat completion requests - and
   no other limits (§5.7). **What the ruling buys:** one number a user can reason
   about, no per-parent accounting to get wrong, and no cap error a model can
   misread as a task failure. **What it costs:** a saturated box cannot be
   attributed - the human sees four sessions crawl and cannot tell which one
   spawned the twelfth subagent, and the parent that over-fans-out is punished by
   its own latency rather than refused. **Accepted:** starvation is a fact of
   local-model life, and the answer ruled is human pause/kill controls per
   session (§7 step 7) rather than a fairness policy - which is the better
   instrument anyway, since a reserved slot is GPU capacity held by a session
   that may not be using it (§5.7).

3. **Workspace isolation.** omp treats it as a platform concern worth a
   cross-backend PAL, and robomp names the worktree the isolation boundary
   (§3.4). **Ruled:** none for now (§5.9). **What it costs:** parallel writers in
   one tree corrupt each other's view of the repository. The ruling is defensible
   because feature 2 does not touch it and read-mostly subagents mostly do not
   either - but it is deferred, not resolved, and §5.9 says so at the point where
   someone will decide to spawn a writing subagent.

### 3.7 Asking the human from outside the loop

The seam §9.4's queue and §5.5's bubbling both lead to: a session needs something
from a person, and it is not in a position to use its normal prompt path - it is a
child, or a background job, or a resumed run nobody has typed at yet. Four
harnesses have solved this and they split into two camps.

**qwen-code: bridge it to the nearest ancestor that can answer.** An approval
request is an event carrying `respond` - literally a callback the requester
closes over (`AgentApprovalRequestEvent`, `background-tasks.ts:240-258`) - plus a
`subagentId` that says which descendant is waiting. The comment on that field is
the load-bearing one: the bridge caller **declares** it, because "the runtime id
and the registry agentId use different suffixes, so comparing them cannot
distinguish own from nested." Attribution cannot be derived; it has to be carried.

The interesting part is what the callback *isn't*. The machinery is in answering
"who can hear this?": `findBackgroundedAncestorAgentId` walks the lineage links to
the nearest backgrounded, still-running ancestor (`agent.ts:501-520`), because "a
nested foreground agent has no inline UI. Its scheduler's TOOL_WAITING_APPROVAL
fires on the invocation's own emitter, which nothing bridges - the call would wait
forever." Approvals get parked "exactly where the ancestor's own approvals go," so
one dialog answers a whole tree. Three refinements, each a scar:

- **No ancestor, no bridge.** A top-level foreground launch "keeps the inline
  confirmation path unchanged" - the fallback is a different mechanism, not a hang.
- **Double answers are deduped** by a per-call `responded` guard, because a dialog
  and an inline path can both be live.
- **The bridge is skipped when the ancestor auto-denies**
  (`getShouldAvoidPermissionPrompts`),
  since under that ancestor "no TOOL_WAITING_APPROVAL can fire and the subscription
  would be dead."
- Cycle protection comes from a visited set rather than a hop budget, because depth
  is configurable up to 100.

**oh-my-pi: do not bridge. Refuse, and make the spawn the boundary.** Flatly the
other answer (`docs/approval-mode.md`): "Subagents run headless with
`tools.approvalMode: yolo` so ordinary tier-based prompts do not stall them. **The
parent `task` approval is the authorization boundary.** Per-tool policies still use
the normal resolver: user `deny` remains absolute, and any call that resolves to
`prompt` rejects because a headless subagent cannot satisfy it" (:216). And the
general rule behind it: "Without an interactive UI (print mode, headless
subagents, the Cursor exec bridge) the call is refused, like any other prompt with
nobody to answer it" (:63).

omp also puts a **floor under yolo inheritance**: stealing the user's foreground
must be asked for "in every mode", and the mode that makes subagents headless
deliberately cannot grant it, "because the default `yolo` would otherwise let every
headless subagent take the user's foreground" (:130). Headlessness is a convenience
for ordinary prompts, not a licence.

**zero: inherit, never widen, and resolve at the seam.** A member's
`PermissionMode` is empty to mean "inherit the orchestrator's mode (never
widened)" (`swarm/definition.go:110`), and the spec that crosses the launcher seam
carries a resolved model "never the `inherit` sentinel" (`member.go:23`) - the same
resolve-before-crossing discipline §5.1 cites for authority. Its subagent prompt is
also the clearest statement of §9.7's identity paragraph in the survey: "You start
with zero context - the briefing below is all you know."

**crush** sidesteps the question by construction: subagents are dispatched into a
read-only or full access tier chosen at spawn time (`readOnlyParent`,
`resolveSubagent`, `agent_dispatch.go:383-402`), so the capability that would need
asking for is largely not offered, and what is offered needs no prompt. That is
omp's posture with the tier chosen per dispatch instead of per mode.

## 4. What mini already proved

Worth recording because it is surprising and because it decided the shape of the
work: the loop, the interpreter, the registry and the store were already
concurrency-clean. A probe running four sessions at once in one process -
different working directories, one shared `*session.Store`, each with its own
`Loop`, `env.Local` and `job.Manager`, writing files into its own repository and
reading them back - passes under `-race` with no changes to any of those
packages. Three sessions each starting a real background job, and each woken by
its own job's ending and only its own, likewise.

The reasons are structural rather than lucky:

- `agent.Loop` keeps its state behind one `sync.Mutex` on the value and takes
  its collaborators (`Cfg`, `Model`, `Env`, `Recorder`, `Jobs`) as fields rather
  than reaching for anything global. `agent` does not import `session`, which
  the `Recorder` comment already names as the reason storage can be dropped or
  replaced - the same seam zero uses for `MemberLauncher`.
- `env.Local` is stateless per call: a fresh `interp.Runner` every `Execute`
  with `interp.Dir(dir)` from the argument (`env/local.go:157`), so `cd` in one
  session cannot move another, and mini never calls `os.Chdir` anywhere.
- `job.Manager` is one per session and every registry query is scoped by
  `session_id`, right down to the composite `PRIMARY KEY (session_id, id)` on
  `jobs` that the first live run of two sessions forced into existence when it
  collided on two first jobs both numbered `j1`.
- `session.Open` was already written for many writers - WAL,
  `busy_timeout(30000)`, `_txlock=immediate` (`store.go:155-157`) - and the one
  transaction in the package (`turns.go:184`) does no I/O inside itself, so
  `SetMaxOpenConns(1)` cannot interleave with a goroutine waiting on anything.

So this was never "make the core thread-safe". It is "remove the six
one-per-process assumptions in the wiring", plus the policy the core cannot
invent for itself: what lineage means, which sessions may be resumed, whose
authority a child carries, and how many requests may be in flight at once.

---

## 5. The design: a Process, and N sessions inside it

The split follows the existing grain of the code rather than inventing a layer.
Things that are genuinely singular go in `host.Process`; everything that is
per-conversation goes in `host.Session`, built by `Process.Open`.

```
host.Process                one per mini process
  Store                     the shared SQLite handle
  InitEnv                   the global .env, applied exactly once
  Gate                      the bound on in-flight chat completions (§5.7)
  TrajDir                   where trajectory files go by default
  Open(Spec) -> *Session    callable any number of times, concurrently
  Sessions()                the live set, for a UI to enumerate
  Close()                   reap every manager's jobs, then close the store

host.Session                one per conversation - top-level, resumed, or subagent
  Cfg, Model, Env, Sess, Jobs, Loop   the six things miniRun already held
  Run(ctx, task)            synchronous, single-flight; panics are fatal
  Go(ctx, task)             asynchronous, for anything needing a job lifecycle
  Wait()                    the result Go's run produced
  CancelTurn / Quit / Close this session only, never a sibling
```

### The fourteen settled decisions

**1. Assembly takes a merged config, not flags.** `Spec.Config` is
`map[string]any`, already resolved. `cmd/mini` keeps owning flags, `-c` specs
and the wizard, because those are how a *human* says what they want; the host
owns what happens with the answer. This is what makes a subagent possible at all
- it has no argv - and it is zero's `MemberSpec` discipline: **resolve before the
seam, never pass the word "inherit" through it** (`member.go:23`).

**2. `host` does not own the front end.** `Run` is synchronous because both
front ends call `Loop.Run` inline today and stream into it via `Hooks`; `Go`
exists for callers that need a job-shaped lifecycle. Choosing one would have
meant rewriting either the GUI or the loop's contract, and the contract is what
the tests are built on.

**3. Lineage is durable.** The `sessions` table gains `parent_id`, `root_id` and
`kind` (`top` / `subagent`), matching zero's shape (§3.1) because every later
question - what may be resumed, whose cost is this, what does the UI nest, what
does `mini sessions` list - is one indexed predicate with those columns and a
transcript walk without them. `ADD COLUMN ... NOT NULL DEFAULT` is not a
breaking change, so it does not yet force the `PRAGMA user_version` decision
`session/store.go:34` defers. `jobs` already has `parent_id` and `tcno`; the
child session gets the same pair of links, so a job and a session can find each
other from either end - which is crush's "sub-session ID derives from the bare
tool call ID so the UI can walk back from a child-session event to this tool's
chat item" (`agent_dispatch.go:426-429`) done with two columns instead of an id
convention.

`root_id` is the **top-level ancestor's own id, and a top-level session is its
own root** - zero's `firstNonEmpty(parent.RootSessionID, parent.SessionID)`
(`internal/sessions/exec_session.go:142`). That is the difference between
"everything in this run" being one indexed `WHERE root_id = ?` and a recursive
walk with an `OR id = ?` clause that somebody eventually forgets, and it is what
makes §5.11's subtree deletion a single query.

There is deliberately **no `depth` column.** zero and qwen both persist it
because their trees nest to arbitrary depth; §5.6 makes mini's exactly two
levels by construction, so `kind` already answers every question depth would
have been asked - and a column nobody can set to a second value is a column
that only drifts.

**4. A child session is not resumable by a human.** `store.List`, `Find` and
`findResumable` default to `kind = 'top'`; `mini sessions` shows `parent=` for
children the way zero does, and opening one explicitly is a *view*, never a
continuation. §3.5.7 is the bug this prevents, and it is preventable only by
this decision: `updated_at` ordering cannot distinguish a subagent from the
conversation the human meant.

**5. Authority never widens downward.** A subagent inherits the parent's
`mode`, `whitelist_actions` and config ceiling; `Open` refuses a spec that asks
for more. Because `confirm` requires a human, and a detached child has no UI of
its own, the child's confirmations **bubble to the parent's front end** through
the existing `Hooks.BeforeExecute`, addressed by label - qwen's
`approvalMode: 'bubble'` (`fork-subagent.ts:34-36`) and the reason it exists
("a detached fork has no inline UI, so 'default' would auto-deny them"). With no
human attached, the child gets the same answer an unattended parent gets today:
refused, with the reason. No new capability, no widening, no silent auto-approve.

**Bubbling is only safe if the prompt says who is asking, and the name is the
parent's to give.** The spawning tool therefore takes a short descriptive
**name** as a parameter - chosen by the model, saved in the database, and used
for every human-facing interaction with that subagent. Session UUIDs are right
for the store and useless in a dialog: a human deciding whether to allow
`rm -rf build/` in the next three seconds cannot compare
`01a1e247-7bf6-7bce-9241-dd22ca0dc497` against anything. So `ui.Question` gains
an origin carrying both - the id for any action the answer triggers, the name
for the one line the human reads - and the confirm card in both front ends
renders it (`ui/ui.go:24-38` has `Kind`, `Title`, `Actions`, `Cfg` and nothing
else today; the GUI's confirm panel paints exactly `q.Title` plus the command
lines, `ui/fyneview.go:1389`). Without that field, bubbling is a regression in
the only property `confirm` mode exists to provide: the human approving a
subagent's command while reading it as their own.

The name lands in the **existing `title` column**, which needs no schema change
to hold it: `title` is already written first-write-wins, backfilled from the
task only `while sessions.title is still empty`
(`session/turns.go:142,155` - `CASE WHEN title = '' THEN ? ELSE title END`).
An explicitly named child is therefore immune to the backfill by construction,
and the one column that already means "what a human would call this session" is
doing double duty. It is also what `mini sessions` already prints
(`cmd/mini/sessions.go:95`), so the name reaches the CLI listing for free.

**The name is unique within its top-level session**, and it is held for as long
as the child is not done - which §5.10 defines as *after* the child's own jobs
end, not merely after its loop submits - §5.12 is what makes a waiting child a
not-done child. Holding the name costs the parent a label; it never costs the
parent its turn, because a waiting child does not block the conversation that
made it. The parent goes on working and simply finds the wake has not come yet,
which is the truth of the situation rather than a delay of it. So the namespace
is one `root_id`, the tree is flat by construction, and a name frees up when the
work it describes has actually left the GPU rather than when the model stopped
talking about it.
`Open` refuses a collision with the remedy in the message - crush's exact
wording, "pick another label or stop it first" (`agent_dispatch.go:440`) - and
the same rule mini's job cap already follows (`job/job.go:44-45`).

The liveness half of that rule is what makes it workable rather than
exasperating. A parent retrying a failed subagent wants the name back, and gets
it; a parent that backgrounded a build and gave it a name cannot start a second
run under that same name while the first is still burning, which is exactly the
ambiguity the name exists to prevent - two live things called "quantise 70b" in
one prompt to a human being asked to approve something.

The job id stays the machine handle and the name the human one; only the
first has to be unique for all time, and only the second has to be
*understandable* in three seconds.

**6. Subagents cannot spawn subagents, and the mechanism is visibility rather
than a depth number.** The spawn tool is not advertised to a child at all: it is
absent from the `tools` array its requests carry, and absent from the tools
listing its system prompt renders. A tool a model was never told about is not a
tool it has to be refused, so there is no retry loop against a denial it could
not have anticipated.

The consequence for the plumbing is the part worth writing down, and it is
bigger than "generate the prompt": **the tool list is written in three places
today, and all three have to derive from one per-session set.**

1. The request body: `model/sushi.go:306` splices
   `[]any{BASH_TOOL, JOBS_TOOL, JOB_KILL_TOOL}` into every query, so the
   advertised set is a property of the client rather than of the session.
2. The prompt: `config/configs/mini.yaml` names tools in prose - line 60 tells
   the model about `job_kill`, and `bash` appears seven times in the
   `system_template` body - so hiding a tool from the array leaves it in the
   instructions, which is the half the ruling specifically forbids.
3. The parser: `model/actions.go:101-105` validates the incoming tool name
   against a hardcoded `case ToolBash, ToolJobs, ToolJobKill:` and reports
   anything else as `Unknown tool '<name>'.`

Point 3 is the one that turns a tidiness argument into a correctness one: an
advertised tool the parser does not know is a tool that cannot be used, so
adding a spawn tool for top-level sessions without touching the switch would
produce a session that was told to call something and then refused for calling
it. Conversely a hidden-but-still-parseable tool is exactly the inconsistency
the third consumer exists to prevent. One set, three renderings.

The codebase has already settled this argument once for a number:
`Loop.TemplateVars` interpolates `view_lines`/`view_chars` into the prompt
rather than retyping them, on the grounds that "a number written down twice is a
number that drifts" (`agent/agent.go:942`) - after the shipped prompt advertised
a 200-line reading habit through a 100-line window. Same failure, same fix, and
the subagent rule is what makes it necessary rather than merely desirable.

This supersedes the depth bound the survey recommended (§3.3, §3.6): with no
child spawning, the tree is two levels by construction.

**7. Concurrency is one global knob: the number of in-flight chat completion
requests.** No per-parent cap on subagents, no per-model slot accounting, no
queue-depth reporting, no divided tree budget. The bound is process-wide and
lives in the model layer, admitting `Query` and `Summarize` alike, so a
subagent's request competes for the same slots as its parent's and no caller can
forget to consult it. That unskippability is the argument for the model layer,
and it settles what §9 used to leave open.

There is exactly one choke point to put it in, which is convenient: every
`chat/completions` POST goes through `Sushi.attempt` (`model/sushi.go:350`),
reached from `retryStream` (`model/sushi.go:258`), which is the only thing both `Query`
(`:165`) and `Summarize` (`:214`) call. So the compaction side-query is bounded
by the same knob as a turn without either path knowing about the other, which is
what makes "one global knob" a true statement rather than a hope.

And the gate belongs at `attempt`, **not** at `retryStream`. Retries back off
exponentially with a 4s floor and a 60s cap (`:119`, documented at `:72`), so a
slot taken for the duration of the retry loop would be held through minutes of
sleeping -
bounding how long a request may *wait to exist* rather than how much work the
GPU is doing, and starving sessions behind it for no reason. One slot per HTTP
attempt means a stalled request releases its place while it backs off, which is
the only reading of "in-flight requests" that costs what it says.

**A slot is held for the entire request and response, streaming included.** The
knob therefore bounds GPU occupancy, which is the resource that actually hurts,
and not the number of sockets in flight - and the honest name for it is
something like `model.max_concurrent_requests` with the stream semantics stated
in the config comment, because a reader who sees "requests" may otherwise expect
a request to be cheap. The consequence is real: a child running a 40-minute
reasoning trace holds its slot for 40 minutes, and everything queued behind it
waits that long. That is accepted for the same reason starvation
is: the mitigation is the human pausing or killing a session, not releasing the
slot early and letting the box oversubscribe itself. It stays
consistent with the gate sitting at `attempt` rather than `retryStream`: one
slot spans one HTTP request and the stream it opens, and is handed back while
the client sleeps through a backoff before trying again.

The bound **blocks rather than refuses.** A refusal inside a turn arrives at the
model as an error it did not cause and cannot fix, whereas waiting costs only
wall time on a box where the work genuinely is queued. Slots are held for the
duration of a *stream*, which on a local server is minutes per request, so this
knob is a statement about GPU occupancy and not about connection count - which
is also why one number is honest here where the survey found two-tier caps
necessary (qwen's global 10 *and* a per-model cap, `background-tasks.ts:649-672`):
mini serves one model from one box, so the two collapse.

Two consequences worth stating rather than discovering. Agent-kind jobs are
exempt from `job.DefaultMaxJobs`, because that cap exists to stop a model
"multiplying its own mistakes" with GPU-heavy background runs
(`job/job.go:42-45`) and an agent job is not a run in that sense - it holds no
pid and needs no stopper (`job/job.go:9-10`). And with no per-child limit, the
only thing a parent can exhaust is the shared bound its own work competes
within, so an over-eager model degrades its own conversation instead of being
refused. That is the intended failure mode; §3.6.2 records what it costs.

**The bound is one number, default 4, and it is stored rather than only
configured.** Persisting it in the settings table - the same place the thinking
toggle lives - is the right home because it is machine state about this box
rather than run configuration about this invocation: scripts and `-c` overrides
must keep the config file's meaning, and nobody wants `mini -p` quietly
rewriting their config (the reasoning already written down at `ui/prefs.go:12-20`
for the two existing keys). Precedence follows specificity, mirroring how
`model.DiscoverContextWindow` resolves a window and logs which of the three
answered: an explicit config value for this run wins, then the stored preference,
then the default - and the key is deliberately *absent* from the embedded
`mini.yaml`, because a shipped default sitting in the file would outrank the
stored choice forever and the setting would be a write-only column. A stored
value that does not parse, or is not positive, is not an opinion: it falls
through rather than closing the gate.

Holding the slot inside `Sushi.attempt` turned out to be free of the awkwardness
this section anticipated. `attempt` reads the entire SSE body and closes it
before returning (`model/sushi.go:374`), so acquire-and-release around that
call *is* the whole request and response, stream included, with nothing to track
past the function boundary.

**Starvation is accepted, on purpose.** A fan-out can therefore fill the gate
with a parent's own children and leave the parent queued behind them - including
behind the step that would deliver their reports. Nothing deadlocks, because
children terminate and release, but a session can stall for a long time. That
is ruled a fact of life for local models rather than a problem to solve with
fairness accounting, and the mitigation is placed where it belongs: the human,
with **pause and kill controls per session**, which is feature 2's UI work
(§7 step 7) and is a better instrument than any reservation policy - a
reserved slot per session would let a stalled session hold GPU capacity it is
not using, which is the opposite of what the knob is for. Two things this
ruling still owes, so that waiting is at least legible: the gate's wait must be
selectable on `ctx` (a quit that hangs behind a queued request is a bug, and
zero documents the same trap, `lifecycle.go:38-49`), and a parked request
must be surfaced, because "a stalled window with no explanation is
indistinguishable from a crash" (`cmd/mini/main.go:348-350`). This draft proposed
reusing the existing `Model.OnRetry` seam for it; that turned out to be a bad
idea worth recording, because `OnRetry`'s signature - attempt, max, error, wait -
describes a request that *failed and is being tried again*, and a slot wait is
neither a failure nor a retry. It has its own hook now, `Sushi.OnGateWait`,
carrying occupancy rather than an error.

**8. Cost rolls up for accounting, and the two numbers are different.** A
subagent's spend is reported as part of its parent's total, and it does **not**
count against the parent's `cost_limit` or `step_limit`: those limits bound the
session's own conversation, and a fan-out must not be able to stop the parent
mid-task on money the parent never directly spent. The split is only honest if
the UI keeps them apart too - a footer reading `$4.10` while the limit is `3`
and the session's own spend is `$0.40` is a lie of the same size in the other
direction, so both numbers are shown, labelled, wherever the total appears.

This is where crush's design and mini's part company, and mini gets the better
of it. crush *mutates* the parent's number and so needs `rolledUpCost` to
remember how much it has already folded in, because "the child's own total is
cumulative across every turn" (`agent_dispatch.go:173-176`) - a per-run
incremental accumulator whose whole purpose is avoiding a double count.
mini's store can make the tree total a **derived query** instead: with
`root_id` on every row, inclusive cost is
`SELECT sum(cost), sum(n_calls) FROM sessions WHERE root_id = ?`, indexed by the
column §5.3 already adds. Nothing is accumulated, so there is nothing to
double-count, nothing to persist on the parent, no ordering to get wrong between
a child finishing and the parent's ledger being written, and a crash between the
two leaves an answer that is still correct. It also sidesteps a hazard the
naive version walks straight into: `Loop.Cost` and `Loop.NCalls` are plain
fields written only from the agent goroutine, and `Snapshot`'s own comment says
reading them from elsewhere "races with the agent goroutine"
(`agent/agent.go:807,1019,1150,1179`). A rollup that added into `l.Cost` from
a child's watcher would be a data race the parallel tests here would catch -
and the derived query never touches them.

One consequence to keep visible rather than discover: because limits count own
spend only, `cost_limit` bounds a *session*, not a *run*. A model spending $40
through twelve children will not be stopped by a parent configured with `3`.
That is the ruling, and the honest place to say so is the limit's own
refusal message.

**9. No workspace isolation, by ruling.** A subagent runs in its parent's
`env.Local`, in the same directory, against the same files.

The survey's strongest counter-example is omp, which built an entire
copy-on-write PAL for this (`crates/pi-iso/src/lib.rs:1-19`: APFS `clonefile`,
Linux overlayfs, Windows ProjFS, `git worktree` as the portable fallback) and
still settles on "per-issue isolation is the git worktree" (`AGENTS.md:114`) -
and omp is running many agents *writing the same tree*, which is precisely the
case this ruling leaves unprotected. What makes it affordable is that zero,
crush and qwen all share the tree too, and the reason it is tolerable for them
is that their subagents are read-mostly: crush gates dispatches toward a
read-only access tier rather than isolating them (`agent_dispatch.go:383-402`).

So the risk is named rather than removed: two concurrent sessions, or a parent
and a child, editing one checkout see each other's uncommitted changes, and
`git status` in one is not a statement about that one. Feature 2 is unaffected -
different repositories are isolated by definition, which is the asymmetry that
makes this the right thing to defer: the prerequisite does not depend on it, and
only some future, write-heavy use of feature 1 will.

**10. Endings are reported, including the ones nobody witnessed.** A bash job's
end is a process exit; an agent job's end is a loop returning, so it needs no
stopper and `job`'s registry is already written to tolerate a kind with none
(`job/job.go:416-10`). On restart, `Sweep` marks it and the host writes the
firing *itself*, with text that says what happened and what is still recoverable
- the shape crush settled on: *"Interrupted: mini exited while this subagent was
running. Its session is kept; ... resumes it with its work in context."*
(`agent_dispatch_status.go:218-225`). Delivery runs at open, once per session,
and only while idle, "so the report lands between turns rather than in the
middle of one" (`agent_dispatch_status.go:200-202`). mini's `job_events` with
`delivered_at IS NULL` already makes this durable, where crush has to
reconstruct it from the parent's messages - a genuine advantage of the registry
being the source of truth - and the reason §4's "the store, not the transcript"
rule is load-bearing rather than stylistic.

**The report is delivered when the child submits, even if the child left jobs
burning.** The row stays `running`, because a process this session started is
still on the box and saying otherwise would be a lie - but nothing waits on it,
and the parent is told immediately, with the residue named: *submitted; it left
two jobs running, `j3` (training, log at ...) and `j7` (server, ...).*

An earlier draft of this section gated delivery on the child's job count
reaching zero, and that was the wrong instinct: it made the harness absorb, with
an automatic wait, a mistake that belongs to the agent. mini already assigns the
duty. The bash tool's own description ends *"end it yourself with `job_kill`
when you are done with it. A job outlives a turn, never a session."*
(`model/model.go:224`). An agent that started a watcher and yielded its
result without ending or declaring it has forgotten it was still doing
something, and what a forgotten instruction needs is visibility and a human, not
a mechanism that quietly extends the deadline - especially when the forgotten
job may be a server that never exits, which makes "eventually" a rhetorical
term rather than a promise. Blocking a parent on its child's oversight converts
one agent's mistake into another agent's stall.

**There is one event, not two.** An earlier draft of this section had the agent
job deliver early and finish late, and that treated a submission as an ending,
which §5.12 rules out: a no-tool-call turn while a job may still report is not
the child having nothing left to do - the job's result is exactly what it is
waiting for, and when it lands the child has work again. So the report is the
step at which the child had nothing to do **and nothing that might still speak
up**, and the agent row goes terminal at that same moment. One event, and the
report cannot be older than the state that produced it.

The dev-server objection that motivated early delivery was sound but aimed at
the wrong mechanism. Waiting is not a hang, because the wait has an ending the
model does not have to guess at: `job_kill` is a terminal transition, so killing
the forgotten server writes a firing, the firing buys a step (`deliverOwed`,
`agent/agent.go:1111`), and the child wakes to find its own watcher gone and can
then genuinely finish. The escape hatch is the human the earlier ruling pointed
at (§5.7, §7 step 7), and reaching them costs a *step* rather than a rescue -
which works only because the thing being waited on is a row with an id in a
listing rather than a mystery process, the same reason §4 makes the registry the
source of truth.

What survives from that analysis is the plumbing: mini's state machine already
separates `finished` from `delivered` (`agent/agent.go:1127`), and `job_events`
already carries firings that are not exits - `monitor_id` and `reason`
(`session/jobs.go:399-400`), where `exit` is only the column's default. That is
precisely what lets a killed job wake a waiting child, so the two-stage
distinction was worth having even after the two-stage *delivery* was wrong.

The residue is also cheaper than it looks, which is why leaving it alone is
tenable. It costs **no gate slot** - slots belong to requests, and the child
stopped making them when it submitted (§5.7) - so a forgotten job does not
starve anybody's GPU time. It is a row in the registry, a held name (§5.5), a
running process, and an output file that keeps growing. The human's remedies are
the ones already ruled for starvation: the roster's per-session pause/kill
(§7 step 7) sees it, and closing the parent reaps it through the cascade
(§9.2). Nothing auto-kills a child's jobs at submission, because a child that
launches a training run and reports the job id is doing precisely what the
registry exists for, and **the harness cannot tell that case from
forgetfulness** - only the human, or the
report's own words, can. Which is why §9.7 rules that children are **guided to
have drained their jobs before reporting**, making the residue this section was
written to describe the exception rather than the expected shape of a subagent's
ending: the prompt does the work, and waiting is the backstop for the turns the
prompt did not reach.

So the duty belongs in the prompt rather than in the machinery: the `agent`
tool's directive to a child has to say that a job it starts is its to end or to
declare in its report, and the report format should have a place to declare it.
That is a prompt-contract requirement on step 6, not a new mechanism - and the
reason it is stated here rather than left for the prompt draft is that §5.6
makes the child's prompt a *generated* listing, so the sentence has to be added
deliberately or the child inherits a tools block and no obligation.

A child that is **killed** reaps its outstanding jobs first, through the
ordering in §9.2, so the forgotten case and the killed case differ in exactly one
respect: somebody chose one. The name frees when the row goes terminal, which the
child's own manager drives as its last job ends - `job.Run.Done()`
(`job/job.go:215`) and `Run.Wait(ctx)` (`:288`) are the watching primitives - and
since that watcher is now off the delivery path, the worst it can do by never
firing is hold a name, which a human can end.

**11. Removing a session removes its subtree, and garbage collection closes
what a crash leaves open.** This ruling went against this document's own
recommendation, which was `ON DELETE SET NULL` on `parent_id` so a parent's
deletion could not vaporise the audit trail of what its subagents did. The
counter-argument wins: a subagent transcript whose parent is gone is not
history anybody can read - it was one step inside a conversation that no longer
exists - and rows nothing can reach are the definition of the mess §5's lineage
columns were added to prevent. So `parent_id` carries `ON DELETE CASCADE`, and
the work moves to making the deletion *complete*.

The trap is that mini's transcript is not all in the database. `Store.Delete`
cascades the rows and then removes `os.RemoveAll(tcrBase/<uuid>)` - for the id
it was handed (`session/store.go:717,733`). Result files live outside the
database and their path is *derived from the row's id*
(`Session.tcrDir()`, `session/tcr.go:12`), so a cascade that deletes twelve
child rows silently strands twelve directories that nothing can name again: the
rows are gone, and the path is computed from the row. That is a permanent leak
of exactly the most expensive bytes mini keeps - every command's full output,
plus the background jobs' logs, since `JobPath` puts those in the same
directory (`session/jobs.go:156-158`).

So `Delete` collects its descendants **before** it deletes anything, and removes
each one's files and rows, then the parent's. `root_id` is what makes that one
query rather than a recursive walk, and it is why §5.3's top-level sessions
store their own id there: with the tree two levels deep,
`WHERE root_id = ?` is the whole subtree including the root.

Orphans still happen - a parent deleted by an older build, a crash between the
directory removal and the row delete, a hand-edited database - so a sweep
removes child sessions whose `parent_id` references a session that is not
there, along with their files. It runs where `job.Manager.Sweep` already runs,
at open and before anything can start (`job/job.go:420`), and it **reports what
it removed** rather than tidying quietly, which is the stance the job sweep
already takes about the thing mini cannot prove.

Two consequences, both ruled. `mini sessions rm` is now a much bigger hammer -
it deletes every subagent's transcript and output at once - so it should count
and name what it is about to remove before doing it. And **a child is removable
only with its parent, and only with its parent**: no `--children` flag, no
prefix that resolves to a subagent. The reasoning cuts in both directions, which
is why the answer is not a flag. Removing a child *before* its parent destroys
data the parent may still use - the transcript a later turn refers back to, the
output file a report points at, the child a follow-up would resume - and
removing one *after* is just garbage, which is precisely what the sweep already
collects. A knob that can only either lose data or tidy up is not a knob.

§5.4's `kind = 'top'` filter is the whole enforcement, since `rm` resolves
through `Store.Find` like `-r` does (`cmd/mini/sessions.go:53-68`): one filter,
two commands that must not be able to name a subagent. That is worth noting
because the resume restriction and the removal restriction look like separate
rules and are the same column doing the same job - subagent sessions are
history, not endpoints.
**12. A session is never finished.** It reaches a state where there is nothing
left to do *without a further user message*, and that is a different state from
being finished.

mini already says the first half out loud and then contradicts it eight lines
later. At the exit boundary the loop notes that "Ending a turn is the model
saying *it* has nothing to do, not that nothing remains to be done"
(`agent/agent.go:1105-1109`) - exactly right - and then: a *finished* undelivered
job buys a step (`:1111`), while a job that is merely still running gets a log
line and the run breaks anyway (`:1114-1118`). So today a session with a build
in flight reports `Submitted`, exits 0 (`cmd/mini/main.go:535`), and writes a
trajectory saying the task is done.

The rule: **a response without a tool call indicates nothing-left-to-do only when
no background job may still deliver.** If one may, there is work remaining, and
it is that job's result that will drive it. The state after a turn is therefore
two states, not one:

| | waiting on a human | waiting on a job |
|---|---|---|
| what will resume it | a message | a firing |
| who can end it | the human, by typing | the human or the model, by `job_kill` |
| is there work left | no | **yes** |
| should `exit_status` claim completion | no | no |

Calling the second column `Submitted` is the same lie as leaving a `running` row
after a crash - and §4 built the whole job sweep on the argument that a record
saying work has stopped when it has only paused is worse than no record. It also
re-arms the exact confusion that made `job_wait` worth deleting
(docs/jobs-research.md §4): a model that has been promised its background
results arrive unprompted will read a transcript saying "submitted" instead of a
registry saying "three still running", and answer a question its own unfinished
jobs were about to answer.

Three consequences land elsewhere in this document rather than here: §5.10's
report is the quiescent step rather than an early delivery, §5.5's name is held
across waiting because a waiting child is not done, and §9.9's table has a
waiting row that is explicitly not an ending. What it opened - whether a waiting
session holds `Run` open - turned out to be a malformed question about two
different things at once, and §9.10 closes it by leaving the top-level loop alone
and testing quiescence in the agent row.

**The scope of the change is the subagent, not the loop.** That paragraph
originally demanded the loop's exit path be rewritten to match the model, down to
a `Waiting` status replacing `Submitted` whenever jobs may still deliver. §9.10
rules against it: nothing here changes how a top-level session operates, so
`Submitted`, `deliverOwed`'s comment ("a job that is still *running* is not an
owed result at all... the run can end beside a server that never exits",
`agent/agent.go:1148`) and the "Agent is ready" prompt all stay exactly as
they are.

That is coherent rather than a concession, and it is worth seeing why. The
existing comment is true *of the human's session*: a person can walk away, the
registry keeps the result, and the next run takes it - the session is not
finished either, it is simply waiting on a human and on a job at once, and the
human is the one who decides. What the model forbids is a claim of completion,
and for a top-level run `Submitted` has always meant "this turn-series has
nothing more to do", which is exactly what the loop returns. A **subagent** is
the case where a no-tool-call turn would be read as completion by *somebody
else* - the parent, collecting a report - so that is where the claim has to be
tested, and §5.10 tests it in the row. The principle lands entirely inside the
agent kind, and the loop never learns about it.

**13. Asking the human is a callback the session owns, and its absence is a
refusal rather than a wait.** Settled from the survey in §3.7 and the maintainer's
leaning toward exactly the mechanism qwen turns out to use.

Every session carries an `Asker`: one function it calls when it needs a person and
cannot use its ordinary prompt path - a subagent's confirmation, a resumed run's
question, a limit reached while nobody is watching. The child constructs the
question, hands it over, and waits for the answer; that is the callback, and it is
all the seam is. What the survey adds is the four things that have to be decided
*around* it, none of which are the callback itself:

- **Attribution is carried, never derived.** qwen's `subagentId` exists because
  ids from different layers cannot be compared to tell own work from nested
  ("comparing them cannot distinguish own from nested; the bridge caller declares
  it"). So `ui.Question` gains an origin set by the asker, naming the session that
  is waiting - which is §5.5's field and §9.4's queue finally having a producer.
- **Who can hear it.** In qwen that costs a lineage walk, a visited set and a
  "nearest backgrounded ancestor" rule because its tree nests to 100. mini's tree
  is two levels by construction (§5.6, backstopped by `Create`), so the answer is
  one hop: **ask my parent's asker, or there is none.** The machinery the survey
  found is real and mini gets to skip almost all of it - which is the strongest
  argument for the simple shape rather than against it.
- **No asker means refuse, not wait.** Both omp (:63, :216) and qwen's
  no-ancestor case land here, and it is the rule the design already uses for
  `job_send` on a bash job: the request fails with a reason the model can act on.
  A callback with no implementation hanging forever is precisely qwen's "the call
  would wait forever" failure, arrived at by a different road.
- **Double answers are guarded.** qwen needs a per-call `responded` flag because a
  dialog and an inline path can both be live. mini has one path and a queue that
  hands out one turn at a time (§9.4), so this is already paid for - but it should
  stay in mind the day a second answering surface appears.

**Headlessness is not a licence, and there is a floor under inheritance.** omp
makes subagents yolo so ordinary prompts do not stall them, keeps `deny` absolute,
and refuses to let that convenience grant the capability that would take the
user's foreground "in every mode". mini's version of that line is worth naming now
even though it has nothing to put behind it yet: an unattended child may not gain
anything the human never approved, and `job_kill` with `all: true` is already
treated this way - the harness refuses to guess at a sweeping action and makes the
model ask for it explicitly. If step 6 grows a capability whose blast radius spans
sessions, that is where the floor goes.

**This retires the confirm-mode spawn guard, and that is its point.** The guard
added in §8 - refuse to spawn from a `confirm` parent because the child would run
unattended - was the right call while bubbling did not exist, and it was always
meant to be temporary: `TestConfirmModeParentCannotSpawnYet` skips itself when it
becomes obsolete. Once a child's questions reach a human, omp's posture is the
better one: the child runs, ordinary prompts bubble, anything that cannot reach a
person refuses with a reason, and **the delegation itself is the thing the human
approves** - which is a decision they can actually make, taken once, at the point
where they can see the task, rather than one they are asked to make blind per
command from a transcript they cannot see.

**14. No turn or time budgets.** They are a relic of the one-shot harness this
port came from: mini-swe-agent solved one benchmark instance, printed a trajectory
and exited, so bounding its steps and its clock was the only way to stop an
autonomous run going forever. mini is an interactive product with a human watching,
a persistent transcript, `jobs` reporting elapsed times, `job_kill`, and a window
that can be closed - so those numbers stopped being a guardrail and became a
second, invisible author of the report. "The subagent ended on its step limit" is
an answer that came from a config file nobody meant as a task specification.

**Landed for everything, at the maintainer's second look.** The first pass
cleared a child's step, cost and wall budgets in `host.Open`, which fixed the
symptom only for the sessions this document happened to be about. The ruling
then widened: no budgets for anything - they are a relic of the one-shot
harness, and mini runs local models, so the only real cost is electricity and
the only honest brake on a runaway is a person deciding to stop it. What went:
the three `Config` fields and their config keys, `checkLimits` and its call,
`OnLimits` from `agent.Hooks` and all four implementations, the limits dialog in
both front ends, `AskLimits` as a live prompt kind, `limitsBanner`,
`ParseLimitLine`, and `cmd/mini`'s `-l/--cost-limit` flag. The trigger had been - a child's spend
belongs to its session and is not reset by another run of it, so re-driving a
helper could stop it partway through its second pass on the strength of its first -
and both alternatives were worse: a fresh ledger per revival is no ledger at all
(anything can be finished in n+1 passes for the price of n), and raising the
parent's number on a child's behalf is the human's decision, not the harness's.
`TestSubagentOutlivesItsParentsBudget` asserts the behaviour, and replaced a test
that asserted the opposite - whose failure was itself the proof, since the report
it captured was the child's real submission rather than a budget notice.

**Two things worth how they were handled.** `OnLimits` was deleted from the
`Hooks` interface rather than left uncallable, because an interface method
nothing can invoke is still a method four implementations have to answer for -
`ui.Interactive`, the batch front end, `host.bubblingHooks` and a test fake - and
the GUI's whole dialog subsystem turned out to exist only for the limits prompt.
That made the removal larger than the field list suggested and is the right size:
a abstraction with one client, whose client is gone, is not an abstraction, it is
a level of indirection to nothing. `LimitsExceeded`, `TimeExceeded` and
`AskLimits` were retired rather than deleted, because old transcripts carry them
as data and a resumed run should still be able to say what ended it - deleting
those would erase history to remove a feature.

Asked directly, the answer on money was that there is no money: `cost_limit`
went with the others. It had the strongest claim to being different in kind - not
a guess about duration but a ceiling on spend, liftable mid-flight by a human -
and on a local box it was a limit against a number that is always zero, which is
worse than no limit because it looks like protection. **What bounds a runaway
instead**: `job_kill`, `Quit`, closing the process
and its subtree (§9.2), and the in-flight-request bound (§5.7), which is the only
cost that actually matters on one GPU. A runaway is visible in `jobs` with a name,
an elapsed time and an output path - a thing a human can act on, where a silent
budget cut is a thing that merely stops.

**Two wiring gaps found by asking "is it actually wired in?" rather than by
reading the implementation notes.** Both were in the spawn path, and both were
the kind that a green test suite would never show because nothing had been
written to look at them:

- **Delegation was not gated.** `NeedsConfirmation` had grown to cover bash and
  the three job tools and had simply never been told about the fourth thing that
  starts work. So a `confirm`-mode human would have approved the parent's
  commands while an agent quietly spawned whole sessions beside them. That
  matters more than an ordinary missed gate: §3.7's omp posture rests on "the
  parent `task` approval is the authorization boundary", and a boundary nobody is
  prompted at is not a boundary. `job_send` stays ungated on the existing
  job_kill reasoning - it can begin nothing.
- **A running subagent looked like a finished call.** The spawn observation
  returned `ReturnCode: 0`, and `ui/blocks.go:88` keys its live card on
  `obs.Pending` - so the card closed immediately, reporting a delegation that had
  produced no output as a successful one, and the running child became
  invisible in the one place the human looks. The handoff path already carries a
  comment explaining why `Pending` rather than `0` - "a 0 here is what made a
  handed-off call look like a succeeded one in every front end that reads it" -
  and the spawn path had not been given the same treatment it warned about.

`TestNeedsConfirmationCoversDelegation` pins the gate across all five tools,
including the bare unlabelled action that defaults to bash.
`TestKillStopsALiveSubagent` is the one that the budget removal makes
load-bearing: with no ceiling left, `job_kill` and `Quit` are the only brakes, so
stopping a mid-turn child has to work, settle its row as `killed`, leave its loop
not running, and hand the parent a summary with how far it got rather than a
blank.

What stays in every reading is the **accounting**: `Cost`, `NCalls`, the tree
total, the card headers, the trajectory. Those answer "what did this cost", which
is a different question from "when should we stop you", and §5.8's rollup depends
on the first staying accurate even as the second goes away.

### Report contract

The report is the child's **submission at quiescence**: its `exit` message
already carries the final text, because mini's prompt contract makes a turn with
no tool call the submission - and per §5.12 that turn only counts as a
submission when nothing the child started may still report. The text is not the
first no-tool-call step of a child with work in flight; it is the one after the
last firing lands. No new mechanism, and
nothing to strip - mini keeps reasoning in a separate `reasoning` field, so the
`<analysis>` scrubbing qwen needs (`subagent-result.ts:142-154`) is not a
problem here, which is worth recording as luck rather than design. A child that
ends any other way (limits, format errors, cancellation) produces a
failure summary naming the state, never an empty report - while a panic is not a
report at all, because the process dies by ruling (§9.9), and both cases follow
mini's existing truncate-and-spill rule: cap the body, point at the child's
output path for the rest.

**15. Sessions get tabs, one per session, top-level or subagent.** *Ruled by the
maintainer, and it overrides §3.7's recommendation and step 7's first draft.*
Each tab wraps the whole current UI for its session - its own transcript, input,
status and permission prompt - and the strip is the window's content.

The recommendation this replaces was "a roster and a parent/child tree, not
browser tabs", drawn from omp-Agent-Hub. That advice is right for what it was
measured against: a roster optimizes for *scanning many* sessions, which is what
a farm of short batch runs needs. mini's realistic workload is the other case - a
handful of long-lived sessions, each in its own repository, where the human
*works in* one at a time and wants the others to keep running beside it. For
that, a tab per session is the better shape, and the roster's real virtue -
seeing every session's state at once - moves into the tab labels rather than
disappearing. What the roster still owes, and tabs must keep, is listed in step 7.

Three earlier rulings change shape because of this, and each is recorded with
what happens to it rather than quietly rewritten:

- **§9.4's one-at-a-time queue becomes per-tab.** It exists so two questions
  cannot interleave in one shared input area. Tabs remove the shared input area,
  so serializing unrelated repositories behind one prompt would be a regression
  bought at the wrong price. Attribution moves from a string to the tab itself;
  `Question.Origin` and `displayTitle` stay, because print mode and a resumed
  transcript have no tabs to attribute through.
- **§5.5's bubbling becomes routing.** A child's confirmation no longer travels
  to whoever gates its parent; it appears where the child is, and
  `host.bubblingHooks` shrinks to "ask this session's own front end".
- **Decision 13's unattended child needs re-reading.** It ruled a child of an
  unattended parent unattended, "because there is nobody to bubble to". With a
  tab, a child *is* attendable - the human can click it - so a child of an
  attended parent should get the parent's real hooks. That changes what
  `SpawnReply.Unattended` means, so it needs re-ruling before it is coded, not
  discovered afterwards in a diff.

### Which Fyne container: the check, and why it is DocTabs

Verified against the vendored source (Fyne 2.8.2, `fyne.io/fyne/v2/container`),
not against documentation. The mutation API is identical in both - `Append`,
`Remove`, `RemoveIndex`, `Select`, `SelectIndex`, `Selected`, `SelectedIndex`,
`SetItems`, `SetTabLocation`, and `Enable`/`Disable` by item or index - so the
choice is entirely about interaction, which is what this feature is.

| | `AppTabs` | `DocTabs` |
|---|---|---|
| `CreateTab func() *TabItem`, a native "+" | absent | `doctabs.go:26`, built at `:303`, hidden when nil (`:466`) |
| `CloseIntercept func(*TabItem)` | absent | `doctabs.go:27`, consulted at `:179` |
| `OnClosed func(*TabItem)` | absent | `doctabs.go:28` |
| per-tab close icon | never wired (`onClosed` unset) | `doctabs.go:333`; hover on desktop, always on mobile (`tabs.go:751`) |
| scrollable strip | no scroller at all (0 references) | yes (15 references, `r.scroller.Content`) |
| "all tabs" jump menu | absent | `buildAllTabsButton`, `:279-300` |
| `OnUnselected` | yes | `doctabs.go:30` |

`AppTabs`' struct carries `OnChanged` (deprecated), `OnSelected`, `OnUnselected`
and a `popUpMenu` field it never populates. It is a section switcher for a fixed,
small set of destinations - exactly the assumption mini does not have: these tabs
come and go, are opened by the human and by a spawn, and can outnumber the strip.

Four consequences worth writing down, because three are bugs waiting:

1. **`CloseIntercept` suppresses removal entirely.** `close()` at
   `doctabs.go:178` reads `if f := t.CloseIntercept; f != nil { f(item) } else {
   t.Remove(item); t.OnClosed(item) }`. The moment mini sets an intercept - which
   it must, to put §5.13's quit guard per tab - the container removes nothing and
   fires nothing, and the intercept owns both the confirmation *and* the
   teardown. Set the guard, forget the removal, and every close silently does
   nothing, which is indistinguishable from a frozen UI. So all removals funnel
   through one `closeTab`.
2. **The jump menu is text-only.** `doctabs.go:285` carries an upstream FIXME:
   "MenuItem doesn't support icons (#1752)". With `TabItem` limited to
   `{Text, Icon fyne.Resource, Content}` and no slot for a widget, status has to
   be encoded in `Text` whatever the container. Settling that now avoids
   designing a glyph system the toolkit cannot carry.
3. **Neither container reorders.** No `Move`/`Insert` in either method set, so
   "children beside their parent" is insertion order plus `SetItems` - which
   `Refresh()`es without re-resolving `current` by identity. Any reorder needs an
   explicit `Select` afterwards, or the highlighted tab can point at a different
   session than the content being shown.
4. **`CreateTab` is synchronous and returns the item**, but opening a session is
   not: it needs a working directory (mini has no picker of any kind) and
   `proc.Open` does store writes plus a context-window discovery. None of that
   belongs on the canvas thread inside a widget callback, against the `GUI.post`
   discipline the whole view obeys. So `CreateTab` returns a *picker* tab whose
   `Content` is a small form, and the session opens from the pump after the human
   commits.

## 6. Cross-cutting components, by value-per-line for mini

1. **Lineage columns + resume filter + recursive removal** - a few lines of
   schema and four queries. Closes a data-loss-class bug (§3.5.7) *before*
   subagents exist, because subagents are what make child sessions possible, and
   the same `root_id` that answers "may this be resumed" is what makes subtree
   deletion one query instead of a walk (§5.11).
2. **Turn serialization (single-flight)** - one mutex and one refusal in
   `Loop.Run`; without it, two callers corrupt a transcript irrecoverably.
3. **Not panic containment - and that is a ruling, not an oversight.** The
   survey's Go harness recovers at precisely this seam ("A panic in a member's
   Run must fail only that member, never crash the orchestrator process",
   `member.go:70-78`) and the first draft of §5 copied it. Ruled against: under
   private active development a panic is a bug caught red-handed, and turning one
   into a tidy `failed` row is the harness declining to report its own defect.
   The process dies, loudly, with the stack. What step 3 owes instead is
   **attribution, not survival** - the `session=` log attribute (§7 step 2) makes
   the crash name the session that caused it - and §9.12 asks the one scope
   question left, about the `recover` that already exists in the runtime path.
4. **Per-session trajectory path** *(superseded by §8.10: nothing writes a
   trajectory automatically; the collision it prevented cannot occur when no file
   is created, and the sibling that needed a path can be exported by name)* - prevents sibling runs overwriting each
   other's records; `defaultOutputPath` is one function.
5. **`Process.Open` extracted from `buildRun`** - the actual prerequisite;
   everything else is already callable concurrently.
6. **Model query gate** - the survey's most valuable import (§3.5.1), and
   ~20 lines with a buffered channel, because mini can queue instead of refuse.
7. **Cost rollup** - small, and required for the limit to mean anything.
8. **Authority checks in `Open`** - cheap policy at one seam. (The depth bound
   that used to be listed here is gone: §5.6 makes children unable to spawn, and
   `Create` refuses a grandchild, so there is no depth to bound.)
9. **Owed-report delivery at open** - mostly already built as `job_events`.
10. **A per-session tool set with three renderings** - request array, prompt
    prose and parser acceptance all derived from one set (§5.6). This is the
    mechanism ruling 1 depends on: an invisible tool needs a generated listing
    or the invisibility leaks through the prose, and an advertised tool the
    parser does not accept is a tool that cannot be used.

Deliberately not built: **any workspace isolation** (ruled out, §3.6.3),
**per-model or per-parent concurrency limits** (ruled out in favour of the single
global knob, §3.6.2), **a persisted nesting depth** (unnecessary once children
cannot spawn, §5.3), zero's lease files (mini's prune is manual and its
`session.lock` equivalent is a single SQLite writer already), and qwen's
slot-reservation protocol (the queue makes it unnecessary while delivery is
push).

## 7. Build order

1. `sessions` lineage columns (`parent_id` with `ON DELETE CASCADE`, `root_id`
   defaulting to the row's own id, `kind`); `List`/`Find`/`findResumable`
   restricted to `kind = 'top'`; `mini sessions` shows the parent; recursive
   subtree removal in `Store.Delete` and the open-time orphan sweep with their
   directories (§5.11). **Tested against the resume bug and the directory leak
   first** - they are the two items here that can bite a user today, and the
   leak is the one that never stops costing.
2. `Loop` single-flight turn mutex (refuse, and name `QueueMessage` as the
   supported path, §9's settled note); `runCtx` under `l.mu`; per-session
   trajectory path (since replaced, §8.10); global env applied once per process; a `session=` attr on
   every record a session logs.
3. **Built.** `host` package, including §5.6's per-session tool set: `Process`,
   `Spec`, `Open` (no `recover` at the session boundary - panics stay fatal by
   ruling, §6 item 3),
   `Run`/`Go`/`Wait`/`Quit`, sweeps that `New` cannot skip, the derived
   tree-total cost query (§5.8), and the model gate at `Sushi.attempt` - one slot
   per request and its whole streamed response, a ctx-selectable wait, reported
   through the new `Sushi.OnGateWait` hook (§5.7). Startup
   model-info lookup cached per process.
4. **Built.** `cmd/mini` calls the host instead of assembling inline, with
   `run()`'s contract unchanged - the existing end-to-end tests were left
   untouched precisely so they could say whether that was true.
5. Tests: the four-session and three-jobs probes, promoted; two sessions
   resuming the same project; queued
   (not refused) queries under a saturated gate; a parent deletion that leaves
   no directory behind; an orphaned child swept at open.
6. **Built; bubbling deferred to step 7** (§8). Feature 1: `KindAgent`; `Spec.Config`
  derived from the
   parent - constructed inside the tool call as a fresh copy, so nothing is
   inherited by accident (§9.8); two tools, `agent` to spawn and `job_send` to
   speak to a child whether it is running or finished (§9.3, §9.5, §9.11), the
   latter restoring a finished child's transcript before delivering to it; the §9.2
   cascade with its sweep ordering and its single batched unwind; the §9.3
   revive-as-a-new-run, with the resumed child's tool set resolved from its own
   kind; the agent row's quiescence test, held in the job wrapper and **not** in
   the loop - `Loop.Run` still returns exactly as it does for a top-level
   session, and `deliverOwed` and `exit_status` are untouched (§5.10, §9.10); the
   §9.7 report paragraph in the child's prompt; `ui.Question`'s
   origin field, rendered by both front ends (§5.5); and the per-session tool set
   with the system prompt's tools listing generated from it (§5.6). The
   paragraph §9.7 rules - drain your background jobs, take the wake, then report
   - belongs inside that generated child prompt rather than beside it.

   Two prerequisites move *earlier* than this step. The question-queue fix
   (§9.4) belongs with step 2, because the pending-slot clobber is a live bug
   whatever feature 1 decides and its symptom - a wedged agent goroutine with
   somebody else's prompt on screen - is the worst kind to debug later. And the
   tool-set templatization (§5.6, §9.6) belongs with step 3, because with a
   single tool set it is a no-op for every existing session, which makes it
   behaviour-neutral to build before there is a second one to differ for.

   **The origin field is not optional in this step** - bubbling without it puts
   an unattributed permission prompt in front of a human, and §9.4 makes
   unattributed questions the normal case rather than the corner.

7. Then feature 2's UI half, **rewritten as tabs** - see decision 15. The first
   draft of this step said "a session strip modelled on the Hub's roster/tree
   rather than browser tabs"; the maintainer overrode it, and the reasoning that
   made the roster the survey's answer is kept in decision 15 rather than
   deleted, because it still describes what the strip has to show. Increments,
   each shippable:

   1. `DocTabs` around the existing view, one tab, no new behaviour. **Done.**
   2. **Built (§8.3).** Extract the per-session state `GUI` currently holds
      singularly - above all
      `stream streamState`, which decides which transcript streamed text lands
      in, plus `pending`, `lastQ`, `contextNote` - into a `tab`, and move the ask
      queue with it. The risky step: leave `streamState` shared and a background
      session writes into the transcript the human is reading. It landed as
      `shell` (the window) plus a `GUI` that *is* one tab, because `ui.UI` was
      already the per-session contract; same seam, one fifth of the renaming.
   3. **Built (§8.5).** `CreateTab` to open a top-level session, with a
      working-directory picker, because a tab whose repository you cannot choose is
      a tab you cannot use.
   4. **Built (§8.4).** A child-created callback on `Process`, so a spawn opens its
      tab. Polling `Children()` would work and is wrong: it makes the UI guess.
      This is also where decision 13 was re-ruled (attended-ness follows the front
      end), where `Session.unattended` went, and where `Spawn`'s hook-assignment
      race - and the comment that denied it - were fixed.
   5. **Built (§8.4, §8.5)** the attention marker came with the routing; the rest
      here too: status and attention markers in the label, `⌥→`/`⌥←`, and the
      per-tab quit guard through `CloseIntercept` - which per decision 15 owns the
      removal and the cascade itself.
   6. **Built (§8.6).** Split the slash commands into tab-level and window-level,
      and re-issue §5.13's batched cancel across N sessions instead of one `runCtx`.
      The cancel became a loop over per-session contexts with step 7.2; what landed
      here is the scoping said out loud in help, and a leaving that arms while any
      session has work running. Everything the roster was owed was still open at
      that point; §8.7 and §8.8 say how each half was closed once the maintainer
      ruled on them.

   The roster's two debts are now closed: per-session **pause and kill** (§5.7's
   starvation mitigation is what made that ruling affordable) are `Loop.Pause`
   (§8.7) and `×` / `Run ▸ Cancel turn` (§8.5), and a session's **outstanding jobs**
   are both visible - on the tab's label (§8.6) and on the card - and endable from
   the card, without ending the session that started them (§8.8). What the roster had
   and tabs still do not is one screen listing every session at a glance, which
   decision 15 traded for the labels deliberately; §5.10's "no auto-kill" residue is
   no longer invisible, which was the whole worry.

## 8. What is built

### 8.0 The tab strip exists, with one tab (step 7 increment 1)

`ui/fyneui.go` now builds `container.NewDocTabs` around the existing `guiView` at
the single place the window's content is set, with the tab labelled by model name
and nothing else moved. The choice of container, and the four source-level
traps that follow from it, are decision 15.

Two deliberate omissions, both because the later steps own them:

- **`CreateTab` is left nil.** The "+" would open a session, and a session needs
  a working directory the UI has no way to ask for yet (increment 3).
- **`CloseIntercept` is set to a refusal, not a teardown.** DocTabs puts an × on
  every tab whether or not anything handles it, and `close()` runs the intercept
  *instead of* removing the item - so with no intercept a mis-click would delete
  the only tab and leave an empty window holding a live session, which is a worse
  way to lose work than anything mini had before. The intercept notes that in the
  transcript and leaves. When increment 5 lands the per-tab quit guard, this is
  the one function that changes, and it must then own both the removal and the
  `proc.Close` cascade - decision 15, consequence 1.

Two flakes surfaced while landing this, one real and one not:

- **`host`'s `TestSpawnRunsAChildAndReportsToItsParent` failed about one full-suite
  run in two**, at clean `59e37ca` with no UI change involved, as `deterministic
  model ran out of outputs after 3 calls`. Not a product bug: the parent's script
  had exactly three outputs, and whether the child's report is owed *before* the
  parent submits decides how many turns the first run spends - so `runChildTurn`
  sometimes needed a call the script no longer had. Fixed by giving the script
  slack for both orderings, with the reason in the test. The assertion was always
  about the child reporting and the row settling, never about turn count.
### 8.1 Copying out of the cards, and the test that could not see it

Card text is now selectable, and it took two attempts. The first swapped
`monoBlock` from `RichText` to a selectable `Label`, and its test asserted that
`monoBlock` returns a selectable `Label` - and passed, while the user still could
not copy anything, because the transcript cards do not go through `monoBlock`.
They go through `transcriptGrid`, which built its own `RichText` via `monoRT`.
`RichText` has no selection whatsoever in Fyne 2.8: `widget.selectable` is
embedded by `Label` and `Entry` only. So the fix had to move `monoRT` itself, and
the test had to move with it to the widget the user actually clicks.

The lesson is not "test the real path", which everyone already knows, but that a
test which asserts *a helper returns what the helper was changed to return* is
not a test of the feature. The replacement drives a mouse-down and a drag across
the card body and then asks the clipboard what arrived, which is the only version
of this that can fail for the reason it just failed for. Two incidental findings
came with it: the drag has to carry the *moved* position, because Fyne's
selection tracks the pointer and ignores the delta, and an unsized text widget
collapses every position onto one character, so a selection test needs the widget
laid out or it reports the feature broken for the wrong reason.

The second pass made **every** card body selectable, which the first did not:
`blockCards` routes a styled turn, thinking, a user or system message, a note, an
error and the compaction summary through `mdBody`, and `mdBody` was markdown all
the way down. It now asks a per-block question instead - `mdOrLabel` renders the
block as a selectable `Label` unless the text carries markdown that would visibly
change the rendering, in which case it keeps `RichText`. The predicate errs
toward formatting (an asterisk or an underscore anywhere sends the block to
markdown, even where the markdown would have rendered the same), because the two
ways to get it wrong are not equal: guessing "plain" silently drops a heading's
formatting and reads as a broken renderer, while guessing "markdown" costs one
styled paragraph its drag-select.

Why not select over the markdown widget directly, since selection is *built* on
one? `widget.selectable` holds a `*RichText` provider and drives it through
unexported methods - `row`, `rows`, `rowLength`, `rowAlignOffset`, `charMinSize` -
so nothing outside package `widget` can attach it to a `RichText` of its own. The
reachable move is to give the text to the widget that already embeds the
selection, and reserve the markdown path for the blocks that need it.

Still not selectable, both on purpose: the `exit` row, which paints two colours
in one line and is a status marker rather than output, and inline-styled prose.

### 8.2 Fyne 2.9's `RichText.Selectable` deletes the whole trade-off (dev pin)

Both halves of 8.1's compromise are gone: every card body is a `RichText` again,
*and* every card body is selectable. Fyne put selection into `RichText` itself -
`Selectable`, `SelectedText()`, `ClearSelection()`, "Since: 2.9" (upstream
issue [#5946](https://github.com/fyne-io/fyne/issues/5946), closed as completed
2026-10-09; landed by commit `2e33fd8a` "Add selection API for RichText"). The
last *release* is v2.8.2 and does not have it, so `go.mod` now pins the develop
pseudo-version `v2.8.3-0.20261115175655-cfb984d35559`. **When 2.9.0 ships, replace
the pin with the release**; until then, treat any Fyne-side regression as ours to
bisect, because the pin moves under us only when we bump it deliberately.

What that bought, measured rather than assumed: a drag across a markdown
`RichText` yields the *rendered* text - `the **build** passed` copies as
`the build passed`, backtick and asterisk markers left behind - and a drag across
blocks reconstructs structure (`first paragraph line\n• item one\n• item two`).
So `mdOrLabel`, `mdShowsFormatting` and `selectableLabel` are deleted, the
formatting-vs-clipboard predicate is gone, and card bodies are one widget kind
again. `exitRT` selects across its two colours, which the Label route could not
draw at all.

The survey behind the decision (15 text-oriented apps from apps.fyne.io, read from
source): **zero** use `Label.Selectable`; every app that renders styled text either
adds a whole-text Copy button and keeps a raw string beside the widget (Janice,
EcNotes, Fyclip - which is also the maintainers' own advice) or hand-rolls
selection over custom painting (Gaze ~2k LOC of caret/anchor/row-rect code;
fyne-io/terminal inverts per-cell `TextGrid` styles; TetherSSH needs a transparent
`TextGrid` plus a pixel-snapped background layer and still documents gaps; DasherG
abandoned its selection highlight as unworkable). `TextGrid` has no selection in
2.8.2 *or* 2.9, so the one-widget-per-block mono body stays a `RichText`.

**The focus trap is not a Fyne bug we can pin away - it is the model.** Mouse-down
in any selectable text widget (`Label`, `RichText`, `Entry`) moves canvas focus to
the internal `*widget.focusSelectable`, whose `TypedKey`/`TypedRune` are no-ops, and
the highlight rectangles are drawn *only while that widget holds focus* (measured:
one visible rectangle while selected, zero after refocusing the input). So
"the selection stays visible" and "the input is focused" cannot both hold, and
`chatInput`'s reclaim cannot fire because `Focused()` is not nil. Left alone, that
means select a card and then every keystroke is swallowed.

The answer is a menu item, not a handler: glfw dispatches a shortcut to the focused
widget and **returns**, so `Canvas.AddShortcut` is unreachable while any text widget
holds focus; only main-menu shortcuts fire *before* the focused widget
(`internal/driver/glfw/window.go`, `triggerMainMenuShortcut`). Hence `Edit ▸ Copy`
carrying `&fyne.ShortcutCopy{}`, whose action asks the *focused object* - which is
`widget.focusSelectable`, not the RichText above it - for `SelectedText()`, puts it on
the app clipboard, and returns the caret to the input: select, ⌘C, type is one
continuous gesture. Two consequences of that focus model are accepted rather than
fought:

- the highlight disappears when ⌘C hands the focus back, so ⌘C *is* the "copied"
  feedback. Fyne draws selection rectangles only on the focused widget, so "still
  visible" and "still typeable" cannot both be had;
- the copy must go through `app.Clipboard()`, the same handle `widget.selectable`
  uses. `window.Clipboard()` is a different object - per-window on Unix, and a
  single-use stub in the test driver, where writing it is silently invisible.

`ClearSelection()` is deliberately not called: it lives on the RichText, while the
focused object is its internal selection, and nothing about that object is
reachable from outside package `widget`. Right-click Copy on a card is Fyne's own.

- **`TestGUITrajectoryMatchesPrintMode` intermittently deadlocks, and the first
  write-up of this got the attribution wrong.** It was recorded above as
  link/CGO contention, because it appeared in full-suite runs while the same
  package finished in 2.7s alone. It is not contention. It reproduces about once
  in three at `go test ./ui/ ./agent/ ./host/ -count=1`, it hangs in that same
  test for the whole package deadline, and it **reproduces at `59e37ca`** in a
  fresh worktree - before the tab strip and before the running card, so neither
  caused it and neither can be blamed for it.

  What is known: `waitFor` gives up after 5s and `t.Fatalf`es, so the minutes of
  silence are not polling. The stall is the test parked on `<-done` with the run
  goroutine still inside `GUI.Ask` - a question that will never be answered
  because the only thing that answers it is the test, and the test has stopped
  pumping to wait. `TestGUITrajectoryMatchesPrintMode` is the one GUI test that
  ends by typing `/quit` *while a question is still pending*, and its own comment
  calls the preceding `p.enter()` "no-op on every frontend", so the resolution
  depends on which path the submit takes.

  Not fixed there, deliberately, and the reasoning held up: it was pre-existing,
  it sat in the quit-answer path rather than in anything that increment touched,
  and a blind change to how a slash command interacts with a pending prompt is
  exactly the sort of edit that turns a one-in-three hang into a one-in-one.

  **Closed by §8.20, on the goroutine dump this note asked for.** The stall is
  exactly as described above: the test on `<-done`, the run goroutine inside
  `GUI.Ask` waiting on a question whose only answerer has stopped pumping. The
  window is between `resolve` clearing the pending slot and the re-ask filling it -
  answering the ready prompt with empty input re-asks it - and a `/quit` landing in
  that gap takes the no-prompt path into `shell.quit()`. That is right for a human,
  because the shell holds the run's cancel and quitting means leaving; it hangs the
  test, because that test drives `Loop.Run` directly and so the session has no
  `cancelRun` for `quit()` to pull, leaving the prompt parked forever behind an
  unbounded wait. The fix is the pattern the sibling test already used - wait for
  the prompt to be standing again before typing - with a cancellable context and
  bounded waits. Reproduced 1 in 13 while working §8.20, and 0/10 `-count=1` runs
  after it.

  **It was not the only test with that race.** `TestGUINextTurnAtTheReadyLineIsTheHuman`
  waits on `Snapshot().Calls >= 2` and then types `/quit` - but that counter is
  published when a call *begins*, not when it ends, so the keystroke can land mid-turn
  and take the same no-prompt path into the guard, where nobody presses again and the
  test's own 15 s bound expires. Surfaced once in ten while §8.20 was being written,
  and fixed the same way: wait for the prompt to be standing before typing. Two tests,
  one cause, and neither was a bug in the product.

§7 steps 1 and 2 - the prerequisite's schema and loop-safety half - are in the
tree, with the survey and the rulings behind them.

**Step 1: lineage, and removal that is actually complete** (`session/store.go`,
`session/lineage_test.go`, `cmd/mini/sessions.go`)

- `sessions` carries `parent_id` (`REFERENCES ... ON DELETE CASCADE`, nullable
  because SQLite exempts NULL from FK enforcement where `''` would be an
  unresolvable id), `root_id`, and `kind`. `Create` resolves the defaults at the
  seam: a top-level session is its own root, a child inherits its parent's, and
  an unknown parent or a grandchild is refused - the store's own backstop for the
  two-level tree, so the rule in §5.6 does not depend on every caller having read
  §5.6.
- `Find` and `List` filter to `kind = 'top'`, which is the entire enforcement of
  §5.4 and §5.11 at once: `-r` and `mini sessions rm` both resolve through
  `Find`, so one predicate stops a subagent shadowing a human's conversation on
  resume and stops it being named by `rm`. `Children` is the only way to a
  subagent row. `TreeTotals` is §5.8's derived inclusive cost - a query, never a
  write into somebody else's ledger.
- `Delete` collects the subtree **before** it deletes, which is the fix for the
  leak §5.11 describes, and removes every collected session's directory. Written
  by `parent_id` rather than `root_id`, because siblings share a root and would
  otherwise be taken along.
- `migrateSessionLineage` ALTERs a pre-lineage database into shape and backfills
  `root_id = id`, and runs after the schema exec rather than before - a fresh
  database has one spelling of the table and a legacy one gets patched, with no
  divergence between them. The two new indexes live in the migration for the same
  reason: an index over a column the legacy table lacks fails the whole exec,
  which the first version of this code did and the migration test caught.
- `SweepLineage` and `SweepStrayResults` run at open, before any session exists,
  and are wired into `buildRun` - not into `mini sessions`, which promises a
  listing. They report what they removed rather than tidying quietly.

Two mutation checks were run against these tests, because a bug-guard that does
not fail when the guard is removed is decoration: deleting the `kind = 'top'`
predicate from `Find` makes `mini sessions rm` happily destroy a subagent's row
and files, and deleting the single-flight test below's guard lets the second run
into the history.

**Step 2: one run at a time, and no process-wide surprises**
(`agent/agent.go`, `cmd/mini/main.go`, `agent/parallel_test.go`)

- `Loop.Run` is **single-flight**: `beginRun` claims the loop under `l.mu` - the
  check and the set in one critical section, because checking `Running()` and
  then setting it is the race, not a narrower version of it - and a second
  caller gets `ErrRunInProgress`, which names `QueueMessage` as the thing the
  caller almost certainly wanted. It refuses rather than blocks, which is the
  opposite of zero's `turnMu` and correct here for one reason: mini has a
  steering channel and ACP does not.
- `runCtx` under `l.mu`, for the same §3.5 reason.
- The trajectory is named after the session under the state directory unless
  `-o` says otherwise, so a second session can no longer overwrite the first's
  record and leave a filename that misdescribes it.
- `loadGlobalEnv` runs once per process behind a `sync.Once`, so a second
  session's startup cannot mutate the environment a first session's shells are
  snapshotting.
- Every record a session logs carries `session=<id>`, including its job
  registry's, which is what keeps a four-session log readable later rather than
  a single interleaved stream.

**The tests that hold the whole design up** (`agent/parallel_test.go`): four
sessions in one process with one store, each writing and reading its own
directory; three sessions each woken by its own background job's ending and by
no sibling's. These are the evidence for §4 and the tripwire for the assumption
§5 rests on - the day the core grows a process-global, one of them fails and
names the assumption that died.

**The model gate** (`model/gate.go`, `model/sushi.go`, `model/gate_test.go`) -
§7 step 3's one blocking piece, now built:

- `Gate` is a **resizable, ctx-cancellable** bound, deliberately not a buffered
  channel: a channel semaphore cannot shrink when a human lowers the limit, and
  its wait cannot be interrupted by a quit - which would have made `mini`
  unquittable while any request was queued. The implementation is a counter plus
  a broadcast token that is replaced on every release, so a spurious wakeup is
  just another trip round the loop.
- It is taken inside `Sushi.attempt`, which reads the whole stream before
  returning, so a slot means one complete request-and-response.
- `DefaultGate` is what a `Sushi` with no `Gate` uses, so the way to escape the
  bound is not "forget to wire one in" - the property that made the model layer
  the right home (§5.7).
- `SetLimit` wakes waiters when raised and never preempts a request already
  running when lowered; `Stats` reports busy/waiting/limit for the UI's
  occupancy line, since `claimed/cap` is what qwen found a user actually needs.
- Resolution and persistence in `applyConcurrency` (§5.7), logged with a
  `source` field the way the context window is.

`TestSushiCapsConcurrentRequests` proves it from the outside: a server that
counts its own concurrent requests, eight queries, a gate of two, and a peak the
server observed - so releasing early, holding through a backoff, or missing a
path all show up there rather than in production.

**Step 2 is complete**, including the §9.4 question queue described there - the
two front ends now take turns, which was a live hang wearing a feature-1 label.

**The startup model-info lookup is cached** (`model/info.go`,
`model/info_test.go`) - §7 step 3's second entry. Six sessions opening at once
now ask `GET /v1/models` once rather than six, and a failed lookup is
deliberately not cached, because a server still loading is not a server with no
opinion. The reason this is worth the code rather than a shrug: that lookup is
not a chat completion, so it never reaches `Sushi.attempt` and is therefore
**invisible to the request gate** - a subagent fan-out would have fired N
unbudgeted requests at a box that was already busy. Accidentally bypassing your
own bound is the specific way a well-intentioned limit fails.

**The interpreter panic is now loud** (`env/local.go`, `env/local_test.go`), per
§9.12's ruling that the recover stands but must not be quiet. Checking that
ruling against the code found `env` had **no logger at all**: the recover built a
`Result` carrying `exception_type: Panic` and discarded the stack, so no record
of an upstream fault outlived the process. `Local` now takes a `Logger`, the
recover calls `recoveredPanic`, and that logs at error level with the panic
value, the cwd, the untruncated command, and `debug.Stack()`; `buildRun` hands it
the session's logger so the record carries `session=<id>`. The command still
fails as before - catching it was never the question.

**Steps 3 and 4: `host`, and the CLI on top of it** (`host/host.go`,
`host/session.go`, `host/host_test.go`, `cmd/mini/main.go`).

`host.Process` owns the store, the live sessions, the context every job inherits,
and the global environment behind a `sync.Once`. `Process.Open(Spec)` assembles
one session - config, model client, interpreter, durable row, registry, loop -
from a merged map and a directory, with no flags, no terminal and no human, which
is the property both features need and `buildRun` could never supply.
`Session.Run` is synchronous for the front ends that stream into it;
`Go`/`Wait` are the job-shaped lifecycle a subagent will use; `Quit` ends one
session and its jobs and nobody else's.

Four things in it are rulings rather than incidental choices:

- `New` runs both garbage-collection sweeps, and cannot be asked to skip them -
  the same reasoning that put the gate in the model client, since a skippable
  cleanup fails by leaking quietly forever. A failed sweep is logged and never
  stops the process: refusing to run because garbage would not collect trades a
  leak for an outage.
- `Spec.Workdir`/`Project` are passed in rather than computed. `projectOf` is a
  rule about checkouts and symlinks - the CLI's idea of identity - not a property
  of running a conversation, so the host is handed the answer.
- `trajectoryPath` gives a **subagent its own file whatever its spec carries**
  (§9.8). The first version honored an explicit path for any kind and
  `TestTrajectoryPathsDoNotCollide` failed on it immediately, which is the case
  for writing the test before the wiring: this leak is invisible until a run's
  record has been overwritten by its own child.
- No `recover` anywhere. §9.9's ruling is stated at the top of the package file
  with its reason, because the recovery this package *does not* contain is the one
  zero writes at exactly this seam, and a thoughtful reader would otherwise add it
  as an improvement.

`buildRun` is now the CLI half only - global env, first-run setup, flag-derived
config, the store, project identity, resume resolution - with one `Open` for the
six objects it used to build by hand. **Its end-to-end tests were not changed,
which is the only real evidence that the rewire preserved behavior.** Verified
against the offline server: a headless run and a resume land exactly as before,
and a seeded orphan child plus a stray result directory are both collected *and*
named in the startup log.

**§5.6's per-session tool set** (`model/tools.go`, `model/actions.go`,
`model/sushi.go`, `agent/agent.go`, `config/configs/mini.yaml`,
`host/host.go`) - which was the last prerequisite item, and it turned out to be
the one the survey's §3.6.1 warning about layers drifting was really about.

One value, `model.ToolSet`, now feeds all three renderings: the request array
(`Sushi.tools().schemas()`), the parser's acceptance
(`parseToolCallActions(..., allowed, ...)`, replacing the hardcoded
`case ToolBash, ToolJobs, ToolJobKill`), and the system prompt's `## Your tools`
block, generated per session from `Loop.tools().Listing()`. `host.Open` picks the
set from the session's kind - top-level gets `TopLevelTools()`, a subagent
`SubagentTools()` - and assigns the same value to the client and the loop, so the
array and the instructions cannot disagree. `ToolAgent` is declared now with a
comment explaining why it precedes its own implementation: the kind split has to
exist before the spawn tool does, or the first commit that adds spawning ships
with subagents able to spawn and a test suite that never had a way to notice.

The prose that depends on tools is gated rather than deleted: the background-jobs
bullet in the Command Execution Rules is wrapped in `{{if .has_jobs}}`, and the
prompt variables (`tool_list`, `has_jobs`, `has_agent`, `subagent`) come from the
set, with `subagent` *derived* from the absence of the spawn tool rather than
stored beside it - visibility is the mechanism, and one fact should not need to
be kept true in two places.

Three tests hold it: `TestParseHonoursTheAdvertisedSet` checks both directions of
the array/parser split and that the zero set means "default", not "nothing";
`TestToolSetRenderingsAgree` asserts every listed name is accepted and every
accepted name is listed; `TestPromptListingFollowsTheToolSet` renders the shipped
template and proves the gate is live by handing it a bash-only set and requiring
the jobs prose to disappear. `tpl`'s `TestShippedTemplatesRender` - the golden
guard on the shipped prompt - failed on the new variables the moment they were
added, which is exactly what it is for, and it now declares them with the same
literal-value reasoning it already documented for `view_lines`.

**Feature 1: subagents** (`job/local.go`, `job/job.go`, `model/tools.go`,
`agent/agent.go`, `host/spawn.go`, plus their tests).

An `agent` tool call opens a child session, registers it as an **agent-kind job
of the parent's registry**, and returns the job id immediately; the child runs its
own conversation in its own row, and its report arrives as a background result at
the parent's next step boundary. Everything new sits in four places, and the
deliberate absence of places is the design:

- **`job.Spec.Run`** is the kind seam - a caller-supplied body the manager puts on
  the same context, output file, state machine, firing and cap as a bash run. The
  stopper for a kind that is not a process is the cancellation, with no
  SIGINT-to-SIGKILL window because there is nothing to signal: the package doc's
  "a kind whose ending is not a process exit simply has none," made real in about
  forty lines. `funcRun.hurry()` keeps §9.2's batched unwind intact - a session
  with six live jobs is torn down in the time one takes.
- **Quiescence lives in the job wrapper** (`childRunner`), not the loop. A child's
  `Loop.Run` still ends beside a running job exactly as a top-level session's
  does; the wrapper asks the child's registry whether anything is still owed, and
  if so waits on `Manager.OnQuiescent` - an edge-triggered notification, fired on
  the watcher's goroutine after the row is recorded - then re-drives the child
  with `Loop.Resume(live history)`, which is the resume path, reused. §9.10's
  four-way select is a real select over wake, context and a watchdog, and the
  watchdog exists so a forgotten server cannot park a goroutine forever; the
  report is whatever the child's eventual quiescent turn says.
- **The report body does not ride the wake; the record does.** This bullet ruled
  the opposite for a while, so it is rewritten with its predecessor named rather
  than deleted: `describeEndedJob` used to read an agent row's file and inline the
  body up to the observation window, on the argument that a parent paying a turn
  to fetch its child's answer hands back exactly the cost the child was meant to
  save. The argument was sound while a wake reported one job. It cannot survive
  batching: a boundary drains the whole pending set, so eight jobs ending in one
  turn made one message out of eight bodies - spent on work the model may not care
  about, and taken out of the window the live transcript needs. It was also never
  applied to a bash job, whose ending had always been a pointer, so the design had
  two shapes for one event.
  Now there is one: `jobDelivery` reports the job id, how it ended (state and exit
  code), the output path, and the output's **line and byte counts**, then the
  guidance for reading the file itself - headed for a subagent report, which leads
  with its answer, tailed for a log, which ends with it, and `cat` when the counts
  say one read holds the whole thing. The counts are what make the read a decision
  instead of a guess, and they are why the turn the old rule was written to save
  is not simply lost: "3 lines" costs one cheap read, "410k lines" says grep
  instead of reading. Counting is a streaming scan of at most `wakeLimit` files per
  boundary, which is precisely the case `jobFileStat` declines - a listing walks
  every row in the registry, where a line count would be a full pass over logs
  that run to hundreds of megabytes.
  Batching follows from the record being self-contained: sections are concatenated
  into a single wake message, each introduced by a rule naming its job, so a batch
  costs one turn of attention instead of one per job, and any section quoted back
  or clipped by a front end still says which job it reported.
- **A watchdog is not a timer.** Found by re-reading this code, not by a test, and
  worth the space because it is the kind of bug no suite catches: the wrapper's
  30-second belt returned "re-drive now" on every tick, so a child waiting on an
  hour-long training run would have been woken with **one model query every thirty
  seconds, forever** - the polling that §5 and the child's own prompt spend real
  effort forbidding, smuggled back in as a safety measure. The tests passed because
  their children finish in milliseconds and never reach a tick. It now re-checks
  the registry and keeps waiting unless something actually changed. The lesson is
  the general one: bounding a wait and clocking a wait are different acts, and the
  difference only shows up at timescales a test does not run at.
- **Two tools, both job-addressed.** `agent` spawns; `job_send` delivers text to a
  running child at its next boundary (the path typed input takes) or restores a
  finished one and then delivers - §9.3's revival as one mechanism seen twice. It
  refuses anything that is not an agent job with the flat `Cannot send to job`,
  which is right for a capability that does not exist rather than a policy the
  model could argue with. `jobs` and `job_kill` needed no changes, which was the
  §9.5 bet.

The two-level tree is now enforced three times over, deliberately: the tool is not
advertised to a child (§5.6, and its prompt says nothing about it - not even "do
not spawn", since a negation is still a mention), `session.Create` refuses a
grandchild, and `Spawn` refuses from a non-top-level session. Three layers that
agree cannot drift, which is the lesson §3.3 took from qwen.

**The parent's half of the prompt contract is a waiting rule, and it is the
half that was under-specified.** Nothing in the mechanism stops a parent from
returning to work beside its own children: the spawn returns a job id, the report
is owed at a step boundary, and §5.5 is explicit that a waiting child "never
costs the parent its turn". That is a statement about capacity, not an instruction
to spend it, and the observed use was spending it on the same task. §5's settled
decision 9 puts a subagent in its parent's directory against its parent's files,
and a subagent is by construction the same model the parent is - so a parent that
investigates, re-runs probes for, or "prepares" work it has already handed over
pays twice for one answer, in the context window that has to hold the answer, and
buys a reconciliation as well whenever the two passes disagree.

So the guidance is rewritten around waiting rather than around spawning.
`AGENT_TOOL`'s description now leads with what to do after the call: launch, then
stop; do not duplicate or poll; wait for the whole fan-out before acting on any of
it; and answer a report that misleads, contradicts another, or falls short by
steering its author with `job_send`. The send tool was briefly rewritten as the
subagent-repair tool by that change and has been set back to job-general, because
that is what §9.11 rules it to be: the id comes from `jobs`, a subagent is only
the first kind that can answer one, and §9.11's own follow-up note is that giving
a bash job real input is an interpreter change rather than a branch in the send
path. So `JOB_SEND_TOOL` describes sending to a *job*, states the
subagents-only limit as a limit rather than as an identity, and phrases
redirect-over-redo about a *result* - guidance this section can lean on without
acquiring the right to rename the tool. `SubagentTools`' omission of it is
annotated the same way, since it follows from there being no target today and not
from §5.6, and interactive input would leave a subagent holding its own jobs to
send to. `config/configs/mini.yaml` carries the matching
`## Waiting on subagents` section, gated on `has_agent` so a child never reads
advice about a tool it was not given - the same §5.6 rule, applied to parent-only
prose rather than only to the listing - and the two bullets that told a session to
keep calling tools "while work that YOU can still do remains" now except delegated
work and point at that section. It stays guidance rather than a gate for the reason
§9.7 gives for the drained-jobs rule: the harness cannot tell a parent's genuinely
independent next step from a duplicate of its child's, so the prompt does the work
and the machinery leaves the turn free.

**One deferral, since retired.** Confirmation bubbling - `ui.Question`'s origin
field, and a child's prompts reaching the parent's human - landed in the next
commit, and it deleted the guard described here rather than weakening it. What
this section shipped was `Spawn` refusing a parent that was neither yolo nor
already unattended, because a child running with no `Hooks` meant no prompts at
all, and a `confirm`-mode parent that spawned one handed a second agent more
permission than the human had granted the conversation. That was the correct call
against the code of the moment, and the guard's own test was written to skip
itself the day it went stale - which is the day the follow-up landed, so the
refusal went out with its test asserting the better behaviour instead.

A child's `BeforeExecute` now forwards to its parent's hooks, so the human who
gates the parent gates the child. Its name reaches that prompt through the loop's
own template variables (`asker`), which `ui.Question.Origin` carries and both
front ends render - attribution declared by the asker, exactly as §3.7 learned it
must be, rather than derived from ids that cannot be compared across layers.
Everything else a hook can be asked deliberately does **not** bubble: whether the
run is over, whether its limits may rise, what the human would like typed next -
those are questions about the conversation the parent's human is watching, and
answering them for a child would have them deciding about a run they were never
shown. A parent with no hooks spawns an unattended child whose prompts then
*reject* rather than hang, which is omp's posture from §3.7 and the case the guard
used to refuse outright.

**§9.3's revival also landed**, found by reading the send path rather than by a
failure: a send to a *finished* child queued a message behind a wrapper
goroutine that no longer existed. No error, no crash - a dead letter, and a parent
waiting on a second report nothing was left alive to write, which is the worst
shape a bug can take in a system whose whole promise is that results arrive
unprompted. A child now has three states a send can meet, and they are
distinguished by a flag rather than inferred, because a non-terminal row means
either "parked, somebody will re-drive this" or "mid-turn" and only the first wants
a nudge: running → queue it, parked → queue and wake, finished → **start a new
agent row over the same transcript** - a revival, not a reopening, since the state
machine has no legal trip from `delivered` back to running and inventing one would
cost the structural termination the jobs design leans on.

Two findings from making that work, both kept because they change behaviour
rather than cosmetics:

- **The lookup was asking memory.** `Manager.Get` sees live handles, so a
  finished job cannot be found by id at all - the send resolved to "unknown job"
  for exactly the case it exists to serve. Sent to the store instead, which is
  what the package doc already says is the source of truth about what a job *is*;
  a handle is only the mechanism for signalling one.
- **A child's budget is per session, not per run, and revivals spend it.** The
  cost limit belongs to the config and the spend to the loop, and `Run` does not
  reset the ledger, so a child re-driven for a second pass is refused partway
  through on the strength of what its first pass already cost. That is the right
  rule - a subagent that could clear its own ledger by being re-asked has no
  ledger - but it is invisible until someone hits it, so `withCost` says so at its
  definition, and the spawned report below now names the spend out loud.

**§9.9's table became code**, because the revival test tripped over the empty
cell: a child stopped by its cost limit ended with `LimitsExceeded` and no
submission, and the wrapper wrote "(the subagent ended without a report)". That is
a summary of nothing - it cannot distinguish a helper that ran out of money from
one that ran out of turns from one that had nothing to say - so an ending that did
not submit now reports which ending it was, how many calls and what spend it took
to get there, and where the transcript is. A parent that knows its child ran out
of budget re-delegates more narrowly; one that knows it ran out of *turns* knows
the task was too vague.

Three tests: the gate forwards with the right name attached while the parent's
run-shaping hooks stay untouched; an unattended parent gives its child no route to
a human who does not exist; and two queued asks do not arrive wearing each
other's labels, which is the attribution failure that would be found by a human
approving the wrong thing rather than by a suite.

Agent jobs are exempt from `DefaultMaxJobs` at **both** cap sites - `Detach`'s row
count and `register`'s live-handle count. The second one is the instructive bug:
exempting only the first produced a refusal that named the cap for a job the
comment three lines up says must not be capped, which is what two places encoding
one rule always gets you.

**Prerequisite complete.** §7 steps 1-4 and §5.6 are built and tested; ten
packages pass under `-race`, twice. What is left is the two features: step 6's spawning
and `job_send`, and step 7's UI. A second session can be opened, run, enumerated,
reaped and given its own tool set today; it cannot yet be *reached* by another
session, and `agent` is not yet in either set - by construction, with the
comment above saying so.

### A known flake, pre-existing

`job`'s `TestCapRefusesAndNamesTheRemedy` fails roughly once in fifty full-suite
runs, always under load, always with "cap did not release after the reap". It was
chased while landing this work and cleared of suspicion by the commit series
itself: it reproduced on a commit that touches no `job` file at all, so it
predates the kind seam, the cap exemption and `noteQuiescent` - and the last of
those returns before its extra store read whenever no hook is set, which is the
case in every `job` test.

The mechanism the evidence points at is the one the test exercises hardest: its
command forks two `sleep`s, and `KillAll` waits a bounded `unwindAllowance` per
run. On a saturated box that window can legitimately expire with a row still
being written, and the next `Start` then sees one live job. That is the
documented design - "a kill that is working is never reported as one that
failed" (`job/job.go:57-62`) - rather than a bug in it, so the fix belongs in the
test: await quiescence instead of trusting the reap's deadline. Noted here so the
next person who meets it does not spend an afternoon suspecting their own
concurrency work.

### 8.3 Step 7.2: the window became a `shell`, and a `GUI` became one session

The plan said "extract the per-session state `GUI` currently holds singularly into
a `tab`". It landed the other way round, for one reason: `ui.UI`
(`Reasoning`/`Content`/`Message`/`Ask`/`Interactive`) plus the optional `Issuer`
*already is* the per-session contract, and `GUI` already held exactly the
per-session state behind it - so making `GUI` mean "one tab" and moving the
window's own belongings into a new `shell` type cuts the same seam with a fraction
of the renaming, and every existing `g.<field>` call site stayed valid. What the
plan asked for is true either way: no per-session field is reachable from two
sessions, and the ask queue moved with the session.

`ui/shell.go` is the window: `app`, `window`, the `DocTabs` strip, the menu bar,
the sticky thinking preference and window size, the one `app.Run()` and the one
per-second tick. `ui/fyneui.go`'s `GUI` is one session: `cfg`, `loop`, `stream`,
`pending`, `lastQ`, `asks`, `inflight`, `runDone`, `cancelRun`, `task`, `resume`,
`sessionID`, its own mutex, and its own `guiView`. `NewGUI(o)` still returns a
`*GUI` with a window around it, which is why `cmd/mini` and all 1673 lines of GUI
tests needed no restructuring.

Three collisions the step existed to kill, each now covered by a test in
`ui/shell_test.go` that two sessions in one window run:

- **streaming.** One shared `streamState` interleaved two turns and painted the
  result into whichever tab repainted first. Each `GUI` owns its buffers, and its
  `Loop.Handler` points at *its* `Content`/`Reasoning`.
- **questions.** One `pending` slot and one `askQueue` meant a keystroke at one
  session could answer another's `AskConfirm` - §5.5's safety property, one shared
  field away from being void - and an unrelated repository's confirmation queued
  behind a prompt nobody was looking at. Per-session queue (decision 15's
  "one-at-a-time becomes per-tab"), per-session panel, per-session `Origin`-free
  attribution: the tab *is* the attribution now.
- **window chrome.** A background session's tick retitled the window with its mode
  and its input could reclaim the caret. The title and the enabled state of
  `Run ▸ Cancel turn` are applied by the visible session only, and what was last
  applied is remembered on the shell (`lastTitle`), not on the view - a tab that
  set the string while hidden would count it as applied and never show it when the
  human finally selected it.

Two findings about Fyne itself, both verified against source:

- **`DocTabs.OnSelected` is what moves the keyboard.** Selecting a tab by click
  selects the *content* and nothing else, so the newly visible transcript has no
  focus owner (and the outgoing one's deferred `FocusLost` reclaim is exactly the
  wrong thing to let fire). `shell` wires `OnSelected` to
  focus-the-now-visible-input + refresh-its-status. `Select` on the already-current
  item is a no-op that does *not* fire the callback, so `selectTab` repeats the
  work rather than relying on it.
- **`FocusManager.Focus` (internal/app/focus_manager.go) walks the complete object
  tree and returns success *without switching focus* when an ancestor is hidden.**
  So the toolkit already refuses to focus a hidden tab's input, which the focus
  tests in `shell_test.go` cannot see - the assertion there is a net, not a proof.
  The `isCurrent` clause in `chatInput.FocusLost` stays for the gap the toolkit
  does not cover: a deselected tab is not hidden *instantly*, and through DocTabs'
  transition the outgoing view is still visible and still focusable.

Not in this step, still owned by later increments: `CreateTab` and the
working-directory picker (7.3), the child-created callback (7.4), the attention
marker and `⌥→`/`⌥←` and the real `CloseIntercept` teardown (7.5), and splitting
the slash commands into tab-level and window-level with the batched cancel across
N sessions (7.6). `/quit` is still window-level: it cancels every session's run in
flight, which is what it always did with one.

### 8.4 Step 7.4: a spawn opens a tab, and the child's prompts go to the child

Decision 15's "bubbling becomes routing" is wired, and with it the re-ruling that
decision 15 demanded of decision 13: **attended-ness follows the front end, not the
parent.** A child session is attended when the process can give it a window, and
`host.Process.OnChild func(*Session) error` is how the GUI says so: `cmd/mini`
installs it, `GUI.OpenSession` builds the child's front end, and the child's
confirmation prompts, transcript, input and tabs are its own from its first step.
Where no `OnChild` is installed - print mode, a batch run, every existing `host`
test - the child still bubbles to its parent's human through `bubblingHooks`, which
is unchanged behaviour rather than a fallback nobody meant to keep working.

**The ordering was the finding, and the old comment was false.** `Session.Spawn`
used to call `Jobs.Start` and *then* assign `child.Loop.Origin` and
`child.Loop.Hooks`, with a comment asserting "Nothing has run yet at this point -
the job below is what starts the loop". The job below was the one started above:
`Jobs.Start` launches the run goroutine, and `agent.Loop` reads `Hooks` and
`Origin` with nothing guarding them, so the child could win the race and run its
first steps with **no confirmation gate at all** - §5.5's authority widening,
reached by timing rather than by design, and invisible in a test that never loses
the race. Everything the child needs before it can be asked to run is now bound
before `Jobs.Start`, and `OnChild` fires inside that window; three assertions in
`TestOnChildAttendsASpawnedSession` pin it (origin already set, hooks still nil,
session not yet running), each of which fails when the assignment moves back down.

Two more decisions fell out of the same seam:

- **`Session.unattended` is deleted.** It was written for every subagent and read
  by nothing, while its comment claimed the inheritance rule this step replaces.
  Attended-ness is now a property of the routing that exists, not a flag nobody
  consults.
- **A child that cannot be given a front end does not run.** `OnChild` returns an
  error, `Spawn` closes the half-built child and hands the reason back to the model
  as a refused tool call - decision 13's "no asker means refuse", applied to a front
  end that failed to open rather than one absent by configuration
  (`TestSpawnRefusesAChildItCannotAttend`).

`GUI.OpenSession` is callable from any goroutine, because that is what a spawn is:
the session's state, its streaming handler and its hooks are bound synchronously on
the caller's goroutine, and only the view and the tab item are posted to the canvas.
So there is a real window - a few milliseconds, one drained queue - in which the
child is attendable but has no tab yet, and that ordering is asserted rather than
assumed (`TestGUIChildSessionIsAttendedInItsOwnTab`, which calls `OpenSession` from
another goroutine and checks the hooks landed before the widgets did).

**Routing the gate did not mean routing the ending, and getting that wrong
deadlocked every subagent.** A child's tab installs `Interactive` as its hooks, and
`Interactive.OnSubmit` asks *"Agent is ready. Type a new task."* in a loop until a
human types `/quit` or another task. On a delegated session that is a deadlock with a
prompt on it: `Loop.Run` never returns, the agent row never goes terminal, no wake is
fired, and the parent waits forever for a report that cannot arrive - reported by the
maintainer as "the subagent does not yield back to its parent". So `Spawn` now wraps
whatever attends a child in `childHooks`, which forwards the gate, the messages and
the interruption text and answers the two *ending* hooks the way `bubblingHooks`
always has: `OnSubmit` ends the run, `NextHumanCommand` declines. A child takes
direction through `job_send`, not by holding its own loop open.

The wrapper is applied only where hooks exist. A child with no front end and no
parent hooks keeps `nil`, because nil is the loop's "nobody can answer, so refuse"
signal (§5.5) and a wrapper over nothing would turn that refusal into silent
approval - which `TestUnattendedParentSpawnsUnattendedChild` still pins.

The strip's label is the only surface a background session has: `TabItem` carries
text and an icon and no widget, and DocTabs' jump menu is text-only upstream
(consequence 2), so a prompt waiting in an unselected tab puts **⚠** on its label,
raised when the question is published and cleared when it is answered or when the
human selects the tab. Nothing else will tell a person that a child is parked
waiting on them - which is what makes routing affordable over bubbling in the first
place.

### 8.5 Step 7.3 and 7.5: the "+" opens a repository, and × closes one

The strip is now reversible in both directions: a human can start a session they
did not type a command for, and stop one without stopping its siblings.

**Two ports, no `host` import in `ui`.** `GUIOptions.Closer func() error` and
`GUIOptions.Opener func(dir string) (GUIOptions, error)` are the whole seam, and
`cmd/mini`'s `sessionGUI(hs, configName)` is the single mapping from a
`host.Session` to a front end. Three paths go through it - the CLI's own session, a
spawned subagent, and a second repository picked in the window - so none of them
can be wired differently by accident, and `ui` still does not know what a `Process`
is. `host.Session.OpenSibling(workdir, project)` is `Spawn`'s existing config clone
(`cloneConfig`, §9.8) with the intent named: same merged config, no lineage,
top-level and resumable, no inherited trajectory path or resume id.

**The "+" is a picker tab, as decision 15 prescribed.** `CreateTab` returns the tab
and DocTabs appends-and-selects it; the session opens on a goroutine after the
commit, and its tab replaces the picker. The first attempt here used
`dialog.NewForm`, which is two fewer widgets and no picker state - and pulls
`github.com/FyshOS/fancyfs` into the build for a one-field form, because Fyne's
dialog package carries the file choosers with it. The picker tab is both the
plan's shape and the cheaper neighbour, so the dialog is gone.

**Every removal funnels through `removeItem`**, because the intercept suppresses
DocTabs' own removal (consequence 1) and two owners of the strip is how `sessions`
and `tabs` start disagreeing. `removeTab` selects a neighbour after removing, which
is the other half of consequence 3.

**Closing is per session and needs a second press when the session is working.**
× on a session with a turn in flight or live jobs notes it in *that* session's
transcript and arms for ten seconds; the next press removes the tab and runs the
closer, which is `host.Session.Quit` - turn, jobs and children together (decision
11), recorded by `host` rather than by the view. An idle session closes on one
press: its transcript is already durable in the store, and the tab is only a view of
it. The closer runs on a goroutine because `Quit` blocks through the batched unwind,
and the window must not freeze while a session's processes are herded. Closing the
last tab ends the window, which is the only way × reaches `app.Quit`.

`Session` menu: **⌥→** / **⌥←** cycle the strip (wrapping - a dead end at the last
tab is not a cycle) and **⌘W** closes the visible one. Chords exist because a
narrow window scrolls labels out of the strip, and because × now means something a
stray click should not be able to do silently.

Tests (`ui/shell_test.go`): the picker's Enter reaches the opener with the typed
directory and the new session's tab lands selected; × calls *only* the closed
session's closer and the last close empties the strip; a working session survives
the first press and dies on the second; `selectOffset` wraps in both directions.
The guard and the closer are each verified by disabling them and watching the
corresponding test fail.

Still owed by step 7: **7.6** - the slash commands split into tab-level and
window-level, and §5.13's batched cancel expressed across N sessions rather than the
one `runCtx` `shell.quit` cancels today - plus the roster's remaining debts:
per-session **pause** (`CancelTurn` exists on the session; nothing exposes it as a
pause) and a view of a session's **outstanding jobs** endable independently of the
session that started them, which is what makes §5.10's deliberate "no auto-kill"
residue visible.
> **Historical (GUI-only 2026-12-16):** the tab-level and window-level command words
> below were retired with the print front end. The scope ruling is kept for its reason
> about which actions belong to a session and which to the window; the actions now
> live in Run ▸ Mode (Alt+1/2/3), View ▸ Show thinking, Session ▸ End session and
> Run ▸ Quit.

### 8.6 Step 7.6: what each command acts on, and a leaving that says so

Half of this increment was already true by construction once a session owned its
own state (`/y /c /u`, `/compact`, `/m` and steering all reach one `GUI`; `/t` and
`/quit` reach the `shell`), and the batched cancel of §5.13 became a loop over every
session's `cancelRun` in `shell.quit` the same day the run context moved per session.
What was left is the part a reader can actually get wrong, so it is now said out loud
in both places a command list is shown.

**Tab-level:** `/y`, `/c`, `/u` (this session's mode), `/compact` (this session's
context), `/m`, `/h`, and prose steering. **Window-level:** `/t` (one sticky thinking
preference, rebuilt across every tab in one pass), `⌥→`/`⌥←`, `⌘W` for the visible
tab, and quitting - `⌘Q`, `/quit`, the close button. The GUI appends `guiScopeNote`
after the shared `helpText` in `/h` and in `Help ▸ Commands`; print mode's help is
untouched, because a printed transcript has no windows to explain and its help must
not start talking about tabs it does not have.

**Leaving with work in flight is armed, like `×`.** One `⌘Q` now ends several
conversations, so the first press notes in *each* working session's transcript that
it is one of N with work running, and a second press inside ten seconds goes through
and cancels every run in the batch. The veto is only possible because of which
callback does what: glfw's `processClosed` runs `onCloseIntercepted` **instead of**
closing the window, while `Close()` fires `onClosed` and then closes regardless
(`internal/driver/glfw/window.go`). `SetOnClosed` alone could never have refused a
close, so the shell sets both - the intercept to guard, `onClosed` for the paths that
close it programmatically.

**The label carries the work in flight, which is the roster's virtue tabs were told
to keep.** `GUI.statusLabel` puts the session's live job count on its tab -
`survey · 2 jobs`, singular-correct, and `⚠ survey · 1 job` when a prompt is waiting
in it too - refreshed by the window's one tick and repainted only when a label
actually changed. A subagent running a twenty-minute training job and a subagent that
has gone quiet must not read identically, and the strip is the only place a session
that is not on screen can say anything at all.

**A tab's name is clipped to 20 runes; the state markers are not.** A session's
name is whatever tells its tabs apart - the repository, the model, a subagent's
spawner-given name, and for a session loaded with `-r` its stored title, which is
the first line of the prompt that started it and is capped at 200 runes by
`session.cappedFirstLine`. `container.TabItem` carries one text field and no
tooltip slot, so the width has to be taken by the text itself: `clipLabel` folds
the name onto one line, cuts at `maxTabLabel` on a **rune** boundary - these names
are user text, and slicing a multi-byte character in half writes mojibake into the
one place the human reads to tell sessions apart - and marks the cut with an
ellipsis. Without it a single long initial prompt pushes every other tab into
DocTabs' overflow, which is exactly the "see every session at once" the previous
paragraph undertook to keep, lost to width. The **⚠**, **⏸** and `· 2 jobs`
decorations are added outside the budget: they are two runes each, and dropping a
pending prompt to buy back one character of a task nobody can read at this width
would trade a cosmetic problem for a real one. A name that folds to nothing - a
subagent left unnamed - falls through to the next candidate rather than producing
an empty tab.

**Both debts were then closed, by ruling rather than by argument.** The maintainer
asked for pause with a definition - *"a paused session should simply not continue
once it hits the next step boundary, and resuming just carries on"* - which is §8.7,
and asked that the cards be real containers rather than rich text with background
colors, which is where the jobs' End control lives (§8.8).

### 8.7 Pause: a session that stops at its next step boundary

Ruled by the maintainer over this document's recommendation to retire the idea, and
the ruling's wording is the specification: **hold at the step boundary, release and
carry on**. So `agent.Loop` gained exactly that much - `Pause`, `Unpause`,
`Paused`, and a `waitUnpaused` select at the top of the loop's boundary, before the
wakes are claimed and before the model is called - and nothing else. The turn in
flight finishes normally, because abandoning a command half-written is what
`CancelTurn` is for and pause claims to mean the opposite.

Three consequences worth naming, all of them tested:

- **A held session is still running.** `Running()` stays true, so `×`, the job-count
  label and the quit guard all treat it as work in flight. That is correct - it owns
  a transcript, jobs and gate slots - but it also means a hold has to be *visible*
  or it is indistinguishable from a hang, which is the exact confusion `Issuer`
  exists to remove. Hence `⏸` on the tab and `paused` in the footer.
- **The wait is a select, not a receive.** Quitting or cancelling a held run ends it
  (`ctx.Err()` back out through the normal path); a plain `<-release` would make
  pause a way to build a run nobody can stop. Cancelling does *not* clear the hold:
  the next run of that session is still meant to stop at its boundary until the
  human says otherwise.
- **`esc` on a parked session says so and does nothing else.** There is no turn to
  interrupt; the old branch would have noted "cancelling this turn" over a session
  that had none, and then the hold would have looked like the thing that lied.

Surfaces: `/pause` and `/resume` (tab-level, like `/compact`), `Session ▸
Pause/resume this session` on ⌘. / Ctrl+. , the `⏸` tab marker, and `paused` in the
footer beside the mode. `print` mode has no control yet - the loop capability is
there, the front end is not - and `helpText` stayed silent about it for that reason:
the shared help block must not advertise a command one of the two front ends will
feed to the model as prose. The window's own scope note covers it.
### 8.8 Cards became containers, and the job cards got an End control

Ruled by the maintainer: *all of the cards should be real containers instead of
being just rich text widgets with background colors.* So `blockCards` no longer
returns bare `RichText` for the exit marker, an error, or a note - every transcript
row is now an `area`: bubble, header naming the kind, body. That also retires the
line in §8.1 that kept those three as plain rows, and it is what makes a card able
to carry a control at all.

`area.actions` is an empty horizontal box in the trailing slot of the header line -
zero MinSize, so the majority of cards pay nothing for the possibility - and
`setActions` is called from `newRow` while the row is being built, never after it
reaches the canvas. That ordering is the whole reason there is no refresh path to
get wrong here, and it keeps `blockCards` what it always was: a pure mapping from a
block to its widgets. The registry is not a block, so the view supplies the wiring.

**A running job's card gets End.** It calls `Manager.Get(id)` then `(*Run).Kill()` -
the same pair `job_kill` already reaches through, so nothing new is invented about
what ending a run means - and it exists because §5.10 deliberately leaves a job
running past the turn that started it: a human watching a card that says *still
running (14m)* had no way out except convincing the model to ask, or closing the
whole session. Three rules make the button trustworthy:

- **Armed like `×`.** The first press reads `End it?` and touches nothing; the
  second within ten seconds ends the run. `Kill` waits through the unwind, so it
  runs off-thread and the card's own state comes back from the registry on the next
  refresh rather than from anything the button assumes.
- **Absent when there is nothing to end.** The control is built only for a card
  whose job the registry still reports as running, and only when the front end was
  handed a `JobEnd` at all. A disabled button or a button wired to nothing is the
  lying affordance §8.6 refused to ship.
- **Per session.** `JobEnd` rides `GUIOptions`, so a window with tabs ends each
  session's own runs; the ender a subagent's tab carries is that child's registry.

**The regression that taught something about rows.** Wrapping notes in cards made
the per-line split in `noteLocal` and `GUI.note` visible in the worst way: `/h`
printed eight separate bubbles for one help block, and because the transcript
materializes a *window of rows*, the help text that the test checked had been pushed
out of it entirely. Both functions now append one card per message. The lesson is
not that a test was brittle - the window's row budget is the real constraint, the
same one the ten-line card cap is written against, and any change that turns one
message into N rows spends it.

One measured cost of a taller header: `estimateBlockHeight` counts a card's lines
and a fixed chrome allowance, and it cannot know that this card's header row now
carries a button. That is a one-frame drift, not a permanent lie - the visibility
pass writes the row's actual height back into `blockH` (`fyneview.go:217`) - but a
control that changes a card's height must be expected to shift the scrollbar by a
few pixels the first time the row is seen.

### 8.9 Sticking to the working edge is intent, not geometry

Reported by the maintainer: scrolling to the bottom of the transcript no longer
sticks, and it comes un-done both by cards growing past the bottom of a tab and by
the transient running/question screens. Both halves of that diagnosis were right,
and they were the same bug.

`updatePinned` answered the question *"was the view at the bottom before this
content change?"* using **current** geometry: `Offset.Y >= body.MinSize().Height -
viewport - 4`. Anything that moves the bottom away from an offset that was the
bottom a moment ago is then read as "the human scrolled up", and the hold is dropped
- permanently, until the human happens to drag back to the tail:

- the question or running card takes a strip of the center column, so the viewport
  shrinks and the bottom moves down by exactly the card's height;
- a card's measured height replacing the estimate it was placed by - which every
  card does now that they all carry chrome (§8.8), and job cards do continuously as
  the elapsed time and log tail update.

The `-4` tolerance was the wrong knob: the discrepancy is a panel's worth of pixels,
not four.

**So `pinned` is now intent, and exactly one thing may change it.** The scroll
callback - which only a human gesture reaches unguarded - sets it from `atBottom()`;
every programmatic trip to the tail goes through `follow()`, which sets
`following` because Fyne's `ScrollToBottom` calls `scrollBy` and fires `OnScrolled`
*on the way* (`internal/widget/scroller.go`), so an unguarded follow would be
indistinguishable from a drag upward. `updatePinned` is gone; `atBottom` is a
question, not a side effect, and it keeps the rule that an unmeasured viewport
counts as at the bottom (§8's two-cards bug).

**Where a change alters the viewport, the view follows again.** `setPanel`,
`rebuildAll` and `refreshCommitted` call `centerResized()` rather than
`layoutCenter()`: re-lay the column, and if the transcript was holding the working
edge, take it back. A reader must not lose the tail because a prompt went up or came
down - that happens several times a turn. The follow is in `centerResized` and not
inside `layoutCenter` deliberately: the latter is also how the column is re-laid from
within a layout pass, and mutating the materialized row set mid-layout is a different
kind of trouble.

**Tests** (`ui/scroll_test.go`) run the view at real geometry - a scroll with no
viewport reports "at the bottom" by definition, which is the pre-Show case, not the
one under test. The panel test was checked against the old logic restored in both
halves and fails there with exactly the reported symptom, `the running card un-pinned
the transcript`; the release-and-restore test was checked by making the callback
always pin. Honest limit: the *growth* half passes under the old logic in isolation,
because `relayoutTranscript` still followed while pinned - what killed the hold in
practice was a viewport change preceding it, and the two are indistinguishable to the
reader.

`TestGUITrajectoryMatchesPrintMode`'s documented intermittent deadlock appeared
twice during this work, in whole-package runs. Measured in isolation it was 0/10
after this change and 1/10 before it, which is not enough to attribute it either
way; it is the pre-existing flake recorded above until someone catches its
goroutine dump, and nothing here touches the code it waits on.

*[Superseded by §8.20, which caught that dump and fixed the race: the paragraph's
refusal to claim either way was correct - the cause was never in anything near it.]*
### 8.10 Nothing writes a trajectory because a session ran

Maintainer's ruling: the `.traj.json` file at session end should be an explicit
export, not a side effect. The side effect was worse than "at session end" sounds -
`host.trajectoryPath` derived a path for **every** session, children included, and
`Loop.save()` rewrote that whole file after every step, so a run quietly produced a
growing JSON document in `~/.mini/trajectories/` whether or not anyone wanted it.

> **Historical:** the per-run `-o` flag and `mini -p` are gone; `agent.output_path`
> and `mini sessions export -o FILE` are the surviving named-output paths.

Now `Process.explicitOutputPath` returns a path only when the human named one -
`Spec.OutputPath`, `-o`, or `agent.output_path` - and "" otherwise, which `Loop.Save`
already treats as nowhere to write. `mini -p -o traj.json` keeps working exactly as
before, per-step and crash-durable, because that path was asked for. A child gets
nothing even if its spec carries a path: the parent's artifact is the parent's, and
the collision §4 item 3 was written to prevent is now prevented by there being
nothing to collide rather than by giving each sibling its own file.

`mini sessions export [-o FILE] [uuid-prefix]` and the window's `/export [path]` (plus
`Session ▸ Export this session's trajectory`) produce the document **from the store**,
which is the transcript's source of truth. That is what lets one code path export a
live tab, a session that ended last week, and a subagent - and it is also why the
exported `info` block has no `config`: the store never recorded the configuration a
session ran under, and filling that field with today's config would attach a document
to the past that the past never had. `Loop.Serialize`'s richer shape, config included,
is what an explicit `-o` writes, for the run doing it right now.

The lookup is `Store.FindAny`, which is `Find` without the `kind = 'top'` filter, and
the separation is deliberate: that filter is the whole enforcement that a subagent is
not resumable and not removable by a human (§5.4, §5.11), and both `-r` and
`sessions rm` resolve through `Find`. Export is a third question - *whose transcript
may I write out* - which those rules never spoke to, so it gets its own door instead
of a widened one. The window reaches it through one more `GUIOptions` port
(`Exporter`), so `ui` still does not know a store exists, and a tab exports the
session it shows rather than the session that happens to be visible.
### 8.11 Tool cards have a life: created, running, finished - and no panel

Three reports from the maintainer, one shape underneath them. A subagent did not
yield back to its parent (§8.4's correction). A transcript with a backgrounded job's
card jumped once a second instead of tracking the tail or staying where it was
scrolled. And the panel that showed a call that was running but not yet backgrounded
could fill the window and swallow clicks meant for the tab strip - "that panel should
not be there; it should just be another tool card."

**The panel is gone.** `Issuer.IssueCalls` now appends a card per call into the
transcript, in state `created`, *before* any job backing it exists, and the bottom
panel belongs to questions only. The panel was the second UI in the window: it
competed with the transcript for the center column, its `MinSize` could push the
window taller than the screen, and while it was up the tab strip could not be
reached. A card cannot do any of that, and it keeps the property the panel existed
for - a call that runs for two minutes says so for two minutes, in the column where
the reader is already looking.

**One call is one card.** `block` gained `tcid` (the tool call it tracks) and
`state` (`created` / `running` / `finished` / `ended`), and `commitBlock` *upgrades*
the card a call was issued into when its observation lands instead of appending a
second card below it. `ended` is the state of a call that never got an answer - a
cancelled step, a refused batch, a run that stopped - which `SettleCalls` marks on
the belt that already exists; a card backed by a live job is never settled, because
it really is still running.

**The tick rewrites, it does not rebuild.** `refreshJobCards` used to call
`refreshCommitted`, which evicts every materialized row and builds them again; under
a running job whose elapsed line changes every second, that was a once-a-second
rebuild of the transcript, and it moved the scroll offset under a reader who had not
touched it. A materialized card now keeps a handle on its own text widget
(`transcriptRow.body`, found once at build time), and `rewriteCardLines` sets that
segment, refreshes that one widget, re-measures that one row and re-lays the column -
no eviction, no jump. A row that is off screen needs nothing but its height
estimate. Rebuilding stays as the fallback for cards whose shape cannot be rewritten
in place (an accordion, or a card that gained a control).

**Focus, after the change.** Initial focus is the input. Nothing in the window takes
focus on its own any more: the panel that used to appear and disappear is gone, and
the only automatic focus move left is selecting a tab, which puts the caret in the
session the human just asked to look at. Card text takes focus when it is clicked,
because that is Fyne's selection model and the click was the human's; ⌘C gives the
keyboard back (§8.2). Typing without a preceding click therefore always reaches the
focused session's input.

Two matching rules that are easy to get wrong and are now pinned by tests: a call
with no tool-call id - every scripted model, and any provider that omits them - is
matched to its created card by command, and a card the belt already marked `ended`
is revived by the result that arrives a moment later, because `OnMessage` settles
before it commits. Without those, one call draws two cards, which is the failure
mode this whole change was at risk of trading the panel for.

**Not done, with the seams named.** Live output *streaming into a running
foreground card* still needs the loop to tell a front end where a call's result file
is when it opens the slot - `Recorder.OpenToolCall` already hands the loop that path
before executing, so it is one `Hooks` method (`OnCallOpened(action, path)`) plus
four implementations, not a redesign. And a subagent's card showing its steps and
token counts needs the child's stats reachable from the parent's job row, which
means exporting the `agentJobs` edge `host` already keeps in memory. Both are honest
gaps rather than half-wired controls: a card that claims to be live while showing
stale text is the lying affordance §8.6 refuses to ship.
### 8.12 Live cards: a running command's output, and a running child's progress

The two gaps §8.11 left named, closed.

> **Historical:** this passage's "print mode implements neither half" names the
> retired front end; `CallOpener` is now reached from the window only.

**A foreground call's card follows its output.** The loop opens a call's result file
*before* executing it - `Recorder.OpenToolCall` returns the row with the file already
open - and that is the only moment the path can be handed to a front end, because
after the call there is only the result. So `agent` gained an optional `CallOpener`
(`OnCallOpened(action, path)`), asserted on `Hooks` the same way `Issuer` is asserted
on `UI`: print mode implements neither half and nothing is forced onto it.
`Interactive` forwards to a `callObserver` the GUI implements, and the card a call was
issued into becomes the card that tails its file - through `tailFile`, the same
bounded window the model is given for the same path, so the card and the conversation
cannot disagree about what a command printed. `childHooks` forwards the seam when the
attending front end wants it, so giving a child its own tab cannot quietly take the
live card away from it; `bubblingHooks` does not implement it, because an unattended
child has no card to fill.

**A subagent's card reports progress**: `host.Process.ChildOfJob` exposes the
in-memory parent→child edge the registry already keeps, and the card prints the
child's steps, cumulative tokens and cost from its live `Snapshot`. The child's
transcript is one click away in its own tab; what the parent needs from the card is
"is it working, and what is it costing me". A bash job's card gains no step counts it
cannot know, and a child from an earlier process - not in the in-memory edge - says
nothing rather than guessing.

**The gap this section first recorded, closed the same day.** The streaming worked but
the foreground card still took the rebuild path, and the cause was one condition, not
the widget walk: `buildRow` captured a row's text handle only when
`committed[i].job != ""`, so a card that was live because the loop named its file -
and not because it tracked a job - was built with no handle, and `rewriteCardLines`
correctly reported it could not rewrite in place. It captures on `live()` now, and the
test asserts both halves: the handle exists, and the tick that brings new output does
not replace a single row. The first version of that assertion passed vacuously for a
moment, because it compared row identity before the transition rebuild had settled -
which is the same lesson as §8.1, in a different costume: a test that cannot fail is
not a test of the feature.

Also gone: a duplicated `p.Jobs = jobReader(...)` in the print-mode setup, which
assigned the same value twice.

### 8.13 Bubbles carry their kind as an outline, and a window to look at it in

Coloured backgrounds are out, coloured outlines are in. A transcript card is now
the plain theme surface inside a frame in the kind's own hue - the same five
colours the fills used, at full intensity, half the theme padding thick (2 pt at
the default theme, floored at 1 pt). `fyneview.go`'s bubble section is the
change; `docs/ux-audit-2026-11.md` §10 is the survey amended to match.

**Why.** The fills were each accent blended 16-20% onto the theme background, and
the survey had already recorded the complaints: side by side the pale tints were
near-identical at a glance - only the violet was nameable - body text sat on five
different surfaces, and every kind missing from the map (note, exit, error,
system, and each free-form compaction title, which cannot match a fixed key) fell
to the same 9.4% grey. An outline carries the same hue without putting the colour
under the words it has to be read through. `bubbleFill` and `blendOnto` went with
the fills: one client each, and the client is gone.

**One polygon, not two shapes.** `canvas.ArbitraryPolygon` grew
`StrokeColor`/`StrokeWidth` in Fyne 2.8 and both painters honour it, which was
checked before depending on it: the GL fragment shader strokes **inward** from the
path (`fill_mask = smoothstep(-strokeWidth + edgeSoftness, -strokeWidth -
edgeSoftness, dist)`, so the frame lands inside the bubble's own box), while the
software painter strokes centred but grows the texture by `VectorPad =
StrokeWidth + 2` and offsets by `-pad`, so nothing clips there either.
`bubble.points` did not move by a point - and did not need to: the tail's flanks
are already part of the closed perimeter, so the tail outlines for free and no
line is drawn across its mouth. Had the primitive not stroked, the honest version
of this change would have been a second inset polygon and a comment explaining
that the border was faked.

**Opaque is still the property, and that is a bug story.** `bubbleAccent`'s
entries were three-field composites, so every hue had `A: 0`. As *blend* inputs
that was harmless - `blendOnto` set alpha on its result and never read it - and
it is invisible to a test that only asks what colour was assigned. As a **stroke**
the same zero is a fully transparent line: the bubble is there, the frame is not,
and nothing fails. Every literal now says `A: 0xff`, with a comment. What caught
it was a scratch test that rendered a real area through `test.NewWindow(...)` and
counted painted pixels; that scratch became `TestGUIBubbleOutlinesPaint`, which
asserts the hue forms a **ring** - accent pixels exist at the edges, none appear
in the centre band, and they never cover more than a quarter of the card. So "the
colour went back in the background" fails a test rather than a review. The same
probe found that `test.NewCanvas()` cannot do this at all: it has no painter, and
its `Capture()` returns a blank image - a convincing way to write a rendering
test that can never fail, and the reason the test builds a window.

**The header question this opens, pinned rather than answered.** `areaColor`
takes a kind label and returns `theme.ColorNameForeground` for all of them. Under
a tinted fill that was a readability fix (same-hue text on a same-hue surface -
blue on blue, amber on amber - was near-unreadable). With the colour moved to the
frame there is no readability problem left to rescue, and what is left looks like
a hook that ignores its argument, which is indistinguishable from unfinished work;
the survey's §7 had it on the dead-code list for exactly that reason. It is a
decision, so a test says so: `TestGUIAreaHeadersAndAlignment` now asserts every
kind's header stays foreground (verified non-vacuous - pointing `areaColor` at a
hue fails it). Flipping it is one function, and that assertion is the thing that
has to fail on purpose. Worth naming for whoever picks this up: the hierarchy
inverted. The frame is now the loudest coloured thing on a card and the header is
the only neutral part of it, so the header *text* is doing all the non-chromatic
work of saying which kind this is - and for the kinds sharing the neutral frame,
it is doing all the work, period.

**A mockup command, because looking is cheaper than arguing.** `go run
./cmd/bubblemock` opens one card of every kind through the same `blockCards` the
app uses, with outline weight, outline strength, light/dark and the pre-redesign
tinted fills on knobs (`ui.ShowMockup`; `mockOldTint` is a deliberate copy of the
deleted blend so the before picture cannot drift toward the after one). It is a
**command** and not an env-gated test for a reason worth keeping: the first
version was a test, and a Fyne window must be built on the process's main thread,
which a test function never is - it started, created its objects, and drew
nothing, with no window, no error and no output. And a mockup only earns its keep
if it reproduces the *constraints*, not just the colours: the first window
stacked its cards at full viewport width, putting every card's right edge - and
every scrollable card's own bar - on top of the transcript scrollbar, the exact
mis-grab `scrollbarGutter()` exists to prevent. `newMockup` insets the column by
that same function rather than a number, so the tool cannot disagree with the app
silently, and `TestGUIMockupLeavesScrollbarGutter` holds it.

**Not done, on purpose.** Neutral crowding: note, error, exit and compaction
still share one frame, and it is more conspicuous now that it is a real line
rather than a wash - deferred, to be given distinct hues or dropped. Amber on the
light variant is the weakest of the five and stays. No hues were invented, no
hues were changed, and nothing else about the card moved.

### 8.14 Which side of the transcript a card sits on is who spoke

Reported against the GUI: text the user typed showed up as a `harness` card.
Fixed, and the fix is decision 5/13 applied where it had not been.

**The derivation was the bug.** `messageKindLabel` classified a user-role block by
asking whether `subtype` was one of a short list of human-authored
`interrupt_type` strings, and sent everything else left as harness feedback. That
list was written when the only kinds in existence were unwrapped entries and
steering, so every human-typed kind added afterwards was mislabelled by default -
the comment typed at the interruption prompt, and the next thing typed at the
ready line. Nothing failed, no test complained, and the user's own words arrived
wearing the harness's colour. A rule of the form *"this, this and this are the
human's; everything else is ours"* is a claim that the list is complete, and the
list is never complete.

**Authorship travels with the message.** `ui/blocks.go` gained `block.typed`, set
from `extra["user_typed"]` (`userTypedKey`), and `ui/slash.go` gained `userWords`
next to `interruptUser` for the two sites where the sentence came off the
keyboard. The wire format is otherwise untouched - `interrupt_type` keeps its
values, so the model reads what it always read and stored transcripts keep their
shape - and the subtype list stays as the fallback for sessions written before the
marker existed. Marking the *case* rather than teaching the view to see through
each new wrapper is the difference between fixing this bug and fixing it again the
next time a kind is added.

**What stays harness, and why.** Rejections, format errors, job updates, a
parent's message to a child, and "Temporary interruption caught." - a cancellation
the human chose not to comment on. The test is who wrote the sentence, not whether
the human is mentioned in it: `"Interrupted by user: X"` is the harness recording
an interruption, but the X came off a keyboard and the transcript is showing the
human what they typed. A harness report borrowing the user's side of the window is
the §8.6 lying affordance with a colour and an alignment attached.

**The framing this drags into the open.** `"UserNewTask"` and its wrapper - "The
user added a new task: ..." - belong to a model of the UI where a run is a
sequence of discrete tasks. It is not: in a session the turns build on each other,
and the next thing typed is the conversation continuing. The display now says so,
because a human-typed message reads as the human's whatever the type is named; the
prompt title (`newTaskTitle`) and the sentence handed to the model still use the
task framing, and changing *those* changes what the model reads, so they are a
separate decision with its own commit.

**Pinned** by a table (`TestGUITranscriptSideFollowsAuthorship`) that includes a
subtype invented on the spot, by a round-trip test on the message itself, and by
both flows end to end - each checked to fail against the old condition. Mid-run
steering was already right and still is: it is echoed unwrapped, so the narrower
truth is that the same keystroke was mislabelled only where a prompt takes it as
an answer.

### 8.15 The harness stopped narrating the human's turns

`docs/harness-turn-framing.md` surveyed six harnesses and the chat server to
settle whether the framing sentences §8.14 left standing were doing any work.
They were not, and four of them are gone.

**What the survey found.** `"The user added a new task:"` exists in mini and in
`mini-swe-agent` and in none of crush, zero, oh-my-pi, qwen-code or little-coder.
Every control event that is *about a call* - cancelled, refused, malformed, never
run - goes into that call's result in all six, usually with a structured field
beside it (`StopTurn`, `isError`, `Meta[policy_refusal]`, `details.__synthetic`).
Where harness text must occupy the user slot, it is a directive addressed to the
model ("do not retry", "retry if still needed") or it is labelled - pi carries
`attribution: "user" | "agent"` orthogonally to role, qwen wraps injections in
`<system-reminder>` with a recognizer, crush computes `IsPrompt()` from the
message's parts. Nobody writes a sentence in the human's voice about what the
human did. Two corrections worth keeping, because they argue against a naive
reading: sushi validates the role *vocabulary* but neither tool pairing nor
alternation, so closing a dangling call is the harness's job; and zero's
`is_error` reaches no provider at all, so words are genuinely load-bearing - the
fix is the right slot, not silence.

**The four changes.** The ready line and the interruption comment now send what
was typed, verbatim, and the `user_typed` marker from §8.14 carries the
attribution. A refusal is reported per call: `model.Interrupt` gained
`Observations []env.Result`, the loop feeds them to `FormatObservations` on the
`BeforeExecute` failure path, and each refused action's `exception_info` says
"action was not executed: refused by the user; do not re-run these commands
unchanged". `rejectMessage` and `newTaskMessage` are deleted. A resumed task
arrives verbatim too, marked with `model.UserTypedKey` - the literal moved to
`model` so the UI and the loop cannot drift apart on a string.

**A decision that changed during implementation.** §8.14's plan kept a
session-state restatement on resume. It did not survive contact with the rule: a
sentence in the human's slot is either a false claim of authorship or harness
prose wearing the human's, and the honest third channel has no reliable position,
because sushi folds every system message after index 0 into the head
(`chat.zig:95-127`). So the resume path sends the task and nothing else. If a
resumed model turns out to need "you are continuing, not starting", that belongs
in the system template rendered for the resumed session - a prompt decision, with
its own evidence requirement, not a message to invent at runtime.

**Why mini was paying twice.** `agent.go` already padded every un-run action with
`NotExecutedResult()` (`rc -1`) and `model/sushi.go:296-297` strips `extra`
before the wire, so the narrated user turn duplicated a fact the observation had
already delivered, in a voice the model could only misattribute.

**Ordering is now a tested property.** zero's warning - "a user message between
tool_results breaks strict provider replay" - is why the refusal observations are
appended before the interrupt's messages, and `TestTypedTextRejectsAndReappearsInHistory`
asserts that order rather than trusting it. Two assertions were *removed* while
doing this because the scripted models' observation templates render rc and
output only: an assertion about `exception_info` there could not have failed. The
reason text is asserted where the template can show it, and a comment in the
other test says why it is not asserted there.

**Still standing.** `"Temporary interruption caught."`, `"Switched to human
mode."` and the format-error prompts are harness-authored and render as harness
cards - correctly, and unchanged. Legacy transcripts still classify through the
§8.14 fallback. Print mode remains blind to all of it (`Print.Message` labels
every user-role row `User:`), which is the §7 drift, narrowed but not closed.
The human-facing prompt still reads "Agent is ready. Type a new task." -
which §8.16 narrows for the one case where the agent is stalled rather than done.

### 8.16 Repeated tool-call failures teach, and hand back; they do not end the run

**The symptom was the program exiting.** A session whose model kept producing
malformed tool calls quit the window, and the human had been asked nothing on the
way out. The chain was four links long and each of them was sensible on its own:
`Loop.handleFormatError` counted the failures, and at `max_consecutive_format_errors`
(3) appended an `exit` row with `exit_status=RepeatedFormatError`; `Run` saw
`lastRole() == "exit"` and broke; `GUI.drive` returned to `finish`; and
`guiView.showRunDone` treats a finished last session as the end of the app. The
link that was not sensible was the first. A model that cannot call its tools is not
a run that has nothing left to do, and it is very often one sentence from being
fine.

**A refusal now carries the repair, when the harness knows it.**
`model/callhint.go` exists because `Unknown tool 'python'.` and
`Missing 'command' argument in bash tool call.` name a symptom and leave the model
to guess the cure - and guessing three times in a row used to be fatal. The
guessing is mechanical: the harness is holding the exact `ToolSet` it advertised
and the JSON schema of every name in it, so a rejected call is answered with the
closest thing to what was written (`Did you mean \`job_kill\`?`), the complete list
this session may call, and the argument object spelled out from the schema
(`Call it with arguments {"command": <string>} (optional: ...)`). Every hint is
*derived*, never written beside the parser: a hand-authored example is a second
copy of the schema, and second copies are what §5.6's ToolSet was built to end.
Three decisions keep the guesses honest - the offered list always appears, a
near-miss is only named when it is inside one edit per three characters (a
confident wrong tool is worse than no guess), and a subagent's hint lists its own
set, so an error message can never offer a capability §5.6 deliberately withheld.
One shape per call, not one per complaint: bad JSON that also missed a key failed
twice, and repeating the hint is noise that displaces the conversation.

**The breaker hands over instead of exiting.** At the threshold the loop posts a
note saying how many calls failed and that the harness stopped, then asks the same
question a submission asks - `Hooks.OnSubmit`, the `confirm_exit` seam that already
refuses to treat the model stopping as the human being done. If the human answers,
their words continue the run and the counter **re-arms**: guidance is a fresh start,
and a model that fails again earns another trip and another question. That cannot
spin, because every trip past the first costs a keystroke. If nobody can be asked -
no hooks, `confirm_exit` off, stdin exhausted, or `host.childHooks` declining on a
subagent's behalf because its human is somebody else's - `OnSubmit` returns nil,
the exit row is appended, and the run ends exactly as it always did. The batch and
child paths are therefore unchanged in both history shape and outcome, which is
what makes this safe to do at all.

**This is why the seam is `OnSubmit` and not a new hook.** The window cannot run a
second `Loop.Run` - `drive` closes `runDone` once - so a hand-back that ended the
loop would have had to restart it, and the only honest way to park a session in
front of a human is the path that already parks it there. It also inherits
`Print`'s EOF rule for free (`errNoInput` at an `AskNewTask` prompt is the explicit
`/quit`), which is what keeps a non-interactive run from looping on a question that
will never be answered. Adding a fifth method to `Hooks` would have needed four
implementations and a fifth reason to get them wrong.

**One sentence in §8.15 changes shape.** It closed by noting "the human-facing
prompt still reads *Agent is ready. Type a new task.*" When the breaker hands over
it now reads *Agent stopped after repeated tool call failures. Type what it should
do instead.* - same `AskNewTask` kind, so the tab still raises its marker and every
slash command still works at it, but the window no longer calls a stalled agent
ready. The note is a `user`-role message with `interrupt_type=RepeatedFormatError`,
which is how a harness statement reaches the model inside the conversation and
still renders as the harness talking rather than the human (§8.14), so it needs no
second copy painted onto the canvas.

**Tested.** `TestRepeatedFormatErrorsHandTheSessionToTheHuman`,
`TestFormatErrorBreakerReArmsAfterGuidance` and
`TestFormatErrorBreakerEndsWhenNobodyIsAsked` hold the three outcomes at the loop;
`TestGUIRepeatedFailuresHandToTheUser` holds the window - asked, not quit, note
visible and attributed to the harness, guidance continued, and `/quit` the only
thing that ended it. `TestRepeatedFormatErrorsTerminate` still pins the
no-hooks shape, unchanged, and it is the test that says this change did not make
batch runs unkillable. On the teaching side: `TestRejectionTeachesTheRepair`,
`TestSubagentHintNeverOffersWhatWasWithheld`,
`TestNearestSuggestsOnlyPlausibleTypos`, `TestToolShapeIsDerivedAndStable`.
`TestExactErrorStrings` had its pinned sentence widened, deliberately, rather than
being loosened into a `Contains`.

### 8.17 The stream belongs to a call, and every row ends one

**The symptom was an interruption eating its own transcript.** Press esc while the
model was thinking, type the new prompt, and the turn that followed streamed into
the card already on screen instead of starting a new one - the output card reading
`previous turnthis turn`, the collapsed thinking marker counting both - while the
interrupted turn's card went blank, so the human's prompt appeared to have replaced
the text they had just watched being written.

**One cause, two faces.** `streamState` is retired by the callback
`GUI.blockFor` hands to `messageBlock`, and that callback was called from the
assistant branch of the role switch alone. It was the only branch that needed it -
an assistant row is the committed form of what just streamed - but a turn does not
always end with one. Esc mid-generation, a refused batch, a cancelled call, an API
error: `Loop.Query` returns before `addMessages(msg)`, so **no assistant row is ever
appended**, the buffers keep the aborted turn's text, and the next call's chunks
append to it. That is the concatenated card. The blank card was the same buffers
seen from the other side: `finalizeLive` read `GUI.StreamText()` on the toolkit
goroutine while the next assistant row cleared them on the agent one, so which text
the retired card got depended on which got there first - sometimes the previous
turn's, often nothing at all.

**So the rule is now "any row ends the call that was streaming."** `messageBlock`
retires the buffers for every role it shows, not just the assistant's - sound
because the loop appends only at step boundaries, never during a call, so a row
reaching the transcript is proof that whatever was streaming is finished. And
`finalizeLive` reads `liveStream.src` instead of the GUI: the live area already
holds the full text of both sections, even while thinking is collapsed, so what the
human was watching is exactly what the card carries, with no cross-goroutine read
left to race.

**Posting the clear is the part worth keeping.** Retiring the buffers where
`messageBlock` runs - synchronously, on the agent goroutine - was wrong, and the
test caught it: this session's own chunks are still sitting in the post queue, each
one painting from those buffers, and `streamChunk` returns early when they are
empty. Clear first and the pending chunks paint nothing, the live area is never
created, and an interrupted turn's text is lost outright - a worse bug wearing the
same clothes. The clear is therefore *posted*, which puts it behind every chunk
already promised and ahead of any the next call will send, in the order the queue
already guarantees.

**The retired card says what it is.** Kept as its own entry, the interrupted turn
otherwise reads as an answer that chose to stop short - and which of the two it was
is exactly what the human needs before typing again. So `block.interrupted` marks
it, and `finalizeLive` sets the flag, giving the header one extra word between the
kind and the metrics: `thinking · interrupted`, `LLM output · interrupted`. Both of
the turn's cards carry it, because being cut off is one event, and the mark is text
rather than a glyph because the tab strip already spends ⚠ on "a prompt is waiting
here" (decision 15) - a second meaning for the same character in the same window is
how a marker stops being readable. The area's `label` stays the message kind, since
the bubble outline and its colour are keyed to it: a mark qualifies a card's header
without moving the card into a different vocabulary.

**Tested on both halves.** `TestGUIInterruptedTurnStartsTheNextOneFresh` drives the
sequence directly (stream, interruption row, stream again) and asserts the new live
area holds only the new turn's text and that the two turns are two cards;
`TestGUIEscDuringThinkingHandoversIsItsOwnTurn` drives the real path - `esc` during
a streaming call, the interruption prompt answered, the run carried on - and
asserts the prompt lands as a `user` card, the interrupted turn keeps what it had
streamed, and neither `[thinking hidden: 20 chars]` nor a merged card shows up.
`TestGUIInterruptedTurnStartsTheNextOneFresh` also asserts both cards are marked and
that the turn which commits normally afterwards is not, and
`TestGUIAreaHeadersAndAlignment` pins the marked header's word order.
Each fix was verified to fail against its own half reverted, and
`TestGUILiveCardsAreCreatedAndGrownPerTurn` still pins the ordinary per-turn
lifecycle that this must not disturb.

### 8.18 The transcript has three regions, and a waiting card says so

**What the window used to do with a queued message was put it in the wrong place
and then apologize.** Steering typed mid-turn was appended to the committed stream -
so it rendered *above* the turn still running, between two turns the model has
already seen - and a note was pinned beside it: `(queued for the model's next turn)`.
A parent's `job_send` to a running child drew nothing at all until the boundary. In
both cases the transcript was claiming a message was part of the conversation when
the model had not been shown it, and the only thing correcting the claim was prose.

**Now the order of the transcript is the order of the conversation.** Top to bottom:
completed cards, the work in flight, what is waiting on it. The waiting region is
`guiView.pending`, materialized as `pendingRow` - a tail after the live row, attached
and detached by the same window rule that carries `liveRow`, so scrolling away from
the working edge takes it with the live area rather than leaving a stale card
behind. Each of its cards carries `block.queued`, and that puts the word
`pending` in front of the kind: `pending user`, `pending harness`. When the loop
delivers the message the mark is stripped and the card moves into the committed
stream at the position its message occupies in the history - one card, never two,
because delivery removes the waiting card before it commits the delivered one.

**Prefix, not suffix, and not a new kind.** `cardHeaderText` composes
`[region] [kind] [qualifier] [metrics]`, which is why it now takes both `pre` and
`mark`: `pending` runs into the kind with a space because it is a word *about the
kind* - "pending user" is a user turn that has not happened - while `interrupted`
(§8.17) is a separate fact and takes the bullet. Neither touches the area's
`label`, which stays the bare message kind, because the label keys the outline
colour, the bubble, and every lookup that finds a card by what it is. A state that
redefines the kind is how a taxonomy quietly doubles.

**The region is not virtualized, and that is deliberate.** `committed` keeps its
index space - `blockH`, `winFirst/winLast`, `newRow(i)`, the card-rewriting lookups
by index - describing committed history and nothing else. The waiting region is a
handful of rows at the working edge, rebuilt wholesale when it changes. Folding
ephemeral rows into the virtual window would mean every one of those indices can
shift under a running job, to save rendering a few cards nobody scrolls to.

**One producer, one drawing.** Both kinds of queued message now arrive through the
loop: `Loop.QueueMessage` announces what it accepted to an optional
`agent.QueueNotifier` on the hooks, so the GUI draws the card and print mode says
nothing - it prints the message when it lands, and a printed line cannot sit waiting
out of order. Steering dropped its local echo for the same reason: two call sites
drawing the same card is two rules about when it appears, and they had already
drifted (one drew, one did not). The notifier is the first Hooks method that can
arrive on **another goroutine** - a parent's `job_send` reaches a child's loop from
the parent's tool call - so its contract is "record or post, never paint, never
block", and `TestQueueMessageNotifiesAFrontEndThatWantsIt` enforces the
never-block half by reading the transcript back from inside the callback, which
hangs rather than passes if `QueueMessage` announces under `l.mu`.

**Forwarding is by hand, so it was checked by hand.** `host.childHooks` names every
hook it wraps, which means an unforwarded optional seam degrades to silence instead
of an error - exactly how a feature that works in the session you are typing into
can do nothing in the one the message is addressed to. `childHooks` forwards it
conditionally, the way it forwards `OnCallOpened` (§8.12); `bubblingHooks` answers
it with an explicit nothing, because an unattended child has no canvas of its own
and the parent's transcript must not grow rows the parent never spoke.

**Tested.** `TestGUIQueuedMessagesWaitBelowTheWorkInFlight` runs the real thing - a
command executing, a turn streaming over it, steering typed, a parent message
queued - and asserts the waiting cards sit below the live text, that neither the
`queued for the model` sentence nor any `pending` mark survives delivery, and that
each message ends up exactly once, above the turn it was meant to steer.
`TestGUIWaitingRegionHoldsAndReleasesItsCards` pins the region's own mechanics,
including the rebuild that a thinking toggle triggers and oldest-first retirement of
look-alike messages. `TestGUISteeringLandsInTheHistory` was rewritten rather than
deleted: it asserted the note, and now asserts the mark and its removal.
### 8.19 Cards count tokens, the footer keeps the money

**Four numbers wore two labels.** A card's header took `completion_tokens` - one
turn's output - while the footer took `total_tokens` - one call's prompt *plus* its
reply - and both said `tok`. In a real step the prompt dwarfs the reply, so a card
reading `254 tok` under a footer reading `1254 tok` invited exactly the wrong
inference: that the footer was summing the cards. It was not summing anything; it
was one call, dropped into a list whose step count and cost were both to-date -
three figures in two different tenses, unmarked.

**A card shows what its step cost the model to read, not how big the conversation
is.** `LLM output · in: 249 out: 146 · 1.2s`. `in` is deliberately *not*
`prompt_tokens`: a request carries the whole projected context, so that field is the
size of the conversation and it grows every turn until a compaction resets it. What a
step added is the part the KV cache could not serve - `prompt_tokens` minus
`prompt_tokens_details.cached_tokens`, clamped at zero - which is precisely the
quantity sushi already computes for its own prefill rate (`generate.zig
prefillTokensPerSec`: "the tokens actually pushed through the model (prompt minus the
prefix served from KV cache)").

That was cross-checked against the server rather than reasoned about: 5,923 requests in
a live log show steady-state steps of ~36k prompt with ~35.8k cached, i.e. **249-300
new tokens a turn**, and the run's summed new input is 9.7M against 816M of summed
`prompt_tokens` - a factor of 84. `formatChatUsage` emits `cached_tokens` unconditionally
("0 when cold"), so a cold call showing its whole prompt is the right answer rather than
an overcount, and a provider that omits the details block is reporting no known reuse.

`model.Usage.UncachedPrompt` in `model/usage.go` (formerly `model.UncachedPromptTokens`) is now the single definition of that subtraction, used by
`Sushi.cost`, by the loop's running total, and by the card - so the `in:` on a card and
the `in` money beside it are one quantity by construction, which they were not when the
card counted cached tokens and the price did not. A half the server did not report is
still left out rather than zero-filled, because "in: 0" would claim the model read
nothing; a row stored before any of this falls back to `total_tokens` and labels itself
`1254 tok` so it cannot be mistaken for a half.

**Money left the cards entirely, because it rounds to a lie there.** Pricing is per
million tokens, so one turn's cost is routinely a five- or six-digit decimal, and
several models in one session make it worse: the cheap one used for summaries really
does cost fractions of a cent per turn. A card printing `$0.00` beside a turn that
just read 40k tokens is read as "that was free", which is worse than printing
nothing. So cost is a run-level figure and lives in the footer alone:
`$1.00 (in $4e-05/out $0.0005)`. The split is real money, so it comes from where the
money is computed - `Sushi.cost` now returns `(total, in, out)` and writes
`cost_in`/`cost_out` into the message's extra, beside the cost the limit is compared
against. The loop accumulates all three, so the footer's halves add to the footer's
total by construction, and a resumed or exported transcript shows the same split the
turn cost when it ran. Recomputing it in the UI would have meant a second copy of the
cached-token and pricing rules - the number-written-twice this file has been arguing
against since `ToolSet`.

**`money` widens before it zeroes out.** `$0.00` was the bug, so the formatter takes
four digits below half a cent and `%g` below that, rather than settling on a fixed
precision that still rounds a tenth-of-a-microcent turn to nothing. Verbose in the
extreme case, and the extreme case is the one where a clean number would be a false
one. A model with no pricing configured has no cost to show and shows none: nothing is
invented, and no zero is printed as a fact.

**Cumulative, in the same tense as its neighbours, and not called "input".** The
footer's token pair is the run's total, gathered in `Query` beside `l.Cost` rather
than re-derived from the transcript - compaction removes turns from the context, not
their cost from the bill, and a recomputed sum would quietly disagree with what was
charged after a compaction.

`prompt_tokens`, however, is a **per-request** figure: every call re-sends the whole
projected context, so summing it and calling the result `in:` produces a footer reading
`in: 820000` beside `ctx 40k (15%)` - twenty times the context on a 40-step tool loop,
which reads as a broken counter rather than as anything true. The first cut of this
change did exactly that, and the number was caught by being looked at.

The interim answer - label that traffic `sent:`, and keep the card showing a request's
whole prompt - measured the wrong thing twice and dressed it as two different questions.
What a step reads is the uncached suffix, and that quantity *is* additive, so the label
became true rather than being hedged: the footer now prints `in: 1749 out: 281`, which is
the sum of the cards above it, and it sits **below** the `ctx 36k` beside it, which is how
a per-step total and a context size ought to relate. `ctx` remains the size, where it was
already correct. The claim this section made a moment later - that a card's per-request
pair "is correct - one call's prompt, one call's completion" - was the error that let the
first cut through; it is recorded here rather than removed, because "correct for one
request" and "what the reader wants from one card" are not the same test.

This also fixes the subagent job card, which had inherited the same misleading field:
`cmd/mini/jobs.go` reported the child's *last call's* `total_tokens` as its progress
figure, so a subagent looked like it had done one call's worth of work however long it
had been running. It now reports `in + out` on that same per-step basis.

**The estimated context says it is estimated.** `prepareContext` already knew whether
the figure it published was anchored on server-reported usage or carried by the chars/4
stopgap, and dropped the flag on the floor. `Snapshot.CtxReported` keeps it, and the
footer prints `ctx ~9k (28%)` when there is no anchor at all - the honest label for a
number that decides whether the next turn compacts. It is deliberately about the anchor
and not about the whole figure: whatever is appended after the newest reported reply is
always estimated on top of it, so tilting that too would put a tilde on nearly every
step of a tool loop, where a reply is inevitably followed by the observations it
produced. A mark that is always on says nothing by the third turn (and §8.16
made the same argument about a tab always carrying ·).

**Tested.** `TestRunTotalsAreCumulativeAndSplit` runs a loop with two priced calls and
asserts the published figures are the pair summed over both rather than the last call's
combined figure - including that 1000 tokens of context re-sent twice is reported as
2000 *sent* and never as an input size - that the money halves add to the billed cost,
and that anchored usage suppresses the tilde. `TestRunStatsTotals` further asserts the
footer labels no token figure `in`, on a 40-step fixture whose summed prompt count is
twenty times its context. Print mode reads the same usage object through the same
helper, so no front end can show a per-turn input figure that its own bill disagrees
with. `TestRunStatsTotals` pins the footer's wording, the absence of a
split when pricing is unknown, and that `money` cannot render a non-zero charge as
zero. `TestUsageUncachedPrompt` pins the subtraction's edges - warm step, cold call,
missing details block, integer counts, the clamp when cached exceeds prompt, nil usage -
because three callers now depend on one answer. `TestCardInputIsTheStepsNewTokens`
asserts a 36k-token request with a 35,751-token cache renders `in: 249`, and that its
header's token figure and its priced input half are the same 249. `TestGUIAreaHeadersAndAlignment` asserts a card header contains no `$` at any
size, and `TestGUISessionsStreamIntoTheirOwnTranscripts` was moved from cost to tokens
as its per-session discriminator - once cost left the cards, that assertion was
checking nothing, and the cross-session bug it exists to catch is still caught. Print
mode's per-step banner still carries its cumulative cost, because in a stream of text
that *is* the footer.

### 8.20 Three things the transcript asserted that were no longer true

**The resume banner is worth one read.** `resumed session 01hx (12 turns)` opens every
continued window, and it stayed at the top of the transcript forever, pushing the first
real turns out of view while repeating something the human had already acted on. It is
now retired by the first keystroke in the input (`noteLocalTransient` +
`retireTransient` on `chatInput.TypedRune`) rather than on submit, so the banner is gone
before the message it prompted is written. Removing a row from the *middle* of the
committed stream shifts every later index, which is why the retirement goes through
`rebuildAll` instead of a repaint, and why the recorded slot is cleared before the
removal: a second keystroke must not evict whatever row now sits at that index.
`TestGUIResumeNoteIsTransient` types three times for exactly that reason - the card
beside the banner has to survive all of them.

**A resumed window stopped replaying the previous run's ending, and a cancelled run
stopped being called a failure.** Two separate wrongnesses in one card. The store keeps
an `exit` row per run, so a session resumed twice replayed one ending per ending - the
latest of them routinely saying `✓ RuntimeError` / `context canceled`, which is what
pressing quit on the last session had recorded. An exit row is a boundary between runs,
not a turn in the conversation, and this window is about to write a new ending, so
`prepareTranscript` no longer draws them; the row stays in the store, where
`mini sessions` and export read it. The label was the other half: every interactive
quit arrives at `handleUncaught` as `context.Canceled`, and `exitStatusName`'s
fallthrough called that `RuntimeError`. Nothing failed. `model.KindCancelled` says what
happened, in the row, in the footer's `run finished:`, and in the report a parent reads
about a child it ended - and because `sessions.exit_status` is written *only* from that
row (`session/turns.go`), the row still has to exist; the fix was the word, not the
record. `TestGUIResumeDoesNotReplayTheOldEnding` pins the replay; a genuine bug still
classifies as `RuntimeError`, which `TestUncaughtErrorEndsRun` continues to pin.

**The quit and close guards ask about work, not about run state.** Both armed on
`loopRunning() || liveJobs() > 0`. But `loopRunning()` means only that `Run` has not
returned, and a loop parked on a prompt - the ready line, a confirmation, an
interruption comment - has not returned while doing nothing at all. Every ordinary idle
window therefore demanded a second press, which trains a human to double-tap past a
warning that is meant to mean something. `GUI.working()` now asks whether a step is
executing (`Loop.InTurn()`, which reports the same handle esc cancels rather than
inventing a second notion of busy), whether work was handed off and has not reported, or
whether a job has finished without its result reaching the model - and treats a session
waiting on a person as the clean stopping point it is.

**Paused is not idle while its turn is still running.** The first cut of `working()`
excluded paused sessions, which is wrong in the dangerous direction: `/pause` means
*finish what is running, then hold*, so a paused session with a command burning has work
in flight, and treating the flag as idleness would have let one keystroke end a
twenty-minute run that merely had the hold set. `TestGUIPausedSessionIsIdleOnlyOnceTheTurnEnds` asserts
both halves - working while the command runs, idle once the loop
reaches its boundary - and was verified to fail against the first cut.

**The quit guard's first real test subject was the suite.** Making an idle window leave
in one press removed the accidental `quit()` arming that had been masking the flake
recorded in §7, and the goroutine dump that note asked for arrived on the first
full-suite run afterwards - confirming the earlier diagnosis rather than contradicting
it, and confirming once more that the cause predates the tab strip, which a bisect had
already established. Fixing it is §8.20's only change to test plumbing beyond its own
assertions: three unbounded `<-done` waits became bounded, the trajectory test's
`/quit` now waits for the prompt to be standing again - as does
`TestGUINextTurnAtTheReadyLineIsTheHuman`, which carried the same race behind a
different signal - and its run got a cancellable context so a failing assertion cannot
wedge the package. The new guard test failed its first `-race` runs for the same class
of reason and learned the lesson twice over: it waited on `Snapshot().Calls == 0`, which
can be true *before* the loop has a turn to cancel, so the assertion it fed was flaky;
and switching that wait to `InTurn()` - the very predicate under test - would have made
it pass while proving nothing. It now blocks on a channel the model signals from inside
`Query`, which establishes the step bracket causally, because `Query` is only ever
reached from inside `step`. A suite whose hangs outlive its
assertions tells you nothing about which change broke what - which is why this one had
been carrying an unattributed flake for two increments.

**A transient card cannot be asserted by polling for it, and §8.18's test learned
that the hard way.** The steering test added last round waited for the `pending user`
card to appear, and it failed about one run in four under `-race`: the queue drains at
the next `Query`, this scripted run reaches it in milliseconds, and a keystroke that
lands after the boundary never produces a waiting card at all. The assertion is gone -
not lengthened - because the card's transience is the feature, and no deadline fixes a
predicate that is sometimes legitimately never true. That test keeps its actual
subject, where the message lands in the history, which is deterministic; the waiting
region is covered by `TestGUIQueuedMessagesWaitBelowTheWorkInFlight`, which first waits
for a command to be genuinely running and so cannot have its queue drain underneath it.
The lesson generalizes: assert a transient state by making it hold, not by hoping to
catch it.

**Why reading loop state from the canvas thread is safe.** `working()` takes `l.mu` from
the toolkit goroutine, which only works because of a discipline stated where it matters:
`addMessages` documents that the lock covers the append and nothing else, precisely
because holding it across `Hooks.OnMessage` would deadlock against a front end that
reads `Snapshot` back through the same mutex. `CancelTurn`'s handle is the field
`InTurn` reads, and it is set and cleared inside `Run`'s step bracket, not under any
lock the UI also wants.

> **Historical:** the hand-assembled `--print` front end named below was retired;
> `GUI.Resume` is now the only path that restores a tab.

### 8.21 A window remembers its tabs, and can take back ones it dropped

**The rule.** A GUI run restores the sessions its tab strip was holding when it last
ran, however each of them ended, and its Session menu can take back any number of the
conversations it is not showing - each one chosen as a top-level session, and each one
restored together with the subagent tabs that were open beside it. Before this, closing a
tab or quitting lost the conversation until somebody typed `mini -r` with the right
prefix, and a process that died took the whole strip with it.

**One column, `sessions.shown_order`.** 0 means no window was displaying it; a
positive value means one was, the number being its position in the strip. Membership
and order share a column because the second is meaningless without the first, and
because restoring three tabs in the order the human left them is the difference between
"your sessions came back" and "some sessions came back". Values need only be monotone,
not dense - a closed tab leaves a gap and an ordering survives gaps - but the window
renumbers the whole strip on every attach and close anyway, which is two writes' worth
of cost on a handful of tabs and leaves a column that cannot accumulate positions no
window ever held.

**It is memory, not a lock, and the code that reads it must know that.** A process that
died leaves nonzero values behind deliberately: restoring what was running regardless of
how it ended *is* the crash case, so the column is not filtered by `exit_status` and must
not start to be. That has a consequence worth stating plainly - **`shown_order > 0` does
not mean a session is open**. So the question "is this session already in the strip" is
answered by the strip (`shell.holding`), never by the database, and the store offers the
window no read at all (`ui.Displayed` is one setter) to keep it from being tempted to
treat its own last write as news. One-driver-per-session stays enforced where it always
was: `host.Open` refuses a duplicate handle in-process and the owner stamp refuses across
processes.

Only a GUI writes the column. Batch and print runs leave it 0, so a scripted session -
however many thousands `mini -p` runs through - never resurrects into somebody's window.

**Reopening is the resume path, not a new one.** `host.Session.Reopen(id)` resolves a row
by exact id and hands it to `Process.Open` with `Spec.Resume` set, so it gets the transcript
via `Session.Transcript`, the stored system prompt winning over a changed config, the
ledger restored onto the loop (`l.Cost, l.NCalls = sess.Cost, sess.NCalls`), and
`ResumeMsgs`/`ResumeNote` for the front end - the same six things `mini -r` does, because
it is the same code. Two things it cannot restore, recorded rather than glossed: the
configuration is the one this process resolved, since the store keeps no config beside the
row (already true of `OpenSibling` and `-r`), and anything that never reached the store -
a command still running when the process died is gone, and `Open` sweeps its job row to
orphaned exactly as it does for any resumed session.

**Reopen reaches subagents, and that is a deliberate exception with a boundary.** A child
is not an endpoint for `mini -r` or `mini sessions rm`, and `store.Find`'s kind filter is
what keeps that rule from depending on every caller remembering it (section 5.4). It stays
exactly where it is: `Reopen` resolves through `Store.Get`, the widened lookup export
already uses, because a child that had its own tab was being *read* by the human and a
strip that comes back missing half its tabs is not the strip they left. What the child
comes back as is decided by its row - its kind still selects the child tool set, its title
still names the tab, its parent is still its parent.

**A subagent is restorable and not selectable.** The exception above is a capability in
`host`, and the first picker mistook it for a listing rule: children appeared as rows of
their own beside their parents. They do not. Nobody goes looking for a helper as a
conversation - they go looking for the conversation that made it - and a list where
picking one row can imply another is a list whose checks do not mean what they look like.
So the picker lists top-level sessions, full stop (`Store.List`, whose `kind = 'top'`
filter is the same one `mini sessions` answers with), and the children come back *with*
their parent: `reopenSet` expands one checked id into the session and every subagent that
was open beside it - which is `shown_order > 0` on the child row, the strip's own memory
again, and the reason `Store.OpenSubagents` exists rather than a filter written at the
call site. A child whose tab the human had closed stays closed: shutting a tab is not the
same act as quitting the window, and resurrection is not restoration.

The set is read at the moment of restoring, not carried on the row from when the list was
fetched, because which children were open is a fact about a window that may have changed
meanings since. Each member then goes through the same `reopenSession` the single case
always did, so a restored child is claimed, ledgered and transcripted exactly like a
restored parent. One more consequence: this window already holding a member is *not* a
failure to report - the tab is there - so `restoreSessions` skips it instead of letting
`host` refuse a second handle and telling the human something went wrong.

**A gap this surfaced, and fixed: only the primary session knew its own id.**
`SetSessionID` was called at one site in `cmd/mini`, for the session the CLI was started
on. Every other tab - a spawned child, a sibling from the "+", a restored one - was built
through `sessionGUI` without it, so their transcript headers named nothing, `/export`
answered "this session has no stored id to export yet", and a restore could not have
recorded their positions at all. The id now travels in `GUIOptions`, set by `sessionGUI`,
which is the one funnel every session in the process reaches a window through; the
standalone call is gone. That is the same argument the funnel was built for - a path that
must be wired identically cannot be allowed to be wired at call sites.

**The picker is four columns, not one sentence.** Each row shows the check, the
session's name, the checkout it ran in, and when its tree last moved - and filters as you
type over exactly what it displays. The first version composed those into one string,
`title · project · N steps · 2026-11-19 14:03`, which reads acceptably for a row and badly
as a list: nothing lines up, a long checkout path pushes every timestamp to a different
place, and a human comparing two attempts at the same task is comparing prose. Separate
columns are also what the check needs - a row you can identify at a glance is a row you
can safely tick without reading twice. The project column keeps the *end* of a path
(`shortenPath`) rather than the beginning a sentence would keep, because a checkout is
identified by its last segment: head-clipped, a human's whole set of repositories reads
as `/Users/victor/src/l…` and the column has stopped doing its job.

The uuid still addresses the row and is still not shown: a list of ids is only usable by
somebody who already knows which one they want, which is the opposite of reopening
(`mini sessions` still prints ids, for copy-paste). Two rows that would otherwise be
indistinguishable - same name, same checkout, same minute - get the head of their id
appended on *both* sides of the collision, so neither is addressable by a rule the other
does not follow, and the forty-eight rows that nobody else matches stay unmarked.

**The fourth column is the tree's, and that is borrowed, not invented.** A row's
`LastActive` is `Store.TreeActivity` - the same `MAX(updated_at)` over the same tree
grouping `PlanGC` uses to decide idleness, extracted into a shared constant rather than
written a second time. The reason is not tidiness: a parent that dispatched a helper an
hour ago and has said nothing since is *not* an hour stale, and ranking it by its own row
timestamp puts two attempts at the same task in the wrong order in the one list whose job
is telling them apart. One definition of "when did this tree last move" also means the
picker and the collector cannot disagree about which sessions are old.

**Checks, not radios: one picker, many sessions.** Reopening is a batch operation - the
strip a human lost was usually several tabs, and they want them back in one go - so the
view ticks rows and the button acts on everything ticked, in the order the list showed
them, which is the order the strip is then built in. A row the filter hides loses its
check rather than keeping it out of sight: acting on what the human cannot see is the
picker answering a question nobody asked it any more. An `all` box applies to the visible
rows only, and pressing a button with nothing checked says so and does nothing, which is
what the first picker's "pick a session to reopen first" was reaching for.

**The action bar is pinned, the same way a session's input box is.** Heading, filter and
status above; rows between; buttons in the `Border`'s bottom object - the identical shape
`guiView.root` uses for the editor. This is not cosmetic. With the list unbounded the
buttons landed below the fold of an off-screen window, and with it bounded they still
have to be *somewhere the eye knows*: a human choosing twenty sessions scrolls the list
and expects the button to be where they left it, not further down the content.

**The view is a widget, not a feature.** `sessionPicker` knows rows, columns, checks, a
filter and a set of buttons handed to it as data (`pickerSpec`, `pickerAction`); it does
not know what restoring is, and nothing in it names the store, the strip or the window.
That is so the second question of this shape - "which sessions should I collect?" - can
be asked with a different heading and a different verb over the same scrolling,
filtering, checking and pinned-bar code, rather than as a second implementation of all
four that someone has to remember to fix twice. `TestPickerServesADeleteToo` holds that
shut: it builds the same widget over the same rows with a Delete action and asserts the
checked rows reach it. (Wiring a GUI delete is its own decision - it wants an arm like
the tab's ×, because `Store.Delete` takes the subtree and the result files with it - and
is not made here.)

**The candidate list scrolls, because its length is not the window's business.** The first
picker put a bare `RadioGroup` in the tab's layout, and the window that came up was taller
than the screen with no way to reach the rows below it - including the Reopen button. The
chain is worth writing down because each link is reasonable: a plain column of rows
reports a `MinSize` the height of all of them (as did the `RadioGroup` that was there
first); a tab strip's `MinSize` is the maximum over *every* tab it holds, an unselected
picker included; and the glfw window clamps `Resize` **up** to its content's
`MinSize` (`internal/driver/glfw/window.go:91`), so the saved window size is a request and
the strip's minimum is a floor. Two hundred candidates - `reopenListLimit` - is about 7000px
against a 1080p screen, and nothing scrolled, so the overflow was simply unreachable. The
list now lives in a `Scroll`, whose own `MinSize` is a constant: the rows scroll inside the
height the window already had, and the strip keeps the floor the transcripts set it at. Its
floor is `pickerMinRows`, set from a measured row height rather than a guessed one and
recomputed on every filter pass, and it stays deliberately small - a viewport the border
would have to be *given* more than this, so the number protects a short window from
shrinking the picker to a slot without ever becoming the reason a window grows. Filtering
also returns the list to its first row, since an offset kept from the set the human just
narrowed is blank space where the answer should be. (Wrapping it in `NewVScroll` instead
would have traded one inflation for another: vertical-only scrolling still propagates the
content's *width*.)

**A restored tab gets a run, or it is not restorable.** `shell.startSession` already
carried the reasoning for the "+": a session with no driven loop reads to its own input as
one that *ended*, so the first thing the human types to pick it up is dropped and replaced
with "the run has ended". Restored and reopened tabs take the same path.

**A restored tab has to show the conversation it restored.** `host.Open` loads a resumed
session's turns into the loop and hands them to the front end as `Session.ResumeMsgs`, and
only one call site ever read them: `cmd/mini` called `g.Resume` for the session the CLI was
started on. Every other tab - restored, reopened from the picker - was assembled by
`sessionGUI`, which copied the model, the config and the identity but not the history, so
the tab opened on a header over an empty transcript while its own model was already
mid-conversation. That is what "I quit and resumed and the transcript did not populate"
actually was: not a lost session, an unshown one. The turns now travel in `GUIOptions`, the
same gap `SessionID` had and for the same reason - a fact every tab needs cannot live at one
call site - and the standalone `Resume` call is gone, leaving `GUI.Resume` for the front end
that assembles itself by hand (`--print`). Exit rows stay out of the replay for restored tabs
too: the last one is the cancellation this window caused, and drawing it makes a fresh
window claim the session ended in front of the human.

**The restore's policy is separate from its mechanics.** `restorePlan` decides which
displayed rows still need a tab - skipping the session this invocation was started on and
anything the process is already driving - in strip order, as a pure function over rows, so
the two skip rules and the order are tested without a store, a server or a window.
`restoreDisplayed` then walks that plan, in order, and **carries on past a session it
cannot open**. The first cut stopped at the first refusal; that was wrong, and the case
that proved it was testing this very feature - one locked conversation, typically the
session the human is still reading in another window, held the whole strip hostage to
whichever row came first. A refusal means another process is driving that row right now,
which says nothing about the sessions either side of it. Each failure is named in the
transcript the human is looking at, once per session, which is bounded by the number of
tabs and is information rather than noise. `ReportRestoreFailure` names the lost session by its
title, because the failure of a restore is exactly the moment an id nobody can read is the
wrong thing to show.

**Known boundary, not fixed here.** With collection manual, no pass runs before the
window opens; the boundary appears when a human runs `mini sessions gc` while a session
is displayed. The collector protects a tree by a *live* owner stamp, not by `shown_order`.
It is aligned with the restore in practice - it keeps the most recent sessions per
project, and a displayed session is by definition recent - but a human who wants a
displayed session to survive indefinitely is relying on recency and on the window still
holding the row open, not on a guarantee. Making `shown_order > 0` a GC pinch would also
mean a crashed process's sessions are never collected, which is a worse default; it wants
its own decision, with its own numbers.

**Tested.** `session`: `TestShownRoundTripsStripState` (order preserved against creation
and update order, gaps harmless, closed slots cleared), `TestShownIgnoresHowTheSessionEnded`
(submitted and RuntimeError rows both return - the ending is not a filter),
`TestShownIncludesSubagentTabs`, `TestShownOrderMigratesAnOldDatabase` (a pre-existing
database arrives as not-displayed rather than as an error). `host`:
`TestReopenRestoresTheConversationItStopped` (transcript, note, and the cost/call ledger
come back; the test closes first, because that is the case Reopen exists for),
`TestReopenReachesASubagentTab` (kind, title and lineage survive),
`TestReopenRefusesWhatIsAlreadyDriving`. `ui`:
`TestGUITabStateIsRecordedAndCleared`, `TestGUISessionWithoutAnIDIsNotWritten` (no id means
no write - guessing 0 there would silently delete a session from next launch),
`TestSessionRowsCarryTheColumnsAndTellRowsApart` (the naming rules, the tree time winning
over the row's own, the collision marked on both sides and nowhere else),
`TestGUIReopenPickerTakesTheSlot`, `TestGUIRestoreOpensTheSubagentsThatWereOpen` (a checked
row lands its parent *and* its open helpers, parent first, in set order, with an
already-shown child skipped rather than reported),
`TestGUIRestoreCarriesPastASessionThatWillNotOpen`,
`TestGUIReopenPickerScrollsPastItsViewport` (the open picker demands no more height *or*
width than the window opens at, the list overflows its viewport and scrolls to its last
row), `TestGUIReopenedTabReplaysItsStoredTranscript`,
`TestGUIRestoredTabReplaysItsStoredTranscript` (prompt plumbing and the old ending stay out
of both), `TestGUIFirstTabReplaysWhatItsOptionsCarry`. The view itself is tested apart from
the shell, which is what makes it reusable: `TestPickerRowShowsTheFourColumns` (including
the columns of two rows starting at the same x), `TestPickerFilterNarrowsAndCounts`,
`TestPickerChecksAreTheSelection` (list order, withdrawn on filter, empty press refused),
`TestPickerSelectAllCoversOnlyWhatIsShown`, `TestPickerPinsItsActions` (the bar is at the
bottom of a pane far shorter than its list, the list gets the leftover, and neither moves
when the list shrinks), and `TestPickerServesADeleteToo` for the generality. `cmd/mini`:
`TestRestorePlanSkipsWhatTheWindowAlreadyHolds`,
`TestSessionGUICarriesWhatATabMustReplay`,
`TestReopenCandidatesAreTopLevelAndTreeFresh` (no child rows, and the parent stamped with
its child's newer time), `TestReopenWithIsTheOpenSubagentsInStripOrder`. `session`:
`TestTreeActivityIsTheWholeTree`, `TestOpenSubagentsAreTheOnesThatWereOpen`.

### 8.22 A window that starts empty, a pane that is reused, and a provider that is proved

**The rule.** `mini` with no task and no session named opens a window containing no
conversation. Its Session menu can take back as many sessions as it is told to, delete
as many as it is told to, and configure the provider over three validated steps, in the
window rather than in the terminal that launched it.

**A GUI-first start creates nothing until the human asks.** Opening `mini` used to build
a session in whichever directory happened to be current before anything was displayed: a
row written to the store, that row claimed against every other window that might want it,
a context window fetched from the server, and a run waiting for a task. None of that is
what "I typed mini" means, and the cost is not cosmetic - the claim is the reason a
second window cannot open the conversation the first one never used. So
`buildRun(..., openPrimary)` now stops above the session: store, process, resolved config
and the startup sweep, and no conversation. The first tab arrives from a pane. Print
mode, `-t` and `-r` each still name a conversation and still get one built, because
there the human did ask.

What the empty window shows is one decision in order: the tabs the last window was
holding come back first, and the invitation to start something appears only when there is
nothing to come back to. A window that restored four tabs and then covered them with a
directory prompt would have forgotten why it opened. If the config cannot yet say what
model to run, the wizard is what appears instead - the case the terminal wizard used to
handle by printing questions into a window nobody was looking at.

An empty strip is a legitimate resting state, not a stuck one: `widget.DocTabs` still
offers its "+", every pane is on the menu, and quit is quit. Nothing auto-reopens a pane
the human dismissed, because a form that returns when you close it is a form you cannot
close.

**This needed a window without a `*GUI`, and that was the real work.** `NewGUI` builds
the shell around a session; `NewWindow` builds the shell. The seam-level methods the
restore and the panes need - `OpenSession`, `StartRestored`, `ReportRestoreFailure` -
were already shell concerns wearing `*GUI` methods, so they moved to the shell and
`*GUI` delegates, and both a window and a session satisfy the `restoreTarget` interface
the CLI hands to the restore. `shell.runEmpty` is `shell.run` with the conversation
taken out: the log mute, the `Show`, the footer tick, the one `app.Run`.

Two things that used to be wired at one call site are now wired where every session is
assembled, for the same reason `SessionID` was: the retry notice, which only the CLI's
first session's model client had (every other tab had a client whose retries nobody was
told about, and a bare start would have had *only* those tabs), and `/export`'s project
scope, which was the first session's project - so a tab opened in a second checkout
could not export its own conversation. An exact id names its own row; the scope is empty
now and any tab can export itself.

**`mini` needed a deletion policy it had never had.** `Process.Deletable(id)` refuses a
session this process is driving and one a live foreign process holds, reusing
`resumeBlocked` so "open somewhere else" means one thing in this package. `sessions rm`
has never asked, and gets away with it because it exits; a window intends to keep
writing, and `Store.Delete` cascades to the subtree and removes directories whose paths
are derived from the rows - so deleting under a live tab leaves a conversation that
cannot save its next turn and jobs whose rows vanish mid-flight. The collection pane
lists only what nobody is holding *and* the deleter refuses again on the press, because
a tab can open between the listing and the click.

**Destructive batches are armed, not confirmed by a dialog.** The first Delete press
reports what will go and re-labels the button with the count; the second, on the same
set inside `closeArmWindow`, does it. That is the tab's × and the window's quit generalised
rather than a new convention, and the arm is a *set* and a time rather than a bool
because "press again to confirm" means again on the thing that was named: widen the
selection between the two presses and it arms afresh rather than deleting a row that was
never confirmed. A delete that partially failed reports the count and the refusals, names
each by the row the human read rather than by its uuid, and re-reads the list so what is
on screen is what the store holds.

**The cancel button was dead, and the reason is a lesson about gates.** Every press was
refused when nothing was checked - which made Cancel do nothing at all, since Cancel is
precisely the button you press having decided against the operation and therefore with
nothing checked. The gate belongs to the action (`pickerAction.NeedsSelection`, default
false, so a forgotten flag costs a missing warning rather than a dead button). Closing
now also *releases*: a list of two hundred rows holds eight hundred widgets and a
closure each back into the shell, and a fetch that was already in flight could repaint a
pane nobody had left visually. `release()` drops the rows, cuts the handlers, and turns
every later entry point into a no-op, so closing is an event that ended the pane rather
than a change of scenery - and an in-flight read is discarded by comparing the pane's
identity, which is why the slot holds a `pickerPane` and not a bare `TabItem`.

**Where the wizard runs is decided by whether a conversation was named.** A bare `mini`
answers the setup questions in the window, because that is the surface the human is
looking at. `mini -t "..."` and `mini -r` still answer them in the launching terminal,
and that is a deliberate boundary rather than an unfinished one: those invocations name a
conversation, so the config has to be complete *before* the session can be assembled -
and `buildRun` assembles it, before a window exists to ask in. Moving that inside the GUI
means the window owning a pending task ("configure first, then run what I asked for"),
which is a step of its own with its own reporting questions: `-o`, the resume line, and
the exit code all currently describe the primary session, and there would not be one yet.
Worth doing; not silently half-done here.

**The wizard asks in an order that matters, and saves nothing until the last answer.**
Endpoint (with an optional key) → the models that endpoint lists → a test prompt against
the chosen one. Each step unlocks the next, and `Save` unlocks only when a model produced
a token. Nothing is written before that, because a saved-but-unverified provider is a
configuration that fails an hour later with a green tick in front of it. Saving writes
the same keys into the same file the terminal wizard uses - there is one configuration
and two front ends, and a provider the GUI saved that the terminal ignored would be a
program with two settings - mirrors them into this process's environment, and re-merges,
so the session opened a moment later uses the endpoint just typed rather than the one the
process started with.

Three decisions worth their reasons. A model the server did not list is *not* a veto: a
server that lists nothing is a working server, and the catalogue is its opinion about its
shelves while the test prompt is the truth about this request - so the pane says the list
disagrees and lets the reply decide. The probe is one request with no retry
(`model/probe.go`): `Query`'s budget is ten attempts at 4-60s each, which turns a typo
into minutes of a frozen pane, and a verification that retries is a verification that
lies about whether the endpoint is down. And the context window the probe learned is
deliberately *not* saved, because a session asks the server for it every time it opens -
a second stored answer to a question that has one would only ever be the staler one.

**Adding a credential found a leak, and it is closed.** `env.Local.TemplateVars` merges
the entire process environment into the prompt context so a config can reference it, and
mini's configuration *arrives* through the environment (`config.LoadEnv` exports every
key in the global `.env`). So `MINI_API_KEY` was one `{{.MINI_API_KEY}}` away from being
rendered into a prompt, sent upstream, and archived in a trajectory. Credential-shaped
names - `KEY`, `TOKEN`, `SECRET`, `PASSWORD`, `CREDENTIAL`, case-insensitively - are now
withheld from that map. No shipped template referenced an environment name, and the rule
errs toward over-redaction on purpose: the alternative is deciding which secrets are safe
to hand to the prompt. The model's own config dump records only `api_key_set`, never the
value, so a trajectory can still distinguish "authenticated and got a 401" from "never
sent a key".

**The window is the pane's home, not a dialog's.** Fyne's `dialog` package would have
made the wizard two fewer widgets, and it is still not imported: it pulls in a
virtual-filesystem dependency (`github.com/FyshOS/fancyfs`, absent from this `go.sum`
today) and a modal that covers the window is the wrong shape for something the human may
need to leave half-answered while they go and start the server it is asking about. As a
pane in the strip's single slot it gets a × for free, cannot trap the window, and keeps
its answers on screen while a network step runs. Which is the same argument the pickers
already had, now with a wizard agreeing with it.

**Four bugs the wiring turned up, all fixed here.** Making the start quiet made the
noisy paths ordinary, and three of them had never been walked before:

- Saving a blank API key deleted the line from `.env` but left the value in this
  process's environment, where `loadGlobalEnv` had put it at startup and where
  `NewSushi` reads it as the fallback - so the next tab in the same window kept
  sending the credential the human had just cleared. The file and the process have to
  be told the same thing.
- `runFirstTimeSetup` decided "a human can answer" from `ModeCharDevice`, and
  `/dev/null` is a character device: a script with stdin redirected there was asked to
  enter its default model, read nothing, and died with a bare `EOF` where the sentence
  naming `mini config setup` should have been. `canPrompt` now rules out the null
  device by identity.
- `setupWizard` armed `defer os.Setenv("MINI_CONFIGURED", "true")` on entry, so the
  sentinel - which `needsFirstTimeSetup` reads as an answer - was left in the process
  on every failure path, including a wizard cut off before its first question. It
  belongs at the end, with the other write that means "this was answered".
- `Process.Open` created the session row and only then refused to name a model, leaving
  an orphan row no process owns and the collection pane lists as a session nobody
  started. The model is resolved first now; an assembly that cannot begin has no
  business having begun. This one went from exotic to ordinary with the GUI-first
  start, because a fresh install refuses repeatedly - once per attempt.

**Tested.** `ui`: `TestNewWindowStartsWithNoConversation` (including a menu command
failing in a window with no transcript to say it in), `TestEmptyWindowArrivesOnTheNewSessionPane`,
`TestEmptyWindowStartsItsFirstSession`, `TestWindowPanesShareOneSlot`,
`TestPickerDismissNeedsNoSelection`, `TestPickerReleaseEndsTheView`,
`TestGUIPickerCancelClosesTheTabAndLetsGo`, `TestGUIDeletePaneIsTheSessionListAgain`,
`TestGUIDeleteArmsBeforeItDeletes`, `TestGUIDeleteArmingIsAboutTheSetItNamed`,
`TestGUIDeleteCarriesOnPastARefusalAndNamesIt`, `TestWizardAsksForTheEndpointFirst`,
`TestWizardSavesOnlyAfterTheModelAnswers`, `TestWizardRefusesToSaveAModelThatDoesNotAnswer`,
`TestWizardUnreachableEndpointOpensNothing`, `TestTypedModelNotInTheListIsStillTested`,
`TestStaleProbeCannotAdvanceTheWizard`, `TestWizardSendsTheKeyItWasGiven`,
`TestWizardSaveFailureKeepsTheAnswers`, `TestEditingAfterTheProofBlocksTheSave`
(retrying after an edit saves nothing, and reverting the edit does not resurrect the
tick). `model`: `TestNewSushiReadsAPIKey`,
`TestAPIKeyGoesToBothEndpoints`, `TestNoKeySendsNoAuthorizationHeader`,
`TestAPIKeyKeptOutOfTrajectoryAndPrompt`, `TestListModelsThreeOutcomes`, `TestMatchModel`,
`TestModelProbeMakesOneRequest`, `TestModelProbePayloadAdvertisesNoTools`,
`TestModelProbeBillsNothing`, `TestModelProbeWaitsForTheGate`, and six more in
`model/setup_test.go`. `host`: `TestDeletableRefusesWhatIsBeingDriven`. `env`:
`TestTemplateVarsWithholdCredentials`. `cmd/mini`:
`TestBuildRunWithoutAPrimaryNamesNoSession` (zero rows after a GUI start),
`TestBuildRunWithATaskStillOpensItsSession` (the half that must not regress),
`TestSetupGateDoesNotFireForAnEmptyWindow`, `TestDeleteSessionsAnswersEveryId` (every id
answered, refusals reasoned, the subtree and its result files gone with the parent),
`TestSaveSetupWritesWhatTheWizardProved`, `TestSaveSetupLeavesTheDefaultEndpointUnwritten`,
`TestSaveSetupBlankKeyClearsAnOldOne` (file *and* process). `host`:
`TestAFailedAssemblyLeavesNoOrphanRow`.

### 8.23 A long silence gets one honest word: elapsed

**The rule.** While a model call has sent its request and received no chunk, the window
draws one line above the input - `waiting for the model . 41s` - and takes it back the
instant a chunk arrives. It reports a duration and nothing else. It is the third
honesty callback beside `OnRetry` and `OnGateWait`, and it is placed after the gate is
acquired, so the line means "this request is in flight", never "this request is queued":
queueing is `OnGateWait`'s business and the two must not be confused.

**Why it exists.** A resumed conversation re-sends its whole stored context, and once
the system prompt has changed underneath it none of that context is in the server's
prefix cache - so the first token can be minutes away while the window says nothing at
all. That reads exactly like a hang. The complaint was never "I cannot see progress";
it was "I cannot tell alive from dead", and a duration answers that on its own.

**Why there are no counts, and why the code that would draw them is commented rather
than deleted.** sushi publishes `prefill_tokens_live`/`prefill_tokens_expected`, and the
first cut polled them once a second and drew a bar. It was turned off because the
numbers cannot be tied to the request asking for them: the gauges are server-wide,
naming the one in-flight prefill, so any other tab, any subagent, or any unrelated
client of the same server owns them - and a typical sushi runs `--max-concurrent 2`,
which makes a second prefill the configured normal rather than a rare race. A
percentage that quietly belongs to another conversation's prompt is worse than no
percentage: it is precise-looking, trusted, and wrong exactly when the user's own
request is the slow one. Elapsed is the one measurement certainly this request's,
because the clock starts when this client sends this body.

The three APIs were checked for a way out before removing it, and none offers one
today. `/metrics.json`'s `sessions[]` rows do carry per-request sizes, but the key that
identifies a row is `request_id`, minted by the scheduler and never put on the wire -
sushi's own comment records that the response's `chatcmpl` id "is minted later, at
response time, and does not map to this", so a client cannot find its own row even
after the first chunk, which is after prefill by definition. The Responses API is the
natural home for out-of-band progress and answers "there is no queue/poll machinery
behind `background`" with a 400; its `response.created`/`in_progress` envelope carries
no usage. The Anthropic API is the closest - `message_start` arrives before prefill
completes and includes our own `usage.input_tokens`, and `/v1/messages/count_tokens`
answers how many tokens a prompt will prefill today - but a denominator is not a row
handle, and no row carries a live progress counter.

**What would make the counts worth restoring**, recorded with the commented code as
`TODO(prefill-provenance)`, in order of cost:

1. Gate them on provable attribution - `requests_prefilling == 1` and the single
   prefilling row is for our model. Correct and unglamorous; it goes quiet often, which
   is the right behaviour for a cue.
2. The real fix, and one line in `metrics.zig`: emit the cache key sushi *already*
   stores per slot (`.cache_key`, hashed from the client-supplied `prompt_cache_key` or
   `metadata.user_id`) in the `sessions[]` row. mini then sends its session id as
   `prompt_cache_key` and matches exactly - no heuristics, no extra round trip, no API
   migration.
3. A per-request status endpoint keyed by a client-supplied id, which is what background
   mode would have been.

**Turning the polling off retired two costs nobody had asked to pay.** A request per
second per in-flight call, and - the only place mini changes a server's state to render
its own UI - a `POST /metrics/enable`, once per client, which was also the feature's one
untested path.

**A detail that is a design rule.** The intervals are fields on the client
(`prefillGrace`, `prefillTick`, zero meaning the package default) rather than package
vars, following `Sushi.backoff`. They used to be vars a test rewrote in its cleanup
while a watcher goroutine spawned by the *previous* test was still reading them on its
tick, which `-race` reported at `model/prefill.go:102`. Shrinking a clock must not touch
another client's state; with the timings per-client, two tests can want different ones.
`prefillGrace` also carries the flicker rule: a step whose prompt is cached answers
inside it, and a line that appears and vanishes every second teaches the reader to
ignore the one time it matters.

**Ordering, because a cue that outlives its wait is a lie.** Every emission is
serialised against the clear, so a tick already inside the callback cannot post its line
after the nil that removes it - the one interleaving that would leave "still working"
frozen on screen forever. `stop` is idempotent, fires on every way out of an attempt, and
again the moment a chunk parses; the terminal callback is always a nil, and only a wait
that drew a line gets the line taken back. With no sink installed - print mode, the
probes, every test that never asked - nothing is started at all.

Tests. `model`: `TestPrefillWatchReportsElapsedAndReadsNothing` (a duration arrives, the
counts stay zero, and the stub's counter proves `/metrics.json` was never hit),
`TestPrefillWatchStaysQuietForACachedReply`, `TestPrefillWatchIsAbsentWithoutASink`.
`ui`: `TestPrefillLineReportsTheWaitThenClearsIt`, which asserts only the form the
watcher can actually produce - exercising the dormant counts branch would prove nothing
but that a string formats.

### 8.24 Settings live in a tab, and the tab edits one scope at a time

**The rule.** Session > Settings opens the remembered configuration as a tab beside
the conversations. A scope picker defaults to Global, lists every project the store has
seen, and accepts a typed path for one that has not. Each row shows the shipped default
it falls back to; Revert forgets the key at that scope and only that scope; Save writes
what changed and forgets what was cleared, in one transaction.

**A tab, not a dialog.** A modal would either stop the conversation the human is
watching or hide the pane behind it, and the strip already carries non-conversation
tabs -- the wizard, the reopen list, the collection list. This one shares that slot for
the same reason: one pane at a time, closable, with its buttons pinned to the bottom.

**The pane edits a scope, and says which one in every control that could be
ambiguous.** A Save that quietly wrote globally when the human meant this checkout is a
wrong answer that looks like it worked, so the status line names the scope and the row
count remembered there on every load.

**ui still does not import session.** Three methods -- load a scope, save a scope,
list projects -- with `project ""` meaning the install. That is what lets the pane be
tested against a map and a window be built with no database at all, in which case the
menu entry says there is nothing to edit rather than opening a form that cannot save.

**The form is passed in, not declared in ui**, and cmd/mini builds it from the shipped
defaults, taking each field's widget from the default's Go type. A key that becomes a
bool in `mini.yaml` becomes a checkbox here with nobody editing a UI file -- the
consequence of "the embedded file is the source of defaults" that pays for itself a
fourth time, and the reason there is no third list of settings free to drift.

**What is deliberately not on the form.** `model.temperature` and
`model.parallel_tool_calls` are presence-gated: a blank field and an unset one are
different requests, so a control whose "off" and "default" disagree would be a control
that changes what goes over the wire. `model.pricing.*` is a property of an endpoint,
not of this machine. Window geometry is changed by dragging. `model.model_name` IS
editable, and blanking it returns the install to the unconfigured state that opens the
setup pane -- which is the correct meaning of blank, and the opposite of its meaning for
a credential.

**Three bugs the tests caught, all of them the kind that ship.** `addRow` never
registered its row, so the form would have drawn every value and saved none of them. A
toggle or dropdown showing its default was reported as a change, so an untouched Save
would have written a value for every default on the machine -- how a default becomes a
preference nobody expressed and stops tracking the file. And the one that would have
done damage: a credential's box is always empty because it is never prefilled, so the
"blank means not set" rule read it as an instruction to delete -- opening the editor and
pressing Save would have wiped every credential on the machine. Blank now means nothing
for a secret; its Revert button is the only way to forget one, and the adapter redacts
the value before it reaches ui, so no path through the package can print, log or
screenshot it.

**Ordering, the same rule as every other pane here.** Reads and writes happen off the
canvas and arrive through `sh.post`, and a token makes a late reply to an abandoned
scope paint nothing: the failure it prevents is one scope's values in a form labelled
another, and a Save that is then exact, intentional and wrong.

**Layout is a correctness problem, and it was skipped.** The first cut rendered as
though the row were a table with two ends and no middle: label and hint as the left
block, control and Revert as the right block, nothing in the centre. Fyne obliges by
giving each side its minimum and abandoning the rest, so the label column collapsed to
its narrowest and wrapped to three lines, every control shrank to its minimum width --
37px for an entry -- and huddled at one edge, and most of the tab was unused canvas. A
settings pane whose values are unreadable is not a draft of a usable one; it is the bug.

Each row is now a label column, a control that fills what is left, Revert beside the
label, and the hint on its own full-width line beneath. The label column is one width
for the whole form, measured from the widest label *after* the rows exist: a constant
would be wrong the first time a label is reworded -- too narrow and the labels wrap
again, too wide and the controls shrink, which is the same mistake rotated -- and
per-row widths are what made the controls start at a different x on every line. Revert
moved under the label rather than out at the trailing edge, because a button a canvas
width away from the value it acts on is the empty-middle problem wearing a different
costume.

**A headless suite cannot see a void, so it measures one.** The layout test asserts
that every control is positioned after the label column, that text-like controls fill
at least 40% of the pane, that all controls in the form start at the same x, and that no
label is taller than one line. It is verified to bite: on the original layout it fails on
all six fields with the entries at their minimum width, and on an intermediate attempt
that shared only the label column it fails the alignment check at 79px against 61px. A
layout test written against the layout it was written for would have proved nothing.

Tests: `ui/settings_test.go` -- painting a scope, saving only what changed, saving an
untouched form as an explicit no-op, rejecting a non-numeric value and handing the Save
button back, the secret's three cases, the superseded-read guard, that a write goes to
the scope on display rather than to whichever table felt convenient, and the geometry
described above.


### 8.25 A resumed tab opens already knowing

**The symptom.** Reopen a session and the footer is blank -- `step 0`, no cost, no
tokens, no ctx -- until the human sends a message. The store had the call count and the
spend on the session row, every turn row carried its own usage, and nothing assembled
them into the line the window draws. `Loop.Resume` took messages and no numbers.

**The fix sits in the loop, not in a query.** Resume folds the stored turns with the
*same* readers a live run uses -- the same keys, the same accessor, the same
uncached-prompt rule -- rather than computing totals with a second SQL pass. Two ways of
arriving at one number is the mistake already made once with per-card and per-footer
token counts (section 8.19), and a restored total that disagrees with a live total is
worse than a blank one, because it is trusted. It also means the next call accumulates
on top of the seed instead of restarting, which is asserted directly: the difference
between the snapshot before and after one new reply is that reply's contribution, no
more.

**What is restored, and what is refused.** Calls and Cost stay seeded from the session
row by the caller -- they are what `RecordProgress` persists for exactly this purpose and
what the step and cost limits are compared against, so a second arithmetic over rows
would be a figure able to disagree with the one that decides whether a run continues.
The priced halves and the token totals come from the turns: a resumed run used to print
`$2.50` with no split at all, halves appearing only after a keystroke, from a run that
had already spent them. The context figure anchors on the newest reply that reported
usage, which understates whatever was appended after it -- the same relationship the live
number has to its anchor, so the footer's tilde logic carries on working unchanged. A
transcript with no usage anywhere leaves every figure absent, and the formatters omit a
zero rather than printing one, so "this server never told us" stays invisible instead of
becoming `in: 0`, which would claim the model read nothing. Generation speed comes from
the last reply that carried it: instantaneous by nature, and a tab showing no tok/s that
grows one after a single turn is the same inconsistency in miniature.

**The accessor was already right.** `model.usageOf` tried `response.usage` then the
folded `model_stats`, because a turn that just arrived and a turn read back out of the
store do not carry usage in the same place. It is exported as `UsageOf` and is what the
seed calls -- a seeder reading only one of the two would report zero for transcripts that
have the numbers, which is the bug this whole change is about, one level down.

**No GUI change was needed**, which is worth saying plainly: `prepareTranscript` already
ends by refreshing the status line, so the gap was data rather than painting. The
restore note and the replayed cards were already there; only the run totals were missing.

Tests at the three places the seam could break: the loop's arithmetic and its two usage
shapes; `host` reopening a session whose rows carry stats, which is the one that proves
the assembly path actually asks; and the footer text a resumed GUI draws at open.

And the defaults invariant caught the change instead of the change catching it. The new
`config.Float(usage, "prompt_tokens", ...)` looked to the scanner exactly like a new
setting with no shipped default, and failed the build until it was classified as per-call
response data -- which is the mechanism working: a non-config allow-list nobody is forced
to maintain is an allow-list that quietly stops being true.


### 8.26 Every door in the strip opens the room it advertises

Reported as: *in the tab bar, clicking on a tab or on the new session button does not
always work.* Two causes, both silent, both in the strip - and the report was right that
they are one complaint, because a door that opens a different room and a button that
answers to something else both feel like a dead click. Verified against the vendored
Fyne source rather than reasoned about, and `ui/tabclick_test.go` now clicks through the
canvas hit-test instead of calling `Select`, which is what every earlier test in the
package did and why none of them could see either one.

**One slot, enforced by dropping the request.** Every pane the strip can hold - the "+"
form, the reopen list, the collection list, the wizard, the settings editor - shared a
single `picker` field, and `showPicker` kept it to one by re-selecting whatever was
already there and returning it. So with the settings editor open, pressing the "+"
raised the *settings editor*, returned `nil`, and DocTabs appended nothing: the "+" was
not flaky, it was honest about a slot that was taken. `openSettings` was the same door
swinging the other way - its guard read `sh.picker != nil && sh.picker.settings != nil`,
which asks for the settings pane and then settles for any pane at all, because
`showPicker` refused the one it was handed; the goroutine and the `reload()` that
follow it then fed a view nobody ever showed. The guide had already been given a field
of its own (§8.24's reasoning: a reference is read *beside* the settings editor), which
is the argument that settled the general case. `sh.panes` is a registry keyed by
`pickerPane.kind` - the pane's own tab title - and each kind is still one at a time:
`showPane` raises the one that is open instead of stacking a second copy of the same
form, which is the only rule the old slot actually enforced. `picker` and `helpPane`
survive as pointers recomputed from it, so a dismiss button still has an answer when the
front tab is not a pane at all.

The consequence worth naming: closing is now `paneOf(item)` rather than two `==` tests.
Under the old code a pane tab that nothing pointed at answered its own × with nothing,
because `closeTab` knew only the picker and the guide - an unclosable tab holding an
unreleased view and a fetch that would still paint it. With a registry, every tab in the
strip resolves to the pane that must be released, and
`TestGUIEveryPaneTabClosesItsOwnPane` walks four panes out in reverse to hold it.

**DocTabs draws the close icon *inside* the tab button.** `tabButtonRenderer.Layout`
puts it at `width - inlineIcon - padding` and `Refresh` shows it whenever the tab is
hovered (`tabs.go:731`), and a pointer is always hovering a tab at the moment it clicks.
The icon is 24 of a tab whose label is clipped to twenty runes (§8.6), so between a
third and a half of every tab is the ×, and pressing it used to end the session behind
that tab - the turn, its jobs, its children, and its place in the next window's restore
(`forgetDisplayed`) - whether or not that session was the one on screen. The guard from
decision 11 caught the working ones and printed "press × again" into the transcript of a
session that was *not* on screen, so the press looked like nothing at all.
`CloseIntercept` now points at `closeTabFromStrip`: a × on a tab that is not in front
raises the tab, and the deliberate close - the × of the tab you are looking at, and the
menu's ⌘W, which reaches `closeTab` directly - is unchanged. A click on a background tab
can now do exactly one thing, it is the thing the human was looking at the tab for, and
the refusal note has nowhere else to be written but in front of them. `selectTab` clears
the attention marker as part of raising a tab, because `OnSelected` fires only on a
*change* and a select that lands on the already-current index is a silent no-op - which
is the ordinary case after a removal, since DocTabs moves `current` itself.

Two more things were verified against Fyne and are **not** fixed here, because they are
the toolkit's and are recorded so the next reader does not go looking for them in
`ui/shell.go`:

- **A click that moves two pixels is not a click.** `dragMoveThreshold = 2`
  (`internal/driver/glfw/window.go:25`), and the tab strip is a `Scroll`, which is
  `Draggable`: press a tab, move two canvas units, release, and `mouseClicked` sees
  `mouseDragStarted` (read at the top of the function, before the drag is ended) and
  never calls `Tapped`. On a trackpad that is a mis-click, not a rare one, and the only
  visible result is that the strip scrolled a little. There is no seam to close from
  here - `updateTabs` re-sets the scroller's `Direction` on every refresh, so the app
  cannot even turn the drag off. Upstream.
- **`removeIndex` decrements the selection twice.** `container/tabs.go:164` calls
  `setItems`, which already re-resolves an out-of-range `current` by selecting the last
  item, and then applies its own `if s := t.getCurrent(); index < s { t.setCurrent(s-1) }`
  against the *fixed* value. Closing a pane that sits before the last tab, while the last
  tab is the one in front, therefore lands the strip one tab early. `removeTab` masks it
  for sessions by selecting its own neighbour afterwards; nothing did for panes, so
  `closePane` ends on `removeItem` + `restoreFocus` and `raisePane` re-appends an item the
  strip lost instead of silently doing nothing.


### 8.27 The thread that answers the mouse reads nothing

The report came back: the `+` still did not answer until something was typed, and the
strip was unresponsive *while the harness was streaming thought* - with no job cards in
play. That is a second bug under the same symptom, and it was the window's own thread
waiting on the store.

`session.Open` opens the store with `_txlock=immediate` and `busy_timeout(30000)`, and
the file is shared with every other mini process, so any statement can wait on the write
lock for up to half a minute. Fyne delivers a click, a posted closure and a paint on one
thread - `internal/driver/glfw` pumps events in the same loop that runs `fyne.Do` - so
**a closure that waits on the store is a frozen window**, and a frozen window looks
exactly like a button that does not work. Three places did that:

1. **The footer, on every streaming flush.** `refreshStatus` → `RunStats` →
   `liveJobs` → `CountRunningJobs`. `flushLive` runs once per `paintGap` (80ms), so a
   turn that was *thinking* asked the store a dozen times a second. That is the
   reported trigger, and why the window came back to life when the turn ended.
2. **A card row, on every materialization.** `attachCardActions` asked the registry
   whether the job was still running to decide whether to draw its End button, and rows
   are materialized whenever the visible range moves - every scroll, every recompute.
3. **The tab order, on every attach and close.** `recordDisplayed` and
   `forgetDisplayed` wrote `shown_order` synchronously on the canvas. At startup that is
   once per restored tab, while the restored sessions are themselves claiming rows and
   fetching context windows: the window is on screen, and the first press of the `+`
   queues behind the store. "Not armed until I type something" was that queue draining.

(The first draft of this section blamed the pool cap - `SetMaxOpenConns(1)` - for the
serialization, repeating the reason `session.Open` gave for it. That was measured rather
than repeated; see §8.28.)

Now: the footer's count is a value the tick *publishes* (`GUI.liveCount`), which the
paint path reads without blocking; `refreshLiveJobs` is the read, and it runs on a
goroutine - once a second for anything worth watching, and immediately when this window
causes the answer to change (a card gaining a job, in `commitBlock`). A count can be a
second late, which the footer's own wording already accepts; it cannot be silently
absent. `working()` still takes the read, because it is the answer that decides whether
a keystroke ends a run and a guard must not act on stale news. A card's row carries the
running answer on the block (`running`/`asked`), rebuilt when it flips - with the
default stated honestly: a card that has a job id has one because a call handed off.

The tick itself became ask / read / paint - `cardAsks` on the canvas (no I/O, so it is
safe to call before deciding there is work), `readCards` on a goroutine, `applyCards`
back on the canvas, matching answers to cards by tool-call identity because the
transcript may have moved underneath a read. One pass is in flight at a time; a second
queued behind a slow disk only arrives later, and the pile-up is how a lagging store
turns into a window that never catches up. The tab order's writes go to a single writer
goroutine holding the *latest* snapshot - an older snapshot is not an earlier fact, it
is a wrong one - with the ids to clear kept apart, and `quit()` waits on it so a window
closed immediately after a tab is closed still forgets the right thing.

`model.LiveView` is the same lesson from the disk. `ViewOf`'s contract says the loop
calls it once for a closed file and **no later reader repeats its arithmetic** - and the
card path was calling it once a second for a file still being written, where the
arithmetic is: double the read window until 100 lines fit, then count every newline in
front of it. Measured here: 23ms for a 60 MB log with a warm page cache, per card, per
second, growing with the file - and the count it computed was discarded by the caller,
which only wanted the tail. A view is never longer than `MaxViewBytes`, so a fixed tail
window gives the identical answer, which `TestLiveViewMatchesViewOf` now holds across
ten shapes of file (long lines, multibyte, no trailing newline, 200k lines then one
huge one). A card that shows a log also remembers the bytes it rendered (`logTail`), so
a job that prints nothing for a minute costs a stat.

What is left on the canvas deliberately, because both happen once per press rather
than once per paint: the registry read a card is first built from (`pendingCardLines`),
and the refresh the End button asks for after `jobEnd` returns - the answer is needed to
paint the very card it acted on. The synchronous form (`refreshJobCards`) is kept for
those callers; the ticker is not one of them.

Tests: `TestGUIPaintPathNeverAsksTheStore` and `TestGUITickReadsOffTheCanvas` hold the
store open inside a query and assert that the footer, the labels, a tab click, a
streaming flush and a second tick all return anyway - which is the property, stated as a
test instead of as a rule nobody can see. `TestLogTailIsNotReReadWhenUnchanged` proves
the stat-only steady state by making the log unreadable, and `TestLiveViewMatchesViewOf`
that bounding the read did not change what it shows.


### 8.28 The store's pool: two false justifications, and where ordering really lives

The tab bar investigation made `SetMaxOpenConns(1)` a live question, and it took three
tries to get it right. The setting now bounds a resource instead of pretending to be a
lock.

**Justification one, inherited and false.** The comment read "multiple pool connections
interleaving writes/checkpoints desync the WAL header (crush's scar)". Measured against
this driver and this schema: 8 writers × 200 inserts against 8 readers × 400 counts over
several connections, `PRAGMA integrity_check` → ok, `wal_checkpoint` clean, no lost rows.
The claim is about another program and does not hold here.

**Justification two, mine and also false.** Having disproved the first, I raised the pool,
reverted it, and argued the cap was load-bearing for the job wake: a monitor's `INSERT`
versus the step boundary's `UndeliveredFirings`, two goroutines, no channel. Wrong twice
over. `job/local.go` raises `OnFiring` only *after* the firing is written - "say so after
the write and never before: a hint that arrives before the row it describes would be a
wake that finds nothing" - so the woken read is causally downstream of the write, and a
read issued after a write returned sees it every time: 5000 write-then-read pairs, no
stale read. And a pool size was never a defensible answer anyway, because the store's own
stance is that **N processes write this file**; ordering that cannot survive a second
process was never ordering at all.

What a pool cap actually does as a "safeguard" is three unlovely things: it serializes
reads WAL is designed to run concurrently, its wait has no timeout (busy_timeout answers
lock contention; waiting for a connection is not that - one held `Rows` starves every
other caller in the process, which is why `Delete` and the gc sweep each carry a
`rows.Close()` that exists only because of the cap), and it makes an invariant invisible
by living in a comment about connections.

So the pool is four, bounded for one reason: every connection can hold a WAL snapshot, and
a long-lived reader is what makes a checkpoint report busy and `-wal` keep growing. The
ordering, named where it is actually asserted:

- **A signal raised after the write** - the wake path (job/local.go).
- **One owner for a sequence** - `job.Manager.ClaimFirings` documents itself as
  at-most-once "a property of the queue rather than a protocol between consumers", but the
  read-then-mark is two statements with nothing between them, and what makes it true today
  is that the hold and the boundary drain both run on the agent goroutine. **If a second
  consumer ever appears, that is the site needing a transaction** - SQLite's nearest thing
  to a table lock is `BEGIN IMMEDIATE`, which the settings and turn writers already use. A
  single-statement claim (`UPDATE ... WHERE id IN (SELECT ... LIMIT n) RETURNING`) would
  also do it, at the cost of turning today's "crash between inject and mark re-delivers"
  into "crash between claim and inject loses the wake" - a trade worth making deliberately
  rather than by accident.
- **Single statements where a value is allocated or compared** - `UPDATE ... RETURNING
  next_tcno`, `UPDATE jobs ... WHERE state = 'running' RETURNING`.

`session/pool_test.go` pins what a pool of several owes correctness: `_pragma` reaches
every connection the driver opens (without `foreign_keys` on each one, the cascades stop
cascading and result directories leak forever), the cascade still fires when the delete
lands on a different connection from the inserts, a committed write is visible on every
connection, and a reader does not wait on a writer. `agent`'s
`TestStepBoundaryDeliversAnUnseenEnding`, which failed twice under load while the cap was
raised, is exonerated: nothing in the wake path depends on the serialization, so real
subprocesses on a busy machine is the better reading.

### 8.29 Session ▸ Skills was a photograph of the moment the window opened

Reported against the running build: with two sessions open, Session ▸ Skills said
*No session is open*.

Fyne's `MenuItem` has a `ChildMenu` and no way to ask for one lazily - the submenu is a
snapshot, taken when `menus()` ran. That happens in `newShell`, before any session
exists, so the submenu said what was true of a window with nothing in it and stayed
there. `refreshSkillsMenu` did rebuild the bar, but only when the *selected* session's
loaded-skill set changed, so a window whose sessions read no skills never rebuilt at all
- and attaching a tab does not select it, so even arriving at a session with a catalog
left the answer alone. §8.25's note that "a readout that only updates when you switch
tabs is one that lies about the present" was the right instinct about the wrong thing:
this readout did not update when you switched tabs either.

`shell.refreshMenus` now reinstalls the bar whenever the submenu's answer would differ,
compared against the installed one rather than against a guess at what could have moved
it - so a tab attached, closed or selected, a switch to a pane, and a skill read
mid-turn all land in the same place, and none of them has to be enumerated. It is called
from `OnSelected` (deferred, because the pane branch returns early), `selectTab`,
`attach`, `removeTab`, and `refreshSkillsMenu`, whose per-session `skillsSig` it
replaces: comparing the answer is exact where per-session bookkeeping was merely
probable, and it stops a background session's tool row from rebuilding a menu bar that
describes somebody else.

The message was also wrong in a second, smaller way. `selected() == nil` covers two
different facts - nothing is open, and something is open but is not what you are looking
at - and the menu claimed the first for both. A pane tab in front now says so: *"No
session is showing / The tab in front is not a conversation."*

The tests in this file previously called `skillItems()` and asserted on its result, which
is why none of them saw any of this: that function recomputes the answer, so it is never
stale. `installedSkillsSubmenu` reads the bar the window was actually given, and every
assertion here is against that. All three new tests fail against the old code with the
reported string, `[No session is open]`.


## 9. Open questions

Organised by whether implementation can start without the answer, because that
is the only distinction that matters at this point.

Numbering runs continuously across the drafts of this document rather than
restarting: §9.2 and §9.3 are cited from §5 and §7, and a renumbered reference
that silently means a *different* question is worse than a visible gap in the
list. Retired questions keep their slot and say they are retired.

### Blocking steps 1-5, the prerequisite

Nothing. The last open item was the gate's default - **4**, stored and
configurable (§5.7) - and that step is built: `model.Gate`, taken inside
`Sushi.attempt`, with `model.DefaultGate` as the opt-out-free fallback (§5.7).

### Step 6 (feature 1)

Twelve numbered questions, ordered by how much of step 6 each one decides rather
than by difficulty. **Eight are answered** - §9.2 through §9.9, in the round-up
below, which is where the reasoning stays. **Nothing remains open.** §9.10,
§9.11 and §9.12 were answered in the fifth round - the first by ruling the
question malformed, the second by naming the tool `job_send`, the third by
keeping the one `recover` and making it loud, which turned out to be a code
change rather than a design one. §9.1 is a retired placeholder kept so the
numbering does not move. **Step 6 is specified.**

### The fourth round's answers

Eight rulings, each consistent with the analysis it closes; two of them changed
what step 6 contains. The items keep their full reasoning below.

- **§9.2 - the cascade goes all the way down.** Quitting or abandoning a parent
  session does the same to everything related to it: its own jobs, its child
  sessions, and those children's jobs. The four details listed there are the
  implementation - children-before-parents, one batched unwind, the children's
  registries swept first, and the count reported to the human.
- **§9.3 and §9.5 - `job_send` is in scope, so step 6 is two tools and not one.**
  Reviving a child that already reported is not a special operation at all:
  **restore it like any other session, then send it a message.** That collapses
  reopen-versus-new-job, because there is nothing to reopen - the transcript is
  the durable thing, and a send is the only way to make it live again. Two
  mechanical consequences:
  - A send reaching a child **with no live run** must start one, so the tool
    needs `host`'s resume path (`Loop.Resume` with the stored transcript
    authoritative, §9.3) as well as `QueueMessage`. One tool, two targets: a
    running child gets the text at its next boundary; a finished one is restored
    and then driven.
  - A second report is a **second wake**, and one row cannot carry it - the state
    machine has no legal `delivered -> running` transition, and inventing one
    forfeits the structural termination the jobs research leans on ("jobs only
    finish a finite number of times", docs/jobs-research.md §4). So **one new
    agent row per send to a finished child**, same `title`, and a handoff that
    says *resumed* rather than *started*. The parent's spend still rolls into the
    tree total by `root_id`, which is exactly what §5.8's derived query is for:
    five revivals of one named subagent answer "what did this cost" with a single
    indexed sum and no accumulator to get wrong.
- **§9.4 - permissions queue, asked and answered one at a time, for now.** The
  FIFO of option (a). The pending-slot clobber still gets fixed early (§7 step
  2), because a queue is only well-defined once an `Ask` cannot be silently
  dropped. "For now" is honest: three waiting children means the third waits,
  which is correct but will want the roster's per-session surface later.
- **§9.5 - the send tool is job-addressed.** The ruling's own words are "a tool
  to send text to a running job", which for an agent injects a user message at
  the next appropriate boundary - **the path user input already takes**
  (`QueueMessage`, `agent/agent.go:807`, drained at `:1120`), and omp's
  semantics exactly: "Steering uses the normal prompt path, so the message and
  response are written to the subagent's persisted session history"
  (`docs/agent-hub.md:80`). Standard jobs accepting input the same way is
  deferred, which is why the tool should be named and shaped for jobs generally
  - §9.11.
- **§9.6 - the cache cost is real but marginal.** Freshly spawned agents barely
  share a cache worth speaking of with anything, so nothing is designed around
  it. What survives from that item is §5.6's *visibility* requirement, which
  stands on its own: the child's listing is generated so a tool it was never
  told about cannot appear in its instructions, not for cache shape.
- **§9.7 - the report is the final LLM output when there are no background turns
  left to trigger further turns**, which is §5.12's quiescence named directly.
  And children are **guided to have all their background jobs finished before
  issuing it.** So the duty stays in the prompt, where §5.10 said it belonged,
  and waiting is the backstop for when guidance is not enough. This mostly
  *removes* §9.7's question: a child that drained its jobs has nothing to
  declare, and a child that did not is waiting rather than reporting. The
  paragraph step 6 has to write is therefore about *how* to finish - take the
  wake, act on the result, then report - rather than a manifest of outstanding
  work, which would be a form that only ever gets filled in when something
  already went wrong.
- **§9.8 - the child's config is constructed as part of the `agent` tool call,
  and it must be a copy.** Both halves matter, and the first is stronger than any
  allowlist: if nothing is inherited, there is no map to subtract from, so the
  `output_path` and resume-id leaks cannot occur by omission. The copy is not
  pedantry - `Loop.Run` writes through `l.Cfg` when limits get raised at the
  `AskLimits` boundary, so a shared pointer would let a child change its
  parent's step limit mid-run. `ConfigFromMap` per session, already the practice
  in `agent/parallel_test.go`, becomes the rule in `host`.
- **§9.9 - panics stay loud and fatal**, which retracted a design already
  written: see the rewrite there, §6 item 3, and §9.12 for the scope question.

#### 9.1 - 9.3

**1. (retired) The gate's default** - answered: 4, stored and configurable
(§5.7), and the gate is built.

2. **Does ending a parent cascade into the child's registry?** *Ruled: yes.*
   A child's own end
   cascades cleanly (§5.10): killing the child runs the child's `KillAll`. But
   when the *parent's* session closes, its `KillAll` reaches the agent-kind job,
   and stopping that job has to stop the child loop *and* the jobs the child
   started - three levels of "a job outlives a turn, never a session" where each
   level's session is a different session.

   The data model is already there and the traversal is not. `Spec.ParentID` is
   documented as linking a run "to the job that spawned it, for trees and for
   reaping a parent's children" (`job/local.go:52`), and it is persisted on
   every row (`session/jobs.go:80,109,183`) - but nothing anywhere queries by
   it, and no reaper follows the edge. So this is a question about ownership of a
   walk, not about a missing column, and the walk has two halves that cannot use
   the same mechanism:

   - *A child's own jobs* live under the child's `session_id`, so they are one
     call away inside the child's own manager. Trivial.
   - *The child's manager itself* is in a different session, and the database
     cannot bridge that honestly: after a restart a child's `running` row is a
     claim about a process this process does not own, which is exactly the
     reasoning behind §5.11's sweep-instead-of-signal rule. So the parent can only
     reach children it started **in this process**, which means the edge has to be
     held in memory - `host` keeping its children, the way crush's coordinator
     keeps `dispatched` keyed by parent session and label (`coordinator.go:178`).

   **Suggested:** `host.Session` owns an in-memory list of the child sessions it
   opened. `Quit` on a parent cancels each child's context, which makes each
   child reap its *own* registry through code that already exists, and only then
   reaps the parent's rows - children-before-parents, the order that cannot leave
   a running process whose session is already closed. Four details fall out of
   that and all of them are load-bearing:

   - **Sweep ordering on restart.** The child's jobs must be swept before the
     parent's agent rows test for quiescence (§5.10, §5.12), because the agent
     job's terminal state is gated on its child's live-job count. Sweep the
     parent first and it decides "still waiting on two jobs" from rows that are
     about to be marked orphaned, then waits on a number that will never move
     again. The store's sweeps and the manager's sweeps need an explicit order,
     and the order wants a comment saying why.
   - **Do not serialize grace windows.** `unwindAllowance` is per run
     (`job/job.go:57-62`): two grace periods plus slack, sized for one SIGINT
     chain. A cascade that awaits children one at a time would take N x that at
     quit, and a quit that takes nine seconds looks like a hung one. Cancel all,
     then wait once, with a single deadline for the batch.
   - **`jobs` must not over-promise.** A child's jobs are invisible to the
     parent's `jobs` call, because that lists the parent's session. Either the
     listing grows a per-row "2 of its own jobs still running" (which needs the
     memory edge above), or §5.10's wait for quiescence is opaque to the model.
     Recommend the count, not the ids: it answers "why is this one still
     running" - which after §5.12 is a question the parent will ask more often,
     because "still running" is now the honest answer rather than an anomaly
     beside a `Submitted` row - without a second listing the model has to
     chase.
   - **Report it truthfully.** The human should see "stopped 3 subagents and 5 of
     their jobs", not a silence, for the same reason the sweep warns: mini cannot
     prove anything about what it did not start.

   **Blocks:** `host.Session.Close`'s shape, the sweep ordering, `Quit`'s
   reporting, and whether `jobs` grows a column.

3. *Ruled: implement `job_send`; revival is restore-plus-send.*
   Is a follow-up on a finished subagent a new run of the same job (crush's
   reopen, needing §3.2's generation counter) or a new job on the resumed child
   session?**

   The question underneath this one is sharper than it first looks, and step 6
   cannot start without it: **§5.4 forbids a human resuming a child, but a
   follow-up from its own parent has to be allowed** - otherwise the name, the
   transcript, and all of the child's work are wasted the moment it stops. So
   `kind` is being asked to answer two different questions and currently answers
   one: "may `-r` pick this up" (no) and "may the session that made it continue
   it" (yes).

   The clean resolution is that the *caller* differs, not the row. `Find` and
   `List` keep filtering to `kind = 'top'` for every human path; the host resumes
   a child by explicit id with no filter at all. That is precisely omp's split -
   the ambient session is the human's, while the Hub can steer, prompt, and
   **revive** a subagent, where "a killed agent comes back as a fresh instance
   with its full history" (`docs/agent-hub.md:59`).

   **Suggested: revive as a new run on the same transcript.** It needs no `gen`
   column and no second state machine, and crush's generation counter exists only
   because its subagent is one long-lived object being reopened, which mini has
   no reason to imitate. mini is unusually well placed for this: `Loop.Resume`
   already seeds a history from stored turns (`cmd/mini/main.go:518-520`) and
   `Run` then takes the stored transcript as authoritative - "the stored
   transcript already carries the system and instance messages, so Run must not
   render or append them again" (`agent/agent.go:881-884`). That is the entire
   revive path, already written for a different purpose.

   Two consequences to accept deliberately:

   - **A resumed child must get its tool set from its own kind, not its
     parent's.** `Run.Resume` takes the stored transcript as authoritative, so if
     the advertised `tools` array came from anything but the session's own kind,
     a resumed child could be given the spawn tool back - the exact drift §3.6.1
     warns about, arriving through the resume door rather than the creation door.
   - **Two rows for one named thing.** The parent may then see "quantise 70b"
     twice in `jobs`. That is fine if the second is visibly a continuation
     (`jobs` prints the parent's row for the first, and the label carries over),
     and confusing otherwise. Cheap fix: the follow-up's label gets the same name
     and the wake text says *resumed* rather than *started*.

   **Blocks:** whether `agent` grows a "continue this one" parameter, the shape
   of the child registry in `host`, and §5.5's name-hold rule (a name frees when
   the child is *done*, so a resumable child must be able to be not-done twice).

#### 9.4 - 9.9, found while expanding this section

4. **Both front ends assume exactly one question is outstanding, and feature 1
   breaks that in two different ways.** *Ruled: a queue, one at a time.*
   This is the one item here that is a
   **live bug today** rather than a design question, and it is the precondition
   for §5.5's bubbling.

   `GUI.Ask` overwrites `g.pending` with the new channel and stores the new
   question (`ui/fyneui.go:442-445`). Nothing rejects a second concurrent call.
   The first asker's channel becomes unreferenced - `resolve` only ever sends to
   whoever is in the slot now (`:474-480`) - so the first agent goroutine blocks
   in its `select` until its run context ends. Not a wrong answer: a silent
   hang, on the goroutine that owns a conversation, with the prompt showing
   somebody else's question.

   `Print.Ask` has the same assumption expressed differently: it writes
   `q.Title` straight to `p.Out` and reads from one shared stdin with no
   serialization (`ui/print.go:237-241`). Two concurrent asks produce interleaved
   prompts competing for one line reader.

   Neither is reachable while one session exists, which is why it has survived.
   Once a child's confirmation bubbles to the parent's front end, two goroutines
   can ask at the same instant as a matter of course.

   **Options:** (a) a per-front-end FIFO queue - one question visible at a time,
   each labeled with its §5.5 name, plus a "+N waiting" count, with the UI's
   `HasQuestion` becoming "N outstanding"; (b) decline to bubble and make
   children unattended, which is crush's read-only access tier
   (`agent_dispatch.go:383-402`) and qwen's reasoning for `approvalMode: 'bubble'`
   in the negative ("a detached fork has no inline UI, so 'default' would
   auto-deny them", `fork-subagent.ts:34-36`); (c) per-child question surfaces,
   which is a step-7 UI feature and cannot be built before this is understood.

   **Suggested:** (a), and **fix the clobber now, in step 2, with a test** - not
   during step 6. **Done, that way:** `ui/askqueue.go` is a cancellable FIFO
   ticket queue wired into both `GUI.Ask` and `Print.Ask`, and
   `ui/askqueue_test.go` asserts turn-taking, strict order, cancelling a *queued*
   waiter, cancelling the *holder* without wedging the queue, and the original
   two-asks clobber itself. A ticket queue rather than a `sync.Mutex` precisely
   so a waiter can be cancelled. Worth recording that the fix needed a test of
   its own to land: the first version of the GUI test deadlocked by calling `Ask`
   inline and then trying to `resolve` a question that had not returned yet -
   which is a fair illustration of how this bug hides.
   The reasoning is unglamorous and important: the bug is in code
   both features share, its symptom is a wedged goroutine weeks later in
   unrelated work, and a queue is the smallest change that makes the second
   `Ask` well-defined. Whatever mini decides about *displaying* children's
   prompts, "an `Ask` that is silently dropped" is never correct.

   Also decide while here: whose answer is it when a parent question and a child
   question are both pending and the human types? With a FIFO the answer is
   mechanical, which is the fourth reason §5.5's origin field cannot be deferred
   - an unattributed queue is how a human approves `rm -rf build/` believing they
   pressed enter on their own command.

5. **How many tools does feature 1 actually need?** *Ruled: two, spawn and
   send.* The
   surveyed norm is three or four: crush ships `agent_dispatch`, `agent_send`,
   `agent_status`, and `agent_stop` (`agent_dispatch.go:378,676,764`,
   `agent_dispatch_status.go`), qwen has `list-agents`/`task-create`/`task-stop`,
   omp has the Hub.

   mini already owns two of those four by construction. **`jobs` is
   `agent_status`**: it lists id, state, elapsed, exit, and the path output is
   accumulating at (`model/model.go:255`), and an agent-kind row has all of
   them, because §5 chose the registry as the object. **`job_kill` is
   `agent_stop`**: a kind whose ending is not a process exit simply has no
   stopper (`job/job.go:9-10`), so killing an agent job means cancelling its
   context, and the tool already takes an id and already needs no confirmation
   for exactly that reason (`model/model.go:274`).

   So feature 1 is one new tool, `agent`, and the only capability genuinely
   missing is `agent_send` - steering a running child. Recommend deferring it:
   mini has the mechanism (`Loop.QueueMessage`, `agent/agent.go:807`, which
   is exactly omp's "Steering uses the normal prompt path", `agent-hub.md:80`)
   but no way for the *model* to address a child, and adding one parameter later
   is not a redesign.

   **The cost of deferring it should be stated rather than discovered:** without
   send, a parent that notices a child going wrong can only kill and respawn it,
   losing the child's work. That is acceptable for read-mostly subagents - which
   is the same class §5.9 declines to isolate - and poor for long write-heavy
   ones. If feature 1 turns out to be used mostly for edits, this question comes
   back with an answer already written by omp and crush.

   Recording the tool count matters for the claim in docs/jobs-research.md §2
   that mini ends up with *fewer tools than every harness surveyed*: one spawn
   tool on top of three keeps that true, at four. It also keeps §5.6's generated
   listing short, which is the whole reason that listing is worth generating.

6. **Does making the spawn tool invisible cost the prompt cache?** *Ruled:
   marginally, and not worth worrying about.* §5.6 gives a
   child a different tool set, which means a different system prompt prefix,
   which means no warm cache to inherit from its parent. On a box where the
   compaction design goes out of its way to issue its summary as a
   "cache-reading side-query" (`config/configs/mini.yaml:2-8`), that is worth
   checking rather than waving.

   qwen is the cautionary precedent and it decided the opposite on purpose: a
   fork keeps the `agent` tool in its declarations "for byte-identical cache
   parity with the parent" (`fork-subagent.ts:47-48`) and refuses nested spawns
   at runtime instead.

   But the comparison does not transfer, and working out why is what settles it.
   A fork *inherits the parent's conversation*, so its prefix literally is the
   parent's and any divergence in it costs the hit. mini's subagent starts fresh
   - the ruling in the feature statement is "an initial prompt detailing exactly
   what the agent needs to do", not a copy of the parent's history - so it never
   shares the parent's prefix whatever the tool list says. What children *do*
   share with each other is one system prompt, so N concurrent children of one
   parent warm one prefix between them, and that sharing survives the ruling
   intact.

   **Recommendation: proceed as §5.6 rules.** One condition comes out of this
   analysis and it should be honored: the child's prompt must be *identical
   across children*, so the paragraph from §9.7 below is generated from one flag
   rather than assembled per spawn with anything task-specific in it. A prefix
   that varies with the task forfeits the only cache the design gets for free.

7. **What is a subagent's report, actually?** *Ruled: the final output at
   quiescence, and children are prompted to drain their jobs first.* §5.10 and
   the Report contract say
   *the submission text*, and §5.10 adds that the child must declare jobs it left
   running. Nobody has decided what the child is **told** to put in it, and the
   current prompt is written for a human reader: "make it a summary worth
   reading", "ready for the user's next prompt"
   (`config/configs/mini.yaml:34,54`). A subagent's reader is another model with
   no context at all, and what that reader needs is different in kind: which
   files it changed and where they are, which jobs it started and where their
   logs are, what it did *not* accomplish and why, the exact command that failed
   with its error.

   **Options:** (a) the same template plus a conditional paragraph gated on a
   `subagent` flag in `TemplateVars` - cheapest, and the flag is the same one
   §5.6's generated listing already requires, so it costs one boolean and one
   `{{if}}`; (b) a separate `agent.subagent_system_template` in config, which is
   more control and another thing to keep from drifting; (c) a structured report
   (JSON with fields), which is parseable but cuts against the prose-in-
   observation style every other mini tool result uses.

   **Suggested:** (a), plus telling the child its directive came from another
   agent rather than from the human - otherwise it addresses its summary to "you"
   and hedges with next steps it could have taken itself, which is the most
   common way a subagent report wastes its budget. Cap the body like any other
   tool result and append the child's transcript path, since §5.11 puts those
   files inside the parent's own subtree: the parent can already `bash` to read
   more, and that needs no new mechanism, only a path in the report.

   This one needs the maintainer rather than an analysis, because the report is
   where the prompt contract decides what a subagent is *for*, and prompts are
   the product here.

8. **Which config keys must never cross into a child?** *Ruled: the child's
   config is constructed in the tool call, and it must be a copy.* §5.7 and build
   step 4
   already establish the concrete trap: `agent.output_path` - from `-o` or from
   the per-session default - would otherwise be written by parent and child
   alike, which is the clobbering bug this document's §4 item 3 says it fixed,
   reintroduced through inheritance. `-r`'s resume identity must not cross either,
   and neither may `mode` or `whitelist_actions` ever widen (§5.5).

   **Suggested: an allowlist of what a spawn may override** - model name,
   thinking effort, step and cost limit, and the task itself - merged over the
   parent's merged config, rather than a denylist subtracted from it. The reason
   is the failure mode: a denylist that forgets one key fails quietly, by having
   two sessions write one file or two sessions share one resume id, and nothing
   raises an error to tell anybody. An allowlist that forgets one key fails
   loudly, by refusing a child the model asked for.

   Worth naming the trap in code where it is implemented, whatever the answer:
   `agent.Loop.Run` sets `l.Messages = nil` and re-renders templates from
   `l.Cfg`, so a child that inherits the parent's `*agent.Config` **pointer**
   rather than a copy would share mutable run state with its parent - the same
   class of mistake as sharing `Row.Title`. `ConfigFromMap` per session is
   already the habit in these tests (`agent/parallel_test.go`) and should become
   the rule in `host`.

9. **What does a child that did not finish report?** §5.10 promises never an
   empty report, so step 6 needs the mapping written down once, because several
   different endings produce four wakes and each has to say something actionable
   - and one row is not an ending at all, which is the reason to write the table
   rather than describe it:

   | how the child ended | job state | report |
   |---|---|---|
   | no tool call, but a job may still deliver | **not an ending** - stays `running` | none yet. This is waiting (§5.12); the report comes from the step after the last firing |
   | quiescent - no tool call, nothing that may deliver | terminal | the submission text, plus declared jobs |
   | parent quit | `killed` | "stopped by the parent session closing" |
   | child panicked | - there is no row: **the process dies, by design** (§9.9) | none, and correctly so |
   | child hit its own limits | `failed` | which limit and at what spend - the truth of where it stopped |
   | restart mid-run | `orphaned` | §5.10's interrupted text, naming the kept transcript |

   This question is **answered, and its answer removed a row from the design.**
   The draft listed a panicking child as `failed` with a contained summary,
   copying zero's launcher (`swarm/member.go:70-78`). Ruled: **any panic in mini
   is a bug that must be fixed, not ignored or papered over, and while the
   project is in private active development panics are loud and fatal
   throughout.** A recover at the session boundary would convert a defect into a
   plausible-looking job state, which is the one thing a registry designed to be
   the source of truth must not do - a `failed` row silently written by a panic
   handler tells the parent "the subagent did not work out", which is a
   *finding* about the model's attempt when the truth is that mini broke.
   Consequently: no `recover` is added in step 3, §6 item 3 became a
   don't-do-this entry, and the price is accepted knowingly - one session's panic
   ends every session in the process, and their jobs with it, which is what
   §9.2's cascade is for and why the crash must name its session in the log
   (§7 step 2) rather than merely happen.

   The posture is explicitly for-now. The condition for revisiting it is
   unattended or long-running use, where "the whole box's work died because one
   subagent tripped over a nil" stops being a useful failure and starts being
   the failure; that day wants a decision made in daylight, not a `recover`
   dropped in as a defensive reflex. §9.12 is the scope question it raises.

10. **Was a session's wait going to hold `Run` open or return with a state the
    front end re-drives?** *Ruled: the question was malformed, and the answer is
    that top-level sessions are not touched.*

    The word "run" was doing two jobs there - the loop's `Run` call, and the
    session's life - and the analysis below chose between blocking and
    returning as though a subagent had to pick one for the loop's sake. It does
    not. **A subagent is a job that backgrounds itself once its session exists**,
    and nothing in this design changes how a top-level session operates. So:

    - The child's `Loop.Run` behaves exactly as it does today. A turn with no
      tool call and jobs still running still breaks out of the loop after logging
      (`agent/agent.go:1130`); `deliverOwed` is not amended, `exit_status`
      gains nothing, and no exit-contract audit is needed. The three sub-
      decisions this item used to carry - a `Waiting` status, its exit code in
      `-p` mode, what `--exit-immediately` means, and rewording "Agent is ready"
      - are withdrawn with it, because all four were changes to the human's
      session wearing a subagent's clothes.
      Superseded 2026-12-14: the maintainer asked for one label back, but for a
      different case - a top-level run parked with jobs still running, where typed
      text steers a live agent rather than starting a task. `Interactive.OnSubmit`
      now uses `waitingJobsTitle` there; the no-job wording is unchanged.
    - **Quiescence is a property of the agent row, tested by the job wrapper.**
      When the child's run returns, the wrapper asks the child's registry for its
      live job count: if it is zero, the child was quiescent, and this run's
      submission *is* the report, so the row goes terminal and the parent is
      woken; if it is not, the row stays `running` and nothing is reported yet,
      which is the §5.12 truth expressed in the one place that can test it
      without touching anybody else's semantics.
    - **Re-driving is not new machinery.** When one of the child's own jobs
      fires, the host starts the child's run again on the same session. That is
      precisely what mini already does for a human resuming a session whose
      result was "queued for the next run" (`agent/agent.go:1148`) - the
      stored transcript, `Loop.Resume`, and `deliverOwed`'s step-boundary append
      are all existing code, reached by a different caller. So the four-way wait
      select this item feared never has to be built: there is no wait, because
      nothing blocks.

    `job_send` falls out of the same shape rather than needing its own: a child
    with a live run gets `QueueMessage` at its next boundary, exactly like typed
    input; a child without one is started the way a re-drive starts it, with the
    message queued first. §9.3's two targets are one mechanism seen twice.

    What §5.12 still stands for, stated precisely so it is not mistaken for a
    withdrawn item: the *model* - a turn with no tool call is not an ending while
    something may still report - is what makes the row's test correct. What is
    out of scope is rewriting the top-level loop's labels to match the model.

11. **What is the send tool called, and what does it refuse?** *Ruled:
    **`job_send`**, and for now it sends to subagents only - every other job kind
    is refused with a `Cannot send to job` error.*

    The job-general name is right for the reason the item was raised: the
    argument is a job id taken from `jobs`, and `jobs` and `job_kill` already
    address both kinds, so `agent_send` would promise a restriction the registry
    does not have. The refusal is a flat "Cannot send to job", which is the
    correct shape for a capability that does not exist yet rather than a policy
    the model could argue with - there is no remedy to name, because there is
    nothing for the model to do differently except pick an agent job.

    Two things the refusal should not quietly grow into. First, mini's foreground
    shell uses `/dev/null` for stdin (`env/local.go:143,154`), so making a bash
    job *actually* accept input is an interpreter change, not a branch in the
    send tool - fine, since it is deferred, but the tool must keep saying so
    plainly rather than accepting text it will drop. Second, a send needs no
    confirmation gate: `jobs` and `job_kill` are already exempt because they can
    begin nothing (docs/jobs-research.md §4, axis 8), and a message is the same
    case - it can only redirect work the parent was already allowed to start.

12. **Does "panics are fatal throughout" include the `recover` that already
    exists?** *Ruled: the recover stands - it is not our bug - but it must be
    loud and logged, so the fault can be worked around or filed upstream.*


    **Implemented, and it was quieter than it looked.** Checking the ruling
    against the code found that the `env` package had no logger at all: the
    recover turned an interpreter panic into a `Result` with
    `exception_type: Panic` and nothing else (`env/local.go:94,176-180`), so the
    stack existed only in the value the model was handed and no record of it
    survived the process. That is precisely the silent absorption §9.9 rules out
    for mini's own panics, arriving by a different route.

    The change: `Local` gained a `Logger` (nil means `slog.Default()`), the
    recover now calls `recoveredPanic`, and that logs at **error** with the panic
    value, the working directory, the **untruncated command** - it is the repro,
    so a shortened copy cannot be replayed - and `debug.Stack()`. The command
    still fails as before, because recovering here is the point. `buildRun` sets
    `e.Logger` to the session's logger, so the record carries `session=<id>` and
    a crash-adjacent mystery has an owner. `env/local_test.go` asserts exactly
    one record at error level with all four attributes, because "logged" is a
    policy claim and a comment cannot hold one.

    For the record, how the question arose: §9.9 settles code step 3 has not
    written yet, but mini already catches exactly one panic: `env.Local.Execute`
    recovers around `interp.Run`
    and reports it as a failed command carrying `exception_type: Panic` in the
    observation (`env/local.go:176-180`), because the interpreter is third-party
    and can panic on exotic input.

    The two readings differ in consequence. "Any panic *in mini*" leaves that
    recover standing - it is not mini's bug, and a command that takes the process
    down over a malformed glob is worse than one that reports failure, which is
    the same reasoning behind `env`'s existing per-command isolation.
    "Loud and fatal *throughout*" could mean it goes too. If so, a third-party
    parser panic becomes a dead mini, and `env/local.go`'s comment about
    "exotic input" should be read as a promise nobody intends to keep.

    One sentence of ruling settles it, and it should come before step 3, because
    step 3 is exactly where a reader would otherwise infer the new posture and
    delete the existing guard by analogy - the one change in this document that
    could be made by someone faithfully following it.

### Settled, recorded so nobody relitigates them

The fourth round's answers live with the items they close (§9.2-§9.9) rather
than here, except where they removed work: no depth column, no panic
containment, no reopen state machine, and no report manifest.

`root_id` is the session's own id at the top of a tree (§5.3). A second `Run` on
a live loop is **refused**, not blocked, naming `QueueMessage` as the supported
path - mini has a steering channel and zero does not, which is why their answers
differ. Startup model-info lookup is cached per process, since it bypasses the
gate entirely (`model/info.go:246-252`). Every record a session logs carries
`session=<id>`, and a gate wait is surfaced through its own `Sushi.OnGateWait`
hook rather than `OnRetry`, whose signature means a failed request (§5.7). **Gate
slots span the full request and response, streaming included** (§5.7). Cost
limits bound own spend only, and the tree total is a derived query (§5.8).
**Starvation is accepted**, with per-session pause/kill as the remedy, which is
why that ruling was affordable (§5.7, §7 step 7). **Subagent names go in
`title`**, already first-write-wins (§5.5), **unique per top-level session and
held until the child's own jobs end** - enforced in `nameAvailable`, which keeps a
name held while the child runs *or* has jobs running (§5.5, §5.10). **A session is never
finished** - a turn with no tool call means nothing-left-to-do only when no job
may still deliver, so a child reports at quiescence and a forgotten job is
recorded as waiting with a human's way out of it, never as completion (§5.12).
**A child is removable only with its parent** - before is data loss, after is
garbage (§5.11). Permission
prompts bubble with the name attached, and the origin field is part of step 6
rather than a later hardening pass (§5.5).

One question from the earlier list dissolved rather than being answered: whether
a top-level session waits at submission for children that are still running.
mini already decided the general case - "the run can end beside a server that
never exits", with the result "queued for the next run"
(`agent/agent.go:1148`) - and an agent job is just a job, so a human who
walks away mid-fan-out is resumed into the reports rather than being held at the
prompt. Nothing new to build, and nothing to rule.
