package model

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

var jobSendSpec = Tool{
	Name:    ToolJobSend,
	Brief:   "send text to one of your jobs, running or finished, to steer it",
	Schema:  JOB_SEND_TOOL,
	Command: func(args map[string]any) string { return stringArg(args, "id") },
}
