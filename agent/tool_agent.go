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

// spawnObservation answers an `agent` call the way a backgrounded bash call is
// answered: with the job's id and where its output is going, and no result,
// because there is not one yet. That is the contract the tool description sells
// and the reason the row exists before the report does.
func (l *Loop) spawnObservation(ctx context.Context, action model.Action, sink io.Writer) env.Result {
	if l.Spawner == nil {
		// Unreachable for a session assembled by host - a loop without a
		// Spawner is not offered the tool - but a hand-built Loop could get
		// here, and "this harness cannot spawn" is a truer answer than a panic.
		return refusedObservation(errors.New("subagent spawning is not available in this session"))
	}
	name, _ := action.Args["name"].(string)
	prompt, _ := action.Args["prompt"].(string)
	workdir := action.Str("workdir")
	if strings.TrimSpace(name) == "" || strings.TrimSpace(prompt) == "" {
		return refusedObservation(errors.New("agent needs both a short 'name' and the full 'prompt' for the subagent"))
	}
	reply, err := l.Spawner.Spawn(ctx, SpawnRequest{Name: name, Prompt: prompt, Workdir: workdir})
	if err != nil {
		fmt.Fprintf(sink, "refused: %v\n", err)
		return refusedObservation(err)
	}
	fmt.Fprintf(sink, "started subagent %q as job %s, output at %s\n", reply.Name, reply.JobID, reply.OutputPath)
	fmt.Fprintf(sink, "it runs in its own session; its report arrives as a background result when it finishes.\n")
	// The waiting rule is repeated here on purpose. The `agent` schema and the
	// system prompt both say it, and both may be many turns and one compaction
	// away; this line is read at the moment the parent decides what to do next,
	// which is the only moment the rule has any value. A subagent is the same
	// model on the same task in the same tree, so the tempting move - starting
	// on it while the child is out of the way - is precisely the one that buys
	// one answer twice, and the second copy of the sentence costs a line.
	fmt.Fprintf(sink, "the task is its work now, not yours: doing it beside it pays for one answer twice.\n")
	fmt.Fprintf(sink, "start any other agents you need, then end your turn - the report resumes you by itself.\n")
	fmt.Fprintf(sink, "to steer it or ask it for more, use job_send with this id.\n")
	// Pending, not returncode 0 - the same lesson the handoff path already
	// records (see the comment on `detached` above). A freshly spawned subagent
	// has done nothing yet, and a 0 here is read by every front end as "this
	// call finished successfully", which would close the card on a conversation
	// that has not produced a line.
	return env.Result{
		Pending: true,
		Extra: map[string]any{
			"job_id": reply.JobID, "job_output_path": reply.OutputPath,
			"subagent": reply.Name,
		},
	}
}

func runAgent(l *Loop, ctx context.Context, action model.Action, _ model.ToolCall, sink io.Writer) callRun {
	return callRun{res: l.spawnObservation(ctx, action, sink)}
}
