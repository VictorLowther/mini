package agent

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
)

// killObservation ends jobs. It is the only way to do that, and the reason is
// structural rather than a permission: the interpreter is in-process, so a
// command may be holding several external children at once (a pipeline, a
// `&`, make -j, a loop) and none of them is addressable as "the job" from
// inside a shell. Cancellation reaches all of them, because the run owns the
// context every command it started was signalled through.

func (l *Loop) killObservation(action model.Action, sink io.Writer) env.Result {
	if l.Jobs == nil {
		return noRegistryResult()
	}
	all := action.Bool("all")
	ids := []string{}
	switch {
	case all:
		list, err := l.Jobs.List()
		if err != nil {
			return env.Result{ReturnCode: 1, ExceptionInfo: err.Error()}
		}
		for _, j := range list {
			if j.State == session.JobRunning {
				ids = append(ids, j.ID)
			}
		}
	case action.Command != "":
		ids = append(ids, action.Command)
	default:
		return env.Result{ReturnCode: 1,
			View: "job_kill needs an id from the jobs tool, or all: true\n"}
	}

	var b strings.Builder
	failed := 0
	for _, id := range ids {
		run, err := l.Jobs.Get(id)
		if err != nil {
			// No live handle. It may be a row this process never started -
			// after a restart mini cannot prove a pid is still the job's, and
			// guessing is how you kill somebody else's recycled process.
			row, rerr := l.Jobs.Session.GetJob(id)
			switch {
			case rerr != nil:
				failed++
				fmt.Fprintf(&b, "%s: no such job in this session\n", id)
			case row.State == session.JobOrphaned:
				failed++
				fmt.Fprintf(&b, "%s: already orphaned when mini restarted; its process is outside this run's ownership and was not signalled\n", id)
			default:
				fmt.Fprintf(&b, "%s: already finished (%s)\n", id, row.State)
			}
			continue
		}
		if err := run.Kill(); err != nil {
			failed++
			fmt.Fprintf(&b, "%s: %v\n", id, err)
			continue
		}
		row, _ := run.Row()
		fmt.Fprintf(&b, "%s: killed\n", id)
		if row != nil && row.Command != "" {
			fmt.Fprintf(&b, "  stopped: %s\n", oneLine(row.Command, 120))
		}
	}
	if len(ids) == 0 {
		b.WriteString("no running jobs to kill\n")
	}
	code := 0
	if failed > 0 && failed == len(ids) {
		code = 1
	}
	if sink != nil {
		_, _ = io.WriteString(sink, b.String())
	}
	return env.Result{ReturnCode: code}
}

func runJobKill(l *Loop, _ context.Context, action model.Action, _ model.ToolCall, sink io.Writer) callRun {
	return callRun{res: l.killObservation(action, sink)}
}
