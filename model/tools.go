package model

import (
	"fmt"
	"sort"
	"strings"
)

// ToolSet is one session's advertised tools, and the single source of truth for
// them (docs/parallel-sessions.md §5.6).
//
// Before this, the same list was written in three places: the request body
// (`Sushi.requestBody` spliced BASH_TOOL, JOBS_TOOL and JOB_KILL_TOOL into every
// query), the prompt (`config/configs/mini.yaml` names the tools in prose), and
// the parser (`parseToolCallActions` switches on the names it will accept). The
// third is what makes it a correctness problem rather than a tidiness one: an
// advertised tool the parser does not know cannot be used, and a tool hidden from
// the array but left in the prose is a tool the model is told about and then
// refused for wanting.
//
// So there is one value, and three renderings of it. A subagent's set omits the
// spawn tool - which is how "subagents cannot spawn subagents" is enforced
// (§5.6): a capability is not hidden until neither the array nor the instructions
// mention it, and a listing assembled from the set cannot drift from the set.
type ToolSet []Tool

// Tool pairs an OpenAI function schema with the two things derived from it: the
// name the parser accepts, and the one-line purpose the generated prompt listing
// shows. The brief is deliberately short - this text is read by a model on every
// turn, and the full description already travels in the schema.
type Tool struct {
	Name   string
	Brief  string
	Schema map[string]any
	// SelfContained marks a tool whose entire result is the string it returns:
	// nothing keeps running, nothing streams, and the observation the loop hands
	// back IS the whole answer. It decides whether the call needs a result file
	// at all (see agent.Loop.runCalls), and it is a property of the tool rather
	// than a branch on its name for the same reason the rest of ToolSet is - a
	// tool added to TopLevelTools picks the right behaviour here by declaring it.
	//
	// bash is the case that cannot have this bit: its child needs an fd at spawn,
	// so the file exists before anyone knows how big the answer will be.
	// `read` is the case that can: it runs in-process and knows the whole answer
	// before anything is written (docs/read-tool-survey.md §6.4).
	SelfContained bool
}

// TopLevelTools is what a session started by a human is offered. The spawn tool
// joins it in step 6 (docs/parallel-sessions.md §7); until then a top-level and a
// subagent set differ only by that future entry, which is the point of building
// the mechanism before the capability it distinguishes.
func TopLevelTools() ToolSet {
	return ToolSet{
		Tool{Name: ToolBash, Brief: "run a bash command; long work moves to the background instead of being killed", Schema: BASH_TOOL},
		Tool{Name: ToolRead, Brief: "read a file by line or byte range; 100 lines by default, 5000 inside a skill location", Schema: READ_TOOL, SelfContained: true},
		Tool{Name: ToolJobs, Brief: "list this session's jobs and where their output is accumulating", Schema: JOBS_TOOL},
		Tool{Name: ToolJobKill, Brief: "end a job, or all of them", Schema: JOB_KILL_TOOL},
		Tool{Name: ToolAgent, Brief: "delegate one task to a subagent, then wait for its report", Schema: AGENT_TOOL},
		Tool{Name: ToolJobSend, Brief: "send text to one of your jobs, running or finished, to steer it", Schema: JOB_SEND_TOOL},
		Tool{Name: ToolLedger, Brief: "keep the session's map: the route to the goal, what was ruled out, whose move it is", Schema: LEDGER_TOOL, SelfContained: true},
		Tool{Name: ToolHistory, Brief: "search past sessions, or read a verbatim window of turns from one", Schema: HISTORY_TOOL, SelfContained: true},
	}
}

// SubagentTools is what a session spawned by another session is offered: every
// tool a top-level session has except `agent`, which lets it have children.
// That one exception is stated, not inferred.
//
// Dropping the spawn tool is the ruling (§5.6) - a subagent that cannot see the
// capability cannot reach for it, and there is no refusal for it to retry past.
//
// `history` used to be withheld here as well, on the argument that an unscoped
// child query could read its parent's in-progress transcript. That was reversed:
// a child that runs long enough to compact needs its own elided turns back, and
// the tool now pins every query to the child's own session row. Withholding it
// forbade the recall along with the reach; scoping keeps the one-value rule and
// the use.
//
// It used to drop `job_send` too, on the argument that a subagent can create no
// agent-kind jobs, so the tool "has no possible target". That reasoning is
// superseded, deliberately, by the rule it was written against: **`agent` is the
// only tool withheld from a subagent**, and any future exception has to be stated
// rather than inferred the way this one was. Two things carried the decision.
// Per-kind filtering is the drift `ToolSet` exists to remove, and the target-less
// state is temporary: the day a background command grows a readable stdin, a
// subagent's own jobs become legal targets and a withheld tool would be the bug.
//
// The consequence is stated rather than hidden: today a subagent can be offered
// `job_send` and be refused by it. That is the shape §5.6 warns about - a tool in
// the array the call cannot use - and it is accepted because `job_send`'s own
// description already states the restriction as a restriction rather than as the
// tool's identity, so the refusal arrives with a reason the parent's registry
// knows how to explain, rather than as a missing capability the model guesses at.
//
// `read` is advertised because a subagent's work is mostly reading, and because
// withholding it would leave a child doing 65% of its I/O through bash - the file
// per read (§2 of docs/read-tool-survey.md) multiplied by every child in the run.
func SubagentTools() ToolSet {
	set := ToolSet{}
	for _, t := range TopLevelTools() {
		if t.Name == ToolAgent {
			continue
		}
		set = append(set, t)
	}
	return set
}

// schemas is rendering one: the `tools` array of the request body.
func (t ToolSet) schemas() []any {
	if len(t) == 0 {
		t = TopLevelTools()
	}
	out := make([]any, 0, len(t))
	for _, tool := range t {
		out = append(out, tool.Schema)
	}
	return out
}

// accepts is rendering two: the parser's set. An empty set means the default, so
// a client built without one - every test, and any future caller that did not
// think about it - still parses what it advertises.
func (t ToolSet) accepts(name string) bool {
	set := t
	if len(set) == 0 {
		set = TopLevelTools()
	}
	for _, tool := range set {
		if tool.Name == name {
			return true
		}
	}
	return false
}

// Has reports whether the set advertises a tool by name. Prompt gates read this
// rather than testing a kind, so the instructions and the array cannot disagree.
func (t ToolSet) Has(name string) bool { return t.accepts(name) }

// Names lists the advertised tools, sorted - for logs, assertions, and any
// caller that needs to say which set it handed out.
func (t ToolSet) Names() []string {
	set := t
	if len(set) == 0 {
		set = TopLevelTools()
	}
	out := make([]string, 0, len(set))
	for _, tool := range set {
		out = append(out, tool.Name)
	}
	sort.Strings(out)
	return out
}

// Listing is rendering three: the block the system prompt shows. It is generated
// from the same set the request carries, because a hand-written list of tools is
// a list that will one day name a tool the model was not given - and the codebase
// has already made this argument once about a number that was written down twice
// (agent/agent.go:790).
func (t ToolSet) Listing() string {
	set := t
	if len(set) == 0 {
		set = TopLevelTools()
	}
	var b strings.Builder
	for _, tool := range set {
		fmt.Fprintf(&b, "- `%s` - %s\n", tool.Name, tool.Brief)
	}
	return strings.TrimRight(b.String(), "\n")
}

// AGENT_TOOL spawns a subagent: a second session, created with one directive,
// whose report is the text of its final turn. It is a job, which is the whole
// design decision behind it - the registry already owns the row, the output
// file, the terminal state, the firing and the delivery at a step boundary, so
// spawning costs one new kind rather than a new mechanism, and `jobs` and
// `job_kill` work on a subagent with no changes (§5.10, §9.5).
//
// The description leads with what to do *after* the call rather than with the
// call itself, because that is where the observed failure is. A parent that
// spawns an agent and then keeps working has not delegated anything: it has
// started the same task twice and paid for both, on the same model, in the same
// tree, and it usually arrives at an answer its own child is still deriving.
// The mechanism cannot prevent that - the parent's next turn is legitimate, and
// nothing in the registry says "do not query me while my child is running"
// without becoming the polling this design removed (§9.7, and the watchdog note
// at host/spawn.go:340 that the harness declines to do what the prompt forbids).
// So it is a prompt-contract requirement, stated where the model reads the
// capability: hand over, end the turn, wait for the whole fan-out, and answer a
// bad report with `job_send` instead of with a redo.
var AGENT_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name": ToolAgent,
		// The description carries the contract, because this is the only place
		// a model learns that the result is not in this response.
		"description": "Start a subagent to complete one task and report back. It runs as a job in its own session: the call returns immediately with a job id, and the subagent's report - the text of its final turn - reaches you at a step boundary when it has finished, exactly like any other background result. Delegation is a handover, not a head start. The agent is this same model, pointed at the same task in the same tree, so anything you work on while it runs is bought twice, and a disagreement between you is a second bill on top. So launch it, then stop: do not investigate its task, re-run its probes, or check whether it has finished, because ending your turn is not losing the result - the report is pushed to you and starts the next turn by itself. Wait for every agent you launched before acting on any of them, and never start a second one for a task an agent already has. Work again when the reports land: check them against what you asked for, and answer a misleading, contradictory or incomplete result by steering its author with `job_send` rather than redoing its work here. Give each agent a short unique name: it is the label a human sees, and a name is held until that subagent is genuinely done. Write the prompt so it stands alone - a subagent sees neither this conversation nor your reasons for the task, and cannot ask you anything once it starts. It works in this session's directory unless you set the optional `workdir`; set it when the subagent operates in a different directory, such as a read-only survey of another checkout or a worker in a git worktree. Its project, configuration and skills stay this session's, whichever directory it works in.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{
					"type":        "string",
					"description": "A short descriptive name for this subagent, unique among your running and finished subagents. It is what any human-facing prompt will say, so 'quantise 70b' and not 'task 3'.",
				},
				"prompt": map[string]any{
					"type":        "string",
					"description": "The complete task, self-contained. Include the directory, what to find out or change, what a finished job looks like, and what the report should contain - the subagent sees neither this conversation nor the reasoning that led here.",
				},
				"workdir": map[string]any{
					"type":        "string",
					"description": "Directory the subagent runs its commands in. Omit to use this session's directory. A relative path is resolved against this session's directory; the path must already exist and be a directory. The subagent keeps this session's project, configuration and skills regardless.",
				},
			},
			"required": []string{"name", "prompt"},
		},
	},
}

// JOB_SEND_TOOL delivers text to a running job. For an agent job it appends a
// user message at the next step boundary - the same path typed input takes - and
// for a job that has already finished it restores the session and starts another
// run with the message queued first, which is what §9.3's "revival is
// restore-plus-send" means in practice.
//
// The description is written about *jobs* and not about subagents, which is the
// whole of §9.11's naming argument carried into the prose: the tool is
// `job_send` rather than `agent_send` because its argument is a job id taken from
// `jobs`, and a subagent is only the first kind that can answer one. Whether a
// kind accepts input is a fact about the registry today - `Session.Send` refuses
// anything but KindSubagent, because a background command's stdin is /dev/null
// and making it readable is an interpreter change rather than a branch in the
// send path - so the description states that restriction as a restriction, not as
// the tool's identity. It matters for the guidance layered on top of it too: the
// "redirect rather than redo" rule is phrased about a result, so the day
// interactive commands grow a stdin the sentence still holds, and nobody has to
// hunt through the delegation prose to widen it a second time.
var JOB_SEND_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name":        ToolJobSend,
		"description": "Send text to one of your jobs that can take input. A running job receives it as a user message at its next step boundary - exactly the path a typed keystroke takes - so you can steer it, correct it, or answer a question it has not asked yet. A finished job is resumed with its full history and continues from there, so a send reaches a job whether or not it has already reported. Subagents are the jobs that accept input today; a job of another kind is refused with a reason, because a background command has no stdin to read. Reach for this before redoing anything: a result that misleads, contradicts another, or stops short can be sent back to the job that produced it, which already holds everything it learned, where starting that work over here pays for it again and a second job pays for it twice. The job id comes from `jobs`.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{
					"type":        "string",
					"description": "The job id to speak to, exactly as `jobs` printed it.",
				},
				"text": map[string]any{
					"type":        "string",
					"description": "The text to deliver. A session job reads it as a user turn, so write it as an instruction rather than a note to self.",
				},
			},
			"required": []string{"id", "text"},
		},
	},
}

// SelfContained reports whether a tool's result needs no result file. It reads the
// advertised set rather than a name so that the bit declared beside the schema is
// the only place the answer is written; the top-level set is the lookup because a
// subagent's set differs by membership, never by a tool's own properties.
func SelfContained(name string) bool {
	for _, t := range TopLevelTools() {
		if t.Name == name {
			return t.SelfContained
		}
	}
	return false
}
