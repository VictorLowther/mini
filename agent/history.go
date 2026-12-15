package agent

import (
	"fmt"
	"strings"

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
		short := h.SessionID
		if len(short) > 8 {
			short = short[:8]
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
