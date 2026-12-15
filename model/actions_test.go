package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// parseOne runs one bash tool call through the parser and returns the action,
// failing the test if the response was rejected.
func parseOne(t *testing.T, arguments string) Action {
	t.Helper()
	actions, err := parseToolCallActions(
		[]map[string]any{{
			"id":       "call-1",
			"function": map[string]any{"name": "bash", "arguments": arguments},
		}},
		"{{ .error }}", TopLevelTools(), map[string]any{"finish_reason": "tool_calls"})
	if err != nil {
		t.Fatalf("arguments %s: %v", arguments, err)
	}
	if len(actions) != 1 {
		t.Fatalf("actions = %d", len(actions))
	}
	return actions[0]
}

// A server may omit tool-call ids; answer slots still need a key for every
// call. The synthesized ids come from the loop index, so two id-less calls in
// one turn cannot collapse onto the same slot.
func TestIdlessToolCallsGetDistinctIds(t *testing.T) {
	call := func(command string) map[string]any {
		return map[string]any{"function": map[string]any{
			"name": "bash", "arguments": `{"command":"` + command + `"}`,
		}}
	}
	actions, err := parseToolCallActions(
		[]map[string]any{call("one"), call("two")},
		"{{ .error }}", TopLevelTools(), map[string]any{"finish_reason": "tool_calls"})
	if err != nil {
		t.Fatalf("id-less tool calls were rejected: %v", err)
	}
	if len(actions) != 2 {
		t.Fatalf("actions = %d, want 2", len(actions))
	}
	if actions[0].ToolCallID == "" || actions[1].ToolCallID == "" {
		t.Fatalf("synthesized ids are empty: %+v", actions)
	}
	if actions[0].ToolCallID == actions[1].ToolCallID {
		t.Errorf("both id-less calls got %q", actions[0].ToolCallID)
	}
}

// The optional parameters are permissive by design: a value the parser cannot
// make sense of means "the model did not ask", never a rejected call. A job that
// failed to start because a number was quoted is strictly worse than one that
// ran on the default budget (docs/jobs-research.md §4).
func TestParseOptionalBashParameters(t *testing.T) {
	cases := []struct {
		arguments      string
		wantTimeout    int
		wantBackground bool
	}{
		{`{"command":"ls"}`, 0, false},
		{`{"command":"make","timeout_s":900}`, 900, false},
		{`{"command":"make","timeout_s":"900"}`, 900, false},
		{`{"command":"make","timeout_s":900.0}`, 900, false},
		{`{"command":"make","timeout_s":0}`, 0, false},
		{`{"command":"make","timeout_s":-5}`, 0, false},
		{`{"command":"make","timeout_s":"soon"}`, 0, false},
		{`{"command":"make","timeout_s":null}`, 0, false},
		{`{"command":"make","timeout_s":[]}`, 0, false},
		{`{"command":"train","background":true}`, 0, true},
		{`{"command":"train","background":"true"}`, 0, true},
		{`{"command":"train","background":"yes"}`, 0, true},
		{`{"command":"train","background":"false"}`, 0, false},
		{`{"command":"train","background":1}`, 0, false},
		{`{"command":"train","background":true,"timeout_s":60}`, 60, true},
		// An unknown sibling must not cost the call either.
		{`{"command":"ls","shelL":"zsh","timeout_s":42}`, 42, false},
	}
	for _, c := range cases {
		got := parseOne(t, c.arguments)
		if got.Command == "" || got.ToolCallID != "call-1" {
			t.Errorf("%s: action = %+v", c.arguments, got)
		}
		if got.TimeoutS != c.wantTimeout || got.Background != c.wantBackground {
			t.Errorf("%s: timeout_s=%d background=%v, want %d/%v",
				c.arguments, got.TimeoutS, got.Background, c.wantTimeout, c.wantBackground)
		}
	}
}

// timeout_s has a floor and no ceiling: 0 means "no opinion", and a big number
// must survive intact, because the interesting commands here are hours long and
// any ceiling the harness picks is a bug that fires in the middle of a run.
func TestTimeoutSIsUncapped(t *testing.T) {
	for _, n := range []int{1, 100, 3600, 86400, 1 << 30} {
		b, _ := json.Marshal(map[string]any{"command": "x", "timeout_s": n})
		if got := parseOne(t, string(b)).TimeoutS; got != n {
			t.Errorf("timeout_s %d came back as %d", n, got)
		}
	}
}

// The things that must still fail loudly, with the texts that tell a model what
// to fix. These strings are worth their exactness because a malformed turn gets
// nothing else: they are the lesson, not a log line.
func TestParseStillRejectsBrokenCalls(t *testing.T) {
	// A rejection is an Interrupt carrying the rendered template as the message
	// the model reads, so the assertion belongs on that text.
	parse := func(name, arguments string) string {
		t.Helper()
		_, err := parseToolCallActions(
			[]map[string]any{{"function": map[string]any{"name": name, "arguments": arguments}}},
			"{{ .error }}", TopLevelTools(), map[string]any{"finish_reason": "tool_calls"})
		if err == nil {
			return ""
		}
		var in *Interrupt
		if !errors.As(err, &in) || len(in.Messages) == 0 {
			t.Fatalf("%s %s: %v is not a format interrupt", name, arguments, err)
		}
		if in.Kind != KindFormatError {
			t.Errorf("kind = %v, want %v", in.Kind, KindFormatError)
		}
		text, _ := in.Messages[0]["content"].(string)
		return text
	}
	if text := parse("bash", `{"timeout_s":60}`); !strings.Contains(text, "Missing 'command' argument in bash tool call.") {
		t.Errorf("rejection text = %q", text)
	}
	// An unknown tool stays unknown however well-formed its arguments are.
	if text := parse("shell_start", `{}`); !strings.Contains(text, "Unknown tool 'shell_start'") {
		t.Errorf("rejection text = %q", text)
	}
	// And a call that only adds optional keys is not a problem.
	if a := parseOne(t, `{"command":"ls","timeout_s":42}`); a.TimeoutS != 42 {
		t.Errorf("action = %+v", a)
	}
}

// The job tools are their own calls now: bash's required 'command' must not be
// demanded of them, and job_kill must not be allowed to mean "guess".
func TestParseJobToolCalls(t *testing.T) {
	parse := func(name, arguments string) (Action, error) {
		actions, err := parseToolCallActions(
			[]map[string]any{{"id": "c1", "function": map[string]any{"name": name, "arguments": arguments}}},
			"{{ .error }}", TopLevelTools(), map[string]any{"finish_reason": "tool_calls"})
		if err != nil || len(actions) == 0 {
			return Action{}, err
		}
		return actions[0], nil
	}

	a, err := parse("jobs", `{}`)
	if err != nil {
		t.Fatalf("a bare jobs call must parse: %v", err)
	}
	if a.ToolName() != ToolJobs || a.Command != "" {
		t.Errorf("action = %+v", a)
	}
	a, err = parse("jobs", `{"id":"j7"}`)
	if err != nil || a.Command != "j7" {
		t.Errorf("scoped listing = %+v, %v", a, err)
	}

	a, err = parse("job_kill", `{"id":"j7"}`)
	if err != nil || a.Command != "j7" || a.ToolName() != ToolJobKill {
		t.Errorf("action = %+v, %v", a, err)
	}
	a, err = parse("job_kill", `{"all":true}`)
	if err != nil {
		t.Fatalf("kill all: %v", err)
	}
	if !a.Bool("all") {
		t.Errorf("all flag lost: %+v", a)
	}
	// No target at all is the one thing the tool cannot do: all:true ends every
	// job in the session, so guessing is not an option.
	if _, err := parse("job_kill", `{}`); err == nil {
		t.Error("job_kill with no target was accepted")
	} else if !strings.Contains(rejectionText(t, err), "job_kill needs an 'id'") {
		t.Errorf("rejection text = %q", rejectionText(t, err))
	}

	// job_wait is gone: results arrive at a step boundary on their own, so a
	// model asking to be blocked is asking for something the harness now does by
	// itself. It must read as an unknown tool rather than silently succeeding.
	if _, err := parse("job_wait", `{}`); err == nil {
		t.Error("job_wait was still accepted")
	} else if !strings.Contains(rejectionText(t, err), "Unknown tool 'job_wait'") {
		t.Errorf("rejection text = %q", rejectionText(t, err))
	}
}

// rejectionText pulls the message the model would actually read out of a format
// interrupt: the error's own text is just "FormatError".
func rejectionText(t *testing.T, err error) string {
	t.Helper()
	var in *Interrupt
	if !errors.As(err, &in) || len(in.Messages) == 0 {
		t.Fatalf("%v is not a format interrupt", err)
	}
	text, _ := in.Messages[0]["content"].(string)
	return text
}

// The gate policy in one table, because it is the part a reviewer will not
// believe: ending a job asks for nothing.
func TestNeedsConfirmationIsOnlyAboutStartingWork(t *testing.T) {
	cases := []struct {
		tool string
		want bool
	}{
		{"", true},           // human-mode and legacy rows: bash
		{ToolBash, true},     // starts work
		{ToolJobs, false},    // reads a table
		{ToolJobKill, false}, // ends work already permitted
	}
	for _, c := range cases {
		a := Action{Tool: c.tool, Command: "anything"}
		if got := a.NeedsConfirmation(); got != c.want {
			t.Errorf("%q: NeedsConfirmation = %v, want %v", c.tool, got, c.want)
		}
	}
	// Display names the tool for the job calls and stays the raw script for
	// bash, so every existing panel and ledger line is unchanged.
	if got := (Action{Command: "make && make install"}).Display(); got != "make && make install" {
		t.Errorf("bash Display = %q", got)
	}
	if got := (Action{Tool: ToolJobKill, Command: "j1"}).Display(); got != "job_kill j1" {
		t.Errorf("job_kill Display = %q", got)
	}
	if got := (Action{Tool: ToolJobs}).Display(); got != "jobs" {
		t.Errorf("jobs Display = %q", got)
	}
}

// TestParseHonoursTheAdvertisedSet is the third rendering of the tool set: the
// parser accepts what the request offered and refuses the rest (§5.6). The
// hazard it guards is asymmetric - a tool in the array but not the parser is a
// tool that cannot be used, and a tool in the parser but not the array is a
// capability a session was quietly given - so both directions are asserted.
func TestParseHonoursTheAdvertisedSet(t *testing.T) {
	call := func(set ToolSet, name, arguments string) string {
		t.Helper()
		_, err := parseToolCallActions(
			[]map[string]any{{"id": "c1", "function": map[string]any{"name": name, "arguments": arguments}}},
			"{{ .error }}", set, map[string]any{"finish_reason": "tool_calls"})
		if err == nil {
			return ""
		}
		var in *Interrupt
		if errors.As(err, &in) {
			return fmt.Sprint(in.Messages[0]["content"])
		}
		return err.Error()
	}

	if got := call(SubagentTools(), "bash", `{"command":"ls"}`); got != "" {
		t.Errorf("a subagent could not use bash: %s", got)
	}
	if got := call(SubagentTools(), ToolAgent, `{}`); !strings.Contains(got, "Unknown tool") {
		t.Errorf("subagent set accepted the spawn tool: %q", got)
	}
	// A set that omits a tool must refuse it even though the schema exists in the
	// package - the advertised set is the authority, not the registry.
	if got := call(ToolSet{{Name: ToolBash, Schema: BASH_TOOL}}, "jobs", `{}`); !strings.Contains(got, "Unknown tool") {
		t.Errorf("a minimal set accepted jobs: %q", got)
	}
	// And the empty set is the default rather than "nothing is allowed", so a
	// client built without thinking about kinds keeps working.
	if got := call(nil, "jobs", `{}`); got != "" {
		t.Errorf("the zero ToolSet refused jobs: %q", got)
	}
}

func TestToolSetRenderingsAgree(t *testing.T) {
	for name, set := range map[string]ToolSet{"top": TopLevelTools(), "subagent": SubagentTools()} {
		listing := set.Listing()
		for _, tool := range set.Names() {
			if !strings.Contains(listing, "`"+tool+"`") {
				t.Errorf("%s listing omits %q", name, tool)
			}
			if !set.accepts(tool) {
				t.Errorf("%s: %q is listed but not accepted", name, tool)
			}
		}
		// The listing is derived from the schemas, so the two can never be a
		// different length - the whole point of one value with three renderings.
		if len(set.schemas()) != len(set.Names()) {
			t.Errorf("%s: %d schemas for %d names", name, len(set.schemas()), len(set.Names()))
		}
	}
	// `agent` is the only tool withheld from a subagent, and the rule is pinned
	// generally rather than per-tool so a sixth tool cannot be hidden by
	// accident. A subagent cannot recurse; everything else it can do, it is told
	// it can do (§5.6, and the reversal recorded at model/tools.go:56-70).
	// `history` is no longer the stated second exception: a child that compacts
	// must be able to recall its own elided turns, and the handler scopes every
	// child query to the child's session row.
	if !TopLevelTools().Has(ToolAgent) {
		t.Error("a top-level session is missing the spawn tool")
	}
	if SubagentTools().Has(ToolAgent) {
		t.Error("a subagent was offered the spawn tool")
	}
	for _, tool := range TopLevelTools() {
		if tool.Name == ToolAgent {
			continue // the one stated exception to the one-value rule
		}
		if !SubagentTools().Has(tool.Name) {
			t.Errorf("a subagent is missing %q, which is not a stated exception", tool.Name)
		}
	}
	if !SubagentTools().Has(ToolHistory) {
		t.Error("a subagent was refused history, and cannot recall turns a compaction elided")
	}
	// `job_send` is the case the old rule removed, so it is named explicitly:
	// a subagent is offered it today even though it can create no agent-kind job,
	// because the restriction is temporary and the description states it.
	if !SubagentTools().Has(ToolJobSend) {
		t.Error("a subagent was refused job_send, which the general rule allows")
	}
	if !SubagentTools().Has(ToolRead) {
		t.Error("a subagent was refused read, which would leave it reading through bash")
	}
}

// TestNeedsConfirmationCoversDelegation pins the gate's shape now that there are
// six tools. Spawning belongs with bash because a subagent is the same act -
// starting work - with a wider reach and nothing visible until the report lands.
// The three job tools stay ungated on the reasoning that already covers
// job_kill: they can begin nothing, so prompting for them makes the mitigation
// slower than the problem.
func TestNeedsConfirmationCoversDelegation(t *testing.T) {
	cases := []struct {
		tool string
		want bool
		why  string
	}{
		{ToolBash, true, "runs a command"},
		{ToolAgent, true, "starts a whole session"},
		{ToolJobs, false, "reads a table"},
		{ToolJobKill, false, "ends only work already authorised"},
		{ToolJobSend, false, "redirects work already authorised"},
	}
	for _, c := range cases {
		got := Action{Tool: c.tool, Command: "x"}.NeedsConfirmation()
		if got != c.want {
			t.Errorf("%s NeedsConfirmation = %v, want %v (%s)", c.tool, got, c.want, c.why)
		}
	}
	// A bare action predates the tool set and is bash by ToolName's default, so
	// it must still be gated.
	bare := Action{Command: "rm -rf /"}
	if !bare.NeedsConfirmation() {
		t.Error("an unlabelled action escaped the gate")
	}
}

// TestParseEmptyLedgerCallIsTheResetGesture: an empty object is the one
// items-less ledger call that is allowed. Any other partial call would erase
// the route by forgetting a key, which is still refused.
func TestParseEmptyLedgerCallIsTheResetGesture(t *testing.T) {
	parse := func(arguments string) (Action, error) {
		actions, err := parseToolCallActions(
			[]map[string]any{{"id": "c1", "function": map[string]any{
				"name": ToolLedger, "arguments": arguments,
			}}},
			"{{ .error }}", TopLevelTools(), map[string]any{"finish_reason": "tool_calls"})
		if err != nil || len(actions) == 0 {
			return Action{}, err
		}
		return actions[0], nil
	}
	if _, err := parse(`{}`); err != nil {
		t.Fatalf("an empty ledger call must parse as a reset: %v", err)
	}
	if _, err := parse(`{"floor":"none"}`); err == nil {
		t.Error("a ledger call with only floor was accepted without the whole route")
	} else if !strings.Contains(rejectionText(t, err), "needs an 'items' array") {
		t.Errorf("rejection text = %q", rejectionText(t, err))
	}
}
