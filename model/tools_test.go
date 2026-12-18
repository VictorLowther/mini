package model

import (
	"strings"
	"testing"
)

// TestSpawnDescriptionsCarryTheWaitingContract pins the delegation discipline
// into the schemas, where the parent reads it.
//
// A subagent is the same model as its parent, on the same task, in the same
// directory (docs/parallel-sessions.md §5, settled decision 9), so a parent that
// spawns one and then does the work beside it has bought one answer twice - and
// only has to reach a *different* answer for a reconciliation to arrive on top of
// the duplicate bill. The registry cannot forbid that. The parent's next turn is
// a legitimate request, and withholding it until the children land is the
// polling behaviour §9.7 deleted `job_wait` over, so the rule lives in the prose.
// Which means the only thing standing between a long description and a trimmed
// one is this test: it is here so that shortening the guidance is a decision
// somebody makes on purpose rather than one that happens while editing for
// length.
//
// It asserts on the shipped schemas rather than on a copy, because the schema is
// the only place a model learns the result is not in this response, and on the
// briefs as well, because the brief is the half that survives into the generated
// listing (§5.6) and is therefore the sentence a parent actually rereads.
func TestSpawnDescriptionsCarryTheWaitingContract(t *testing.T) {
	described := func(t *testing.T, name string, schema map[string]any) string {
		t.Helper()
		fn, _ := schema["function"].(map[string]any)
		d, _ := fn["description"].(string)
		if d == "" {
			t.Fatalf("%s ships with no description to read", name)
		}
		return d
	}

	agent := described(t, ToolAgent, AGENT_TOOL)
	// The mechanics first, since they must survive alongside the discipline: a
	// call that hands back a job id is only worth delegating with if the caller
	// knows the report arrives unsolicited.
	for _, want := range []string{
		"returns immediately with a job id",
		"reaches you at a step boundary when it has finished",
		"cannot ask you anything once it starts",
	} {
		if !strings.Contains(agent, want) {
			t.Errorf("the spawn description no longer says %q, which is the contract for using it at all", want)
		}
	}
	// Then the waiting, in the order a parent needs it: hand over, stop, wait for
	// all of them, and steer a bad report instead of redoing it.
	for _, want := range []string{
		"Delegation is a handover, not a head start",
		"launch it, then stop",
		"do not investigate its task",
		"Wait for every agent you launched before acting on any of them",
		"never start a second one for a task an agent already has",
		"steering its author with `job_send` rather than redoing its work here",
	} {
		if !strings.Contains(agent, want) {
			t.Errorf("the spawn description lost %q, which is what keeps a parent from racing its own subagent", want)
		}
	}

	send := described(t, ToolJobSend, JOB_SEND_TOOL)
	// The send is the remedy the spawn description points at, so it has to
	// advertise exactly that: a bad result goes back to the job that produced it.
	for _, want := range []string{
		"Reach for this before redoing anything",
		"sent back to the job that produced it",
		"starting that work over here pays for it again",
	} {
		if !strings.Contains(send, want) {
			t.Errorf("the send description lost %q, so the remedy the spawn tool promises is not the one on offer", want)
		}
	}
	// And it has to stay a *job* tool, which is §9.11's naming argument carried
	// into the prose: the id comes from `jobs` and a subagent is only the first
	// kind that can answer one. Guidance about subagents may ride on this tool,
	// but it may not redefine it - a description written as the subagent-repair
	// tool is the thing that has to be found and widened again the day an
	// interactive command grows a readable stdin, and until then it tells the
	// model not to expect the input path that tool is meant to become.
	for _, want := range []string{
		"Send text to one of your jobs",
		"A running job",
		"A finished job",
		"The job id comes from `jobs`",
	} {
		if !strings.Contains(send, want) {
			t.Errorf("the send description no longer speaks of jobs generally: missing %q", want)
		}
	}
	if opening := strings.SplitN(send, ". ", 2)[0]; strings.Contains(opening, "subagent") {
		t.Errorf("the send tool opens by naming subagents, so it reads as an agent-only tool rather than a job tool with one kind today: %q", opening)
	}
	// The limit that *is* real today still belongs in the text, said plainly
	// rather than implied: a model that sends to a bash job without warning reads
	// the refusal as a harness fault instead of as the capability not existing.
	for _, want := range []string{
		"Subagents are the jobs that accept input today",
		"refused with a reason",
	} {
		if !strings.Contains(send, want) {
			t.Errorf("the send description no longer states the current limit %q", want)
		}
	}

	// And the one-line versions the prompt listing shows every turn. A rule that
	// lives only in the schema nobody re-reads is the weak half of the guidance.
	for _, tool := range TopLevelTools() {
		switch tool.Name {
		case ToolAgent:
			if !strings.Contains(tool.Brief, "wait") {
				t.Errorf("the %s brief %q does not mention waiting for the report", tool.Name, tool.Brief)
			}
		case ToolJobSend:
			if !strings.Contains(tool.Brief, "steer") {
				t.Errorf("the %s brief %q does not mention steering a result that came back wrong", tool.Name, tool.Brief)
			}
			// The listing is the sentence a model rereads every turn, so the
			// narrowing shows up here first (§9.11 again).
			if strings.Contains(tool.Brief, "subagent") {
				t.Errorf("the %s brief %q calls a job-general tool a subagent tool", tool.Name, tool.Brief)
			}
		}
	}
}

// The spawn description is the model's only instruction to set workdir when a
// child works somewhere else. The argument itself must also be advertised, so
// the generated argument hint names it as optional.
func TestAgentToolAdvertisesWorkdir(t *testing.T) {
	fn, _ := AGENT_TOOL["function"].(map[string]any)
	desc, _ := fn["description"].(string)
	for _, want := range []string{"optional `workdir`", "different directory", "project, configuration and skills stay"} {
		if !strings.Contains(desc, want) {
			t.Errorf("the agent description no longer says %q", want)
		}
	}
	tool, ok := TopLevelTools().find(ToolAgent)
	if !ok {
		t.Fatal("the top-level set no longer offers the agent tool")
	}
	if shape := tool.shape(); !strings.Contains(shape, "workdir") {
		t.Errorf("the agent argument shape %q lacks workdir", shape)
	}
}

// A tool's spec is now the only place its name, brief, schema and call-time
// behaviour are declared. A new tool that fills only three of those would still
// build and would still be advertised, so the gap needs a test.
func TestToolSpecsAreComplete(t *testing.T) {
	for _, spec := range TopLevelTools() {
		fn, _ := spec.Schema["function"].(map[string]any)
		if name, _ := fn["name"].(string); name != spec.Name {
			t.Errorf("tool %q schema names itself %q", spec.Name, name)
		}
		if strings.TrimSpace(spec.Brief) == "" {
			t.Errorf("tool %q has no prompt brief", spec.Name)
		}
		if spec.Command == nil {
			t.Errorf("tool %q has no display spelling", spec.Name)
		}
	}
}

// The history tool's window mode makes it tempting to start at seq 1, which is
// the shared system prompt rather than a record of this session. The caution has
// to live in the schema: it is the only place a model reads how to use the tool.
func TestHistoryDescriptionDiscouragesReadingTheSystemPrompt(t *testing.T) {
	fn, _ := HISTORY_TOOL["function"].(map[string]any)
	desc, _ := fn["description"].(string)
	for _, want := range []string{"turn 1", "system prompt", "shared across sessions", "not session specific"} {
		if !strings.Contains(desc, want) {
			t.Errorf("the history description no longer says %q", want)
		}
	}
}
