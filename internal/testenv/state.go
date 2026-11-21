package testenv

import (
	"os"
	"path/filepath"
)

// SandboxState redirects the places mini keeps state -- HOME, the session database and
// the retired global config directory -- into one temporary directory for the whole
// test binary, and returns the root plus a cleanup.
//
// This exists because a settings tier is a file shared by the machine. A test that
// opens the store without redirecting it first does not read a fixture, it writes the
// developer's remembered provider, and the damage is invisible until the next session
// starts with someone else's endpoint. One test did exactly that, and migrated the
// real .env into the real database on the way. Redirecting once per binary means the
// mistake is survivable; tests still call their own miniEnv when they need to assert
// on a specific path.
func SandboxState() (root string, cleanup func()) {
	dir, err := os.MkdirTemp("", "mini-testenv-")
	if err != nil {
		// No sandbox is worse than no test: fail here rather than let the suite
		// write somewhere it should not.
		panic("testenv: cannot create a sandbox: " + err.Error())
	}
	home := filepath.Join(dir, "home")
	state := filepath.Join(dir, "state")
	config := filepath.Join(dir, "config")
	for _, d := range []string{home, state, config} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			panic("testenv: cannot build the sandbox: " + err.Error())
		}
	}
	previous := map[string]string{}
	for _, name := range []string{"HOME", "MINI_STATE_DIR", "MINI_GLOBAL_CONFIG_DIR"} {
		if v, ok := os.LookupEnv(name); ok {
			previous[name] = v
		}
	}
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("MINI_STATE_DIR", state)
	_ = os.Setenv("MINI_GLOBAL_CONFIG_DIR", config)
	return dir, func() {
		for name, v := range previous {
			_ = os.Setenv(name, v)
		}
		for _, name := range []string{"HOME", "MINI_STATE_DIR", "MINI_GLOBAL_CONFIG_DIR"} {
			if _, had := previous[name]; !had {
				_ = os.Unsetenv(name)
			}
		}
		_ = os.RemoveAll(dir)
	}
}
