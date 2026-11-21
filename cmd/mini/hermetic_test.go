package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/model"
)

// insideTempDir reports whether a path is under this platform's temporary root,
// resolving symlinks the way the store does -- /var is a link to /private/var on
// macOS, and a check that ignored that would reject the very sandbox it means to
// accept, then fail every test in the package for the wrong reason.
func insideTempDir(path string) bool {
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		temp = os.TempDir()
	}
	got, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		// Not created yet, which is fine: compare the parent of the file.
		got = filepath.Clean(filepath.Dir(path))
	}
	return got == temp || strings.HasPrefix(got, temp+string(os.PathSeparator))
}

// TestEnvTierTrimsWhatItReads keeps the trimming rule that used to be asserted
// inside NewSushi, where the environment was read as a fallback. It belongs to the
// tier now, and it is not cosmetic: a value exported from `export MINI_API_KEY="key "`
// or pasted out of a README with a trailing space would otherwise become a credential
// with a space in it, and the resulting 401 has nothing to do with the mistake.
func TestEnvTierTrimsWhatItReads(t *testing.T) {
	cleanDeclaredTier(t)
	t.Setenv("MINI_API_KEY", "  sk-padded  ")
	t.Setenv("MINI_MODEL_NAME", "\tbeamster/padded\n")
	layer := envConfigLayer()
	model := sub(layer, "model")
	if got := str(model, "api_key"); got != "sk-padded" {
		t.Errorf("api_key = %q, want the surrounding whitespace gone", got)
	}
	if got := str(model, "model_name"); got != "beamster/padded" {
		t.Errorf("model_name = %q, want the tab and newline gone", got)
	}
}

// TestDeclaredTierIsInertWithoutVariables is the shape standard operation actually
// has: nothing exported, and the shipped defaults answer every provider question.
// TestMain scrubs the environment for the binary, so this asserts the common case
// rather than the developer's shell.
func TestDeclaredTierIsInertWithoutVariables(t *testing.T) {
	cleanDeclaredTier(t)
	if layer := envConfigLayer(); len(layer) != 0 {
		t.Errorf("the declared tier produced %#v with nothing exported", layer)
	}
	merged, _, err := buildConfig(&options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := str(sub(merged, "model"), "base_url"); got != model.DefaultBaseURL {
		t.Errorf("base_url = %q, want the shipped default", got)
	}
	// And the first-run gate is armed, because with no environment and no stored
	// row nothing names a model -- which is the state a fresh install must reach.
	if !needsFirstTimeSetup(merged) {
		t.Error("a bare process did not want to run setup; something is supplying a model")
	}
}
