package host

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/VictorLowther/mini/internal/testenv"
)

// TestMain parks the global config directory in a temp dir for the whole package
// run. The state directory was already redirected per test by newProcess, but the
// *config* file was not, and one test writes it with os.WriteFile - which
// truncates. Pointed at the real $HOME, that deleted the developer's saved
// MINI_MODEL_NAME / MINI_BASE_URL / MINI_CONFIGURED on every `go test ./host/`,
// so the CLI forgot its configuration and re-ran the first-run wizard each start.
//
// This is the package-level guard rather than a per-test line, because the
// failure mode is invisible from inside the test: it passes either way, and the
// only symptom is someone else's editor session losing its settings.
//
// A test that needs to observe an unset config dir can still t.Setenv it;
// t.Setenv's value wins and is restored afterwards.
//
// It also scrubs the declared environment for the package: NewSushi no longer reads
// the process environment at all, but four of these tests assembled for weeks only
// because the developer's shell exported MINI_MODEL_NAME, and a suite that is green
// on one machine and red on another is not measuring the code.
func TestMain(m *testing.M) {
	defer testenv.Scrub()()
	// SandboxState, not just a config dir: Open now resolves skill roots against
	// HOME, and a host test that leaves HOME pointing at the developer's account
	// reads their real ~/.agents/skills into every catalog. The test passes either
	// way, which is exactly what makes it the wrong kind of green — the suite would
	// measure this machine instead of the code.
	root, cleanup := testenv.SandboxState()
	defer cleanup()
	if os.Getenv("MINI_GLOBAL_CONFIG_DIR") == "" {
		_ = os.Setenv("MINI_GLOBAL_CONFIG_DIR", filepath.Join(root, "config"))
	}
	code := m.Run()
	_ = os.RemoveAll(root)
	os.Exit(code)
}
