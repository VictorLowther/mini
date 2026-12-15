package model

import "strings"

// READ_TOOL is the file-reading tool, and its description carries the parts of
// the contract a model cannot infer from the parameter names: what the default
// is, that the header line before the body is where the total lives, and that
// byte and line addressing are alternatives rather than filters.
//
// It is also where the prompt stops sending the model into a shell to look at a
// file. That is not decoration: every read through bash costs a result file on
// disk that 99% of the time holds nothing the transcript does not already have
// (docs/read-tool-survey.md §2), and `sed -n 'A,Bp'` - the idiom the system
// prompt used to teach - cannot say how long the file was, which is the one
// number that decides whether to keep reading.
var READ_TOOL = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name": ToolRead,
		"description": "Read a file. With no arguments it returns the first 100 " +
			"lines, which is the whole observation window, so a default read is " +
			"complete rather than cut off mid-file. A file inside a skill location " +
			"is the deliberate exception: there the default is 5000 lines and up " +
			"to 64 KB, because a SKILL.md and the references it names are " +
			"instructions that only work in sequence, and a skill read halfway " +
			"is worse than one not read at all. The answer is one header " +
			"line - `read {from}-{to} / {total} lines` - and then the file's " +
			"own text: no line numbers, no reformatting, exactly what `grep -n` " +
			"and `sed` will match. Ask for a later window with from/count " +
			"(lines are 1-based), or the end of it with tail: true, which is " +
			"the right call for a job log. A header whose `to` is below the " +
			"total means more lines exist and the marker names the `from` that " +
			"gets them; a range past the end of the file is an answer naming " +
			"the total, not an error. Line ranges and byte ranges are " +
			"alternatives: byte_offset (0-based) with byte_count reads a slice " +
			"of the file, which is what to reach for when one line is too long " +
			"to fit a window, and passing both kinds of range is refused " +
			"rather than silently decided. Image files - PNG, JPEG, GIF, WebP " +
			"and BMP - are attached to the conversation when the model accepts " +
			"images: the observation is a short header and the model sees the " +
			"pixels themselves. On a model that cannot see images the tool says " +
			"so and names the alternative. Directories, named pipes, devices " +
			"and other binary files are refused with the reason - use bash for " +
			"those, and use grep or find to locate rather than to read. A path " +
			"the user has placed off limits comes back refused: do not go " +
			"around it through bash, which is not covered by the same rule " +
			"yet, say so instead.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "The file to read. A relative path resolves against the session's working directory, the same one a command would run in.",
				},
				"from": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"description": "1-based line to start at. Omit for the start of the file, or set it to a line you got from grep -n or a header's continue marker.",
				},
				"count": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"description": "How many lines to return. Defaults to 100 - 5000 for a file inside a skill location - which is the observation window; a request larger than the byte bound comes back cut, with the marker naming it.",
				},
				"tail": map[string]any{
					"type":        "boolean",
					"description": "Return the last `count` lines instead of the first. For logs and transcripts, where the interesting end is the end.",
				},
				"byte_offset": map[string]any{
					"type":        "integer",
					"minimum":     0,
					"description": "0-based byte offset to start at, for reading a slice of a file whose lines are too long for a window. Use instead of from/count, never with them.",
				},
				"byte_count": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"maximum":     MaxByteChunk,
					"description": "How many bytes to return with byte_offset. Defaults to 10000 (65536 inside a skill location) and is capped at 65536; page further with the byte_offset the marker names.",
				},
			},
			"required": []string{"path"},
		},
	},
}

var readSpec = Tool{
	Name:          ToolRead,
	Brief:         "read a file by line or byte range; 100 lines by default, 5000 inside a skill location",
	Schema:        READ_TOOL,
	SelfContained: true,
	Command:       func(args map[string]any) string { return stringArg(args, "path") },
	Validate: func(args map[string]any, _ bool) []string {
		path, _ := args["path"].(string)
		if strings.TrimSpace(path) == "" {
			return []string{"Missing 'path' argument in read tool call."}
		}
		return nil
	},
}
