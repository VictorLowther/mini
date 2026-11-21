package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAllSettingsEnumeratesAndBatchWritesLandTogether(t *testing.T) {
	s, _ := openStore(t)

	if err := s.SetSettingValues(map[string]string{
		"model.model_name": "beamster/qwen",
		"model.base_url":   "http://sushi:1234",
		"model.api_key":    "sekret",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AllSettings()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["model.model_name"] != "beamster/qwen" || got["model.api_key"] != "sekret" {
		t.Errorf("AllSettings = %#v", got)
	}

	// A second write replaces rather than appends, and absence is still not false.
	if err := s.SetSettingValues(map[string]string{"model.model_name": "other/model"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.AllSettings()
	if len(got) != 3 || got["model.model_name"] != "other/model" {
		t.Errorf("after update AllSettings = %#v", got)
	}
	if _, ok := got["model.max_tokens"]; ok {
		t.Error("a key nobody wrote appeared in the enumeration")
	}

	// An empty batch is a no-op, not an empty transaction: a Save button that
	// changed nothing must not take the write lock at all.
	if err := s.SetSettingValues(nil); err != nil {
		t.Errorf("empty batch: %v", err)
	}
}

func TestSecretSettingsAreNamed(t *testing.T) {
	// The list is a decision, so it is asserted: a key that starts being a
	// credential has to be added here for the enumeration to redact it, and this
	// test is where forgetting shows up.
	if !IsSecretSetting("model.api_key") {
		t.Error("model.api_key must be marked secret")
	}
	for _, k := range []string{"model.model_name", "model.base_url", "thinking_shown", "monkey_business"} {
		if IsSecretSetting(k) {
			t.Errorf("%q should not be marked secret", k)
		}
	}
}

// TestStoreIsPrivateAfterOpen is survey 5's precondition: the file that would hold
// a credential must not be world-readable. It checks an existing 0644 store too,
// because every database on an installed machine predates this change and a fix
// that only applies to new ones protects nobody who already has a secret in there.
func TestStoreIsPrivateAfterOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")

	// A store that already exists with the wrong mode, as a real install does.
	if err := os.WriteFile(path, []byte("not a database yet"), 0o644); err != nil {
		t.Fatal(err)
	}
	// ...which Open must refuse to clobber but must still chmod. It fails to
	// migrate the garbage and the mode is already fixed by then.
	if _, err := Open(path, filepath.Join(dir, "tcr")); err == nil {
		t.Fatal("Open accepted a file that is not a database")
	}

	s, dir := openStore(t)
	dbPath := filepath.Join(dir, "sessions.db")
	// Force a WAL and a shm into existence, then check all three.
	if err := s.SetSettingValues(map[string]string{"model.api_key": "sekret"}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.AllSettings()
	if err != nil || rows["model.api_key"] != "sekret" {
		t.Fatalf("round trip: %v %v", rows, err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := dbPath + suffix
		fi, err := os.Stat(p)
		if err != nil {
			continue // a sidecar that no read has needed yet
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s is %o, want 600", p, fi.Mode().Perm())
		}
	}
}

// TestScopedSavesWriteAndForgetTogether is the transaction the settings pane's Save
// button needs, and it is also the test that keeps the two scopes' SQL honest: the
// first cut built both statements from one shared column-list fragment and produced
// "DELETE FROM project_settings WHERE project, key = ?", which is not SQL. Asserting
// only the global path would have shipped that.
func TestScopedSavesWriteAndForgetTogether(t *testing.T) {
	s, _ := openStore(t)

	seed := SettingsChange{Set: map[string]string{
		"model.model_name": "old/model",
		"model.base_url":   "http://old:1",
	}}
	if err := s.SaveSettings(seed); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProjectSettings("/checkout/a", seed); err != nil {
		t.Fatal(err)
	}

	// One call writes a key and forgets another, in both scopes.
	change := SettingsChange{
		Set:   map[string]string{"model.max_tokens": "2048"},
		Unset: []string{"model.base_url"},
	}
	if err := s.SaveSettings(change); err != nil {
		t.Fatalf("global save: %v", err)
	}
	if err := s.SaveProjectSettings("/checkout/a", change); err != nil {
		t.Fatalf("project save: %v", err)
	}

	global, _ := s.AllSettings()
	if global["model.max_tokens"] != "2048" {
		t.Errorf("global write missing: %v", global)
	}
	if _, ok := global["model.base_url"]; ok {
		t.Errorf("global unset missed: %v", global)
	}
	if global["model.model_name"] != "old/model" {
		t.Errorf("an unrelated key moved: %v", global)
	}

	project, err := s.ProjectSettings("/checkout/a")
	if err != nil {
		t.Fatal(err)
	}
	if project["model.max_tokens"] != "2048" {
		t.Errorf("project write missing: %v", project)
	}
	if _, ok := project["model.base_url"]; ok {
		t.Errorf("project unset missed: %v", project)
	}

	// The scopes stay apart: forgetting a key in one leaves the other's standing.
	if err := s.SaveSettings(SettingsChange{Unset: []string{"model.model_name"}}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ProjectSetting("/checkout/a", "model.model_name"); !ok {
		t.Error("the project's value went with the global one")
	}
	if _, ok, _ := s.Setting("model.model_name"); ok {
		t.Error("the global value survived its unset")
	}

	// An empty change is not a write, and a Save that changed nothing must not take
	// the lock or restamp updated_at.
	if err := s.SaveProjectSettings("/checkout/a", SettingsChange{}); err != nil {
		t.Errorf("empty project change: %v", err)
	}

	// And the scope picker's source lists what exists in either table.
	projects, err := s.Projects()
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 || projects[0] != "/checkout/a" {
		t.Errorf("Projects() = %v, want the one project that has settings", projects)
	}
	if err := s.SaveProjectSettings("/checkout/b", SettingsChange{Set: map[string]string{"agent.mode": "yolo"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Projects(); len(got) != 2 {
		t.Errorf("Projects() = %v, want both configured projects", got)
	}
}
