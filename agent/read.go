package agent

import (
	"fmt"
	"path/filepath"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// readObservation answers a `read` call, and it is the first tool whose whole
// result is the string it returns rather than the tail of a file it wrote.
//
// That distinction is why there is no sink argument here. Every other observation -
// jobs, job_kill, the handoff note - writes its text into the call's result file and
// lets phase 3 read the window back off disk, because a command's output is unbounded
// and the file is the only place the whole of it can live. A read is bounded by
// construction: model.ReadResult always fits one observation (its body is capped at
// MaxViewBytes, docs/read-tool-survey.md §6.2), so re-reading it from disk would
// create an inode to store bytes the process is already holding - and, worse, would
// re-window it through ViewOf, which keeps the LAST 100 lines. The tail is right for
// `go test` output and wrong for a file the model asked to see from the top: the
// answer would arrive with its header stripped and its first lines elided.
func (l *Loop) readObservation(action model.Action) env.Result {
	req, err := action.ReadRequestOf()
	if err != nil {
		return readFailure(err)
	}
	path, err := l.ResolvePath(action.Command)
	if err != nil {
		return readFailure(err)
	}

	// Deny is enforced here, in the tool, and not only in the confirmation gate.
	// The gate is one front end's hook: print mode runs with Hooks == nil
	// (host/host.go), and a child session's prompts bubble up to its parent's
	// Interactive (host/spawn.go:96), so a policy that lives only in
	// BeforeExecute is a policy with holes depending on how the run was started.
	//
	// Ask is deliberately NOT handled here: by the time a call has been
	// dispatched the human has already been asked, and a session with no hooks to
	// ask through treats ask the way yolo mode does - as allowed. The gate in
	// ui decides; this function only ever refuses.
	if v, why := l.Paths.Check(path); v == model.PathDeny {
		return readFailure(fmt.Errorf("%s; do not try to reach the same file through bash, which is not covered by this rule yet", why))
	}

	res, err := model.ReadFile(path, req)
	if err != nil {
		return readFailure(err)
	}
	// Nothing else is recorded: the header line IS the metadata (window, unit,
	// total), the ledger row already carries the path under `command`, and an
	// Extra map nobody renders is a second place for the same fact to go stale.
	return env.Result{ReturnCode: 0, View: res.Observation()}
}

// ResolvePath turns a path the model typed into the file it names. It is
// exported because the confirmation gate has to ask about the SAME file the tool
// will open: a gate that resolves relative paths one way and the tool another is
// the drift env.Decompose exists to remove on the command side (env/decompose.go),
// and a prompt about `main.go` that approves /srv/other/main.go is not a prompt.
func (l *Loop) ResolvePath(p string) (string, error) {
	if filepath.IsAbs(p) {
		return p, nil
	}
	base := l.workingDir()
	if base == "" {
		return "", fmt.Errorf("read cannot resolve %q: this session has no working directory", p)
	}
	return filepath.Join(base, p), nil
}

// workingDir is what a relative path means. The Environment owns the answer
// because the Environment owns where commands run; a nil Environment is a loop
// built without one, and the process directory is the only thing left to mean.
func (l *Loop) workingDir() string {
	if l.Env == nil {
		wd, err := filepath.Abs(".")
		if err != nil {
			return ""
		}
		return wd
	}
	return l.Env.WorkingDir()
}

// readFailure is a read that did not happen. ReturnCode -1 rather than 1: the
// shell's exit codes are not available here, and 0 would be indistinguishable
// from a successful read of an empty file. The text goes in ExceptionInfo
// because that is the field the observation template renders for "this call
// failed", and the model's next turn is written from it.
func readFailure(err error) env.Result {
	return env.Result{
		ReturnCode:    -1,
		ExceptionInfo: err.Error(),
		Extra:         map[string]any{"exception_type": "ReadRefused"},
	}
}
