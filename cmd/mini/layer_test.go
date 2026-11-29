package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/model"
)

// The tiers are only real if their order is tested pairwise, because the whole
// value of merging them into one map is that no consumer can see where a value
// came from -- which is also what makes a wrong order invisible from the outside.

// fakeStore is a settings table with no project rows; projectFake has them.
type fakeStore map[string]string

func (f fakeStore) AllSettings() (map[string]string, error) { return f, nil }
func (f fakeStore) ProjectSettings(string) (map[string]string, error) {
	return map[string]string{}, nil
}

type projectFake struct {
	global   map[string]string
	projects map[string]map[string]string
}

func (p projectFake) AllSettings() (map[string]string, error) { return p.global, nil }
func (p projectFake) ProjectSettings(project string) (map[string]string, error) {
	return p.projects[project], nil
}

type brokenStore struct{}

func (brokenStore) AllSettings() (map[string]string, error) {
	return nil, errors.New("database is busy")
}
func (brokenStore) ProjectSettings(string) (map[string]string, error) {
	return nil, errors.New("database is busy")
}

func provider(t *testing.T, o *options, store settingsStore) *model.Sushi {
	t.Helper()
	merged, _, err := buildConfig(o, store)
	if err != nil {
		t.Fatal(err)
	}
	return model.NewSushi(sub(merged, "model"))
}

func TestStoredSettingBeatsTheShippedDefault(t *testing.T) {
	cleanDeclaredTier(t)
	// The tier this exists for: mini.yaml ships a base_url, and a remembered
	// setting has to be able to move it, because a setting nobody can override is
	// the write-only column survey 1 warned about.
	s := provider(t, &options{}, fakeStore{"model.base_url": "http://remembered:1"})
	if s.BaseURL != "http://remembered:1" {
		t.Errorf("base_url = %q, want the stored setting to beat the shipped default", s.BaseURL)
	}
}

func TestEnvBeatsStoredSetting(t *testing.T) {
	cleanDeclaredTier(t)
	t.Setenv("MINI_BASE_URL", "http://from-env:1")
	s := provider(t, &options{}, fakeStore{"model.base_url": "http://remembered:1"})
	if s.BaseURL != "http://from-env:1" {
		t.Errorf("base_url = %q, want the environment to beat the remembered setting", s.BaseURL)
	}
}

func TestDashCBeatsStoredSetting(t *testing.T) {
	o, err := parseFlags([]string{"-c", "model.base_url=http://from-spec:1"})
	if err != nil {
		t.Fatal(err)
	}
	if s := provider(t, o, fakeStore{"model.base_url": "http://remembered:1"}); s.BaseURL != "http://from-spec:1" {
		t.Errorf("base_url = %q, want -c to beat the remembered setting", s.BaseURL)
	}
}

func TestFlagBeatsStoredSetting(t *testing.T) {
	s := provider(t, &options{url: "http://from-flag:1"}, fakeStore{"model.base_url": "http://remembered:1"})
	if s.BaseURL != "http://from-flag:1" {
		t.Errorf("base_url = %q, want --url to beat the remembered setting", s.BaseURL)
	}
}

func TestTheWholeLadderInOneRun(t *testing.T) {
	cleanDeclaredTier(t)
	// defaults < stored < env < -c < flag, all five answering the same key at once.
	// Someone reordering the merge in buildConfig should not be able to leave this
	// green.
	t.Setenv("MINI_MODEL_NAME", "env/model")
	o, err := parseFlags([]string{"-c", "model.model_name=spec/model"})
	if err != nil {
		t.Fatal(err)
	}
	o.modelName = "flag/model"
	store := fakeStore{"model.model_name": "stored/model"}
	if s := provider(t, o, store); s.Model != "flag/model" {
		t.Errorf("model = %q, want the flag to win the whole ladder", s.Model)
	}
	// Drop the flag and each rung takes its turn.
	o.modelName = ""
	if s := provider(t, o, store); s.Model != "spec/model" {
		t.Errorf("model = %q, want -c next", s.Model)
	}
	o = &options{}
	if s := provider(t, o, store); s.Model != "env/model" {
		t.Errorf("model = %q, want the environment next", s.Model)
	}
	t.Setenv("MINI_MODEL_NAME", "")
	if s := provider(t, o, store); s.Model != "stored/model" {
		t.Errorf("model = %q, want the stored setting next", s.Model)
	}
	if s := provider(t, o, nil); s.Model != "" {
		t.Errorf("model = %q, want the shipped default last, which for model_name is absent", s.Model)
	}
}

func TestStoredValuesAreReadInTheTypeTheFileUses(t *testing.T) {
	cleanDeclaredTier(t)
	// The settings table holds text. Every accessor coerces it the way pydantic
	// did, so a stored "false" must switch a bool and a stored "12345" an int --
	// otherwise the tier works for strings only and fails for everything a pane
	// would actually toggle.
	store := fakeStore{
		"agent.mode":                    "yolo",
		"agent.compact_enabled":         "false",
		"agent.context_window":          "12345",
		"agent.compact_threshold_ratio": "0.5",
	}
	merged, _, err := buildConfig(&options{}, store)
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.ConfigFromMap(sub(merged, "agent"))
	if cfg.Mode.Get() != "yolo" || cfg.CompactEnabled || cfg.ContextWindow != 12345 || cfg.CompactThresholdRatio != 0.5 {
		t.Errorf("coercion lost: %+v", cfg)
	}
}

func TestUndottedRowsAreNotConfiguration(t *testing.T) {
	// `thinking_shown` and `gc.idle_days` are front-end and store state read
	// straight from the table. They must not leak into the config map, where a
	// same-named key would shadow nothing and confuse everything.
	merged, _, err := buildConfig(&options{}, fakeStore{"thinking_shown": "true", "gc.idle_days": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if config.Bool(merged, "thinking_shown", false) {
		t.Error("an undotted settings row leaked into the config map")
	}
}

func TestEmptyStoredSettingFallsThrough(t *testing.T) {
	cleanDeclaredTier(t)
	// A pane that clears a field must reveal the tier below it, not pin an empty
	// string over the default. This is the same rule the env tier follows, and the
	// reason they need to match is the os.Setenv the old wizard used: the two tiers
	// were the same mechanism wearing different names.
	merged, _, err := buildConfig(&options{}, fakeStore{"model.base_url": "   "})
	if err != nil {
		t.Fatal(err)
	}
	if got := str(sub(merged, "model"), "base_url"); got != model.DefaultBaseURL {
		t.Errorf("base_url = %q, want the shipped default to stand", got)
	}
}

func TestAStoreThatWillNotAnswerIsNotFatal(t *testing.T) {
	// A preference is a nicety. If the settings read fails, the run still gets its
	// defaults and starts -- the per-call timeout exists so this path can be taken
	// at all, and a tier that turned a busy database into a refused start would
	// hand back the failure the timeout was written to prevent.
	s := provider(t, &options{}, brokenStore{})
	if s.BaseURL != model.DefaultBaseURL {
		t.Errorf("base_url = %q, want the shipped default when the store is silent", s.BaseURL)
	}
}

// TestNamedConfigFileIsAttributedSeparately guards the honesty of the
// "source" log line. A bound that only exists because the user passed `-c
// ./mine.yaml` is a declared choice for that run, and reporting it as the shipped
// default would send whoever is debugging a concurrency limit to read the wrong
// file -- which is the only reason applyConcurrency still names its source at all.
func TestNamedConfigFileIsAttributedSeparately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mine.yaml")
	if err := os.WriteFile(path, []byte("model:\n  max_concurrent_requests: 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := parseFlags([]string{"-c", path})
	if err != nil {
		t.Fatal(err)
	}
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	modelCfg := sub(merged, "model")
	if got := config.Int(modelCfg, "max_concurrent_requests", 0); got != 7 {
		t.Fatalf("the named file did not layer over the defaults: %d", got)
	}
	// The prompts survive, which is what "layers" means: a three-line personal
	// config cannot delete the system configuration.
	if agent.ConfigFromMap(sub(merged, "agent")).SystemTemplate == "" {
		t.Error("naming a config file replaced the built-in defaults")
	}
	t.Cleanup(func() { model.DefaultGate.SetLimit(model.DefaultMaxConcurrentRequests) })
	applyConcurrency(o, nil, modelCfg)
	if got := model.DefaultGate.Limit(); got != 7 {
		t.Errorf("gate limit = %d, want 7 from the named file", got)
	}
	if got := concurrencySource(o, nil, 7); got != "named config file" {
		t.Errorf("source = %q, want the named file to claim its own value", got)
	}
	// And a file that does not carry the key is not credited with it.
	other := filepath.Join(t.TempDir(), "other.yaml")
	if err := os.WriteFile(other, []byte("agent:\n  mode: yolo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o2, _ := parseFlags([]string{"-c", other})
	if got := concurrencySource(o2, nil, model.DefaultMaxConcurrentRequests); got != "shipped default" {
		t.Errorf("source = %q, want the default when the named file is silent on this key", got)
	}
}

// The project tier, and the ordering that makes it worth having: a project may set
// the model its sessions default to, and may never overrule what the human typed
// this time.

// cleanDeclaredTier blanks the provider variables the ambient environment may be
// carrying. The machine this suite runs on exports MINI_MODEL_NAME in the shell, and
// the first version of the project tests came back with "beamster/qwen" where they
// expected a project value -- which was rule 1 working exactly as specified, against a
// test that had forgotten the operator is allowed to have opinions. Anything asserting
// the order of the tiers below the environment has to say so about the environment
// first.
func cleanDeclaredTier(t *testing.T) {
	t.Helper()
	for _, name := range []string{"MINI_MODEL_NAME", "MINI_BASE_URL", "MINI_API_KEY",
		"MINI_THINKING", "MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT"} {
		t.Setenv(name, "")
	}
}

func projectLayers(t *testing.T, store settingsStore, args ...string) *configLayers {
	t.Helper()
	o, err := parseFlags(args)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := resolveLayers(o, store)
	if err != nil {
		t.Fatal(err)
	}
	return layers
}

func baseURL(m map[string]any) string {
	return str(sub(m, "model"), "base_url")
}

func TestProjectBeatsGlobalAndDefaults(t *testing.T) {
	cleanDeclaredTier(t)
	store := projectFake{
		global: map[string]string{"model.base_url": "http://global:1"},
		projects: map[string]map[string]string{
			"checkout-a": {"model.base_url": "http://projA:1"},
		},
	}
	layers := projectLayers(t, store)
	if got := baseURL(layers.Merged()); got != "http://global:1" {
		t.Errorf("process config = %q, want the global setting", got)
	}
	if got := baseURL(layers.ForSession(store, "checkout-a")); got != "http://projA:1" {
		t.Errorf("session config = %q, want the project to beat the global setting", got)
	}
}

func TestAProjectWithNoSettingsIsNotASpecialCase(t *testing.T) {
	cleanDeclaredTier(t)
	// The common case, and the one that must be quiet: most projects have no rows,
	// and "empty" and "never heard of it" are the same answer.
	store := projectFake{global: map[string]string{"model.base_url": "http://global:1"}}
	layers := projectLayers(t, store)
	for _, project := range []string{"", "unseen-project"} {
		if got := baseURL(layers.ForSession(store, project)); got != "http://global:1" {
			t.Errorf("ForSession(%q) = %q, want the global setting", project, got)
		}
	}
}

func TestDeclaredTiersStillBeatTheProject(t *testing.T) {
	cleanDeclaredTier(t)
	store := projectFake{projects: map[string]map[string]string{
		"checkout-a": {"model.base_url": "http://projA:1"},
	}}
	// environment
	t.Setenv("MINI_BASE_URL", "http://from-env:1")
	if got := baseURL(projectLayers(t, store).ForSession(store, "checkout-a")); got != "http://from-env:1" {
		t.Errorf("env over project = %q", got)
	}
	t.Setenv("MINI_BASE_URL", "")
	// -c
	if got := baseURL(projectLayers(t, store, "-c", "model.base_url=http://from-spec:1").ForSession(store, "checkout-a")); got != "http://from-spec:1" {
		t.Errorf("-c over project = %q", got)
	}
	// flag
	if got := baseURL(projectLayers(t, store, "--url", "http://from-flag:1").ForSession(store, "checkout-a")); got != "http://from-flag:1" {
		t.Errorf("--url over project = %q", got)
	}
}

func TestProjectSettingsAreScopedToTheirProject(t *testing.T) {
	cleanDeclaredTier(t)
	store := projectFake{projects: map[string]map[string]string{
		"a": {"model.model_name": "a/model"},
		"b": {"model.model_name": "b/model"},
	}}
	layers := projectLayers(t, store)
	if got := str(sub(layers.ForSession(store, "a"), "model"), "model_name"); got != "a/model" {
		t.Errorf("project a sees %q", got)
	}
	if got := str(sub(layers.ForSession(store, "b"), "model"), "model_name"); got != "b/model" {
		t.Errorf("project b sees %q", got)
	}
}

func TestABusyStoreDoesNotStopAProjectTierBeingRead(t *testing.T) {
	// Same rule as the global tier: a preference layer must never be able to refuse
	// a start, and a session still gets its process configuration.
	layers := projectLayers(t, brokenStore{})
	if layers.Merged() == nil || layers.ForSession(brokenStore{}, "checkout-a") == nil {
		t.Error("a failing settings read collapsed the configuration")
	}
	if got := baseURL(layers.ForSession(brokenStore{}, "checkout-a")); got != model.DefaultBaseURL {
		t.Errorf("base_url = %q, want the shipped default", got)
	}
}

// TestSessionConfigAppliesProjectSettingsInARun drives the tier through a real
// buildRun rather than a hand-built layer, because the wiring is the part that can
// be wrong while every unit test stays green: buildConfig returns the merged process
// map, and a session opened from that map silently runs without its project.
func TestSessionConfigAppliesProjectSettingsInARun(t *testing.T) {
	cleanDeclaredTier(t)
	miniEnv(t)
	r := windowRun(t)

	workdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workdir, ".git"), []byte("gitdir: /nowhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, project := projectOf(workdir)
	if project == "" {
		t.Fatal("the fixture did not resolve to a project")
	}

	// A project with nothing remembered is not a special case, and the session and
	// process views agree.
	process := baseURL(r.configs())
	if got := baseURL(r.sessionConfig(project)); got != process {
		t.Errorf("empty project changed the session config: %q vs %q", got, process)
	}

	// The write path the settings editor will use.
	if err := r.Store.SetProjectSettingValues(project, map[string]string{
		"model.base_url": "http://per-project:1",
	}); err != nil {
		t.Fatal(err)
	}
	if got := baseURL(r.sessionConfig(project)); got != "http://per-project:1" {
		t.Errorf("session config = %q, want the project's endpoint", got)
	}
	// The process view stays clean: a project must not leak into the banner, the
	// first-run gate or the provider the setup pane shows when it opens from.
	if got := baseURL(r.configs()); got != process {
		t.Errorf("configs() = %q after a project write; the process tier moved", got)
	}
	// And a different project in the same run still sees nothing of this one's.
	if got := baseURL(r.sessionConfig("/some/other/checkout")); got != process {
		t.Errorf("another project inherited these settings: %q", got)
	}
	// Forgetting returns the session to the process answer, which is the only route
	// back -- unset on the global row would be the wrong button here.
	if err := r.Store.DeleteProjectSetting(project, "model.base_url"); err != nil {
		t.Fatal(err)
	}
	if got := baseURL(r.sessionConfig(project)); got != process {
		t.Errorf("after delete session config = %q, want %q", got, process)
	}
}
