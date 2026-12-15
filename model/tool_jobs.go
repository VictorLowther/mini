package model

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

var jobsSpec = Tool{
	Name:    ToolJobs,
	Brief:   "list this session's jobs and where their output is accumulating",
	Schema:  JOBS_TOOL,
	Command: func(args map[string]any) string { return stringArg(args, "id") },
}
