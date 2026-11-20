package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/ui"
)

// windowRun builds the miniRun a desktop start leaves behind - no session, no
// model client, everything else - which is exactly the receiver the setup pane
// saves into. The first-run gate is left ARMED (no MINI_CONFIGURED, nothing
// naming a model) so that each of these tests also shows a window with no
// provider can end up with one.
func windowRun(t *testing.T) *miniRun {
	t.Helper()
	o, err := parseFlags(nil)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	r, err := buildRun(o, devNullStdin(t), io.Discard, ui.NewLogTarget(io.Discard), false)
	if err != nil {
		t.Fatalf("buildRun: %v", err)
	}
	t.Cleanup(r.closeStore)
	return r
}

// TestSaveSetupWritesWhatTheWizardProved is feature B's contract: the endpoint,
// key and model the pane tested against a live server become the configuration
// every later session reads, in the same file the terminal wizard writes. One
// configuration and two front ends - a provider saved by the GUI that `mini -t`
// ignored, or the reverse, would leave the program with two settings.
//
// Three places have to agree for that to be true: the file (the next process),
// this process's environment (what the merge reads from), and the merged config
// the window keeps behind its mutex (what the next tab opens with). Testing only
// the first is how a saved-but-unused provider happens.
func TestSaveSetupWritesWhatTheWizardProved(t *testing.T) {
	cfgDir, _ := miniEnv(t)
	r := windowRun(t)

	const (
		base = "http://elsewhere:9999"
		name = "qwen3:32b"
		key  = "sekret"
	)
	// ContextWindow travels because the pane shows it as part of the proof, and
	// is deliberately NOT saved: a session asks its server, and a second stored
	// answer would be the staler one.
	if err := r.saveSetup(ui.SetupProvider{BaseURL: base, APIKey: key, Model: name, ContextWindow: 131072}); err != nil {
		t.Fatalf("saveSetup: %v", err)
	}

	want := map[string]string{
		"MINI_BASE_URL":   base,
		"MINI_MODEL_NAME": name,
		"MINI_API_KEY":    key,
		"MINI_CONFIGURED": "true",
	}
	got := envFile(t)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("the env file says %s=%q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	// The file is the one and only global .env, in the temp config dir this test
	// pointed mini at - not a per-repo file, and not a path built by hand.
	path := filepath.Join(cfgDir, ".env")
	if config.GlobalConfigFile() != path {
		t.Fatalf("GlobalConfigFile = %q, want %q", config.GlobalConfigFile(), path)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("saveSetup wrote nothing at %s: %v", path, err)
	}
	// The number the probe learned is not saved, under any key: a session asks
	// its server when it opens, so a stored one would be a second answer to a
	// question with one - and the staler of the two.
	for k, v := range got {
		if v == "131072" {
			t.Errorf("the probed context window was frozen into the config as %s", k)
		}
	}

	for k, v := range want {
		if os.Getenv(k) != v {
			t.Errorf("this process still has %s=%q, want %q: the next tab would open against the old provider",
				k, os.Getenv(k), v)
		}
	}

	// And the live merged config resolves the same way a session's model client
	// will, through the constructor rather than by reading keys.
	m := model.NewSushi(config.Sub(r.configs(), "model"))
	if m.BaseURL != base || m.Model != name || m.APIKey != key {
		t.Errorf("the window's config resolves to %s / %s with a key (%v), want %s / %s with key %q",
			m.BaseURL, m.Model, m.APIKey != "", base, name, key)
	}
	if needsFirstTimeSetup(r.configs()) {
		t.Errorf("the gate still wants to ask: the sentinel the wizard answers with was not honoured")
	}
}

// TestSaveSetupLeavesTheDefaultEndpointUnwritten keeps the GUI's rule identical
// to the terminal wizard's: a default is not a preference. Freezing
// http://127.0.0.1:1234 into the file would pin this machine's loopback address
// as the answer for every later start, so a future change to
// model.DefaultBaseURL - or a sushi that moves to another port on the same box -
// would be silently ignored by a config that only ever says what the human
// actually chose.
func TestSaveSetupLeavesTheDefaultEndpointUnwritten(t *testing.T) {
	miniEnv(t)
	r := windowRun(t)

	if err := r.saveSetup(ui.SetupProvider{BaseURL: model.DefaultBaseURL, Model: "sushi/mimo"}); err != nil {
		t.Fatalf("saveSetup: %v", err)
	}
	got := envFile(t)
	if v, ok := got["MINI_BASE_URL"]; ok {
		t.Errorf("MINI_BASE_URL=%q was written for the default endpoint; the default must stay unfrozen", v)
	}
	if v := os.Getenv("MINI_BASE_URL"); v != "" {
		t.Errorf("MINI_BASE_URL=%q in this process's environment, want untouched: the same rule applies to the merge", v)
	}
	if got["MINI_MODEL_NAME"] != "sushi/mimo" {
		t.Errorf("MINI_MODEL_NAME = %q, want sushi/mimo", got["MINI_MODEL_NAME"])
	}
	if got["MINI_CONFIGURED"] != "true" {
		t.Errorf("MINI_CONFIGURED = %q, want true: the human answered the questions, whatever the answers were", got["MINI_CONFIGURED"])
	}
	// The endpoint the file does not name is still the endpoint the session uses.
	if m := model.NewSushi(config.Sub(r.configs(), "model")); m.BaseURL != model.DefaultBaseURL {
		t.Errorf("the config resolves to %q, want the default %q", m.BaseURL, model.DefaultBaseURL)
	}
	// No key was offered, so none may be left behind either.
	if v, ok := got["MINI_API_KEY"]; ok {
		t.Errorf("MINI_API_KEY=%q written by a wizard that was given none", v)
	}
}

// TestSaveSetupBlankKeyClearsAnOldOne is the DeleteEnvValue branch, and the only
// test for a credential that can be removed: the pane lets the human blank the
// key field to mean "this server takes none", and a save that left the previous
// key sitting in the file would have written a credential it never tested -
// which is also a key that keeps authenticating sessions long after somebody
// decided it should not.
func TestSaveSetupBlankKeyClearsAnOldOne(t *testing.T) {
	miniEnv(t)
	r := windowRun(t)

	path := config.GlobalConfigFile()
	if _, err := config.EnsureConfigDir(); err != nil {
		t.Fatalf("EnsureConfigDir: %v", err)
	}
	// Seed the file the way a previous save would have, and include an unrelated
	// line: DeleteEnvValue rewrites the file, so anything else in it - the
	// thinking level, a hand-written export - has to survive the surgery.
	for _, kv := range [][2]string{{"MINI_API_KEY", "old"}, {"MINI_THINKING", "low"}} {
		if err := config.SetEnvValue(path, kv[0], kv[1]); err != nil {
			t.Fatalf("seeding %s: %v", kv[0], err)
		}
	}
	if envFile(t)["MINI_API_KEY"] != "old" {
		t.Fatalf("the seed did not land in %s: %v", path, envFile(t))
	}

	if err := r.saveSetup(ui.SetupProvider{BaseURL: "http://elsewhere:9999", Model: "qwen3:32b", APIKey: ""}); err != nil {
		t.Fatalf("saveSetup: %v", err)
	}
	got := envFile(t)
	if v, ok := got["MINI_API_KEY"]; ok {
		t.Errorf("MINI_API_KEY=%q is still in the file after saving a blank key", v)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	if strings.Contains(string(raw), "MINI_API_KEY") {
		t.Errorf("the key line survived as text:\n%s", raw)
	}
	if got["MINI_THINKING"] != "low" {
		t.Errorf("clearing the key also cleared somebody else's setting: %v", got)
	}
	if got["MINI_MODEL_NAME"] != "qwen3:32b" || got["MINI_CONFIGURED"] != "true" {
		t.Errorf("the rest of the save did not happen: %v", got)
	}
	// The config this window now carries resolves to no key at all, which is
	// what "this server takes none" is supposed to mean for the next tab.
	if key := model.NewSushi(config.Sub(r.configs(), "model")).APIKey; key != "" {
		t.Errorf("the merged config still carries a credential: %q", key)
	}
	// The process is cleared as well as the file, and this is the half that a user
	// would actually feel: loadGlobalEnv exported the old key into the environment at
	// startup, NewSushi reads that as its fallback, and a save that only edited the
	// file would leave the next tab in this same window authenticating with a
	// credential the human had just said the server does not take.
	t.Setenv("MINI_API_KEY", "old")
	if err := r.saveSetup(ui.SetupProvider{BaseURL: "http://elsewhere:9999", Model: "qwen3:32b"}); err != nil {
		t.Fatalf("saving blank a second time: %v", err)
	}
	if v := os.Getenv("MINI_API_KEY"); v != "" {
		t.Errorf("MINI_API_KEY=%q is still in this process's environment", v)
	}
	if key := model.NewSushi(config.Sub(r.configs(), "model")).APIKey; key != "" {
		t.Errorf("the re-merged config still resolves a credential: %q", key)
	}
}
