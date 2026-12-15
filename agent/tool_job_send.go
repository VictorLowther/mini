package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// sendObservation answers `job_send`. Success is a bare ok: the message is not
// an result the model waits on, and inventing a shape for "it was delivered"
// would be one more thing to describe in the tool.
func (l *Loop) sendObservation(ctx context.Context, action model.Action, sink io.Writer) env.Result {
	if l.Spawner == nil {
		return refusedObservation(errors.New("this session cannot speak to subagents"))
	}
	id, _ := action.Args["id"].(string)
	text, _ := action.Args["text"].(string)
	if strings.TrimSpace(id) == "" || strings.TrimSpace(text) == "" {
		return refusedObservation(errors.New("job_send needs an 'id' (from the jobs tool) and the 'text' to send"))
	}
	if err := l.Spawner.Send(ctx, id, text); err != nil {
		fmt.Fprintf(sink, "refused: %v\n", err)
		return refusedObservation(err)
	}
	fmt.Fprintf(sink, "delivered to %s\n", id)
	return env.Result{ReturnCode: 0}
}

func runJobSend(l *Loop, ctx context.Context, action model.Action, _ model.ToolCall, sink io.Writer) callRun {
	return callRun{res: l.sendObservation(ctx, action, sink)}
}
