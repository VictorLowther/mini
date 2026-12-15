package agent

import (
	"context"
	"io"

	"github.com/VictorLowther/mini/model"
)

// toolHandler is one tool's execution path. Every handler lives in the file
// named after its tool, beside the observation it produces; the table below is
// the only place that maps a name to a handler.
type toolHandler func(*Loop, context.Context, model.Action, model.ToolCall, io.Writer) callRun

var toolHandlers = map[string]toolHandler{
	model.ToolBash:    runBash,
	model.ToolRead:    runRead,
	model.ToolJobs:    runJobs,
	model.ToolJobKill: runJobKill,
	model.ToolAgent:   runAgent,
	model.ToolJobSend: runJobSend,
	model.ToolLedger:  runLedger,
	model.ToolHistory: runHistory,
}

// runCall executes one action into its call's result file. It returns a value
// rather than writing anything down precisely so that the caller stays the only
// place any state changes hands.
func (l *Loop) runCall(ctx context.Context, action model.Action, tc model.ToolCall) callRun {
	var sink io.Writer
	if tc.File != nil {
		sink = tc.File
	}
	if handler, ok := toolHandlers[action.ToolName()]; ok {
		return handler(l, ctx, action, tc, sink)
	}
	// An empty or unknown tool name has always meant bash: stored rows and
	// older models predate the name, and refusing them would lose work.
	return runBash(l, ctx, action, tc, sink)
}
