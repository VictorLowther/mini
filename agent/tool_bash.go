package agent

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/job"
	"github.com/VictorLowther/mini/model"
)

// runCommand executes one action, deciding what happens when it outruns its
// budget: the command becomes a job rather than a corpse.
//
// Both cases go through the job manager, and that is the load-bearing part.
// Waiting and running have to be separate things before the deadline arrives,
// because env's handler kills the process group when its context expires - so a
// design that ran the command normally and "promoted" it afterwards would be
// promoting something it had already killed. With the manager holding the run,
// expiring the wait means stopping the wait and keeping the run.
//
// detached reports that the caller handed off, which means the result file is
// still open for writing and the observation is the handoff note, not a tail.
func (l *Loop) runCommand(ctx context.Context, action model.Action, tc model.ToolCall, sink io.Writer) (res env.Result, detached bool, err error) {
	if l.Jobs == nil {
		if action.Background {
			// Refuse rather than obey the letter of the request and break its
			// intent: running a 30-second command in the foreground after being
			// told not to wait for it is worse than an error, because the model
			// would have no way to tell the two apart.
			return noRegistryResult(), false, nil
		}
		// No registry, so nothing can be promoted: the environment's own
		// deadline is the only bound, and it still ends the command.
		r, err := l.runForeground(ctx, action, sink)
		return r, false, err
	}
	run, err := l.Jobs.Launch(job.Spec{
		Command: action.Command, Label: action.Description,
		TCNO: tc.Number, File: tc.File, Path: tc.Path,
	})
	if err != nil {
		return refusedObservation(err), false, nil
	}

	if action.Background {
		return l.handoff(run, action, "started in the background")
	}

	budget := l.budget()
	if action.TimeoutS > 0 {
		budget = time.Duration(action.TimeoutS) * time.Second
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-run.Done():
		return run.Result(), false, nil
	case <-ctx.Done():
		// A user interruption ends the run too: the command was asked for by a
		// turn that the human just cancelled, and leaving it burning would be
		// the abandoned-job failure this design exists to prevent. Promotion is
		// for a budget running out, not for a person running out of patience.
		_ = run.Kill()
		return env.Result{}, false, ctx.Err()
	case <-timer.C:
		return l.handoff(run, action, fmt.Sprintf(
			"still running after %s", budget.Truncate(time.Second)))
	}
}

func runBash(l *Loop, ctx context.Context, action model.Action, tc model.ToolCall, sink io.Writer) callRun {
	res, detached, err := l.runCommand(ctx, action, tc, sink)
	return callRun{res: res, detached: detached, err: err}
}
