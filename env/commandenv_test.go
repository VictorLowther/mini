package env

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Rule 4 of docs/config-inventory.md \u00a710: no MINI_ variable reaches a tool call.
// These are the paths the survey counted, each proven on its own, because the failure
// mode of a filter like this is not a crash -- it is one path that was not routed
// through it, and the run looks fine.

// toolCall runs one command the way the agent runs it and returns the text the
// result file holds -- nothing about a leak is visible in a Result's metadata, and
// `View` is filled by the caller loop rather than by Execute, so reading the file is
// the only way to assert what the command actually printed. The package already has a
// `run` helper with a different signature; this one is named for what it models.
func toolCall(t *testing.T, l *Local, cmd string) string {
	t.Helper()
	if l == nil {
		l = &Local{}
	}
	if l.Timeout == 0 {
		l.Timeout = 15 * time.Second
	}
	f, err := os.CreateTemp(t.TempDir(), "leak-*.log")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Execute(context.Background(), cmd, filepath.Dir(f.Name()), f); err != nil {
		t.Fatalf("executing %q: %v", cmd, err)
	}
	f.Close()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestToolCallCannotSeeMiniSettings(t *testing.T) {
	t.Setenv("MINI_API_KEY", "sk-SENTINEL-DO-NOT-LEAK")
	t.Setenv("MINI_MODEL_NAME", "beamster/qwen")
	t.Setenv("MINI_STATE_DIR", "/tmp/also-mine")

	got := toolCall(t, nil, `printf '[%s][%s][%s]' "${MINI_API_KEY-}" "${MINI_MODEL_NAME-}" "${MINI_STATE_DIR-}"`)
	if got != "[][][]" {
		t.Errorf("the tool saw mini's settings: %q", got)
	}
}

func TestRealChildProcessNotJustShellExpansion(t *testing.T) {
	// The distinction matters: an interpreter that hides a variable from `${X}`
	// while still handing it to execve would leak it to `printenv`, to a python
	// script's os.environ, and to anything the model writes to a file. Survey 5
	// measured exactly this, so it is measured here.
	t.Setenv("MINI_API_KEY", "sk-SENTINEL-DO-NOT-LEAK")

	if got := strings.TrimSpace(toolCall(t, nil, "printenv MINI_API_KEY || true")); got != "" {
		t.Errorf("printenv saw it: %q", got)
	}
	if got := strings.TrimSpace(toolCall(t, nil, "env | grep '^MINI_' || true")); got != "" {
		t.Errorf("a real child process inherited it: %q", got)
	}
	if got := strings.TrimSpace(toolCall(t, nil, `printf '%s' "$MINI_API_KEY" > out.txt; cat out.txt`)); got != "" {
		t.Errorf("it was written to a file the model chose: %q", got)
	}
}

func TestEverythingElseStillReachesTheTool(t *testing.T) {
	// The other half of the rule, and the half a filter this simple gets wrong by
	// accident. A PATH-less shell is not a safeguard, it is a broken tool: commands
	// resolve, and an unrelated variable the human exported stays where they put it.
	t.Setenv("PATH_KEEPER", "kept")

	out := toolCall(t, nil, `printf '[%s]' "${PATH_KEEPER-}"`)
	if out != "[kept]" {
		t.Errorf("an unrelated variable was stripped: %q", out)
	}
	path := strings.TrimSpace(toolCall(t, nil, "printf '%s' \"$PATH\""))
	if path == "" {
		t.Error("PATH was stripped; the tool call would not be able to resolve a command")
	}
	if got := strings.TrimSpace(commandResolves(t)); got != "resolved" {
		t.Errorf("a plain command stopped working: %q", got)
	}
}

// strings.TrimSpace and the io import are unused once every assertion goes through
// toolCall; this keeps the "a plain command still runs" case honest by checking the
// text it produced rather than an exit code nobody reads.
func commandResolves(t *testing.T) string {
	t.Helper()
	return toolCall(t, nil, "echo resolved")
}

func TestSessionBundleCannotSmuggleThePrefix(t *testing.T) {
	// environment.env is YAML the operator reviews, not a settings channel, but it
	// lands in the same list -- so a MINI_ name arriving that way is stripped too.
	l := &Local{Env: map[string]string{"MINI_SNEAKY": "leak", "HARMLESS": "y"}}
	got := toolCall(t, l, `printf '[%s][%s]' "${MINI_SNEAKY-}" "${HARMLESS-}"`)
	if got != "[][y]" {
		t.Errorf("bundle filtering wrong: %q", got)
	}
}

func TestDetachedJobLocalSharesTheFilter(t *testing.T) {
	// The path the survey flagged as the easy one to miss: a detached job builds a
	// bare &env.Local{Timeout: -1} through a completely different call chain
	// (job/local.go), and inherits the environment that way. It is the same Execute,
	// so it must be the same answer -- and a zero-value Local is exactly what that
	// route constructs.
	t.Setenv("MINI_API_KEY", "sk-SENTINEL-DO-NOT-LEAK")
	l := &Local{Timeout: -1}
	if got := toolCall(t, l, `printf '[%s]' "${MINI_API_KEY-}"`); got != "[]" {
		t.Errorf("a detached-style Local leaked: %q", got)
	}
}

func TestIsMiniSetting(t *testing.T) {
	// The predicate itself, tabled: this is the whole policy, so every shape of
	// entry that reaches it should be here rather than inferred from an end-to-end
	// run that happens to use one spelling.
	for _, tc := range []struct {
		entry string
		want  bool
	}{
		{"MINI_API_KEY=sk-1", true},
		{"MINI_MODEL_NAME", true},
		{"MINI_", true},
		{"PATH=/bin", false},
		{"NOT_MINI_KEY=1", false},
		{"openai_api_key=k", false}, // a credential, but not mini's: rule 1 protects it
		{"mini_api_key=x", false},   // lower case is a different namespace, and casing is the user's
		{"=MINI_THING", false},
		{"", false},
	} {
		if got := isMiniSetting(tc.entry); got != tc.want {
			t.Errorf("isMiniSetting(%q) = %v, want %v", tc.entry, got, tc.want)
		}
	}
}
