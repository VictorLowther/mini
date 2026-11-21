package main

import (
	"os"
	"testing"

	"github.com/VictorLowther/mini/internal/testenv"
)

// TestMain is the package-level guard for the two ways these tests can damage the
// machine they run on.
//
// State: the settings tier is one database shared by the whole install, and a test
// that opens it without redirecting first writes the developer's remembered provider.
// One did -- it seeded model.api_key and an endpoint into ~/.mini/sessions.db and
// migrated the real .env on the way. Redirecting HOME and both config/state
// directories once per binary makes that class of mistake survivable rather than
// discovered, and tests that assert on a specific path still call miniEnv(t), whose
// t.Setenv values win over what is set here.
//
// Configuration: MINI_ variables are scrubbed for the same reason. The env tier is
// real and tested, but a test earns that by setting the variable itself; inheriting it
// from a login shell means the suite measures the developer's checkout.
func TestMain(m *testing.M) {
	scrub := testenv.Scrub()
	_, unsandbox := testenv.SandboxState()
	code := m.Run()
	unsandbox()
	scrub()
	os.Exit(code)
}
