package env

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// DefaultTimeout matches LocalEnvironmentConfig.timeout.
const DefaultTimeout = 30 * time.Second

// Local runs commands on the machine that started the agent. Like the Python
// LocalEnvironment it is stateless: every action is a fresh shell, so `cd` and
// `export` do not persist.
type Local struct {
	// CWD is the default working directory; empty means the agent's cwd.
	CWD string
	// Env overrides the inherited process environment (the config's env block).
	Env map[string]string
	// Logger receives the interpreter's own failures. Nil is slog.Default().
	// It exists for one reason - the interp.Run recover below - so a panic
	// inside the third-party interpreter is reported with its stack instead of
	// arriving at the model as a bare command failure nobody can act on.
	Logger *slog.Logger
	// Timeout bounds one command. Zero means DefaultTimeout, and a negative
	// value means no deadline at all: only the caller's context can end the
	// run. That is what a background job needs
	// (docs/jobs-research.md §4 decision 2 - the model's timeouts are its own
	// and there is no upper bound), and it is why the job manager drives this
	// same Execute rather than a second runner of its own.
	Timeout time.Duration
}

func (l *Local) timeout() time.Duration {
	if l.Timeout == 0 {
		return DefaultTimeout
	}
	return l.Timeout
}

// runContext applies the command's budget and hands back its cancel and the
// number of seconds it settled on, so the timeout message can name the deadline
// that actually expired instead of the environment default.
//
// A deadline already carried by ctx wins, which is how a per-call budget reaches
// an Environment whose Execute signature has no timeout field: the caller wraps
// the context. That keeps the interface something a docker or singularity
// environment can imitate, and makes the precedence one rule instead of a second
// budget to keep in sync. l.Timeout is the default for callers with no opinion,
// and negative means no default at all, which is what a background job needs.
func (l *Local) runContext(ctx context.Context) (context.Context, context.CancelFunc, time.Duration) {
	if deadline, ok := ctx.Deadline(); ok {
		return ctx, func() {}, time.Until(deadline)
	}
	d := l.timeout()
	if d < 0 {
		// No deadline: cctx.Err() can never report DeadlineExceeded, so the
		// timeout branch in Execute stays unreachable without a fake timer to
		// prove it.
		return ctx, func() {}, 0
	}
	cctx, cancel := context.WithTimeout(ctx, d)
	return cctx, cancel, d
}

// logger is the interpreter's own sink; nil means the process default.
func (l *Local) logger() *slog.Logger {
	if l.Logger != nil {
		return l.Logger
	}
	return slog.Default()
}

// recoveredPanic turns a panic from inside mvdan.cc/sh into the failed Result
// the caller expects, after saying so loudly: level error, the offending
// command, and the stack, because the stack is the only thing that distinguishes
// "an input shape we can tell the model to avoid" from "a bug worth filing
// upstream" - and without it logged, both look identical to a command that
// simply did not work.
//
// The command text is logged in full rather than truncated. It is the repro, so
// a shortened copy is not actionable, and a panic path is not where a size limit
// earns anything.
func (l *Local) recoveredPanic(rec any, command, dir string) Result {
	l.logger().Error("interpreter panic: recovered so the run survives, but this is a bug in mvdan.cc/sh or an input shape worth working around",
		"panic", fmt.Sprint(rec),
		"command", command,
		"cwd", dir,
		"stack", string(debug.Stack()))
	return Result{
		ReturnCode:    -1,
		ExceptionInfo: fmt.Sprintf("An error occurred while executing the command: command execution panic: %v", rec),
		Extra:         map[string]any{"exception_type": "Panic", "exception": fmt.Sprint(rec)},
	}
}

// WorkingDir is the directory commands start in, which is the directory a
// relative path names. Local's files are the process's files, so this is the
// same answer Execute gives itself; see the Environment contract.
func (l *Local) WorkingDir() string {
	dir := l.CWD
	if dir == "" {
		dir, _ = os.Getwd()
	}
	return dir
}

// Execute runs one command and returns its Result. The only Go error it
// returns is the caller's context cancellation, which the agent turns into a
// user interruption; timeouts come back as a partial-output Result.
func (l *Local) Execute(ctx context.Context, command, cwd string, out io.Writer) (result Result, err error) {
	dir := cwd
	if dir == "" {
		dir = l.CWD
	}
	if dir == "" {
		dir, _ = os.Getwd()
	}
	if out == nil {
		out = io.Discard
	}

	// The budget comes from l.Timeout; a caller that wants a different one per
	// call wraps the context itself, which is how the job manager runs one
	// command with no deadline at all (Timeout < 0).
	cctx, cancel, budget := l.runContext(ctx)
	defer cancel()

	file, perr := syntax.NewParser().Parse(strings.NewReader(command), "")
	if perr != nil {
		return Result{
			ReturnCode:    -1,
			CWD:           dir,
			ExceptionInfo: fmt.Sprintf("An error occurred while executing the command: could not parse command: %v", perr),
			Extra:         map[string]any{"exception_type": "ParserError", "exception": perr.Error()},
		}, nil
	}

	// stdin is one shared handle for the life of the process, opened nowhere
	// per command and closed nowhere at all - see devNull. What used to be an
	// os.Open plus a deferred Close here was half of a real race: the
	// interpreter can hand that same handle to a background statement's
	// goroutine, which is still reading its platform handle during fork when
	// this function returns and destroys it.
	devnull := devNull()

	// The lifetime handshake for `out`. See fdguard.go for why the close and
	// the fork need each other, and why Execute's return is the moment that
	// makes the difference to everyone upstream: the job watcher and the agent
	// loop both close the result file after this returns, and a background
	// statement is allowed to still be starting.
	guard := newFDGuard(out)
	defer guard.shutdown()
	runner, rerr := interp.New(
		// /dev/null as stdin: immediate EOF for children and for `read`,
		// without mvdan's pipe-copy goroutine.
		//
		// `out, out` is deliberate, not a typo to fix: interp assigns the same
		// writer to cmd.Stdout and cmd.Stderr (interp/handler.go:155-156),
		// and os/exec returns an *os.File writer unchanged (exec.go:591-603),
		// so fd 1 and fd 2 are dup'd from one file description and share one
		// offset — the kernel's own ordering, byte-identical to
		// `cmd > file 2>&1`, with no copying goroutine and no cap. Wrapping
		// the file in a counting writer would destroy that property, which is
		// why output_bytes comes from Stat.
		interp.StdIO(orNil(devnull), out, out),
		interp.Interactive(false),
		interp.Env(expand.ListEnviron(l.commandEnv()...)),
		interp.Dir(dir),
		// The singular, deprecated option on purpose: interp.ExecHandlers
		// always appends DefaultExecHandler, which signals only the child PID
		// and would orphan grandchildren.
		interp.ExecHandler(processGroupExecHandler(KillGrace, guard)),
		// Every command runs as if it had begun with `set -e -o pipefail` and
		// `shopt -s nullglob extglob globstar`.
		//
		// The reason is the result file. A command's whole output is kept on disk so
		// a later call can look again without re-running an expensive one, and a
		// filter appended to the command destroys exactly that, three ways: the
		// trimmed line can be the one that named the failure; "no matches" reads as
		// success when the pattern was wrong; and the status reported is the
		// filter's, so `make test | head -20` on a failing suite exits 0. errexit and
		// pipefail make the status mean what the model is told it means - the first
		// failure in the line, not whatever ran last - and the two glob options
		// remove the reasons a filter gets written: an unmatched pattern expands to
		// nothing instead of being handed to the command as a literal, and `**`
		// recurses instead of needing `find`.
		//
		// Set on the runner rather than prepended to the string: the gate matches the
		// text the model wrote (Program.Steps) and the human approves and reads back
		// that same text, so a `set` nobody asked for would sit in front of every
		// whitelist pattern and every card. `-o errexit` is `-e` (interp's own table
		// maps 'e' to "errexit"), so the flags below are the full list.
		//
		// extglob is partial upstream: mvdan.cc/sh v3.14.1 matches `?(…)` against
		// paths and `@()/+/!()` inside [[ ]] and case, but not `@()/+/!()` as pathname
		// patterns the way bash does. Setting it is still worth it, because without
		// the option those words are an interpreter error rather than a literal.
		//
		// Each Execute builds a fresh runner, so none of this persists between
		// commands and a command that wants the looser behaviour can say so itself
		// (`set +e`), which the tests pin both halves of.
		interp.Params("-e", "-o", "pipefail"),
		interp.BashOpts("-s", "nullglob", "extglob", "globstar"),
	)
	if rerr != nil {
		return Result{ReturnCode: -1, ExceptionInfo: fmt.Sprintf("An error occurred while executing the command: %v", rerr)}, nil
	}

	// interp.Run can panic on exotic input; a panic must not kill the agent.
	// Recovering here is deliberate and it is the only recover in mini's
	// runtime path (docs/parallel-sessions.md §9.12): every other panic is a
	// bug in mini and is left loud and fatal on purpose. This one is not our
	// bug, so it is caught - but "caught" must not mean "quiet", or a repeatable
	// interpreter fault reaches the model as an unexplained exit -1 and nobody
	// ever learns there is an upstream issue to file or a syntax to work around.
	// Hence recoveredPanic, which logs the stack at error level before building
	// the Result.
	defer func() {
		if rec := recover(); rec != nil {
			result = l.recoveredPanic(rec, command, dir)
			err = nil
		}
	}()

	runErr := runner.Run(cctx, file)

	switch {
	case ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded):
		// A cancellation somebody asked for - the user, or the shutdown signal -
		// stopped the run mid-command: an interruption, not an observation.
		// Testing Canceled-ness rather than "ctx.Err() != nil" matters now that a
		// caller may carry the deadline itself: with no deadline of its own,
		// ctx IS cctx, so a model-set timeout would otherwise be reported as
		// though the human had pressed Ctrl-C, and the partial output - the
		// useful half of a timed-out build - would be dropped on the floor.
		return Result{}, ctx.Err()
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		// Either budget expiring lands here - the environment's default or a
		// per-call one the model asked for. Killed the whole process group, so
		// partial output (already in out) is all we get, and returncode -1 is the shape the observation template
		// already renders for a command that could not finish. budget is the
		// number the model asked for when it asked for one, which is the only
		// honest thing to name in a message about a deadline it can read back.
		secs := int(budget.Seconds())
		if secs < 1 {
			secs = 1
		}
		msg := fmt.Sprintf("Command %q timed out after %d seconds", command, secs)
		return Result{
			ReturnCode:    -1,
			CWD:           dir,
			ExceptionInfo: "An error occurred while executing the command: " + msg,
			Extra:         map[string]any{"exception_type": "TimeoutExpired", "exception": msg},
		}, nil
	}

	code := 0
	if runErr != nil {
		var es interp.ExitStatus
		if errors.As(runErr, &es) {
			code = int(es)
		} else {
			code = 1
		}
	}
	return Result{ReturnCode: code, CWD: dir}, nil
}

// commandEnv is the environment one tool call runs in: this process's environment
// plus the session's own bundle, with mini's settings removed.
//
// It is the only place a command environment is built, which is what makes the rule
// enforceable rather than aspirational. The alternative -- filtering wherever a
// setting is read -- would have to be repeated at every spawn site, and the audit that
// found the leak counted three separate paths that each took os.Environ() as-is, one of
// them a bare &env.Local{Timeout: -1} for detached jobs inheriting the environment
// through an entirely different call chain. They all arrive here, so there is one
// filter to read, one to test, and no path that has to be remembered.
//
// The session's bundle (the YAML environment.env map: PAGER, LESS, ...) is filtered
// too, not just what the process inherited: a name carrying the prefix must not arrive
// from that direction either, even though today's bundle holds none. Both sources land
// in the same list and the model cannot tell them apart, so neither may carry it.
func (l *Local) commandEnv() []string {
	inherited := os.Environ()
	extra := l.envList()
	out := make([]string, 0, len(inherited)+len(extra))
	for _, kv := range inherited {
		if !isMiniSetting(kv) {
			out = append(out, kv)
		}
	}
	for _, kv := range extra {
		if !isMiniSetting(kv) {
			out = append(out, kv)
		}
	}
	return out
}

func (l *Local) envList() []string {
	out := make([]string, 0, len(l.Env))
	for k, v := range l.Env {
		out = append(out, k+"="+v)
	}
	return out
}

func orNil(f *os.File) io.Reader {
	if f == nil {
		return nil
	}
	return f
}
