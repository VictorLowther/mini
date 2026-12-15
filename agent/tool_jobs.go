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

// jobsObservation answers the jobs tool by writing the registry listing into the
// call's own result file. That is deliberate: a session with two hundred
// finished jobs then gets mini's normal truncate-and-spill treatment instead of a
// special case, and the model gets a path it already knows how to page through.
func (l *Loop) jobsObservation(action model.Action, sink io.Writer) env.Result {
	if l.Jobs == nil {
		return noRegistryResult()
	}
	list, err := l.Jobs.List()
	if err != nil {
		return env.Result{ReturnCode: 1, ExceptionInfo: err.Error()}
	}
	want := action.Command
	running := 0
	var b strings.Builder
	for _, j := range list {
		if want != "" && j.ID != want {
			continue
		}
		if j.State == session.JobRunning {
			running++
		}
		fmt.Fprintf(&b, "%s  %s  %s", j.ID, j.State, jobAge(j))
		if j.ExitCode != nil {
			fmt.Fprintf(&b, "  exit %d", *j.ExitCode)
		}
		if why := jobWhy(l, j); why != "" {
			fmt.Fprintf(&b, "  why=%s", why)
		}
		fmt.Fprintf(&b, "\n    out=%s", j.OutputPath)
		if size, age, ok := jobFileStat(j.OutputPath); ok {
			fmt.Fprintf(&b, "  (%s, last write %s)", size, age)
		}
		if j.Label != "" {
			fmt.Fprintf(&b, "\n    label=%s", j.Label)
		}
		if j.Command != "" {
			fmt.Fprintf(&b, "\n    cmd=%s", oneLine(j.Command, 200))
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		if want != "" {
			return env.Result{ReturnCode: 1,
				View: fmt.Sprintf("no job %s in this session\n", want)}
		}
		return env.Result{ReturnCode: 0, View: "no jobs in this session. A command that outlives " +
			"its wait, or one started with background: true, appears here with its id and output path.\n"}
	}
	// The pointer to the log has to name a tool this session was actually given:
	// `tail -n` is the right instruction for a session without `read`, and the
	// wrong one for every session that has it - a job's log is exactly the file
	// where `read` beats `tail`, because the header it prints names the total and
	// `tail` never does.
	how := fmt.Sprintf("Read a log with %s, or from=N for a known part", l.readCommand("<out>", true))
	fmt.Fprintf(&b, "%d job(s), %d running. %s; end one with job_kill.\n",
		strings.Count(b.String(), "\n    out="), running, how)
	if sink != nil {
		_, _ = io.WriteString(sink, b.String())
	}
	return env.Result{ReturnCode: 0}
}

func runJobs(l *Loop, _ context.Context, action model.Action, _ model.ToolCall, sink io.Writer) callRun {
	return callRun{res: l.jobsObservation(action, sink)}
}
