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

// Tool is one tool's whole model-facing spec: the name the parser accepts, the
// brief the prompt listing shows, the schema sent with every request, and the
// call-time checks that schema implies. Each tool's spec lives in its own
// tool_*.go file. The brief is deliberately short - this text is read by a model
// on every turn, and the full description already travels in the schema.
type Tool struct {
	Name   string
	Brief  string
	Schema map[string]any
	// Validate checks the call's arguments beside the schema that declares
	// them, so a new required key cannot be added in one place and forgotten
	// in the other. named is false only for a legacy call with no function
	// name, which defaults to bash and says so in its message.
	Validate func(args map[string]any, named bool) []string
	// Command is the one line the ledger and confirmation panels show for a
	// call. bash shows its script, the addressed tools their argument, and the
	// ledger a summary because it has no single argument to name.
	Command func(args map[string]any) string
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
	return append(ToolSet(nil), allTools...)
}

// allTools is the one list. Every tool's schema, brief and call-time checks
// live together in its own tool_*.go file; this is the only place they are
// gathered.
var allTools = ToolSet{
	bashSpec, readSpec, jobsSpec, jobKillSpec,
	agentSpec, jobSendSpec, ledgerSpec, historySpec,
}

// specFor finds a shipped tool by name regardless of what this session
// advertises: validation is about what a call needs, not what it was offered.
func specFor(name string) (Tool, bool) {
	for _, spec := range allTools {
		if spec.Name == name {
			return spec, true
		}
	}
	return Tool{}, false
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
