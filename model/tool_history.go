package model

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
			"id prefix, and defaults to this session. Reading turn 1 of a session is " +
			"seldom useful: it is the system prompt, shared across sessions and " +
			"not session specific. Search defaults to this " +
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

var historySpec = Tool{
	Name:          ToolHistory,
	Brief:         "search past sessions, or read a verbatim window of turns from one",
	Schema:        HISTORY_TOOL,
	Command:       func(args map[string]any) string { return stringArg(args, "id") },
	SelfContained: true,
}
