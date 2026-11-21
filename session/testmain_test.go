package session

import (
	"os"
	"testing"

	"github.com/VictorLowther/mini/internal/testenv"
)

// TestMain makes the operator's environment irrelevant to this package's tests.
// Standard operation sets no MINI_ variables at all -- configuration comes from the
// ladder in cmd/mini, which a test drives explicitly -- so anything inherited from a
// login shell is either noise or, worse, the reason a fixture passes. The scrub runs
// once for the binary; a test that genuinely wants a variable sets it with t.Setenv
// and says so where a reader can see it.
func TestMain(m *testing.M) {
	cleanup := testenv.Scrub()
	code := m.Run()
	cleanup()
	os.Exit(code)
}
