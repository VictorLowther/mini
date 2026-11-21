package session

import "testing"

func TestProjectSettingsRoundTripAndScope(t *testing.T) {
	s, _ := openStore(t)

	// Absent is not an error and is not empty-by-accident: an unknown project simply
	// has no overrides.
	got, err := s.ProjectSettings("never-seen")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("unknown project has rows: %v", got)
	}

	if err := s.SetProjectSettingValues("checkout-a", map[string]string{
		"model.model_name":          "a/model",
		"agent.compact_keep_tokens": "20000",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectSettingValues("checkout-b", map[string]string{
		"model.model_name": "b/model",
	}); err != nil {
		t.Fatal(err)
	}

	a, err := s.ProjectSettings("checkout-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 2 || a["agent.compact_keep_tokens"] != "20000" {
		t.Errorf("checkout-a = %v", a)
	}
	b, _ := s.ProjectSettings("checkout-b")
	if len(b) != 1 {
		t.Errorf("settings leaked across projects: %v", b)
	}

	v, ok, err := s.ProjectSetting("checkout-a", "model.model_name")
	if err != nil || !ok || v != "a/model" {
		t.Errorf("ProjectSetting = %q, %v, %v", v, ok, err)
	}
	if _, ok, err := s.ProjectSetting("checkout-b", "agent.compact_keep_tokens"); err != nil || ok {
		t.Errorf("checkout-b inherited a key it never set: %v %v", ok, err)
	}

	// Overwrite in place, then forget one key and watch it fall back to nothing
	// rather than to the other project's value or the global row.
	if err := s.SetProjectSettingValues("checkout-a", map[string]string{"model.model_name": "a/model2"}); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := s.ProjectSetting("checkout-a", "model.model_name"); v != "a/model2" {
		t.Errorf("after update = %q", v)
	}
	if err := s.DeleteProjectSetting("checkout-a", "model.model_name"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ProjectSetting("checkout-a", "model.model_name"); ok {
		t.Error("the key survived its deletion")
	}
	if _, ok, _ := s.ProjectSetting("checkout-b", "model.model_name"); !ok {
		t.Error("deleting from one project removed the other's")
	}
	// Deleting a key that was never set is not an error to the store -- the caller
	// (`mini config unset`) is what decides whether to report it.
	if err := s.DeleteProjectSetting("checkout-a", "no.such.key"); err != nil {
		t.Errorf("deleting an absent key: %v", err)
	}
	// And an empty batch takes no lock at all.
	if err := s.SetProjectSettingValues("checkout-a", nil); err != nil {
		t.Errorf("empty batch: %v", err)
	}
}
