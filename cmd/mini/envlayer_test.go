package main

import (
	"testing"

	"github.com/VictorLowther/mini/config"

	"github.com/VictorLowther/mini/model"
)

// The env tier is what makes "flags > env > ... > shipped defaults" true rather
// than aspirational. Each test here is one pair of neighbours in that ladder.

func providerOf(t *testing.T, o *options) *model.Sushi {
	t.Helper()
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	return model.NewSushi(configSub(merged, "model"))
}

func configSub(m map[string]any, key string) map[string]any {
	if sub, ok := m[key].(map[string]any); ok {
		return sub
	}
	return map[string]any{}
}

func TestEnvBeatsTheShippedDefault(t *testing.T) {
	// The regression that started this: mini.yaml now ships a base_url, and an
	// env value read only as a `def` argument lost to it.
	t.Setenv("MINI_BASE_URL", "http://elsewhere:9999")
	t.Setenv("MINI_MODEL_NAME", "somewhere/model")
	s := providerOf(t, &options{})
	if s.BaseURL != "http://elsewhere:9999" {
		t.Errorf("base_url = %q, want the environment to beat the shipped default", s.BaseURL)
	}
	if s.Model != "somewhere/model" {
		t.Errorf("model = %q", s.Model)
	}
}

func TestFlagBeatsEnv(t *testing.T) {
	t.Setenv("MINI_BASE_URL", "http://from-env:1")
	t.Setenv("MINI_MODEL_NAME", "env/model")
	s := providerOf(t, &options{url: "http://from-flag:2", modelName: "flag/model"})
	if s.BaseURL != "http://from-flag:2" || s.Model != "flag/model" {
		t.Errorf("flags must outrank the environment, got %+v", s)
	}
}

func TestDashCBeatsEnv(t *testing.T) {
	// -c is a flag, so it sits above the env tier even though both are "declared".
	// This is the ordering a user would guess and the one the old scattered
	// fallbacks could not deliver.
	t.Setenv("MINI_MODEL_NAME", "env/model")
	o, err := parseFlags([]string{"-c", "model.model_name=spec/model"})
	if err != nil {
		t.Fatal(err)
	}
	if s := providerOf(t, o); s.Model != "spec/model" {
		t.Errorf("model = %q, want the -c spec to beat MINI_MODEL_NAME", s.Model)
	}
}

func TestEmptyEnvIsUnsetNotAMissingValue(t *testing.T) {
	// The distinction a GUI pane depends on: clearing a field must fall through to
	// the lower tiers, not pin an empty string over them.
	t.Setenv("MINI_MODEL_NAME", "")
	t.Setenv("MINI_BASE_URL", "   ")
	if s := providerOf(t, &options{}); s.BaseURL != model.DefaultBaseURL {
		t.Errorf("base_url = %q, want the shipped default to stand, got %q", s.BaseURL, s.BaseURL)
	}
}

func TestNonsenseEnvNumberIsUnset(t *testing.T) {
	// A retry budget of "soon" is not a budget of 0, which would mean "do not
	// retry at all". Unparseable means no opinion, the same rule the GC knobs use
	// for idle_days and for the same reason: the destructive reading of a typo is
	// the worse one.
	t.Setenv("MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT", "soon")
	merged, _, err := buildConfig(&options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 10 is what mini.yaml ships. The point is that a garbage value leaves the
	// lower tier standing rather than installing a 0, which would mean "retry not
	// at all" -- the destructive reading of a typo.
	if got := config.Int(configSub(merged, "model"), "retry_stop_after_attempt", -1); got != 10 {
		t.Errorf("retry_stop_after_attempt = %d, want the shipped default to stand", got)
	}
}
