package model

import "encoding/json"

// BASH_TOOL is the only tool the agent advertises. The shape is mini's own to
// change: it arrived as a port of mini-swe-agent's, which was the fastest way
// to tell whether the loop worked, and that scaffolding is not a constraint.
// A command that outlives its tool call needs parameters the ported agent never
// had, and the tool description - not a reference implementation - is where the
// model learns what this one does (docs/jobs-research.md §4).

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

var bashSpec = Tool{
	Name:   ToolBash,
	Brief:  "run a bash command; long work moves to the background instead of being killed",
	Schema: BASH_TOOL,
	Command: func(args map[string]any) string {
		// A non-string command survives as its JSON spelling, like Python
		// passing the value straight through.
		if script, ok := args["command"].(string); ok {
			return script
		}
		b, _ := json.Marshal(args["command"])
		return string(b)
	},
	Validate: func(args map[string]any, named bool) []string {
		if _, ok := args["command"]; !ok {
			// The unnamed case says so rather than accusing the model of
			// misusing a tool it never picked. The bash default stays where
			// it was: this is about the sentence, not the ruling.
			msg := "Missing 'command' argument in bash tool call."
			if !named {
				msg = "The tool call carried no function name, and the bash default needs a 'command'."
			}
			return []string{msg}
		}
		return nil
	},
}
