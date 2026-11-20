package session

import "testing"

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
