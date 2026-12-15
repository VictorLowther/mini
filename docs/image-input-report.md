# Image input for mini: report and recommendation

Surveyed 2026-12-12 as a design report; the recommendation was then implemented
in the same tree (see "Implementation status" below). It answers one question —
how should mini take images alongside text, from the human and from a tool,
without growing the tool set — and it is written against
`docs/non-text-io-survey.md` (2026-11-25), with fresh source checks of the peer
harnesses and the five local servers.

**Recommendation in one paragraph.** Add no tool. Let the existing `read` grow a
third outcome beside text and refusal: when it is pointed at a recognizable image
and the session's model can see images, it writes the bytes out of line under the
session's `tcr/` directory, leaves a short text placeholder in the observation,
and records a media reference in the message's `extra`. A single pass at the
request boundary turns those references into `image_url` parts and hoists them
onto one synthetic user turn after each tool batch. Human input arrives through
the same reference carrier — GUI paste/drop, and a prompt that names a path the
model then `read`s — so the same loader, path policy and gate serve both
directions. One tri-state capability value, resolved from `/v1/models` next
to the context window the session already looks up and overridable in config,
decides everything. On a text-only model, `read` returns a **result** naming the
remedy, never an error and never a silent drop.

---

## Implementation status (2026-12-12)

Implemented after this report was written. `go test --race ./...` is green.
Deviations from the design below were deliberate:

- **No CLI `--image` flag.** The human either names a path in the prompt and
  lets the model call `read`, or pastes/drops an image into the Fyne window.
  `Loop.AttachImages` queues a user turn carrying the same references; it
  checks the read path policy and the capability before storing anything.
- **The hoist sits in `Sushi.requestBody` beside its `ProjectContext` call,
  not inside `ProjectContext` itself.** That keeps the projection's
  positional/idempotence contract untouched and makes the operation a
  request-build concern, as the report's gating rule requires. Projecting the
  hoisted messages again does not duplicate them.
- **The reference is a symlink in `<state>/tcr/<session>/media/` pointing at
  the source file, named by a hash of the absolute source path and its size.**
  The file a `read` or a drop named is already on disk, so copying it would
  double every attachment. A filesystem that refuses symlinks falls back to a
  copy. If a source later moves and the link dangles, the request builder drops
  that image part and keeps the text rather than failing the request. The
  reference stays in `extra`; `turns.content` remains a string, so the store
  cannot turn a media turn into an empty row.
- **Capability is one value on the model client** (`Sushi.InputImages`,
  resolved from the same cached `/v1/models` list as the context window, with
  `model.input_modalities` as an override). `read` and the request builder
  both ask that client, rather than reading two copies of the flag.
- **Not implemented:** compaction's per-image elision to a text marker. Media
  references in elided turns disappear with the turns; `EstimateMessageTokens`
  prices each live reference at 1000 tokens so the budget stays honest.

---

## 1. Why "wire it into `read`" is the right instinct

`model.TopLevelTools()` advertises five tools (`bash`, `read`, `jobs`,
`job_kill`, `job_send`; subagents lose only `agent`). Adding `view_image` would
not be one schema: a new tool means a new name constant in `model/model.go`, a
new `Tool` in `model/tools.go`, a new entry in `help/topics.go`, and a new bullet
in the rendered prompt. `cmd/mini/help_test.go` and `agent/prompt_test.go` exist
to catch exactly the drift that creates, and `AGENTS.md` requires the prose and
the code to change in one commit. `read` already owns every one of those
surfaces, already resolves and policy-checks a path, and already refuses binary
files. Image support is a branch in a tool that exists, not a sixth tool.

The peers confirm the shape. **Three of eight harnesses make their file-read
tool return media directly**: crush's `view` sniffs the file and returns an image
response (`crush/internal/agent/tools/view.go:196-219`), qwen-code's `read_file`
returns `inlineData` base64 (`packages/core/src/tools/read-file.ts`,
`packages/core/src/utils/fileUtils.ts`), and pi / oh-my-pi's single `read` tool
returns an image block with a text fallback
(`oh-my-pi/packages/coding-agent/src/tools/read.ts:2970`, bundled
`pi-coding-agent/dist/core/tools/read.js:161-183`). The other five use a
dedicated `view_image`/`read_image` (zero, codex, goose) or nothing (mini-swe-
agent). Mini's `read` already carries qwen-code's binary sniff
(`model/read.go:binaryReason`); taking the other half of that same decision is
the smallest change available.

## 2. What mini has today, and the four places that would lose an image

All of these were re-opened in this session.

- **Message and wire.** `model.Message` is `map[string]any` (`model/model.go`)
  and every producer writes a string `content`. `Sushi.requestBody`
  (`model/sushi.go`) copies every message minus `extra` into the request, so a
  content array would already reach sushi intact. No request-side `modalities`
  negotiation is needed; none of the five servers negotiates media on the
  request.
- **The store.** `session.RecordMessage` (`session/turns.go`) does
  `content, _ := m["content"].(string)`. A part array type-asserts to `""`, so
  the row is written empty and resume replays an empty turn. This is the
  load-bearing break, and it fails silently.
- **Token accounting.** `EstimateMessageTokens` (`model/compaction.go`) counts
  only string content, so a part array costs the flat `messageFrameTokens` (8).
  A 5 MB screenshot would be priced as eight tokens against the window.
- **The observation path.** `agent.readObservation` (`agent/read.go`) returns
  `env.Result{View string, Extra map[string]any}`; `formatObservations`
  (`model/actions.go`) renders that through `observation_template`
  (`config/configs/mini.yaml`) into a string. There is no branch in which a tool
  result is anything but text.
- **The read tool itself.** `model.ReadFile` (`model/read.go`) sniffs 8 KiB and
  refuses NUL / >30 % control bytes in line mode, replying "use bash (od -c,
  strings, base64)". A byte range is deliberately allowed on binary files.

Mini already has the pieces the peers had to build: a tolerant, cached,
singleflighted `/v1/models` reader (`model/info.go`, `windows`), an out-of-line
blob convention (`<state>/tcr/<session>/<tcno>.log`, `session/calls.go`), a path
policy enforced in the tool rather than only in a front-end hook
(`model/permissions.go`, `agent/read.go`), and a Fyne markdown renderer that
maps `![alt](path)` to an inline image on desktop, so showing a human an image
is a path in prose rather than new rendering code.

## 3. What the peers do (freshly verified)

| Harness | Human input | Tool image | Tool-role media on the wire | Capability gate | Read tool |
|---|---|---|---|---|---|
| zero | `--image`, `/image`, clipboard, drag/drop → one `imageinput.LoadFile` | dedicated `view_image`, hoisted to `"Image output from <tool>:"` | hoist; user role only | model registry `vision` | no |
| crush | ctrl+f picker, ctrl+v, `@` path | `view` returns media, hoisted to `"Here is the media content from the tool result:"` | hoist | `Capabilities.Vision` | **yes** |
| qwen-code | pasted `@path` → `inlineData` | Gemini attaches, OpenAI hoists to `"(attached media from previous tool call)"` | hoist on OpenAI | `InputModalities` + name defaults | **yes** |
| oh-my-pi | clipboard paste, `@file` | tool blocks hoisted to `"Attached image(s) from tool result:"` | hoist | `model.input` + `stripImageInput` | **yes**, text-only remedy |
| codex | `-i/--image`, TUI paste/drop | `view_image` attaches **to the tool message** | Responses `input_image`, no hoist | `input_modalities` from `/models` | no |
| goose | image path in ordinary user text is auto-detected | hoisted to `"…uploaded in the next message."` | hoist | `supports_vision`, defaults false | no (`read_image`) |
| little-coder/pi | `@file` args | hoisted to `"Attached image(s) from tool result:"` | hoist | `model.input` | **yes** (bundled pi) |
| mini-swe-agent | none found | observations expand tagged text in place | raw URL passthrough | config `multimodal_regex`, empty by default | no |

Five rulings worth taking:

1. **Five of eight hoist tool media onto a user turn; two attach to the tool
   message; one expands a tagged observation in place.** The hoist is the
   majority and the portable choice. qwen-code's comment states why: strict
   OpenAI-compatible servers drop or reject media on `role: "tool"`. It also
   emits the combined user message *after* the parts loop so parallel tool
   results stay contiguous (`converter.ts`, "Emit one combined user message…").
2. **Text-only is a result, not an error, and the text names a remedy.**
   zero says "Switch to a vision-capable model before retrying"; oh-my-pi's
   `read` points at a `?q=<question>` vision route; qwen-code says "try using
   skills if applicable". Nobody silently drops.
3. **Sniff, don't trust the extension.** crush prefers the sniffed MIME because
   Anthropic 400s on a JPEG saved as `.png` (`view.go`, `sniffImageMimeType`).
   zero centralizes `Stat` → size-limit → sniff in one loader used by CLI, TUI
   and tools (`internal/imageinput/imageinput.go`).
4. **One explicit capability signal, overridable.** Every mature harness has
   one field and one predicate at the wire boundary. mini-swe-agent's config-
   only regex is the counter-example: it cannot tell a vision model from a text-
   only one and leaves raw tags in the prompt when unset.
5. **Price the pixels.** qwen evicts and slims old images for compaction;
   oh-my-pi budgets per image set; zero caps 10 MiB per result. Mini's 8-token
   array is the failure mode this ruling exists to prevent.

## 4. What the servers do — and two corrections to the older survey

Common denominator: **`{"type":"image_url","image_url":{"url":"data:<mime>;base64,<b64>"}}`**
on chat completions, `input_image` on Responses, `image` + `source.base64` on
Anthropic. sushi parses all three (`sushi/src/request_media.zig:readContentParts`,
`readOpenAiMessages`; `src/responses.zig:readInputParts`); llama.cpp, mlx-serve
and omlx do the same. Send base64 data URLs. Do **not** send `detail`: sushi
hard-400s on anything but `low`/`high`/`auto`, mlx-serve ignores it, and
llama.cpp deliberately ignores it.

| Server | Capability signal | Media on `role:"tool"` | Limits / refusal |
|---|---|---|---|
| sushi | `/v1/models` `capabilities:["vision"]`, `input_modalities` — from a **resident** tower (`models_api.zig:has_vision`); streamed loads strip it | **accepted** on all three surfaces, at its content offset (`request_media.zig:readOpenAiMessages` + its test for a tool-role image) | data URL only; 1024 images (`chat.zig:MAX_REQUEST_IMAGES`); 128 MB body; exact errors at `request_media.zig:imageRejectReason` |
| mlx-serve | same pair, from engine facts (`models.zig:has_vision`) | accepted; tower-less models reject media on the newest user turn and **replace older/tool media with a note** (`media_gate.zig:mediaRejectReason`, `dropMedia`) | 512 MB body; `IMAGE_DECODE_REJECT` |
| mlx-lm | advertises **nothing** | v1 accepts; `server_v2` rejects any non-text part with 400 | v1 even fetches http(s) itself; v2 is text-only |
| omlx | `/v1/models` `model_type:"vlm"`; no `capabilities` field | OpenAI accepts; Anthropic moves `tool_result` images to the next user turn; Responses uses `"(see attached image)"` on text-only | 50 MiB / 2048 px downscale; data URL only |
| llama.cpp | `/props modalities.vision` = `mtmd_cap.vision`; `/v1/models` `meta.architecture.input_modalities` | accepted on all three | data URL, http(s), `file://`, raw base64; no mmproj → "image input is not supported" |

**Corrections to `docs/non-text-io-survey.md`** (fresh source reads; the older doc
should get a superseded note rather than a silent rewrite, per `AGENTS.md`):

- §6 Q2 says omlx silently drops tool-role media. It does not: OpenAI chat
  accepts it; Anthropic hoists it; Responses substitutes a placeholder on
  text-only engines (`omlx/api/anthropic_utils.py`, `omlx/api/responses_utils.py`).
  mlx-serve drops older/tool media **only** on a tower-less model. Sushi accepts
  tool-role images and even preserves their position.
- §6 Q4 says no surveyed server emits media. mlx-serve routes
  `/v1/images/generations` and `/v1/images/edits` and returns `b64_json` PNG
  (`src/host/http/router.zig`). Sushi still removes the route
  (`src/http_conn_test.zig`). This does not change the input design; emission
  stays out of scope.
- The hoist recommendation therefore stands for **portability**, not because
  sushi needs it. mini's own backend is the permissive case; `mlx_lm.server_v2`
  and strict OpenAI-compatible endpoints are the reason to hoist.

One more finding that settles the tool question: sushi ships a `view_image`
tool, but only in its **REPL tool set** (`src/repl_tools.zig`: `image_tool`,
`viewImage`, `imageOutput` returning an inline data URL). It is not an HTTP tool
mini can call through `/v1/chat/completions`. Mini must produce the part itself.

## 5. The design: one capability, one carrier, one gate, two entry points

### 5.1 Capability — tri-state, resolved once

Extend `model.ModelInfo` (beside `ContextWindow`) with `InputImages bool` and
`InputFrom string` using the `ContextFrom*` vocabulary already in
`model/info.go`. Read, in order: top-level and nested (`meta`, `metadata`,
`model_card`) `input_modalities` containing `"image"`; `capabilities` containing
`"vision"`, `"image"` or `"multimodal"`; omlx `model_type == "vlm"`; and
llama.cpp `/props modalities.vision` where `/v1/models` says nothing. Absent
fields are **unknown**, not false. Reuse the process-wide `windows` singleflight
cache so N sessions still pay one request. Add `model.input_modalities: [text,
image]` as an override that works in both directions — absent, server, config
is the same ladder `ContextWindow` already uses. Do not build a name-regex
table; mini's model list is small and the catalog is the table.

One predicate, e.g. `Session.SupportsImages()`, is read by `read`, the request
pass, the estimator and the UI. This is the lesson from oh-my-pi's three sites
that disagreed about the same fact.

### 5.2 Carrier — references in `extra`, bytes out of line

Keep `Message.content` a string. Put media in `extra` under one named key, e.g.
`model.MediaRefsKey`, as `[]MediaRef{Path, Mime, Bytes}`. This choice matters:

- `RecordMessage` keeps working unchanged — no empty rows, no resume loss.
- `extra` is already JSON-persisted and already stripped by `requestBody`; it
  is harness-side metadata today and becomes wire content only at the boundary.
- Bytes go under `<state>/tcr/<session>/media/`, next to the result files the
  store already garbage-collects. No base64 in SQLite, no second GC policy.
- The same carrier serves a human attachment and a tool result, so there is one
  loader and one path policy for both.

`model` owns a small `ImageInfo(path)` helper: `Stat`, a size cap, magic-byte
sniff (PNG/JPEG/GIF/WebP/BMP — sushi's readable set), and a canonical MIME.
`agent` owns writing the blob and checking `l.Paths.Check(path)` before either a
tool or a human may attach it. Refuse a denied path through the same message
`read` uses today; do not let the attach route become the bypass bash is today.

### 5.3 Tool-driven — a third outcome in `read`

In `agent.readObservation`, after `ResolvePath` and `Paths.Check` and **before**
the binary check in `model.ReadFile`: if `req` asked for a whole-file/line read,
the file sniffs as an image, and the capability is on, write the bytes to the
session media directory and return a normal `env.Result` whose `View` is a short
header (`"image attached: foo.png (183 KB, image/png)"`) and whose `Extra`
carries `MediaRefsKey`. No error, no new tool name, no new parameter.

When the capability is off, return a **result** in the same shape with no refs
and a remedy in the text: "this model cannot see images; switch to a
vision-capable model, or use `byte_offset`/`byte_count` if you need the bytes."
Never an error — an error aborts the turn and teaches the model nothing. Keep
`byte_offset`/`byte_count` able to read image bytes as bytes; the media branch
must not close that door.

### 5.4 User-driven — same carrier, no new tool

- **Headless:** a repeatable `-i/--image <path>` flag (codex and zero both use
  this spelling), parsed in `cmd/mini/main.go`, loaded through the same helper,
  and attached to `taskMessage` (`agent/agent.go`) as `MediaRefsKey`.
- **GUI:** paste or drop an image onto the composer; `queueSteering`
  (`ui/fyneui.go`) builds the message with the same refs. The Fyne renderer
  already draws `![alt](path)` inline, so the card needs no new widget.
- **Optional, later:** goose-style detection of an explicit `@path` in user
  text (`detect_image_path`, `crates/oi-kit-provider-types/src/images.rs`).
  It costs no UI but it is implicit and can misfire; do not make it the only
  surface.

Do not attach user images to a subagent's opening prompt without saying so:
`agent.taskMessage` distinguishes human words from a parent's by
`model.UserTypedKey` and `interrupt_type`. A synthetic media turn must be
harness-authored by the same convention.

### 5.5 The hoist lives in the projection, not the transcript

Add one pass to `model.ProjectContext` (or immediately before
`Sushi.requestBody` calls it): for each batch of tool messages carrying refs,
keep the tool rows contiguous with their placeholder text, then append **one**
`role:"user"` message containing a text part ("Image output from `read`:") plus
one `image_url` part per ref. Do not store that synthetic row in the transcript.
If it were recorded, resume would hoist a second time from the tool row and
duplicate every image; keeping it in the projection makes the operation
idempotent, like compaction. Mark it harness-side in `extra` so the UI does not
draw it as human speech. This is the same "rebuild the call from the raw
transcript" discipline `ProjectContext` already applies to compaction.

In the refuse case the tool row keeps its placeholder text and the hoist emits
nothing; never drop the row, because that breaks the tool-call pairing recorded
in `session/turns.go`.

### 5.6 Price and compact the pixels

`EstimateMessageTokens` needs a media branch: a conservative documented cost per
image (the compaction research already uses ~1000), or, where available, sushi's
`POST /v1/messages/count_tokens`, which prices media as the template expands it.
Eight tokens is not acceptable. Compaction's projection must preserve live
media refs and elide old ones to a text marker such as `[image: image/png]` —
the qwen-code discipline — with the same positional, idempotent rules it applies
to turns.

### 5.7 Keep the human's view honest

Return the file path in prose unconditionally (as every harness does) and draw
the inline image only through the markdown path. Refusal text, `read`'s tool
description (`model.READ_TOOL`), and the system prompt's "use bash for binary
files" line must all become capability-aware in the same commit; a model told it
can see images when it cannot will loop, and a model told it cannot when it can
will shell out and waste a turn.

## 6. Concrete change list

| Area | Change | Obligation |
|---|---|---|
| `model/info.go` | `InputImages`, `InputFrom`; union reader; `/props` fallback | config key + `config/configs/mini.yaml` comment + settings guide |
| `model/tool_read.go` | `READ_TOOL` description; `model/model.go` holds `MediaRef`, `MediaRefsKey`, `ImageInfo` | prose matches code; help tests |
| `model/read.go` | image branch before binary refusal; size/MIME sniff | unit tests: magic vs extension, cap, byte mode still works |
| `agent/read.go` | session media writer, path policy, text-only result | tests for deny, refuse, and success shapes |
| `env/env.go` | no new tool; media travels in `Result.Extra` | keep `AsMap` text-only |
| `model/actions.go` / `model/view.go` | hoist refs to one user part-message in projection | tests for contiguity, idempotence, pairing on refuse |
| `session/turns.go` | nothing for content; confirm `extra` round-trips refs | resume test with a media ref |
| `model/compaction.go` | media token cost and elision | estimate test; projection identity test |
| `cmd/mini/main.go`, `ui/fyneui.go` | `--image`, paste/drop | flag/prose tests; GUI test |
| `docs/non-text-io-survey.md` | superseded note on §6 Q2 and Q4 | no silent rewrite |

Gate: `go test --race ./...`, plus `git status --porcelain testdata/` clean.
`cmd/mini/defaults_test.go`, `cmd/mini/help_test.go` and `agent/prompt_test.go`
will fail if the new config key or changed tool description is not reflected in
the prose; fix the prose, not the assertions.

## 7. Deliberately not in this change

Documents (PDF/DOCX), audio, TTS/image generation, terminal graphics, a vision
bridge that describes images with a second model, and client-side resizing.
Sushi resizes server-side to the tower's patch geometry, and sending an 8 MiB
PNG is a performance question, not a correctness one. Attachment counts and a
file picker are GUI work, not protocol work. Triggers for revisiting each are
in `docs/non-text-io-survey.md` §7.3.

## 8. Risks and tripwires

- **Silent loss is the failure to design against.** Every breakpoint in §2
  fails by producing an empty string, not an error. Test resume explicitly.
- **Path policy must be shared.** If the attach route checks a different rule
  from `read`, the deny list is decorative. The comment in `agent/read.go`
  already names this gap for bash; do not widen it to images.
- **Deduplicate the gate.** Capability read at attach time is wrong across a
  mid-session model switch; read it at request build from one predicate.
- **Prompt-injection surface.** Text transcribed from a screenshot is untrusted
  data; never wrap it in the human's voice. The synthetic user message needs an
  explicit harness marker for the same reason.
- **`extra` is a protocol-adjacent field.** It is stripped on the wire today;
  keep the strip. If a media ref ever reaches the server as a literal `extra`
  key, some endpoints will reject the request.

## 9. Method

Four independent source surveys were run: mini itself in this session, eight
peer harnesses and five servers by two subagents. Every load-bearing citation
above was re-opened here — sushi's role-agnostic media loop and its tool-role
test, its capability flag and `view_image`, crush's `view`/hoist, pi's and
qwen-code's hoists, zero's refusal text, codex's `--image` flag, mlx-serve's
generation routes and tower-less drop, and omlx's Anthropic hoist. The older
survey's own §8 records wrong paths from its agents; this report cites
`file:symbol` rather than line numbers for that reason. Nothing is claimed on
the strength of a subagent report alone.
