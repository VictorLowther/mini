package model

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
		"description": "Start a subagent to complete one task and report back. It runs as a job in its own session: the call returns immediately with a job id, and the subagent's report - the text of its final turn - reaches you at a step boundary when it has finished, exactly like any other background result. Delegation is a handover, not a head start. The agent is this same model, pointed at the same task in the same tree, so anything you work on while it runs is bought twice, and a disagreement between you is a second bill on top. So launch it, then stop: do not investigate its task, re-run its probes, or check whether it has finished, because ending your turn is not losing the result - the report is pushed to you and starts the next turn by itself. Wait for every agent you launched before acting on any of them, and never start a second one for a task an agent already has. Work again when the reports land: check them against what you asked for, and answer a misleading, contradictory or incomplete result by steering its author with `job_send` rather than redoing its work here - or end the subagent with `job_kill` and say so. Give each agent a short unique name: it is the label a human sees, and a name is held until that subagent is genuinely done. Write the prompt so it stands alone - a subagent sees neither this conversation nor your reasons for the task, and cannot ask you anything once it starts. It works in this session's directory unless you set the optional `workdir`; set it when the subagent operates in a different directory, such as a read-only survey of another checkout or a worker in a git worktree. Its project, configuration and skills stay this session's, whichever directory it works in.",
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

var agentSpec = Tool{
	Name:    ToolAgent,
	Brief:   "delegate one task to a subagent, then wait for its report",
	Schema:  AGENT_TOOL,
	Command: func(args map[string]any) string { return stringArg(args, "id") },
}
