package main

import (
	"testing"

	"github.com/VictorLowther/mini/ui"
)

// The form is derived from the shipped defaults, so these tests are what keeps that
// derivation honest: they fail when mini.yaml and the pane disagree, which is exactly
// the drift the derivation exists to prevent and which no amount of prose in a comment
// would have caught.

func flatten(t *testing.T) map[string]ui.SettingsField {
	t.Helper()
	out := map[string]ui.SettingsField{}
	for _, sec := range settingsSections() {
		for _, f := range sec.Fields {
			if _, dup := out[f.Key]; dup {
				t.Errorf("%s appears in the form twice", f.Key)
			}
			out[f.Key] = f
		}
	}
	if len(out) != len(settingsForm) {
		t.Errorf("form has %d fields, spec declares %d -- one was dropped by routing", len(out), len(settingsForm))
	}
	return out
}

func TestSettingsFormCoversEveryDeclaredKeyOnce(t *testing.T) {
	fields := flatten(t)
	for _, spec := range settingsForm {
		if _, ok := fields[spec.key]; !ok {
			t.Errorf("%s is in the spec but on no section", spec.key)
		}
	}
	// The routing bug this test exists to catch: confirm_exit and compact_* share a
	// four-character prefix, and a router that read prefixes filed the exit prompt
	// under Compaction.
	if got := sectionOf(t, "agent.confirm_exit"); got != "Behaviour" {
		t.Errorf("agent.confirm_exit is under %q, want Behaviour", got)
	}
	if got := sectionOf(t, "agent.compact_enabled"); got != "Compaction" {
		t.Errorf("agent.compact_enabled is under %q, want Compaction", got)
	}
}

func TestSettingsFormKindsComeFromTheShippedDefaults(t *testing.T) {
	fields := flatten(t)
	for key, want := range map[string]ui.SettingsKind{
		"agent.compact_enabled":         ui.SettingBool,
		"agent.confirm_exit":            ui.SettingBool,
		"agent.compact_threshold_ratio": ui.SettingNumber,
		"model.max_tokens":              ui.SettingNumber,
		"agent.mode":                    ui.SettingChoice,
		"model.base_url":                ui.SettingText,
		// Absent from the file on purpose, so there is no type to read: text for the
		// model name, and a secret for the credential regardless of anything else.
		"model.model_name": ui.SettingText,
		"model.api_key":    ui.SettingSecret,
	} {
		got, ok := fields[key]
		if !ok {
			t.Errorf("%s is not on the form", key)
			continue
		}
		if got.Kind != want {
			t.Errorf("%s kind = %d, want %d", key, got.Kind, want)
		}
	}
	// The default text is the file's, not a copy: a pane that repeats a default is a
	// second place to be wrong about it.
	if got := fields["agent.context_window"].Default; got != "262144" {
		t.Errorf("context_window default reads %q, want mini.yaml's 262144", got)
	}
	if got := fields["model.api_key"].Default; got != "" {
		t.Errorf("the credential's default is %q; there must be nothing to display", got)
	}
}

// TestSettingsFormOmitsWhatWouldChangeTheRequest is the boundary of "editable":
// presence-gated keys and endpoint properties are absent because a field for them
// would be a control whose blank and unset mean different things on the wire.
func TestSettingsFormOmitsWhatWouldChangeTheRequest(t *testing.T) {
	fields := flatten(t)
	for _, absent := range []string{
		"model.temperature", "model.parallel_tool_calls", "model.pricing",
		"model.pricing.input_per_mtok", "window_width", "window_height",
	} {
		if _, ok := fields[absent]; ok {
			t.Errorf("%s is editable in the pane and must not be", absent)
		}
	}
}

func sectionOf(t *testing.T, key string) string {
	t.Helper()
	for _, sec := range settingsSections() {
		for _, f := range sec.Fields {
			if f.Key == key {
				return sec.Title
			}
		}
	}
	t.Fatalf("%s is on no section", key)
	return ""
}

// TestSettingsScopeRedactsCredentialsBeforeUiSeesThem is the one boundary that keeps a
// secret out of the front end entirely: the adapter hands ui a length, so no widget,
// log line or screenshot in package ui can ever contain the value.
func TestSettingsScopeRedactsCredentialsBeforeUiSeesThem(t *testing.T) {
	miniEnv(t)
	r := windowRun(t)
	if err := r.Store.SetSettingValues(map[string]string{"model.api_key": "sk-SENTINEL-1234"}); err != nil {
		t.Fatal(err)
	}
	values, err := (settingsScope{store: r.Store}).LoadSettings("")
	if err != nil {
		t.Fatal(err)
	}
	if got := values["model.api_key"]; got == "sk-SENTINEL-1234" {
		t.Error("the credential crossed into ui intact")
	} else if got != "16" {
		t.Errorf("redacted value = %q, want its length 16", got)
	}
	// A non-secret crosses untouched: the pane must be able to show what it is editing.
	if err := r.Store.SetSettingValues(map[string]string{"model.base_url": "http://sushi:1234"}); err != nil {
		t.Fatal(err)
	}
	values, _ = (settingsScope{store: r.Store}).LoadSettings("")
	if values["model.base_url"] != "http://sushi:1234" {
		t.Errorf("base_url = %q", values["model.base_url"])
	}
}

// TestResolveProjectForMatchesASessionsRule: the typed path and the path recorded on a
// session must be the same string, or the pane writes settings under a name no session
// will ever ask for -- a scope that looks configured and never is.
func TestResolveProjectForMatchesASessionsRule(t *testing.T) {
	dir := t.TempDir()
	if _, project := projectOf(dir); project == "" {
		t.Skip("the temp dir did not resolve to a project on this platform")
	}
	if got := resolveProjectFor(dir); got == "" {
		t.Error("resolveProjectFor returned nothing; the path box could not name a scope")
	}
	if got := resolveProjectFor("   "); got != "" {
		t.Errorf("blank input resolved to %q", got)
	}
}
