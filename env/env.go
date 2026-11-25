// Package env executes the agent's commands. Local is the one environment that
// ships: it interprets commands in-process with mvdan.cc/sh's bash interpreter
// instead of forking /bin/sh, so the bash grammar the prompts teach ([[ ]],
// arrays, heredocs, $'…') works identically on every machine.
package env

import (
	"context"
	"io"
	"os"
	"strings"
)

// Result is one executed action: where its merged stdout+stderr went, the
// exit code, and the exception details when the command could not run to
// completion. It is always returned as data, never as a Go error, so a broken
// command reaches the model as an observation (that is the whole point of the
// agent) instead of unwinding the loop.
type Result struct {
	// OutputPath is the file holding the complete merged stdout+stderr and
	// OutputBytes its size. View is the bounded text the model reads, with
	// ViewOffset the byte of the file it starts at and ElidedLines the lines in
	// front of it; Truncated is ViewOffset > 0. All four are filled by the loop
	// after the command finishes: nothing here holds the whole output.
	OutputPath  string
	OutputBytes int64
	View        string
	ViewOffset  int64
	ElidedLines int
	Truncated   bool
	// ViewError is set by the loop when the view could not be read from the
	// file; the observation reports it instead of silently showing nothing.
	ViewError  string
	ReturnCode int
	// Pending marks a command that handed off instead of finishing: a job is
	// running and has no outcome yet, so there is no return code to report.
	// Callers must not read the zero value of ReturnCode as success for a
	// pending result, and the observation template omits the field entirely
	// when it is set - which is what keeps a tool card from claiming "exit 0"
	// for work that is still burning.
	Pending       bool
	ExceptionInfo string
	Extra         map[string]any
	// CWD is the directory the command actually ran in, resolved by Execute.
	// It is transcript metadata for the UI, never part of the observation the
	// model reads.
	CWD string
}

// AsMap is the "output" object the observation template renders. The "output"
// key carries the bounded view, so the non-truncated template branch does not
// change when the full text moves to disk.
func (r Result) AsMap() map[string]any {
	m := map[string]any{
		"output":         r.View,
		"elided_lines":   r.ElidedLines,
		"bytes":          r.OutputBytes,
		"path":           r.OutputPath,
		"truncated":      r.Truncated,
		"returncode":     r.ReturnCode,
		"pending":        r.Pending,
		"output_error":   r.ViewError,
		"exception_info": r.ExceptionInfo,
	}
	if r.Extra != nil {
		m["extra"] = r.Extra
	}
	return m
}

// Environment executes actions and contributes prompt variables. It exists so
// a docker/singularity environment can be dropped in later without touching
// the loop, exactly as in the Python original.
type Environment interface {
	// Execute runs command, writing its merged stdout+stderr to out. Passing
	// the same *os.File as out is what makes the file byte-identical to
	// `cmd > file 2>&1`; a nil out discards.
	Execute(ctx context.Context, command, cwd string, out io.Writer) (Result, error)
	// WorkingDir is the directory a relative path resolves against - the same
	// one a command starts in. It exists so tools that touch the filesystem
	// without a shell (the `read` tool) agree with the shell about what `src/x.go`
	// means: two ways to name a file and one answer about where it lives is the
	// drift this interface already exists to prevent.
	//
	// yagni: `read` opens the harness's own filesystem, so an Environment whose
	// files are not the process's files (a container) MUST grow a read seam of
	// its own before `read` is correct inside it - a WorkingDir it answers alone
	// is not enough. Nothing in the tree can reach that case today: Environment
	// has one implementation, env.Local.
	WorkingDir() string
	TemplateVars() map[string]any
	Serialize() map[string]any
}

// configDump mirrors LocalEnvironmentConfig.model_dump.
func (l *Local) configDump() map[string]any {
	return map[string]any{
		"cwd":     l.CWD,
		"env":     stringMap(l.Env),
		"timeout": int(l.timeout().Seconds()),
	}
}

// Serialize is the environment half of the trajectory file.
func (l *Local) Serialize() map[string]any {
	return map[string]any{
		"info": map[string]any{
			"config": map[string]any{
				"environment":      l.configDump(),
				"environment_type": "mini/env.Local",
			},
		},
	}
}

// TemplateVars merges the config dump, platform.uname(), and the process environment
// into the prompt context, in that precedence order: the instance template branches on
// {{system}}, and a template may reference any variable the user exported.
//
// "any variable" is not quite every one of them. The whole environment is handed to
// the template engine so a config can reach it, which means anything in here is one
// `{{.SOMETHING}}` away from being rendered into a prompt, sent to the server, and
// saved in a trajectory - and mini keeps a credential in the environment, because
// that is how its own configuration arrives (config.LoadEnv sets every key in the
// global .env, and MINI_API_KEY is now one of them). A secret that a user-editable
// template can name is a secret that gets echoed, so credential-shaped names are
// withheld here rather than trusted to nobody ever writing the reference.
//
// The rule is the name, not the value: KEY, TOKEN, SECRET and PASSWORD are redacted.
// That over-blocks the occasional harmless variable with a key in its name and
// under-blocks a credential with a clever one; both errors are better than the
// alternative, which is deciding that some secret is safe to hand to the prompt.
func (l *Local) TemplateVars() map[string]any {
	vars := map[string]any{"cwd": l.CWD, "env": stringMap(l.Env), "timeout": int(l.timeout().Seconds())}
	for k, v := range Uname() {
		vars[k] = v
	}
	for k, v := range EnvironMap() {
		if isSecretName(k) {
			continue
		}
		vars[k] = v
	}
	return vars
}

// secretNameParts are the substrings that make an environment variable's name read as
// a credential, matched case-insensitively because every convention spells it
// differently - MINI_API_KEY, aws_secret_access_key, GITLAB_TOKEN.
var secretNameParts = []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "CREDENTIAL"}

// isSecretName is the redaction rule, split out so it can be argued with and tested.
func isSecretName(name string) bool {
	upper := strings.ToUpper(name)
	for _, part := range secretNameParts {
		if strings.Contains(upper, part) {
			return true
		}
	}
	return false
}

// miniEnvPrefix is the namespace mini's own settings occupy in the environment --
// MINI_API_KEY, MINI_MODEL_NAME, and whatever a user exports for a run.
const miniEnvPrefix = "MINI_"

// isMiniSetting reports an environment entry (a KEY=VALUE pair, or a bare name) that
// belongs to mini rather than to the shell it is being handed to.
//
// The rule is a prefix, and it is worth being blunt about what that does and does not
// do, because the difference is the whole design. It DOES mean a `MINI_` variable
// cannot reach a tool call by any route: not the interpreter's expansion, not a real
// child process (exec_unix.go:68 builds cmd.Env from the same list), and not a detached
// job, because every one of those paths is served by the single commandEnv below. It
// does NOT mean a command environment that has been made safe: an AWS_ACCESS_KEY_ID the
// human exported is still visible to the model, on purpose -- that variable is the
// user's declaration about their own machine, mini has no business deciding which of
// them the model may see, and the earlier leak was that a FILE nobody thought of as an
// interface was injecting them wholesale (docs/config-inventory.md §5, §9.5).
//
// It is also not the prompt's redaction, and the two must not be confused: isSecretName
// below guards the template path by matching credential-shaped substrings, which is the
// right heuristic for "do not print a secret into a prompt", and the wrong one for
// "which settings belong to mini" -- it would strip AWS_SECRET_ACCESS_KEY from a build
// that needs it, and pass MINI_MODEL_NAME through because nothing about that name reads
// as a secret. One question per function.
func isMiniSetting(entry string) bool {
	name, _, _ := strings.Cut(entry, "=")
	return strings.HasPrefix(name, miniEnvPrefix)
}

// EnvironMap returns the process environment as a map; later duplicates win,
// like dict(os.environ).
func EnvironMap() map[string]string {
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

func stringMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
