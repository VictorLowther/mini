package agent

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
)

// historyObservation renders session.Search and session.Window as one bounded
// observation. The two modes share a shape deliberately: a hit and a verbatim
// turn both carry the coordinates the model needs for the next hop, and the
// header says which mode answered so a window is never mistaken for a snippet.
func (l *Loop) historyObservation(action model.Action) env.Result {
	if l.Sess == nil {
		return historyFailure("this session has no store, so there is no history to search")
	}
	query := action.Str("query")
	prefix := action.Str("session")
	project := action.Str("project")
	if project == "" {
		project = l.Sess.Row.Project
	}
	if project == "*" {
		project = ""
	}
	if l.Sess.Row.Kind == session.KindSubagent {
		// A child may recall turns an earlier compaction elided from its own
		// window, but its parent's transcript is written live and is not the
		// child's history. Pin both filters to the child's row so a passed
		// session id or `project: "*"` cannot widen the reach.
		prefix = l.Sess.Row.ID.String()
		project = l.Sess.Row.Project
	}
	var hits []session.SearchHit
	var err error
	if query != "" {
		hits, err = l.Sess.Search(query, project, prefix, action.Int("limit"))
	} else {
		hits, err = l.Sess.Window(prefix, int64(action.Int("from_seq")), int64(action.Int("to_seq")), action.Int("limit"))
	}
	if err != nil {
		return historyFailure(err.Error())
	}

	var b strings.Builder
	mode := "window"
	if query != "" {
		mode = "search"
	}
	sessions := map[string]bool{}
	for _, h := range hits {
		sessions[h.SessionID] = true
	}
	fmt.Fprintf(&b, "%d %s result(s) across %d session(s).\n", len(hits), mode, len(sessions))
	for _, h := range hits {
		if b.Len() > model.MaxViewChars {
			b.WriteString("…[truncated; narrow the query or window]\n")
			break
		}
		// A UUIDv7's first segment is the high half of its millisecond
		// timestamp, shared by every session opened in the same minute. Two
		// segments reach millisecond precision, so the prefix pasted back into
		// `session:` names one session instead of silently merging several.
		short := h.SessionID
		if len(short) > 13 {
			short = short[:13]
		}
		// The search already computed episode scent and threw it away. It is a
		// tool observation, not prompt text, so rendering it here costs no cache
		// prefix and gives the model the cheap "dig here or refine" cue §5 owes it.
		if query != "" {
			fmt.Fprintf(&b, "  episode: %s (%s, %s, %d hits)\n",
				scentText(h.Title), scentText(h.Project),
				time.UnixMilli(h.CreatedAt).UTC().Format("2006-01-02"), h.HitsInSession)
		}
		fmt.Fprintf(&b, "%s seq %d [%s]: %s\n", short, h.Seq, h.Role, h.Content)
		if h.TCRPath != "" {
			fmt.Fprintf(&b, "  result: %s\n", h.TCRPath)
		}
	}
	return env.Result{View: b.String()}
}

func historyFailure(msg string) env.Result {
	return env.Result{
		ReturnCode:    1,
		View:          msg + "\n",
		ExceptionInfo: msg,
		Extra:         map[string]any{"exception_type": "HistoryUnavailable"},
	}
}

// scentText flattens one cue to a single bounded line. Titles and projects come
// from turn text a human wrote, so a newline in one must not open a line that
// looks like harness output; the same care is taken in memory's block.
func scentText(s string) string {
	fields := strings.Fields(s)
	if len(fields) > 12 {
		fields = fields[:12]
	}
	runes := []rune(strings.Join(fields, " "))
	if len(runes) > 96 {
		runes = append(runes[:96], '…')
	}
	if len(runes) == 0 {
		return "(untitled)"
	}
	return string(runes)
}

func runHistory(l *Loop, _ context.Context, action model.Action, _ model.ToolCall, _ io.Writer) callRun {
	return callRun{res: l.historyObservation(action)}
}
