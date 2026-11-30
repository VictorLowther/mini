package ui

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/VictorLowther/mini/model"
)

// observation is one executed action in displayable form. Both front ends
// render from the message's extra rather than its content: content is the JSON
// (or XML) block the model was promised, which is unreadable as a transcript
// and, when the model is mid-mistake, wrong. Live and resumed turns take one
// path: the transcript shows the stored view, the same bytes the model was
// shown, read from the result file at its offset.
type observation struct {
	// Tool is which advertised tool answered: a `read` and a `bash` call are not
	// the same event, and a card that renders them identically says "shell
	// transcript" about a file listing. Empty on a transcript written before the
	// tool set grew, where bash is the only thing that can have run - so the
	// default is the old rendering, not a guess.
	Tool string
	// Card is a tool's one-line summary, recorded by the tools whose whole
	// result is a body the collapsed card must not repeat: a read's file and
	// window (model.ReadCardKey), or the map's progress and current step
	// (model.LedgerCardKey). Empty for every other tool, and for a call that
	// never got far enough to produce one.
	Card    string
	Command string
	// CWD is where the call ran. lines() decides whether to show it: only a
	// relative-path read needs a line of its own, and an agent puts it inline.
	CWD       string
	Exit      int
	HasExit   bool
	Path      string
	Output    string // ReadView of Path from Offset
	Offset    int64  // byte of Path where Output starts
	End       int64  // recorded file size at completion
	Elided    int    // lines that came before Output
	Err       string // Path could not be read
	Exception string
	// JobID and Pending mark a call that handed off to the registry instead of
	// completing. Pending is what keeps the card honest: there is no exit status
	// yet, so HasExit stays false and nothing may print "exit 0".
	JobID   string
	Pending bool
}

// firstOf is the first non-empty string, so one Card field can carry whichever
// tool's summary landed without every reader knowing which key each tool writes.
func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func observationOf(m model.Message) (observation, bool) {
	extra, ok := m["extra"].(map[string]any)
	if !ok || !model.IsToolResult(m) {
		return observation{}, false
	}
	o := observation{
		Tool:      str(extra["tool"]),
		Card:      firstOf(str(extra[model.LedgerCardKey]), str(extra[model.ReadCardKey])),
		Command:   str(extra["command"]),
		CWD:       str(extra["cwd"]),
		Path:      str(extra["tcr_path"]),
		Exception: str(extra["exception_info"]),
		Elided:    asIntDefault(extra["elided_lines"]),
		Offset:    int64(asIntDefault(extra["tcr_offset"])),
		End:       int64(asIntDefault(extra["tcr_bytes"])),
	}
	o.JobID = str(extra["job_id"])
	o.Pending, _ = extra["pending"].(bool)
	// A pending observation carries no returncode in the model-facing text, so
	// the card must not manufacture one from the zero value sitting in extra.
	if code, ok := extra["returncode"]; ok && !o.Pending {
		o.Exit, o.HasExit = asInt(code)
	}
	if o.Path != "" {
		var err error
		if o.Output, err = model.ReadView(o.Path, o.Offset, o.End); err != nil {
			o.Err = err.Error()
		}
	} else {
		// A self-contained call (a `read`) wrote no file, so its text is on the
		// row itself. Without this the card renders "(no output)" for a call
		// that succeeded and returned content - a human watching a session
		// conclude the read found nothing.
		o.Output = str(extra["view"])
	}
	return o, true
}

// lines renders the block as a shell transcript: what ran, where, how it ended,
// and what it printed. The view is already capped at the model's bounds, so no
// display-specific line arithmetic exists here.
func (o observation) lines() []string {
	var out []string
	if o.Command != "" {
		for i, line := range strings.Split(strings.TrimRight(o.Command, "\n"), "\n") {
			if i == 0 {
				// An agent's directory is worth knowing, but not worth a line:
				// the task it was handed already owns the first one.
				if o.Tool == model.ToolAgent && o.CWD != "" {
					line += "  (in " + o.CWD + ")"
				}
				out = append(out, "$ "+line)
			} else {
				out = append(out, "> "+line)
			}
		}
	}
	if line := o.cwdLine(); line != "" {
		out = append(out, line)
	}
	switch {
	case o.HasExit && o.Exit != 0:
		out = append(out, fmt.Sprintf("exit %d", o.Exit))
	case o.HasExit:
		out = append(out, "exit 0")
	}
	if o.Exception != "" {
		out = append(out, o.Exception)
	}
	if o.Err != "" {
		return append(out, "(tool result unreadable: "+o.Path+")")
	}
	if o.Elided > 0 {
		out = append(out, fmt.Sprintf("… %d more lines (full output: %s)", o.Elided, o.Path))
	}
	body := strings.TrimRight(o.Output, "\n")
	if body == "" {
		if o.Command != "" || o.HasExit {
			out = append(out, "(no output)")
		}
		return out
	}
	return append(out, strings.Split(body, "\n")...)
}

// summary is the collapsed card: the few lines that say what this call did without
// showing what it printed, and nil for a call whose output is the answer to why it
// ran. blocks.go shortForm is where these lines reach the transcript.
//
// The rule for earning a summary is that nothing a reader needs is hidden by it.
//
//   - A `read` is the clean case: the body is the file's own text, which stays one
//     press away, and the header line already is the whole result.
//   - A `bash` call gets none. Its output is why it ran, and the exit code and the
//     directory it ran in are the two facts a skimming reader is looking for.
//   - A `job_kill` names the jobs it ended, which is the whole result. The command
//     echo, the working directory and the "exit 0" frame it and add nothing - but a
//     nonzero exit stays on the card, because a kill that could not reach the
//     process is the case a human has to notice.
//   - A `ledger` call is `read`'s case again: the collapsed card is the map's own
//     progress line, and the whole map is one press away. A call that failed gets
//     no summary, so the reason is never hidden behind a progress count.
//   - `agent` is summarized on the block rather than here, because its short form
//     tracks a job that is still moving.
//
// cwdLine is the separate working-directory line, and empty when there is
// nothing for it to say. Bash commands begin with a cd to the project id;
// an absolute-path read names the file outright; an agent carries its cwd on
// the command line. The harness-only tools - jobs, job_send, job_kill and the
// ledger - never touch the project filesystem, so a directory there is noise.
// A relative-path read is the one case that still needs the line: the card
// names the file the model typed, not the path it resolved to.
func (o observation) cwdLine() string {
	if o.CWD == "" {
		return ""
	}
	switch o.Tool {
	case "", model.ToolBash:
		return "" // legacy rows are bash
	case model.ToolAgent:
		// Inline when there is a command line to carry it; an agent row with
		// no display command still needs its own line.
		if o.Command == "" {
			return "  in " + o.CWD
		}
		return ""
	case model.ToolRead:
		path := strings.TrimSpace(strings.TrimPrefix(o.Command, model.ToolRead+" "))
		if filepath.IsAbs(path) {
			return ""
		}
		return "  in " + o.CWD
	default:
		return ""
	}
}

func (o observation) summary() []string {
	switch o.Tool {
	case model.ToolRead:
		// Absent on a read that failed before it read anything, which is the
		// signal to show the card whole: an error is not file contents.
		if o.Card != "" {
			return []string{o.Card}
		}
	case model.ToolLedger:
		if o.Card != "" {
			return []string{o.Card}
		}
	case model.ToolJobKill:
		if o.Exception != "" || o.Err != "" {
			return nil
		}
		body := strings.TrimRight(o.Output, "\n")
		if body == "" {
			return []string{"$ " + o.Command}
		}
		out := strings.Split(body, "\n")
		if o.HasExit && o.Exit != 0 {
			out = append(out, fmt.Sprintf("exit %d", o.Exit))
		}
		return out
	}
	return nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// strList reads a list of names out of a message extra. A stored transcript is
// JSON, so the same value arrives as []string in-process and []any after a
// resume; anything else - including the key being absent - reads as no list,
// which is the answer a card wants: it cannot name what it was not told, so it
// shows the whole message instead of a summary that leaves the names out.
func strList(v any) []string {
	switch l := v.(type) {
	case []string:
		return l
	case []any:
		out := make([]string, 0, len(l))
		for _, e := range l {
			s, ok := e.(string)
			if !ok {
				return nil
			}
			out = append(out, s)
		}
		return out
	}
	return nil
}

func asInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case string:
		n, err := strconv.Atoi(t)
		return n, err == nil
	}
	return 0, false
}

// asIntDefault reads an optional count key; absent or unparseable is 0.
func asIntDefault(v any) int {
	n, _ := asInt(v)
	return n
}
