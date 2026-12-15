// Package model talks to the sushi server and turns its replies into agent
// messages and actions.
package model

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"

	"github.com/VictorLowther/mini/env"
)

// Message is an OpenAI-shaped chat message. It is an open map, not a struct,
// because sushi's chat template consumes `reasoning_content` and it MUST
// round-trip back in the history; a closed struct would silently drop the
// model's thinking on every turn (along with any future sibling field).
type Message = map[string]any

// Tool names the agent advertises. bash is the workhorse; the job_* set exists
// because ending a run is something only the harness can do - see Needs-
// Confirmation for why the kill among them asks for nothing.
const (
	// ToolAgent is the name step 6 gives the spawn tool. It is declared with the
	// others now because the tool set and the prompt gates reference it today:
	// TopLevelTools will include it and SubagentTools will drop it, and the
	// distinction has to exist before the capability does, or the first
	// implementation of spawning ships with subagents able to spawn.
	ToolAgent   = "agent"
	ToolBash    = "bash"
	ToolRead    = "read"
	ToolJobs    = "jobs"
	ToolJobKill = "job_kill"
	ToolJobSend = "job_send"
	// ToolLedger is the session's map (docs/polya-rewrite.md). Like the job
	// tools it needs no confirmation: it writes harness state and can begin
	// nothing, so a prompt on it would only slow the recording of progress.
	ToolLedger = "ledger"
	// ToolHistory reads the session store as a verbatim event log.
	ToolHistory = "history"
)

// Action is one parsed tool call.
type Action struct {
	// Tool is the advertised name the call was made against; empty means bash,
	// which is what every model turn and every stored row predates.
	Tool string `json:"-"`
	// Command is the bash script. For the job tools it is the single string
	// argument they take (a job id), so the ledger and the confirm panel still
	// have one column of "what this call asked for" to show.
	Command    string `json:"command"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	// Args is the parsed argument object, kept for the optional parameters the
	// job tools take and read through Str/Bool rather than growing a field per
	// key on this struct.
	Args map[string]any `json:"-"`
	// TimeoutS is the model's own budget for this command, in seconds, from the
	// optional timeout_s parameter. 0 means "no opinion": the environment's
	// default applies. There is deliberately no ceiling - a training run is
	// longer than any number the harness could pick (docs/jobs-research.md §4,
	// decision 2) - and a value the model asks for expires into the same
	// handoff as the default, never into a silent kill.
	TimeoutS int `json:"timeout_s,omitempty"`
	// Background asks for the run as a job: start it, report the id and the
	// path its output is accumulating at, and return without waiting.
	Background bool `json:"background,omitempty"`
	// Description is the model's own short name for the call. It lands on the
	// job's label, which is what `jobs` prints and what a wake will quote, so
	// "j3" becomes "quantise 70b" in anything a human or a later turn reads.
	Description string `json:"description,omitempty"`
}

// Str reads an optional string argument. Absent, null, or the wrong shape all
// come back "", which for these tools means "not specified" and never a
// rejected call.
func (a Action) Str(key string) string {
	switch v := a.Args[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case nil:
		return ""
	default:
		b, _ := json.Marshal(v)
		return strings.TrimSpace(string(b))
	}
}

// Bool reads an optional boolean argument, forgiving the quoted spellings a
// model produces.
func (a Action) Bool(key string) bool {
	switch v := a.Args[key].(type) {
	case bool:
		return v
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		return s == "true" || s == "1" || s == "yes"
	case float64:
		return v != 0
	}
	return false
}

// Int reads an optional integer argument, forgiving the quoted spellings a model
// produces for the same reason Bool does: "from": "120" is a range request, not a
// type error. Anything that is not a number reads as 0, which every consumer here
// treats as "not given" rather than as a value - a silently wrong offset would be
// worse than a default one.
func (a Action) Int(key string) int {
	switch v := a.Args[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0
		}
		return n
	}
	return 0
}

// ToolName is the advertised tool, defaulting to bash for actions built before
// the tool set grew (and for the human-mode path, which only ever runs shell).
func (a Action) ToolName() string {
	if a.Tool == "" {
		return ToolBash
	}
	return a.Tool
}

// Display is what a human reads when the call is listed: the panel that asks for
// confirmation, the transcript's tool card, and the ledger's command column. A
// job call has to say which tool it is, because `job_kill j1` and a bare `j1`
// are not the same thing to skim past.
func (a Action) Display() string {
	if a.ToolName() == ToolBash {
		return a.Command
	}
	if a.Command == "" {
		return a.ToolName()
	}
	return a.ToolName() + " " + a.Command
}

// NeedsConfirmation reports whether the action must reach a human before it can
// have its effect.
//
// Only starting work counts. `job_kill` deliberately does NOT, even though it
// signals processes: it can only end runs this session already started, and
// those already passed whatever gate applied to launching them. A kill cannot
// begin anything new, cannot touch a process the harness did not launch, and
// cannot lose data that was not already being written - it is the mitigation,
// and prompting for it is the one design that makes the mitigation slower than
// the problem. `jobs` reads a table.
//
// This is where the survey's advice stops applying: zero marks TaskStop
// SideEffectShell + PermissionPrompt, little-coder puts ShellStart in the
// gate's SHELL_TOOLS set, and both are right for a registry that can *launch*
// from a tool. Neither argument reaches ending a run that exists.
func (a Action) NeedsConfirmation() bool {
	// Delegating counts alongside starting a command, because a subagent is the
	// same act with a wider reach: it runs a whole session in the parent's
	// directory with the parent's tools, and nothing after the spawn is visible
	// to the human until the report lands. omp's posture - "the parent task
	// approval is the authorization boundary" (docs/parallel-sessions.md §3.7) -
	// is only true if the boundary is a prompt rather than a suggestion, and this
	// is the one place it can be one.
	//
	// `job_send` deliberately stays ungated, on the same reasoning as `job_kill`:
	// it can begin nothing. It redirects work the parent was already allowed to
	// start, and a prompt per steering message would make the mitigation slower
	// than the problem it is there for.
	return a.ToolName() == ToolBash || a.ToolName() == ToolAgent
}

// ToolCall is an issued call plus the open file its complete merged output is
// written to. Number is the session's tool-call number and Path the file name;
// File is handed straight to the shell as stdout *and* stderr, so the file ends
// up exactly as `> out.log 2>&1` would leave it. The zero value means "not
// recorded", and the loop then omits the path from the result's extra and the
// observation renders without one.
type ToolCall struct {
	Number int
	Path   string
	File   *os.File
	Action Action
}

// ToolOutcome is what a finished command left behind, every field already
// measured on the closed result file so the database holds it once and nothing
// recalculates it: Bytes is the file size, ViewOffset the byte the model's view
// starts at, ViewElided the lines in front of it.
type ToolOutcome struct {
	Bytes      int64
	ViewOffset int64
	ViewElided int
	ReturnCode int
	CWD        string
}

// InterruptKind names the control-flow conditions the loop reacts to. They are
// the Python exception class names, which double as the exit_status strings.
const (
	KindSubmitted = "Submitted"
	// LimitsExceeded and TimeExceeded are retired, not deleted. Sessions recorded
	// before the budgets went away carry these strings in their transcripts and
	// trajectories, and a resumed run should still be able to say what ended an
	// old one. Nothing produces them now; deleting them would erase history
	// rather than remove a feature (docs/parallel-sessions.md §5.14).
	KindLimitsExceeded    = "LimitsExceeded"
	KindTimeExceeded      = "TimeExceeded"
	KindFormatError       = "FormatError"
	KindRepeatedFormatErr = "RepeatedFormatError"
	KindUserInterruption  = "UserInterruption"
	// KindJobUpdate and KindSkillsUpdate are the harness reporting an event it
	// caused rather than answering the model: a background job ended, the skill
	// list moved. They are named here because a front end now renders a card from
	// each (ui/blocks.go harnessSummary), and a label the producer spells one way
	// and the reader another is a card that silently reverts to dumping its whole
	// message - docs/ux-audit-2026-11.md §7 lists unconstanted kind strings as the
	// drift to avoid.
	KindJobUpdate    = "JobUpdate"
	KindSkillsUpdate = "SkillsUpdate"
	// KindLookBack is the one question the harness asks about the work rather
	// than about running it: the map says the route is closed, so has the result
	// been examined against the recorded condition (docs/polya-rewrite.md §6).
	// It fires at most once per session, the flag that consumes it is harness-
	// owned and never a tool argument, and the stop after it stands whatever the
	// answer - the survey found no peer with a model-writable `verified` status
	// for the reason given there.
	KindLookBack = "LookBack"

	// KindInstructionUpdate re-points a resumed session at the repository's own instruction
	// files. It carries no operating instructions of its own: a session keeps the system
	// prompt it started with for its whole life, and this names files for the model to go
	// and read with its own tool.
	KindInstructionUpdate = "InstructionUpdate"
	// KindGoalUpdate is the human naming or clearing this session's destination
	// while it is running. The map holds their words and nothing in the
	// conversation does, so the change itself sends the model to read it
	// (agent/ledger.go, armGoalNotice) rather than quoting a second copy of the
	// destination into the transcript: the objective keeps one home, and a
	// session that reads the map also learns who set it and what the route is.
	KindGoalUpdate = "GoalUpdate"
	// KindCancelled is a run whose context ended - the human quit, the window
	// closed, a parent ended the child. It is not a failure, and it is not the
	// same event as an interruption of one turn: the run is over, and nothing
	// went wrong.
	KindCancelled = "Cancelled"
)

// UserTypedKey is the extra key that says "the human spoke this text themselves".
// Authorship travels with the message instead of being guessed from the sentence
// wrapped around it, and from here it is one name for both producers: the UI
// marks its own echoes, and the loop marks a task arriving on a resumed session.
// Like every other extra it never reaches the wire (Sushi.requestBody strips it)
// - it exists for front ends reading the transcript, live or resumed.
const UserTypedKey = "user_typed"

// The interrupt_type values that name who spoke rather than what the control flow
// did. They live beside UserTypedKey because they answer the same question, and a
// front end reads both to pick a side (ui/fyneview.go messageKindLabel); the Kind*
// block above is the exception vocabulary, and neither of these is one. Two of them
// have more than one producer - a task arriving for a resumed session and one
// arriving for a fresh one are the same fact, and a parent's first prompt for a
// child and its later job_send are another - which is why they are named once.
const (
	// KindUserNewTask is a human's own words arriving as a turn: the task a run
	// opens with, and whatever is typed at the ready line afterwards.
	KindUserNewTask = "UserNewTask"
	// KindUserSteering is a line the human typed while a turn was in flight.
	// It is the one subtype with no Kind* sibling above because it names who spoke
	// rather than what happened, which is also why TypedByHuman exists.
	KindUserSteering = "UserSteering"
	// KindParentMessage is one agent speaking to another: the prompt that starts a
	// subagent, and every job_send that follows it. Not the human's voice.
	KindParentMessage = "ParentMessage"
)

// CardExtraKeys are the extra entries whose only reader is a front end's card. They
// are named once for the producer and the consumer for the same reason as
// UserTypedKey: the two sites are in different packages, and a key that arrives
// under a spelling the reader does not ask for renders as nothing at all - not as an
// error. Like every other extra they never reach the wire (Sushi.requestBody strips
// it), and the observation template renders only the keys it names
// (config/configs/mini.yaml), so none of these changes what the model is shown.
const (
	// ReadCardKey holds a read's one-line card, model.ReadResult.CardLine. It is
	// recorded because the alternative is a card parsing the observation header
	// back apart, which puts the header's format in a second package.
	ReadCardKey = "read_card"
	// JobUpdateIDsKey names the jobs a KindJobUpdate message is reporting, alongside the
	// the count already in "job_updates". The count answers "how many" for the
	// model's own bookkeeping; the names answer the human's "which one?".
	JobUpdateIDsKey = "job_update_ids"
	// SkillsUpdateNamesKey names the skills a KindSkillsUpdate message is reporting,
	// in the order the notice lists them: added, changed, then gone. The notice states
	// the delta in the model's terms; this is the same list in the shape a card prints,
	// and the alternative is a card parsing the notice back apart - which would put the
	// notice's format in a second package, exactly as with ReadCardKey.
	SkillsUpdateNamesKey = "skills_update_names"
	// SkillsUpdateSnapshotKey carries the records the notice announced, name to
	// description, path and origin, so a later resume can seed its diff base from what the model has
	// actually been shown. The names list says which skills moved; this says what they
	// said about themselves at the time, which is the only way to know not to say it
	// again.
	SkillsUpdateSnapshotKey = "skills_update_snapshot"
	// GoalUpdateSetKey says which half of the event a KindGoalUpdate message
	// reports: true when the human named a destination, false when they cleared
	// it. The card needs the difference to say "Goal set" rather than "Goal
	// cleared", and deriving it from the notice's prose is parsing a sentence in
	// a second package.
	GoalUpdateSetKey = "goal_set"
	// LedgerCardKey holds the map's collapsed card line, model.Ledger.CardLine,
	// for the same reason ReadCardKey exists: the alternative is a card parsing
	// the observation back apart, which puts the render's format in a second
	// package and lets the card and the observation disagree.
	LedgerCardKey = "ledger_card"
)

// Interrupt carries the messages the loop appends before reacting. It lives in
// model (not agent) because the model raises it and the agent imports the
// model, so the dependency can only point this way.
type Interrupt struct {
	Kind     string
	Messages []Message
	// Observations is what each action of the interrupted batch gets instead of
	// running. A hook that stops a turn before anything executes can say why in
	// the one slot the model reads to learn what happened to a call, rather than
	// narrating it in a message that looks like the human wrote it. Nil keeps the
	// existing behaviour: FormatObservations pads every slot with
	// NotExecutedResult. See docs/harness-turn-framing.md.
	Observations []env.Result
}

func (i *Interrupt) Error() string { return i.Kind }

// Handler receives streaming progress. nil means a non-streaming caller: the
// request still streams (there is only one decode path), the callbacks are
// simply not made.
type Handler struct {
	Reasoning func(string)
	Content   func(string)
	// firstChunk is not a caller's field: attempt installs its prefill watcher
	// in it, so a handler built by the loop (or by Summarize, which builds none)
	// reaches it without knowing it exists.
	firstChunk func()
}

// withFirstChunk returns a copy of h that reports the arrival of the stream's
// first chunk. The receiver is untouched, so the loop's handler stays the loop's
// and a nil handler still gets a way to say "the wait is over".
func (h *Handler) withFirstChunk(first func()) *Handler {
	if h == nil {
		return &Handler{firstChunk: first}
	}
	w := *h
	w.firstChunk = first
	return &w
}

// chunkArrived is readStream's one call per reply, made on the first chunk that
// parsed. Prefill is by definition over once anything has come back.
func (h *Handler) chunkArrived() {
	if h != nil && h.firstChunk != nil {
		h.firstChunk()
	}
}

func (h *Handler) reasoning(s string) {
	if h != nil && h.Reasoning != nil && s != "" {
		h.Reasoning(s)
	}
}

func (h *Handler) content(s string) {
	if h != nil && h.Content != nil && s != "" {
		h.Content(s)
	}
}

// BASH_TOOL is the only tool the agent advertises. The shape is mini's own to
// change: it arrived as a port of mini-swe-agent's, which was the fastest way
// to tell whether the loop worked, and that scaffolding is not a constraint.
// A command that outlives its tool call needs parameters the ported agent never
// had, and the tool description - not a reference implementation - is where the
// model learns what this one does (docs/jobs-research.md §4).// READ_TOOL is the file-reading tool, and its description carries the parts of
// the contract a model cannot infer from the parameter names: what the default
// is, that the header line before the body is where the total lives, and that
// byte and line addressing are alternatives rather than filters.
//
// It is also where the prompt stops sending the model into a shell to look at a
// file. That is not decoration: every read through bash costs a result file on
// disk that 99% of the time holds nothing the transcript does not already have
// (docs/read-tool-survey.md §2), and `sed -n 'A,Bp'` - the idiom the system
// prompt used to teach - cannot say how long the file was, which is the one
// number that decides whether to keep reading.
var READ_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name": ToolRead,
		"description": "Read a file. With no arguments it returns the first 100 " +
			"lines, which is the whole observation window, so a default read is " +
			"complete rather than cut off mid-file. A file inside a skill location " +
			"is the deliberate exception: there the default is 5000 lines and up " +
			"to 64 KB, because a SKILL.md and the references it names are " +
			"instructions that only work in sequence, and a skill read halfway " +
			"is worse than one not read at all. The answer is one header " +
			"line - `read {from}-{to} / {total} lines` - and then the file's " +
			"own text: no line numbers, no reformatting, exactly what `grep -n` " +
			"and `sed` will match. Ask for a later window with from/count " +
			"(lines are 1-based), or the end of it with tail: true, which is " +
			"the right call for a job log. A header whose `to` is below the " +
			"total means more lines exist and the marker names the `from` that " +
			"gets them; a range past the end of the file is an answer naming " +
			"the total, not an error. Line ranges and byte ranges are " +
			"alternatives: byte_offset (0-based) with byte_count reads a slice " +
			"of the file, which is what to reach for when one line is too long " +
			"to fit a window, and passing both kinds of range is refused " +
			"rather than silently decided. Image files - PNG, JPEG, GIF, WebP " +
			"and BMP - are attached to the conversation when the model accepts " +
			"images: the observation is a short header and the model sees the " +
			"pixels themselves. On a model that cannot see images the tool says " +
			"so and names the alternative. Directories, named pipes, devices " +
			"and other binary files are refused with the reason - use bash for " +
			"those, and use grep or find to locate rather than to read. A path " +
			"the user has placed off limits comes back refused: do not go " +
			"around it through bash, which is not covered by the same rule " +
			"yet, say so instead.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "The file to read. A relative path resolves against the session's working directory, the same one a command would run in.",
				},
				"from": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"description": "1-based line to start at. Omit for the start of the file, or set it to a line you got from grep -n or a header's continue marker.",
				},
				"count": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"description": "How many lines to return. Defaults to 100 - 5000 for a file inside a skill location - which is the observation window; a request larger than the byte bound comes back cut, with the marker naming it.",
				},
				"tail": map[string]any{
					"type":        "boolean",
					"description": "Return the last `count` lines instead of the first. For logs and transcripts, where the interesting end is the end.",
				},
				"byte_offset": map[string]any{
					"type":        "integer",
					"minimum":     0,
					"description": "0-based byte offset to start at, for reading a slice of a file whose lines are too long for a window. Use instead of from/count, never with them.",
				},
				"byte_count": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"maximum":     MaxByteChunk,
					"description": "How many bytes to return with byte_offset. Defaults to 10000 (65536 inside a skill location) and is capped at 65536; page further with the byte_offset the marker names.",
				},
			},
			"required": []string{"path"},
		},
	},
}

var BASH_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name": "bash",
		"description": "Execute a bash command. Output is merged stdout+stderr. " +
			"A command still running after 30 seconds is moved to the " +
			"background: nothing is killed, it keeps running, and you get its " +
			"job id and output path instead of a result - so a long command " +
			"costs a turn, not a re-run. Set background: true to skip the wait " +
			"when you already know, and timeout_s to wait longer on purpose. A " +
			"job's result reaches you automatically once it finishes: if your " +
			"turn has already ended, the run continues until it has been " +
			"reported, so never poll a log or sleep to wait for one. A job still " +
			"*running* is not a result owed - the run can end beside it, and " +
			"closing the session stops it, so end it yourself with job_kill when " +
			"you are done with it. A job outlives a turn, never a session. The shell runs " +
			"each command with `errexit` and `pipefail` on, plus `nullglob`, `extglob` and " +
			"`globstar`, so the status you get is the first failure in the line and not the " +
			"last command's, a sequence stops at its first failure rather than ending with " +
			"whatever the last command returned, `**` recurses, and a glob that matches " +
			"nothing expands to nothing rather than being passed on as a literal - an exit " +
			"status of 0 therefore means the work succeeded. A command that wants the older " +
			"behaviour can say so itself with `set +e`. The whole output is logged: write the " +
			"command plain and filter the file in a later call, since a pipe that trims it " +
			"also replaces its exit status and can answer \"no matches\" about a pattern you " +
			"wrote wrongly.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{
					"type":        "string",
					"description": "The bash command to execute",
				},
				"timeout_s": map[string]any{
					"type":        "integer",
					"description": "Seconds to wait for this command before it is moved to the background. Optional and uncapped: set it to what the command actually needs, such as a build or a training run. 0 or omitted means the default of 30 seconds. The deadline ends the wait and never the command, so nothing is killed at it and a half-finished run must not be re-started - ask for the time instead, or background it on purpose.",
				},
				"description": map[string]any{
					"type":        "string",
					"description": "A few words naming what this command is for. Shown in the jobs listing and in anything that reports on the job later, so a long run stays identifiable after the turn that started it.",
				},
				"background": map[string]any{
					"type":        "boolean",
					"description": "Start the command as a job and return immediately with its job id and output path, instead of waiting for it. Use for anything that outlives a few minutes: training, quantising, servers, soak tests, long builds. The job keeps its own output file; read it with the `read` tool (`tail: true` for its end), or grep that file in its own call.",
				},
			},
			"required": []string{"command"},
		},
	},
}

// JOBS_TOOL answers "what is running, and where is its output". It exists
// because the registry, not the conversation, is the truth about live jobs:
// compaction keeps recency and can summarize a handoff away, and a model that
// cannot enumerate what it left on the GPU will either re-run it or forget it.
var JOBS_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name":        ToolJobs,
		"description": "List the session's jobs: id, state, how long, why it is still around, exit status, and the path its output is accumulating at. Read-only. Endings are delivered to you automatically at your next step, so this is for checking in, not for watching. A job is the only way to end a command that outlived its turn - the shell runs in-process, so no pattern-based kill command can reach a whole job.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{
					"type":        "string",
					"description": "One job id to describe instead of listing them all. Optional.",
				},
			},
		},
	},
}

// LEDGER_TOOL records the session's map. The shape of what the model may write
// is the whole design decision, so it is worth being explicit about what is
// *missing*: there is no `looked` field, because a check the model can mark done
// is a claim rather than a check (docs/polya-rewrite.md §6).
//
// `objective` used to be missing too, on the argument that a destination the
// model cannot write cannot be re-scoped quietly (§2.5, §12.2). That held only
// while the harness wrote the field itself from the opening task - and a top-level
// task is an initial human input, not necessarily a goal, so the seed put words in
// the map that nobody had agreed to and left the model no way to record a
// destination at all. It is present now, and writable exactly once: Apply takes it
// only while the map holds none. Immutability moved from "no path to the field"
// into the one place that can see the stored map, which is the whole reason there
// is still no revision counter, no approval stamp and no validation rule here.
var LEDGER_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name": ToolLedger,
		"description": "Record the session's map: the route and whose move it is. Send the WHOLE route " +
			"each call - it replaces what is stored, so include every line worth keeping. Send an empty " +
			"object `{}` to reset the map completely: destination, route, condition, floor and the " +
			"look-back record are cleared. Use it when the old task is finished and its destination would " +
			"mislead the next one - it is the only way to clear a destination. `items: []` clears only " +
			"the route, and a call that forgets `items` is refused. Items are " +
			"{content, status, note?}; status is pending, active, done or abandoned, and only one item " +
			"may be active (an earlier one is closed for you and the change is reported). `abandoned` " +
			"means the approach was tried and failed; the note says why, which is the one line that " +
			"stops a long session re-walking a dead trail once the reasoning has left the window. On a " +
			"done item the note is the fact a re-read would otherwise cost: the file, the flag, the " +
			"number. `condition` is your clarified reading of what would count as done - omit the key to " +
			"leave it alone, send \"\" to clear it; it is not a field you may re-scope into something " +
			"easier, and the destination itself is not yours to write at all. `floor` says who must move " +
			"next: human when a question is outstanding and only they can answer it, work while jobs or " +
			"subagents still owe a report, none otherwise. Use it for multi-step work with a changeable " +
			"route; skip it for a single step you are about to finish. Update it when the route changes, " +
			"not every turn, and in the same response as the calls it describes - they run together. Do " +
			"not restate the map in prose afterwards; the response is the map, and the human sees it too.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"objective": map[string]any{
					"type":        "string",
					"description": "The destination this session is working toward, in a line or two. Accepted ONLY on the call that creates the map: the field is refused with a note once the map holds an objective, and only the human can change it or an explicit `{}` reset clear it after that, so say it once you have something actionable and never to revise it. Omit it entirely while the destination is still unclear - a top-level opening message is a starting point, not a goal, and it may take a round or two with the human to know what the deliverable is; refine `condition`, which is yours and amendable, until then. A goal the human named with --goal or Session > Set goal already occupies the field, and outranks your reading of the task.",
				},
				"items": map[string]any{
					"type":        "array",
					"description": "The whole route, in order, replacing what is stored.",
					"items": map[string]any{
						"type":     "object",
						"required": []string{"content", "status"},
						"properties": map[string]any{
							"content": map[string]any{"type": "string", "description": "The step, in a few words."},
							"status": map[string]any{
								"type": "string",
								"enum": []string{LedgerPending, LedgerActive, LedgerDone, LedgerAbandoned},
							},
							"note": map[string]any{
								"type":        "string",
								"description": "Why an abandoned trail is dead; or, on a done step, the fact worth keeping.",
							},
						},
					},
				},
				"condition": map[string]any{
					"type":        "string",
					"description": "What would count as done, checkably. Omit the key to leave it unchanged; an empty string clears it.",
				},
				"floor": map[string]any{
					"type":        "string",
					"enum":        []string{FloorHuman, FloorWork, FloorNone},
					"description": "Who must move next: the human, running work, or nobody.",
				},
			},
		},
	},
}

// JOB_KILL_TOOL is the only way to end a job. It takes no confirmation, on
// purpose: see Action.NeedsConfirmation.
var JOB_KILL_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name":        ToolJobKill,
		"description": "End a job, or all of them. Give it the job id from `jobs`, or all: true. This is the only reliable way to stop a backgrounded command: a job may be holding several processes at once and they are not addressable from inside a shell, because the shell is the agent process itself. No confirmation is required, and the command it stops does not need re-running.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{
					"type":        "string",
					"description": "The job id to end, exactly as `jobs` reported it.",
				},
				"all": map[string]any{
					"type":        "boolean",
					"description": "End every running job of this session. Use when the work is finished or when you are giving up on a batch.",
				},
			},
		},
	},
}

// Model is what the agent loop needs from a model. Both Sushi and the
// deterministic test model implement it.
type Model interface {
	Query(ctx context.Context, msgs []Message, h *Handler) (Message, error)
	FormatObservations(msg Message, results []env.Result, tvars map[string]any) []Message
	TemplateVars() map[string]any
	Serialize() map[string]any
}

// Summarizer is what compaction asks of a model on top of Model: given the
// exact projected context plus one directive turn, return the summary text.
// Sushi implements it by riding the main request's prefix - the warmed prompt
// cache reads the whole conversation, so the compaction event costs the
// directive's prefill and the summary's decode, never a re-read of the
// session. Models without it (tests, unusual backends) simply never
// summarize: the loop logs and moves on.
type Summarizer interface {
	// Summarize returns the summary text. It is an error (not a truncated
	// success) when the reply ran out of output budget or reached for a tool
	// instead of writing prose.
	Summarize(ctx context.Context, msgs []Message, directive string, maxTokens int) (string, error)
}

// Extra returns (creating if needed) a message's extra map.
func Extra(m Message) map[string]any {
	if e, ok := m["extra"].(map[string]any); ok {
		return e
	}
	e := map[string]any{}
	m["extra"] = e
	return e
}

// ActionsOf returns the parsed actions carried by a message.
func ActionsOf(m Message) []Action {
	e, _ := m["extra"].(map[string]any)
	switch a := e["actions"].(type) {
	case []Action:
		return a
	case []any:
		var out []Action
		for _, item := range a {
			if m, ok := item.(map[string]any); ok {
				act := Action{}
				act.Command, _ = m["command"].(string)
				act.ToolCallID, _ = m["tool_call_id"].(string)
				out = append(out, act)
			}
		}
		return out
	}
	return nil
}

// TypedByHuman reports whether a message is something a human typed, as opposed to
// a harness notice that arrives with role user. The distinction is the transcript's
// oldest one - the human's side versus the harness talking about an exchange - and
// it now has two consumers who must not drift: the window, which puts the card on
// the right, and the ledger, which retires a declared wait on the human when the
// human demonstrably moves. A job firing is not an answer to a question (that is
// the failure docs/polya-rewrite.md §5 exists to prevent), and neither is a goal
// notice or a parent's message to a child.
//
// An unwrapped subtype counts as human because that is what an opening task and a
// human-mode command carry: the rule is inherited from the view's, including the
// reason - see the comment on the user case in ui/fyneview.go.
func TypedByHuman(m Message) bool {
	extra, _ := m["extra"].(map[string]any)
	sub, _ := extra["interrupt_type"].(string)
	switch sub {
	case "", KindUserSteering, KindUserNewTask:
		return true
	}
	return false
}

// HISTORY_TOOL searches the session store, not a memory store: hits are the
// verbatim turns the model and the human produced, with pointers to the same
// result files the original calls named. Its description carries the two modes
// and the project scope because neither is inferable from parameter names.
var HISTORY_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name": ToolHistory,
		"description": "Search past sessions, or read a verbatim window of one. " +
			"With `query`, search across sessions with FTS5 full-text search and " +
			"return ranked snippets; quote identifiers containing punctuation, " +
			"because `prc_v2` tokenises as two words. Results are the original " +
			"turns, not summaries. Without `query`, use `session` with `from_seq` " +
			"and `to_seq` to read a verbatim window of turns; `session` may be an " +
			"id prefix, and defaults to this session. Search defaults to this " +
			"session's project; pass `project` to search another one, or `*` for " +
			"all projects. A hit's `result` line is the path of the full tool " +
			"output file - read it with the `read` tool, the way you would read " +
			"any other file. Full command output is not indexed: use bash and " +
			"Unix tools for that. A subagent is scoped to its own session: " +
			"`session` and `project` are ignored for it, so it can recall its " +
			"own elided turns but cannot read its parent's live transcript.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "FTS5 MATCH expression. Omit to read a window instead of searching.",
				},
				"session": map[string]any{
					"type":        "string",
					"description": "Session id or prefix. In window mode, defaults to this session; in search mode, filters hits to one session.",
				},
				"project": map[string]any{
					"type":        "string",
					"description": "Project path to restrict hits to. Defaults to this session's project; pass * for all projects.",
				},
				"from_seq": map[string]any{
					"type":        "integer",
					"description": "First turn sequence to include in window mode.",
				},
				"to_seq": map[string]any{
					"type":        "integer",
					"description": "Last turn sequence to include in window mode.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum hits or turns to return. Defaults to 10 (40 for a window).",
				},
			},
		},
	},
}
