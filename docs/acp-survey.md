# ACP for mini: the Peer Harnesses, and What Implementing It Would Take

Surveyed 2026-12-14. Groundwork for a possible ACP front end: a JSON-RPC surface
an editor can drive instead of mini's terminal and GUI front ends. Subjects with a
real implementation: `zero` (Go), `goose` (Rust), `qwen-code` (TS), `oh-my-pi`/omp
(TS). Subjects checked for the negative: `codex`, `crush`, `ijah`, `little-coder`,
`mini-swe-agent`.

**Status: parked.** This is a survey and a design argument, not a decision to
implement. Nothing in this repo was changed. Revisit §7 when ACP support is back on
the table; until then the value here is the peer evidence and the list of traps.

**This is a survey, not a spec.** §2 is a short primer on the ACP specification,
drawn from the official documentation at `agentclientprotocol.com` (v1, v2 and the
RFDs). §5–§6 are what the peer harnesses actually did, which is not always the same
thing as what the spec says. §7 is a recommendation with its settled parts marked;
§8 is the list of forks where the peer set genuinely disagrees.

**Method, and its limits.** The official docs were fetched as `llms-full.txt` and
read in three parallel passes (v1 core, v2/migration, capabilities/security). Four
subagents then surveyed one harness each against a shared template. Every claim
that drives a recommendation below was re-opened in this session with `rg`, `sed`
or a direct file read: zero's `ProtocolVersion = 1` and `turnMu`
(`zero/internal/acp/types.go:7`, `agent.go:98-101`), goose's test that stamps v1
even when the client offers v2 (`goose/crates/goose/src/acp/server.rs:3700-3717`),
oh-my-pi's prompt/abort race regression file, qwen's version clamp
(`qwen-code/packages/cli/src/serve/acp-http/dispatch.ts:1332,1825`), and the
library index to confirm that **no official Go SDK exists**. Quoted line numbers
are a snapshot of those checkouts as of 2026-12-14, not stable references; the
file and symbol are the durable part. Four reports agreeing is not the same as a
conformance run, and no peer publishes one (§6).

---

## 1. Verdict

1. **Every peer ships ACP v1, deliberately.** None speaks v2 Preview, including
   the two with SDKs that support newer types. goose has an explicit test for it.
2. **ACP is a thin facade over an existing agent loop, never a parallel agent.**
   Every peer calls its native loop, uses its own session store, and translates
   native events into `session/update` in one layer.
3. **For mini the work is one new package plus one stdout-clean entry point**, not
   a redesign: `internal/acp` over `host.Process.Open`, `agent.Hooks` and
   `session.Store`. The risk is entirely prompt/cancel/permission concurrency.
4. **Do not build v2, an HTTP transport, client `fs`/`terminal`, or a vendor
   method surface.** Those are the three places peer complexity exploded.
5. **No code was written for this survey.** If the work resumes, §7 is the plan.

---

## 2. ACP in one page

ACP (the Agent Client Protocol — not IBM/BeeAI's unrelated "Agent Communication
Protocol") standardizes the boundary between a **Client** (editor, IDE, chat app)
and an **Agent** (the harness). The client launches the agent as a subprocess and
drives it through prompt turns while receiving streamed updates. It is LSP-shaped:
JSON-RPC 2.0, editor-launched stdio subprocess, capability negotiation at
initialization (`llms-full.txt:1980-1985`). It is complementary to MCP — ACP says
*where* the agent lives, MCP says *what tools it has* — and distinct from A2A's
turnkey task handoff.

**Wire.** UTF-8, newline-delimited JSON, no embedded newlines. stdout is reserved
for ACP messages; logs go to stderr (`L16003, L16016-L16021`). Property keys are
`camelCase`, discriminator values `snake_case`, paths absolute.

**Baseline in v1:** an agent MUST support `initialize`, `session/new`,
`session/prompt`, `session/cancel`, `session/update` and `session/request_permission`,
plus `text` and `resource_link` prompt content (`L3966, L3919`). A turn ends with a
`session/prompt` response carrying a `StopReason` (`end_turn`, `max_tokens`,
`max_turn_requests`, `refusal`, `cancelled`). Everything else — `session/load`,
`list`, `resume`, `close`, `delete`, `set_mode`, `set_config_option`, plans,
elicitation, slash commands, subagents, client fs/terminal — is capability-gated.

**v2 is Preview, "ready to build on, and it is not frozen" (`L18116`).** Its four
load-bearing changes: `session/prompt` returns `{messageId}` and no longer ends the
turn (completion arrives as `idle` `state_update`); updates are ID-keyed upserts
with omitted/`null`/value patch semantics; client fs, terminal execution and
session modes are removed; capabilities become one `capabilities` + required
`info` with object markers. Negotiating `protocolVersion: 2` does not unlock
unstable features. The spec's own advice is to support v1 and v2 side by side and
keep v2 opt-in during Preview (`L18104, L18116`).

**Security.** ACP does not sandbox: the agent runs with its process's permissions,
and every agent-authored string, URI and path must be treated as untrusted,
including replayed content (`L12865-L12875, L30497`). Permissions must be enforced
by the agent, not just offered as UI (`L30499-L30501`).

**SDKs:** Python, Rust, TypeScript, Java, Kotlin. No Go SDK. This is why zero's
hand-rolled JSON-RPC, not goose/qwen's SDK usage, is the model for mini. The
`agentclientprotocol/acp-tck` conformance kit exists but is experimental and no
peer reports running it.

---

## 3. The peer set

| Harness | ACP? | What it is |
|---|---|---|
| zero | **yes** | hand-rolled stdlib Go server, `internal/acp/`; one process per editor connection, many sessions |
| goose | **yes** | `acp` module inside the `goose` crate; official Rust SDK; stdio plus HTTP/WS |
| qwen-code | **yes** | official TS SDK; both ACP agent **and** ACP client (daemon bridge); draft HTTP northbound |
| oh-my-pi | **yes** | hand-rolled "behavior-compatible" protocol layer plus an ACP agent mode |
| little-coder | **no** | docs explicitly say it has no server and point at third-party `pi-acp` (`docs/zed-acp.md:3-12`) |
| codex, crush | **no** | search hits are a test module path and a comment, not an implementation |
| ijah, mini-swe-agent | **no** | no ACP markers |

---

## 4. Side by side

| | zero (Go) | goose (Rust) | qwen-code (TS) | oh-my-pi (TS) |
|---|---|---|---|---|
| **Version** | v1 only, `ProtocolVersion = 1` | v1 pinned **with a test** even when client offers v2 | v1 clamped to `[1,1]` | v1, requested version ignored |
| **SDK** | none — stdlib JSON-RPC | `agent-client-protocol` 2.2.0 | `@agentclientprotocol/sdk` `^0.14.1` | hand-rolled replacement |
| **Transport** | stdio NDJSON | stdio + HTTP/WS `/acp` | stdio + hand-rolled Streamable-HTTP on draft RFD | stdio NDJSON |
| **Sessions** | many per process; `turnMu` per session; no close/delete | many per connection; durable SQLite; one active run globally | many per channel; per-session FIFO; bridges to other agents | many per connection; stable ACP handle distinct from durable ID |
| **Breadth** | 9 methods + 1 notification | 12 methods + **111 `_goose/unstable/*`** | 12 methods + `unstable_*` + large vendor HTTP surface | 13 methods incl. nonstandard `session/fork` |
| **Notable gap** | history flattened into a prompt string; client fs/terminal/MCP caps parsed but unused | no ACP plan updates; `authenticate` is a no-op | bridge grew to an ~18k-line control plane | 50 ms sleep to beat a Zed race; inbound params mostly unvalidated casts |
| **Tests** | 119 test functions, pure translation mappers | ~155 Rust tests, ~200 desktop tests, no TCK | extensive integration tests + mock ACP child fixture | ~252 cases incl. named race regressions |

---

## 5. What all four agree on

These are the decisions worth treating as settled.

1. **v1 only.** goose and qwen use SDKs with newer types and still stamp v1. The
   spec's Preview warning is enough reason on its own.
2. **Thin facade.** goose calls `StateMachineServices::reply` directly
   (`acp/server.rs:2325-2341`); zero calls `agent.Run`; oh-my-pi wraps
   `AgentSession`; qwen wraps native `Session`. Persistence stays in the harness's
   own store — goose's ACP session ID *is* a `sessions` row ID.
3. **One namespace for session IDs.** goose, qwen and zero use the native ID;
   oh-my-pi keeps a persisted stable-handle map for the case where an extension
   replaces the durable session. mini does not need that indirection.
4. **One active prompt per session, serialized.** zero's `turnMu`
   (`internal/acp/agent.go:98-101`), goose's `ActiveRun`
   (`agents/active_run.rs:38-63`), qwen's FIFO, oh-my-pi's prompt slot. zero's
   `session/cancel` deliberately does **not** take that lock so cancellation stays
   responsive (`agent.go:461-462`).
5. **Capability-gate client features; fail closed on permissions.** All four
   validate permission replies against exactly the options they offered. oh-my-pi
   invalidates "always" grants at session boundaries; zero treats an unoffered
   option as denial.
6. **One pure native→`session/update` translation layer.** This is the highest-value
   code in every implementation and the easiest to unit-test without a model.
7. **stdout purity designed in.** oh-my-pi monkey-patches `process.stdout` and
   `console.log` (`acp-mode.ts:40-69`) — a workaround mini avoids by owning the
   writer from the start.
8. **Heavy internal tests, no published conformance.** Internal fidelity is high;
   nobody reports a TCK run or an editor-interop matrix.

---

## 6. Where they differ, and what that teaches

- **SDK vs hand-roll.** TS and Rust have official SDKs; Go does not. zero's
  stdlib-only `Conn` — request/response union by field presence, numeric IDs with
  a pending map, mutex-serialized writes, per-method notification tails — is the
  relevant template (`zero/internal/acp/jsonrpc.go`).
- **Version discipline.** zero's negotiation only ever returns 1 and is cosmetic;
  oh-my-pi ignores the requested version. goose's pinned-and-tested choice is the
  one to copy.
- **History fidelity.** zero flattens prior turns into one `"Conversation so far:"`
  string (`agent.go:1235-1253`). mini already has `model.Message`,
  `session.Session` and `ResumeMsgs`; it should never do this.
- **Scope creep.** goose's 111 generated `_goose/unstable/*` methods are a second
  private protocol requiring a hand-maintained TS generator. qwen's bridge is an
  ~18k-line control plane whose own docs have drifted. Both are described in their
  repos as maintenance hazards.
- **Prompt lifecycle is the hard part.** oh-my-pi's git history is mostly races:
  abort landing during image normalization before the prompt owns a turn, steer
  superseding a permission dialog, cancel cleanup hanging, prompts queued then
  closed. `agent-session-prompt-abort-race.test.ts` is the regression file. Any
  mini implementation should design this state machine before writing the transport.
- **Transports beyond stdio are not editor-driven.** qwen's HTTP surface exists for
  its daemon and is hand-rolled against a draft RFD, with deferred fs/terminal
  forwarding and a documented history of oversized frames. goose has HTTP/WS too,
  but editors use stdio.
- **Don't advertise what you don't use.** zero parses client fs/terminal/MCP
  capabilities and never reads them; its constants for `authenticate` and terminal
  methods are declared but have no handlers. goose's `authenticate` is a no-op with
  a "run configure manually" hint. Both are traps for clients.

---

## 7. Recommendation, if this is revisited

### 7.1 Decide first

- Target **ACP v1**, pin it, test it. A client asking for 2 gets `1` back per the
  v1 negotiation rule; never pretend to negotiate (zero's mistake).
- **Explicit non-goals for a first release:** v2 Preview, HTTP/WebSocket, client
  `fs/*` and `terminal/*`, MCP, ACP authentication, vendor `_mini/*` extensions.
- One honest deviation to document: v1 treats stdio MCP servers as a baseline agent
  capability and mini has no MCP client. Do not advertise `mcpCapabilities`; ignore
  client-supplied `mcpServers` as zero does, and say so.

### 7.2 Architecture

One new package, `internal/acp`, importing `host`, `agent`, `session`, `model`,
`config`; only `cmd/mini` imports it. This preserves the import direction in
`AGENTS.md`: `host` never imports `acp`, and `ui` stays out of `session`/`host`.

- `Conn` — NDJSON JSON-RPC 2.0: monotonic IDs, pending map for out-of-order
  responses, typed `RPCError`, mutex-serialized writes, and **per-method
  notification ordering** so `session/update` chunks cannot overtake each other
  while `session/cancel` stays responsive (`zero/internal/acp/jsonrpc.go:328-351`).
- `Server` — `map[uuid.UUID]*acpSession` with a per-session mutex. ACP session ID is
  the existing `session.Row.ID`; no handle-indirection layer.
- `acpHooks` — implements `agent.Hooks`, passed through `host.Spec.Hooks`:
  `OnMessage` → `session/update`; `BeforeExecute` → `session/request_permission`;
  `OnInterrupt` → `stopReason: cancelled`; `OnSubmit` → end of turn.
- A `mini acp` entry point in `cmd/mini` reusing `buildRun`'s config assembly but
  skipping the first-time wizard and all UI construction, owning stdout and
  routing logs to stderr.

### 7.3 Turn lifecycle is the hard part

Mini's `Loop.Run` is single-flight and *refuses* a second run
(`agent/agent.go:2241-2253`), with `QueueMessage` as the supported way to reach a
live loop. That is a better primitive than zero's blocking `turnMu`, but it needs an
adapter:

- Serialize prompts per ACP session with an explicit queue so `ErrRunInProgress`
  never leaks to an editor as a protocol error.
- Use a prompt state machine with a **generation token** (oh-my-pi's fix for abort
  landing before a prompt owns its turn) so a cancel arriving before dispatch
  settles as `cancelled` without starting a run.
- `session/cancel` must not take the prompt lock: call `Loop.CancelTurn()` and still
  answer `session/prompt` with `cancelled` after flushing updates.
- For `BeforeExecute`'s action batch, issue one `session/request_permission` per
  action; build the option list once; validate the reply against exactly that list;
  keep the verb in `optionId`; re-ask if command or target changes; scope
  `allow_always` to the session. Fail closed on unknown outcomes.

### 7.4 Session lifecycle, in order

1. **Baseline:** `initialize`, `session/new`, `session/prompt`, `session/cancel`,
   `session/update`, `session/request_permission`.
2. **Next:** `session/load` replaying `ResumeMsgs` as message chunks; `session/list`
   over `Store.List` filtered to top-level rows with a real opaque cursor (zero
   rejects cursors; goose binds them to filters — do the latter); `session/close`
   as detach only and `session/delete` via `Store.Delete`, enforcing mini's rule
   that a subagent cannot be deleted on its own.
3. **Then:** `session/set_mode` mapped to the existing `agent.mode` config path via
   `ValidateMode` — one door only, unlike zero's duplicated mode/config-option
   paths. Add `usage_update` from `Row.Cost` and `Row.NCalls`.
4. **Differentiators, later and gated:** mini's ledger (`agent.LedgerMap`,
   `session.PutLedger`) is a natural source for ACP `plan` updates, which goose does
   not emit at all; mini's jobs and subagents fit `subagent_update` (client-gated in
   v1).

For load/resume, require an absolute cwd and compare workspaces with `os.SameFile`
as zero does (`internal/acp/agent.go:1395-1430`); string comparison breaks on casing
and symlinks.

### 7.5 Translation and security

- Keep native→ACP mappings in pure functions (message roles → chunk variants, tool
  calls → `tool_call`/`tool_call_update`, structured diffs). Unit-test them without
  a model, following zero's `translate.go` and oh-my-pi's `acp-event-mapper.ts`.
- Derive stable message IDs from mini's turn numbers; do not hash them if the
  transcript already has an identity.
- Never surface persistence failures as agent prose — zero's `[zero warning]` text
  updates blur that line. Use a proper error or `notice`.
- Advertise no auth methods; return a typed error when the model is unconfigured
  rather than goose's no-op `authenticate`.
- Reuse mini's credential scrubbing for child processes; no credentials in `_meta`.

### 7.6 Testing and validation

- `go test --race ./...` stays the gate. Add in-memory client↔agent pipe tests for:
  handshake and capability omission, prompt→updates→stop reason, **cancel during a
  prompt**, permission offered/validated/declined/unknown, malformed-line recovery,
  per-method ordering, version clamping, stdout purity.
- Add a real NDJSON wire test with nested agent→client requests and clean-EOF drain
  (oh-my-pi's `packages/utils/test/acp.test.ts`).
- Run `acp-tck` and one real editor (Zed) smoke test before calling it done. No peer
  has published conformance; that would be a differentiator.
- Per `AGENTS.md`, a new CLI command or config key means updating
  `config/configs/mini.yaml`, `help/topics.go` and the prompt/defaults tests in the
  same commit.

---

## 8. Open forks

These are genuinely undecided and depend on what mini wants ACP *for*:

1. **Which client?** Zed and Neovim are the common targets in the peer set;
   qwen's docs record friction with Mod rendering, ANSI in slash-command output and
   first-request context timing. Choosing one drives how much of §7.4 is needed.
2. **Queue or reject a second prompt?** zero blocks, goose/qwen/oh-my-pi queue or
   steer, mini's `Loop` refuses. Mini's steering channel argues for a queue, but
   that is a policy decision, not a protocol one.
3. **Expose subagents and the ledger at all?** They are mini's strongest
   differentiators against the peer set, but both need new event plumbing and both
   are capability-gated, so they can wait.
4. **MCP.** v1 names stdio MCP a baseline capability. Implementing a small MCP
   client is a much bigger project than the ACP adapter; shipping with a documented
   deviation is the cheaper path, but it is a real deviation.
5. **When to reconsider v2.** If a client requires it, the spec advises a
   version-negotiated second protocol layer beside v1, not a conversion layer.
   Router helpers in the TS and Rust SDKs normalize initialization only.

---

## 9. What was verified in this session

Re-opened directly rather than trusted from the subagent reports:

- `zero/internal/acp/types.go:7` — `const ProtocolVersion = 1`; `agent.go:98-101`
  — `turnMu` comment; `agent.go:461-462` — cancel does not take `turnMu`.
- `goose/crates/goose/src/acp/server.rs:3700-3717` — assertion message that goose
  stamps v1 even when the client offers v2.
- `oh-my-pi/packages/coding-agent/test/agent-session-prompt-abort-race.test.ts`
  exists (11,704 bytes) and is the named regression file for the abort race.
- `qwen-code/packages/cli/src/serve/acp-http/dispatch.ts:1332,1825` — version
  constant and clamp.
- The ACP library index lists Kotlin, Java, Python, Rust and TypeScript only; no
  Go SDK appears anywhere in the full documentation.

Not verified: the exact behavior of a real Zed/Neovim client against any of these
harnesses, the TCK, v2 interop, and most of the peer tests (none of the peer suites
were executed; qwen's checkout has no installed `node_modules`). The reports also
agree that no peer publishes a conformance result, so "works in a harness's own
tests" is not evidence of interoperable ACP.
