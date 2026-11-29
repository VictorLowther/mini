package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
	"github.com/VictorLowther/mini/ui"
)

// windowRun builds the miniRun a desktop start leaves behind - no session, no
// model client, everything else - which is exactly the receiver the setup pane
// saves into. The first-run gate is left ARMED (no MINI_CONFIGURED, nothing
// naming a model) so that each of these tests also shows a window with no
// provider can end up with one.
func windowRun(t *testing.T) *miniRun {
	t.Helper()
	// A window opens the settings database, and that database is one file shared by
	// the whole machine -- so the first thing this does is refuse to open any other
	// one. TestMain redirects MINI_STATE_DIR for the binary, which means the check
	// cannot be "is the variable set" (it always is); the invariant that matters is
	// that the file being opened is under a temporary directory. That is the real
	// claim, it survives whatever else the process environment says, and one test
	// once put `http://elsewhere:9999` and a seeded api_key into the developer's
	// remembered provider by getting exactly this wrong.
	if store := config.SessionDB(); !insideTempDir(store) {
		t.Fatalf("windowRun would write the live settings store: %s", store)
	}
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
// every later session reads. It used to be a promise about a file -- "the same file
// the terminal wizard writes, because one configuration and two front ends is
// better than a program with two settings" -- and the promise is unchanged, only
// the place it is kept.
//
// Two places have to agree now instead of three: the store (what the next process
// and the next tab both read, through the settings tier) and the merged config the
// window keeps behind its mutex. The third party used to be this process's
// environment, which saveSetup wrote so the merge could see it; that export is what
// put a credential in every shell the model ran, and the tier replaced it.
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

	got, err := r.Store.AllSettings()
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"model.base_url":   base,
		"model.model_name": name,
		"model.api_key":    key,
	} {
		if got[key] != want {
			t.Errorf("%s = %q, want %q (all: %v)", key, got[key], want, got)
		}
	}

	// What the next tab in THIS window opens with, which is the half a file-based
	// test could never reach.
	m := model.NewSushi(sub(r.configs(), "model"))
	if m.BaseURL != base || m.Model != name || m.APIKey != key {
		t.Errorf("the window's config resolves to %s / %s with a key (%v), want %s / %s with the saved key",
			m.BaseURL, m.Model, m.APIKey != "", base, name)
	}
	if needsFirstTimeSetup(r.configs()) {
		t.Error("the gate still wants to ask after a provider was saved")
	}

	// The retired file is not written by anything, and creating it here would mean
	// two configurations again -- the exact thing this test's ancestor existed to
	// prevent, arriving from the other direction.
	if _, err := os.Stat(filepath.Join(cfgDir, ".env")); err == nil {
		t.Error("saveSetup wrote a global .env; the file is retired")
	}
	// And the credential does not sit in this process's environment, which is the
	// leak survey 5 measured and the reason the export had to go rather than merely
	// move. t.Setenv has not been used here, so anything in the environment came
	// from the code under test.
	if v := os.Getenv("MINI_API_KEY"); v != "" {
		t.Errorf("MINI_API_KEY=%q is in the process environment, where every tool call would find it", v)
	}
}

// TestSaveSetupLeavesTheDefaultEndpointUnwritten keeps the GUI's rule identical to
// the terminal wizard's: a default is not a preference. Freezing
// http://127.0.0.1:1234 into a row would pin this machine's loopback address as the
// answer for every later start, so a future change to model.DefaultBaseURL -- or a
// sushi that moves to another port on the same box -- would be silently ignored by
// a setting that only ever says what the human actually chose. The shipped
// mini.yaml carries the default now, which makes writing a row that repeats it
// doubly pointless: two copies of an answer, neither of them a preference.
func TestSaveSetupLeavesTheDefaultEndpointUnwritten(t *testing.T) {
	miniEnv(t)
	r := windowRun(t)

	if err := r.saveSetup(ui.SetupProvider{BaseURL: model.DefaultBaseURL, Model: "sushi/mimo"}); err != nil {
		t.Fatalf("saveSetup: %v", err)
	}
	got, err := r.Store.AllSettings()
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := got["model.base_url"]; ok {
		t.Errorf("model.base_url=%q was written for the default endpoint; the default must stay unfrozen", v)
	}
	if got["model.model_name"] != "sushi/mimo" {
		t.Errorf("model.model_name = %q, want sushi/mimo", got["model.model_name"])
	}
	if v, ok := got["model.api_key"]; ok {
		t.Errorf("model.api_key=%q written by a wizard that was given none", v)
	}
	// The endpoint no row names is still the endpoint the session uses, because the
	// shipped default answers it -- which is what makes not writing one safe.
	if m := model.NewSushi(sub(r.configs(), "model")); m.BaseURL != model.DefaultBaseURL {
		t.Errorf("the config resolves to %q, want the default %q", m.BaseURL, model.DefaultBaseURL)
	}
}

// TestSaveSetupBlankKeyClearsAnOldOne is the "this server takes no credential"
// branch, and the only test of the deletion path that saveSetup took over from the
// file's DeleteEnvValue.
func TestSaveSetupBlankKeyClearsAnOldOne(t *testing.T) {
	// miniEnv is not decoration here: this test seeds rows and then saves a
	// provider, so without it both land in the developer's real
	// ~/.mini/sessions.db -- which is exactly where `http://elsewhere:9999` and
	// `qwen3:32b` came from. The settings tier is a global store, and a test that
	// writes to a global has to move the global first.
	miniEnv(t)
	r := windowRun(t)

	// Seed the way a previous save would have, plus an unrelated row: clearing one
	// key must not disturb anything else remembered.
	if err := r.Store.SetSettingValues(map[string]string{
		"model.api_key":          "old",
		"model.reasoning_effort": "low",
	}); err != nil {
		t.Fatal(err)
	}
	if before, _ := r.Store.AllSettings(); before["model.api_key"] != "old" {
		t.Fatalf("the seed did not land: %v", before)
	}

	if err := r.saveSetup(ui.SetupProvider{BaseURL: "http://elsewhere:9999", Model: "qwen3:32b", APIKey: ""}); err != nil {
		t.Fatalf("saveSetup: %v", err)
	}
	got, err := r.Store.AllSettings()
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := got["model.api_key"]; ok {
		t.Errorf("model.api_key=%q is still remembered after saving a blank key", v)
	}
	if got["model.reasoning_effort"] != "low" {
		t.Errorf("clearing the key also cleared somebody else's setting: %v", got)
	}
	if got["model.model_name"] != "qwen3:32b" || got["model.base_url"] != "http://elsewhere:9999" {
		t.Errorf("the rest of the save did not happen: %v", got)
	}
	// The config this window now carries resolves to no key at all, which is what
	// "this server takes none" is supposed to mean for the next tab.
	if key := model.NewSushi(sub(r.configs(), "model")).APIKey; key != "" {
		t.Errorf("the merged config still carries a credential: %q", key)
	}

	// A key that is in the ENVIRONMENT is the harder case, and it is a security
	// guarantee rather than a precedence one. The declared tier outranks the store by
	// rule, so a leftover MINI_API_KEY would win -- and the human has just tested the
	// server without it. saveSetup unsets it for this process and does not persist
	// anything, because nothing writes MINI_API_KEY any more: the next process starts
	// from what the human really exported and no leftover from this one.
	t.Setenv("MINI_API_KEY", "old")
	if err := r.saveSetup(ui.SetupProvider{BaseURL: "http://elsewhere:9999", Model: "qwen3:32b"}); err != nil {
		t.Fatalf("saving blank a second time: %v", err)
	}
	if v := os.Getenv("MINI_API_KEY"); v != "" {
		t.Errorf("MINI_API_KEY=%q is still in this process's environment", v)
	}
	if key := model.NewSushi(sub(r.configs(), "model")).APIKey; key != "" {
		t.Errorf("the re-merged config still resolves a credential: %q", key)
	}
}

// TestDotEnvMigratesIntoTheSettingsTable is the retirement's other half: an install
// that configured itself through the old file has to open with the model it chose,
// not with a question nobody is owed.
func TestDotEnvMigratesIntoTheSettingsTable(t *testing.T) {
	cfgDir, _ := miniEnv(t)
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "MINI_MODEL_NAME='beamster/qwen'\nMINI_BASE_URL=http://sushi:1234\n" +
		"MINI_THINKING=low\nMINI_API_KEY=\nEDITOR=vim\n"
	if err := os.WriteFile(filepath.Join(cfgDir, ".env"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	r := windowRun(t)
	got, err := r.Store.AllSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got["model.model_name"] != "beamster/qwen" || got["model.base_url"] != "http://sushi:1234" ||
		got["model.reasoning_effort"] != "low" {
		t.Errorf("the file's settings did not migrate: %v", got)
	}
	// An empty value is not a setting, and a foreign variable is not mini's to
	// remember. Both must be left in the renamed file rather than promoted to rows.
	if _, ok := got["model.api_key"]; ok {
		t.Error("an empty MINI_API_KEY became a row")
	}
	if _, ok := got["EDITOR"]; ok {
		t.Error("a foreign variable was migrated as if it were a setting")
	}
	// The window opens already configured, which is the whole point.
	if needsFirstTimeSetup(r.configs()) {
		t.Error("a migrated install still wants to run the wizard")
	}
	if m := model.NewSushi(sub(r.configs(), "model")); m.Model != "beamster/qwen" || m.BaseURL != "http://sushi:1234" {
		t.Errorf("the config resolves to %q @ %q", m.Model, m.BaseURL)
	}
	// Retired, not deleted: the file is still there to be read by the person who
	// wrote it, under a name that says what happened.
	if _, err := os.Stat(filepath.Join(cfgDir, ".env")); err == nil {
		t.Error("the .env was left live after migration")
	}
	kept, err := os.ReadFile(filepath.Join(cfgDir, migratedDotEnvName))
	if err != nil {
		t.Fatalf("the retired file is gone entirely: %v", err)
	}
	if !strings.Contains(string(kept), "EDITOR=vim") {
		t.Errorf("the retired file lost the lines mini does not own:\n%s", kept)
	}
}

// TestMigrationDoesNotOverwriteAChosenSetting keeps the migration from turning into
// a rollback: the file is the older answer, so a row a human set through the pane
// wins even when the file disagrees.
func TestMigrationDoesNotOverwriteAChosenSetting(t *testing.T) {
	cfgDir, _ := miniEnv(t)
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, ".env"), []byte("MINI_MODEL_NAME=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := windowRun(t) // migrates on the way in
	if err := r.Store.SetSettingValues(map[string]string{"model.model_name": "chosen/pane"}); err != nil {
		t.Fatal(err)
	}
	// The first migration renamed the file away, so re-running it without a new
	// .env would never reach the "already remembered" branch. A newly written
	// file with the opposite answer is the case that would roll the pane back.
	if err := os.WriteFile(filepath.Join(cfgDir, ".env"), []byte("MINI_MODEL_NAME=from-new-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrateDotEnv(r.Store); err != nil {
		t.Fatal(err)
	}
	got, _ := r.Store.AllSettings()
	if got["model.model_name"] != "chosen/pane" {
		t.Errorf("model.model_name = %q, want the remembered choice to survive the migration", got["model.model_name"])
	}
}

// TestConcurrentFirstStartsShareStateDirAndKeepChosenSetting is finding 16's
// two-process race, driven by two goroutines with a barrier. The second start
// resolves its state directory only after the first has renamed .env, and both
// migrate against a store whose newer value must survive the older file.
func TestConcurrentFirstStartsShareStateDirAndKeepChosenSetting(t *testing.T) {
	cfgDir, _ := miniEnv(t)
	stateDir := filepath.Join(t.TempDir(), "from-dotenv")
	for _, dir := range []string{cfgDir, stateDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	envPath := filepath.Join(cfgDir, ".env")
	if err := os.WriteFile(envPath, []byte("MINI_STATE_DIR="+stateDir+"\nMINI_MODEL_NAME=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := session.Open(filepath.Join(stateDir, "sessions.db"), filepath.Join(stateDir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSettingValues(map[string]string{"model.model_name": "chosen/pane"}); err != nil {
		t.Fatal(err)
	}

	start, renamed := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	var dirs [2]string
	var errs [2]error
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if i == 0 {
				dirs[i] = dotEnvStateDir()
				errs[i] = migrateDotEnv(store)
				close(renamed)
				return
			}
			<-renamed // this start finds the file already renamed
			dirs[i] = dotEnvStateDir()
			errs[i] = migrateDotEnv(store)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range dirs {
		if errs[i] != nil {
			t.Errorf("start %d: migrateDotEnv: %v", i, errs[i])
		}
		if dirs[i] != stateDir {
			t.Errorf("start %d resolved state dir %q, want %q", i, dirs[i], stateDir)
		}
	}
	got, _, err := store.Setting("model.model_name")
	if err != nil || got != "chosen/pane" {
		t.Errorf("model.model_name = %q, %v; the newer pane value must survive both migrations", got, err)
	}
	claim := filepath.Join(cfgDir, dotEnvClaimName)
	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Errorf("the claim was not released: %v", err)
	}

	// A claim left by a start that died mid-move is recovered: backdate it,
	// write a fresh .env, and the next start still migrates without a rollback.
	if err := os.WriteFile(envPath, []byte("MINI_MODEL_NAME=from-new-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim, []byte("dead starter\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * migrationClaimAge)
	if err := os.Chtimes(claim, old, old); err != nil {
		t.Fatal(err)
	}
	if err := migrateDotEnv(store); err != nil {
		t.Fatalf("migration after a stale claim: %v", err)
	}
	got, _, _ = store.Setting("model.model_name")
	if got != "chosen/pane" {
		t.Errorf("model.model_name = %q after recovering a stale claim; want the pane's value", got)
	}
	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Errorf("the stale claim survived recovery: %v", err)
	}
}
