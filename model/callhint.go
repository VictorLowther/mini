package model

import (
	"fmt"
	"sort"
	"strings"
)

// This file exists because a refusal that only refuses is a retry the model has
// to guess at. Before it, the format errors a malformed call produced were
// terminal-looking diagnostics - "Unknown tool 'bictor'.", "Missing 'command'
// argument in bash tool call." - which name the symptom and leave the repair to
// be inferred. Against a small tool set that is the one class of failure the
// harness can fix mechanically: it already holds the list of tools it advertised
// and the schema of every one of them, so it can say what a correct call looks
// like instead of merely reporting that this one was not it.
//
// The hints are therefore *derived* from the same ToolSet the request carried,
// never written out beside the parser. A hand-authored example is a second copy
// of the schema, and a second copy is the drift this package's ToolSet comment
// (model/tools.go) was written to end.

// find returns the advertised tool by exact name.
func (t ToolSet) find(name string) (Tool, bool) {
	for _, tool := range normSet(t) {
		if tool.Name == name {
			return tool, true
		}
	}
	return Tool{}, false
}

// normSet applies the same "empty means the default" rule every other rendering
// of a ToolSet uses, so a hint cannot be generated from a different set than the
// one the request advertised.
func normSet(t ToolSet) ToolSet {
	if len(t) == 0 {
		return TopLevelTools()
	}
	return t
}

// offeredList names the tools this session was given, in the stable order Names
// uses. It is the answer to "then what may I call?", which the bare rejection
// never gave.
func (t ToolSet) offeredList() string {
	return strings.Join(t.Names(), ", ")
}

// shape renders the arguments this tool accepts as the JSON object the model has
// to put in the arguments field: required keys spelled out with their declared
// type, optional keys named after. A tool with no parameters gets the empty
// object, which is its own useful answer - the model was adding keys that do
// not exist.
func (t Tool) shape() string {
	props, required := t.parameters()
	if len(props) == 0 {
		return "{}"
	}
	// A tool with no required keys - job_kill takes an id or all:true, and
	// either satisfies - still has to show the keys it takes, or the hint
	// renders "{}" and teaches the model that the arguments do not matter.
	if len(required) == 0 {
		required = make([]string, 0, len(props))
		for key := range props {
			required = append(required, key)
		}
		sort.Strings(required)
	}
	seen := map[string]bool{}
	var parts []string
	for _, key := range required {
		if _, ok := props[key]; !ok {
			continue
		}
		seen[key] = true
		parts = append(parts, `"`+key+`": `+exampleValue(props[key]))
	}
	var optional []string
	for key := range props {
		if !seen[key] {
			optional = append(optional, key)
		}
	}
	sort.Strings(optional)
	body := "{" + strings.Join(parts, ", ") + "}"
	if len(optional) == 0 {
		return body
	}
	return body + " (optional: " + strings.Join(optional, ", ") + ")"
}

// parameters digs out the JSON-schema property map and the required list of an
// OpenAI function schema. Both lookups tolerate the shape being absent rather
// than wrong: a tool built without a parameters block should produce no hint,
// not a panic in the error path - which is the worst place in the loop to crash,
// because it is reached by a call the model already got wrong.
func (t Tool) parameters() (props map[string]any, required []string) {
	fn, _ := t.Schema["function"].(map[string]any)
	params, _ := fn["parameters"].(map[string]any)
	props, _ = params["properties"].(map[string]any)
	switch r := params["required"].(type) {
	case []string:
		required = r
	case []any:
		for _, v := range r {
			if s, ok := v.(string); ok {
				required = append(required, s)
			}
		}
	}
	return props, required
}

// exampleValue spells one property out as the placeholder the model should
// substitute, using the type the schema declares and, when there is one, the
// first enum choice - an enum is a closed set, and naming its members beats
// telling the model to write a string.
func exampleValue(prop any) string {
	m, _ := prop.(map[string]any)
	switch typ, _ := m["type"].(string); typ {
	case "integer", "number":
		return "<number>"
	case "boolean":
		return "true|false"
	case "array":
		return "[...]"
	case "object":
		return "{...}"
	}
	if enum, ok := m["enum"].([]any); ok && len(enum) > 0 {
		choices := make([]string, 0, len(enum))
		for _, v := range enum {
			choices = append(choices, strings.Trim(fmt.Sprintf("%v", v), `"`))
		}
		return `"` + strings.Join(choices, "|") + `"`
	}
	return "<string>"
}

// nearest answers "did you mean X" for a name the model wrote that is not in the
// set. It ranks the advertised tools by edit distance and keeps only plausible
// candidates, so a call for a tool that does not exist anywhere near it gets the
// offered list rather than a confident wrong suggestion.
//
// Case and stray whitespace are treated as distance zero, because "Bash" and
// " bash " are the two ways this actually happens and neither needs an edit
// distance to explain.
func (t ToolSet) nearest(name string, limit int) []string {
	want := strings.ToLower(strings.TrimSpace(name))
	if want == "" {
		return nil
	}
	type scored struct {
		name string
		dist int
	}
	var all []scored
	for _, tool := range normSet(t) {
		d := editDistance(want, strings.ToLower(tool.Name))
		all = append(all, scored{tool.Name, d})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].dist != all[j].dist {
			return all[i].dist < all[j].dist
		}
		return all[i].name < all[j].name
	})
	// One edit per three characters of the name written is the usual ceiling for
	// "this is a typo, not a different word"; at least 2 lets a short name vary
	// by more than a letter, since "ba" is two edits from "bash" and is clearly
	// meant to be it.
	ceiling := len([]rune(want)) / 3
	if ceiling < 2 {
		ceiling = 2
	}
	var out []string
	for _, s := range all {
		if s.dist > ceiling || len(out) >= limit {
			continue
		}
		out = append(out, s.name)
	}
	return out
}

// editDistance is Levenshtein over runes. It is written here rather than
// imported because it is used only to word an error message, is eight lines
// with a rolling row, and a dependency for that is a worse trade.
func editDistance(a, b string) int {
	if a == b {
		return 0
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, min(cur[j-1]+1, prev[j-1]+cost))
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
