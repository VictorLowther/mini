package env

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDefaultShellOptions is the contract behind every `bash` card: a command runs
// as if `set -e -o pipefail` and `shopt -s nullglob extglob globstar` had been run
// first (env/local.go, via interp.Params and interp.BashOpts).
//
// The last group matters as much as the first: errexit must stop a sequence without
// reaching into the condition contexts bash exempts, or this is a new language
// rather than a stricter default.
func TestDefaultShellOptions(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a/b"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"x.txt", "a/y.txt", "a/b/z.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := &Local{Timeout: 10 * time.Second, CWD: dir}
	cases := []struct {
		name, cmd, want string
		wantCode        int
	}{
		{"errexit stops the sequence", `false; echo never-ran`, "", 1},
		{
			// A grep that finds nothing is the ordinary case rather than an
			// error, and the follow-up is simply gone: the card is empty.
			"a miss stops what follows it", `grep nosuchthing x.txt; echo never-ran`, "", 1,
		},
		{"pipefail reports the failed stage", `false | true`, "", 1},
		{"nullglob drops an unmatched word", `echo nomatch*.zzz done`, "done\n", 0},
		{"globstar walks the tree", `echo **`, "a a/b a/b/z.txt a/y.txt x.txt\n", 0},
		// extglob is the partial one: mvdan/sh v3.14.1 matches ?() against paths
		// and @()/+()/!() inside [[ ]] and case, but not @()/+()/!() as a pathname
		// pattern, where bash would. Setting it still buys two things - without
		// the option those words are a hard interpreter error rather than a
		// literal, and pattern matching works.
		{"extglob is on for pattern matching", `[[ a/b == @(a)/* ]] && echo match || echo no`, "match\n", 0},
		{"extglob pathname patterns do not error", `echo @(a|nomatch)/y.txt`, "@(a|nomatch)/y.txt\n", 0},
		{"a condition still exempts", `if false; then :; fi; echo carried`, "carried\n", 0},
		{"an or-list still exempts", `false || echo carried`, "carried\n", 0},
		{"an and-list's left side still exempts",
			`cd nonexistent && echo carried; echo done`,
			"cd: no such file or directory: \"nonexistent\"\ndone\n", 0},
		{"negation still exempts", `! false; echo carried`, "carried\n", 0},
		{"a command can opt back out", `set +e; false; echo carried`, "carried\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, out := run(t, l, c.cmd, dir)
			if out != c.want || res.ReturnCode != c.wantCode {
				t.Errorf("Execute(%q) = rc %d %q, want rc %d %q (exc %q)",
					c.cmd, res.ReturnCode, out, c.wantCode, c.want, res.ExceptionInfo)
			}
		})
	}
}

// TestShellOptionsAreNotPrependedToTheCommand: the flags are set on the runner, not
// by rewriting the command string. The human approves and reads back exactly what
// the model wrote, and Steps is what a whitelist pattern matches - so a prepended
// `set -e` would put a builtin nobody asked for in front of both.
func TestShellOptionsAreNotPrependedToTheCommand(t *testing.T) {
	prog, err := Decompose("echo hi")
	if err != nil {
		t.Fatal(err)
	}
	if got := prog.Source(); got != "echo hi" {
		t.Errorf("Source() = %q, want the command as written", got)
	}
	steps, err := prog.Steps()
	if err != nil {
		t.Fatalf("Steps(): %v", err)
	}
	if len(steps) != 1 || steps[0].Text != "echo hi" {
		t.Fatalf("steps = %v, want the one command as written", steps)
	}
}
