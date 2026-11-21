// Package testenv makes a test binary's environment irrelevant.
//
// mini used to be configurable from three places at once -- the precedence ladder,
// the ambient process environment read inside model.NewSushi, and a global .env file
// that exported itself into that environment. The last two are gone, and this package
// is what proves they stayed gone: a test that passes only because the developer's
// shell exports MINI_MODEL_NAME is not testing mini, it is testing that machine. Four
// host tests did exactly that and reported green for weeks.
//
// Standard operation now sets no environment variables at all, so that is the pattern
// the tests are written against, and the guard belongs at the top of the process
// rather than in whichever test happened to remember.
package testenv

import "os"

// declaredVars are the environment variables mini reads as configuration. They are
// unset for the whole test binary by Scrub; a test that wants one sets it with
// t.Setenv, which restores it and makes the dependency visible in the test that has it.
//
// MINI_STATE_DIR, MINI_GLOBAL_CONFIG_DIR and HOME are NOT in this list: those are
// locations rather than settings, and SandboxState redirects them instead of clearing
// them, so a test that forgets to sandbox cannot write into the developer's store.
var declaredVars = []string{
	"MINI_MODEL_NAME",
	"MINI_BASE_URL",
	"MINI_API_KEY",
	"MINI_THINKING",
	"MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT",
	"MINI_CONFIGURED",
	"MINI_SILENT_STARTUP",
	"MINI_DEBUG_LAYOUT",
	"MINI_CONFIG_PATH",
	"MINI_CONFIG_DIR",
	"MINI_GLOBAL_CALL_LIMIT",
	"MINI_GLOBAL_COST_LIMIT",
}

// Scrub removes every declared variable from this process's environment and returns a
// function that puts them back. Call it from TestMain and run the cleanup after
// m.Run(), before os.Exit.
func Scrub() (cleanup func()) {
	restore := make([][2]string, 0, len(declaredVars))
	for _, name := range declaredVars {
		if v, ok := os.LookupEnv(name); ok {
			restore = append(restore, [2]string{name, v})
		}
		_ = os.Unsetenv(name)
	}
	return func() {
		for _, kv := range restore {
			_ = os.Setenv(kv[0], kv[1])
		}
	}
}
