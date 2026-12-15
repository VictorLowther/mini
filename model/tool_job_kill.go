package model

import "strings"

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

var jobKillSpec = Tool{
	Name:    ToolJobKill,
	Brief:   "end a job, or all of them",
	Schema:  JOB_KILL_TOOL,
	Command: func(args map[string]any) string { return stringArg(args, "id") },
	Validate: func(args map[string]any, _ bool) []string {
		// "kill it" with no target is not a request the harness can guess
		// at: all: true ends every job in the session, so it has to be the
		// model's own word, and an id it actually read from jobs.
		id, _ := args["id"].(string)
		if strings.TrimSpace(id) == "" && !optionalBool(args["all"]) {
			return []string{"job_kill needs an 'id' (from the jobs tool) or all: true."}
		}
		return nil
	},
}
