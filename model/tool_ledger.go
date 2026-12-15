package model

// LEDGER_TOOL records the session's map. The shape of what the model may write
// is the whole design decision, so it is worth being explicit about what is
// *missing*: there is no `looked` field, because a check the model can mark done
// is a claim rather than a check (docs/polya-rewrite.md §6).
//
// `objective` used to be missing too, on the argument that a destination the
// model cannot write cannot be re-scoped quietly (§2.5, §12.2). That held only
// while the harness wrote the field itself from the opening task - and a top-level
// task is an initial human input, not necessarily a goal, so the seed put words in
// the map that nobody had agreed to and left the model no way to record a
// destination at all. It is present now, and writable exactly once: Apply takes it
// only while the map holds none. Immutability moved from "no path to the field"
// into the one place that can see the stored map, which is the whole reason there
// is still no revision counter, no approval stamp and no validation rule here.
var LEDGER_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name": ToolLedger,
		"description": "Record the session's map: the route and whose move it is. Send the WHOLE route " +
			"each call - it replaces what is stored, so include every line worth keeping. Send an empty " +
			"object `{}` to reset the map completely: destination, route, condition, floor and the " +
			"look-back record are cleared. Use it when the old task is finished and its destination would " +
			"mislead the next one - it is the only way to clear a destination. `items: []` clears only " +
			"the route, and a call that forgets `items` is refused. Items are " +
			"{content, status, note?}; status is pending, active, done or abandoned, and only one item " +
			"may be active (an earlier one is closed for you and the change is reported). `abandoned` " +
			"means the approach was tried and failed; the note says why, which is the one line that " +
			"stops a long session re-walking a dead trail once the reasoning has left the window. On a " +
			"done item the note is the fact a re-read would otherwise cost: the file, the flag, the " +
			"number. `condition` is your clarified reading of what would count as done - omit the key to " +
			"leave it alone, send \"\" to clear it; it is not a field you may re-scope into something " +
			"easier, and the destination itself is not yours to write at all. `floor` says who must move " +
			"next: human when a question is outstanding and only they can answer it, work while jobs or " +
			"subagents still owe a report, none otherwise. Use it for multi-step work with a changeable " +
			"route; skip it for a single step you are about to finish. Update it when the route changes, " +
			"not every turn, and in the same response as the calls it describes - they run together. Do " +
			"not restate the map in prose afterwards; the response is the map, and the human sees it too.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"objective": map[string]any{
					"type":        "string",
					"description": "The destination this session is working toward, in a line or two. Accepted ONLY on the call that creates the map: the field is refused with a note once the map holds an objective, and only the human can change it or an explicit `{}` reset clear it after that, so say it once you have something actionable and never to revise it. Omit it entirely while the destination is still unclear - a top-level opening message is a starting point, not a goal, and it may take a round or two with the human to know what the deliverable is; refine `condition`, which is yours and amendable, until then. A goal the human named with --goal or Session > Set goal already occupies the field, and outranks your reading of the task.",
				},
				"items": map[string]any{
					"type":        "array",
					"description": "The whole route, in order, replacing what is stored.",
					"items": map[string]any{
						"type":     "object",
						"required": []string{"content", "status"},
						"properties": map[string]any{
							"content": map[string]any{"type": "string", "description": "The step, in a few words."},
							"status": map[string]any{
								"type": "string",
								"enum": []string{LedgerPending, LedgerActive, LedgerDone, LedgerAbandoned},
							},
							"note": map[string]any{
								"type":        "string",
								"description": "Why an abandoned trail is dead; or, on a done step, the fact worth keeping.",
							},
						},
					},
				},
				"condition": map[string]any{
					"type":        "string",
					"description": "What would count as done, checkably. Omit the key to leave it unchanged; an empty string clears it.",
				},
				"floor": map[string]any{
					"type":        "string",
					"enum":        []string{FloorHuman, FloorWork, FloorNone},
					"description": "Who must move next: the human, running work, or nobody.",
				},
			},
		},
	},
}

var ledgerSpec = Tool{
	Name:          ToolLedger,
	Brief:         "keep the session's map: the route to the goal, what was ruled out, whose move it is",
	Schema:        LEDGER_TOOL,
	SelfContained: true,
	Command:       func(args map[string]any) string { return LedgerArgsOf(args).Line() },
	Validate: func(args map[string]any, _ bool) []string {
		// The map is full-replace, so an `items`-less call is not a no-op:
		// treated as an empty route it would silently erase the map the
		// session is standing on. Every *value* is coerced instead (see
		// Ledger.Coerce), because a bad status is not worth losing the route.
		if _, ok := args["items"]; !ok && len(args) != 0 {
			return []string{"ledger needs an 'items' array holding the whole route, every call; send {} to reset the map."}
		}
		return nil
	},
}
