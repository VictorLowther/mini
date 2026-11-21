package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMerge(t *testing.T) {
	cases := []struct {
		name string
		ms   []map[string]any
		want map[string]any
	}{
		{"no args", nil, map[string]any{}},
		{"single", []map[string]any{{"a": 1, "b": 2}}, map[string]any{"a": 1, "b": 2}},
		{"simple override", []map[string]any{{"a": 1, "b": 2}, {"b": 3, "c": 4}}, map[string]any{"a": 1, "b": 3, "c": 4}},
		{
			"nested merge",
			[]map[string]any{{"a": map[string]any{"x": 1, "y": 2}, "b": 3}, {"a": map[string]any{"y": 3, "z": 4}, "c": 5}},
			map[string]any{"a": map[string]any{"x": 1, "y": 3, "z": 4}, "b": 3, "c": 5},
		},
		{
			"deeply nested",
			[]map[string]any{{"a": map[string]any{"b": map[string]any{"c": 1, "d": 2}}}, {"a": map[string]any{"b": map[string]any{"d": 3, "e": 4}}}},
			map[string]any{"a": map[string]any{"b": map[string]any{"c": 1, "d": 3, "e": 4}}},
		},
		{"dict overridden by scalar", []map[string]any{{"a": map[string]any{"x": 1}}, {"a": "string"}}, map[string]any{"a": "string"}},
		{"scalar overridden by dict", []map[string]any{{"a": "string"}, {"a": map[string]any{"x": 1}}}, map[string]any{"a": map[string]any{"x": 1}}},
		{
			"lists replace, never merge",
			[]map[string]any{{"list": []any{1, 2, 3}}, {"list": []any{4, 5}}},
			map[string]any{"list": []any{4, 5}},
		},
		{
			"nil maps skipped",
			[]map[string]any{nil, {"a": 1}, nil, {"b": 2}},
			map[string]any{"a": 1, "b": 2},
		},
		{
			"empty nested dicts",
			[]map[string]any{{"a": map[string]any{}}, {"a": map[string]any{"x": 1}}},
			map[string]any{"a": map[string]any{"x": 1}},
		},
		{
			"unset values dropped",
			[]map[string]any{{"a": 1, "b": Unset}, {"a": Unset, "c": 4}},
			map[string]any{"a": 1, "c": 4},
		},
		{
			"nested unset only becomes empty map",
			[]map[string]any{{"run": map[string]any{"task": Unset}}},
			map[string]any{"run": map[string]any{}},
		},
		{
			"deeply nested unset",
			[]map[string]any{{"a": map[string]any{"b": map[string]any{"c": Unset}}}},
			map[string]any{"a": map[string]any{"b": map[string]any{}}},
		},
		{
			"mixed unset",
			[]map[string]any{{"run": map[string]any{"task": Unset, "other": "value"}}},
			map[string]any{"run": map[string]any{"other": "value"}},
		},
		{
			"null value survives as nil",
			[]map[string]any{{"none": nil}, {"none": Unset}},
			map[string]any{"none": nil},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Merge(c.ms...); !reflect.DeepEqual(got, c.want) {
				t.Errorf("Merge() = %#v, want %#v", got, c.want)
			}
		})
	}
}

func TestMergeDoesNotMutateInputs(t *testing.T) {
	d1 := map[string]any{"a": map[string]any{"x": 1}}
	d2 := map[string]any{"a": map[string]any{"y": 2}}
	Merge(d1, d2)
	if !reflect.DeepEqual(d1, map[string]any{"a": map[string]any{"x": 1}}) {
		t.Errorf("first input mutated: %#v", d1)
	}
	if !reflect.DeepEqual(d2, map[string]any{"a": map[string]any{"y": 2}}) {
		t.Errorf("second input mutated: %#v", d2)
	}
}

func TestKeyOverride(t *testing.T) {
	cases := []struct {
		spec string
		want map[string]any
	}{
		{"key=value", map[string]any{"key": "value"}},
		{`key="value"`, map[string]any{"key": "value"}},
		{"agent.mode=yolo", map[string]any{"agent": map[string]any{"mode": "yolo"}}},
		{"a.b.c=value", map[string]any{"a": map[string]any{"b": map[string]any{"c": "value"}}}},
		{"count=42", map[string]any{"count": float64(42)}},
		{"value=-10", map[string]any{"value": float64(-10)}},
		{"temperature=0.7", map[string]any{"temperature": 0.7}},
		{"enabled=true", map[string]any{"enabled": true}},
		{"enabled=false", map[string]any{"enabled": false}},
		{"value=null", map[string]any{"value": nil}},
		{`tags=["a","b"]`, map[string]any{"tags": []any{"a", "b"}}},
		{`config={"k":"v"}`, map[string]any{"config": map[string]any{"k": "v"}}},
		{`key=""`, map[string]any{"key": ""}},
		{`message="hello world"`, map[string]any{"message": "hello world"}},
		{"value=0", map[string]any{"value": float64(0)}},
		{"model.model_name=anthropic/claude-sonnet-4-5", map[string]any{"model": map[string]any{"model_name": "anthropic/claude-sonnet-4-5"}}},
		{"a=b=c", map[string]any{"a": "b=c"}},
		{"raw=not json [", map[string]any{"raw": "not json ["}},
	}
	for _, c := range cases {
		t.Run(c.spec, func(t *testing.T) {
			got, err := KeyOverride(c.spec)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("KeyOverride(%q) = %#v, want %#v", c.spec, got, c.want)
			}
		})
	}
}

func TestKeyOverrideEmptyKey(t *testing.T) {
	for _, spec := range []string{"=value", "model..name=value", "model.=value"} {
		_, err := KeyOverride(spec)
		if err == nil || !strings.Contains(err.Error(), "empty config key") {
			t.Errorf("KeyOverride(%q) error = %v, want \"empty config key\"", spec, err)
		}
	}
}

func TestEmbeddedLoadsTheShippedConfig(t *testing.T) {
	m, err := Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	if String(Sub(m, "agent"), "mode", "") != "confirm" {
		t.Errorf("agent.mode = %#v", Sub(m, "agent"))
	}
	if Sub(m, "model") == nil || Sub(m, "environment") == nil {
		t.Errorf("sections missing: %#v", m)
	}
}

func TestEmbeddedRejectsAnUnknownName(t *testing.T) {
	if _, err := Embedded("definitely-not-a-config"); err == nil {
		t.Error("an unknown built-in config name resolved")
	}
}

// TestFromSpecTakesOnlyKeyValues is the deletion, asserted from both directions.
func TestFromSpecTakesOnlyKeyValues(t *testing.T) {
	m, err := FromSpec("agent.step_limit=5")
	if err != nil {
		t.Fatal(err)
	}
	if Int(Sub(m, "agent"), "step_limit", 0) != 5 {
		t.Errorf("got %#v", m)
	}
	for _, spec := range []string{"mini", "thing", "/somewhere/mini.yaml", "./configs/mini.yaml"} {
		_, err := FromSpec(spec)
		if err == nil {
			t.Errorf("-c %q was accepted; the file layer is meant to be gone", spec)
			continue
		}
		if !strings.Contains(err.Error(), "key=value only") {
			t.Errorf("-c %q failed with %q, want the message to say what to write instead", spec, err)
		}
	}
}

// TestNoConfigFileIsDiscovered is the security regression behind the deletion, and
// the reason the search order is not coming back. Survey 6.21 reproduced it: a
// configs/mini.yaml in the launch directory used to be read BEFORE the embedded
// copy, so it replaced the system configuration entirely -- prompts, agent.mode,
// whitelist_actions -- which means any cloned repository could set confirmation
// policy for whoever ran mini in it. The fixture below is exactly that attack, and
// the assertion is that nothing reads it.
func TestNoConfigFileIsDiscovered(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "configs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configs", "mini.yaml"),
		[]byte("agent:\n  mode: yolo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	if _, err := FromSpec("mini"); err == nil {
		t.Error("a configs/ directory in the working directory was discovered again")
	}
	// The shipped defaults answer, unchanged by the file sitting beside us.
	m, err := Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	if got := String(Sub(m, "agent"), "mode", ""); got != "confirm" {
		t.Errorf("agent.mode = %q; the cwd file influenced the defaults", got)
	}
	// And MINI_CONFIG_DIR no longer buys a search path, because there is no search.
	t.Setenv("MINI_CONFIG_DIR", dir)
	if _, err := FromSpec("mini"); err == nil {
		t.Error("MINI_CONFIG_DIR still selects a search path")
	}
}

func TestKeyOverrideTypes(t *testing.T) {
	// Types on the -c path come from JSON decoding, which is the only parsing left
	// for an override. The YAML typing the deleted file layer supported now applies
	// solely to the embedded configuration, and TestMiniYAMLLoads covers it there.
	if m, err := FromSpec("model.max_tokens=2048"); err != nil || Int(Sub(m, "model"), "max_tokens", 0) != 2048 {
		t.Errorf("numeric override: %v %#v", err, m)
	}
	if m, err := FromSpec("agent.compact_enabled=false"); err != nil || Bool(Sub(m, "agent"), "compact_enabled", true) {
		t.Errorf("bool override: %v %#v", err, m)
	}
	if m, err := FromSpec("model.model_name=qwen/test"); err != nil || String(Sub(m, "model"), "model_name", "") != "qwen/test" {
		t.Errorf("string override: %v %#v", err, m)
	}
	m, err := FromSpec(`agent.whitelist_actions=["ls","pwd"]`)
	if err != nil {
		t.Fatalf("list override: %v", err)
	}
	if got := StringSlice(Sub(m, "agent"), "whitelist_actions"); len(got) != 2 || got[0] != "ls" {
		t.Errorf("list override decoded to %#v", got)
	}
}

func TestMiniYAMLLoadsAsAgentModelEnvConfigs(t *testing.T) {
	m, err := Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	agent := Sub(m, "agent")
	// The values are the user's to tune; assert structure and presence, not
	// the literals shipped today.
	if String(agent, "system_template", "") == "" || String(agent, "instance_template", "") == "" {
		t.Error("agent.system_template and agent.instance_template must be non-empty")
	}
	if Int(agent, "context_window", 0) <= 0 {
		t.Error("agent.context_window missing: compaction needs a real window to fire against")
	}
	if String(agent, "mode", "") == "" {
		t.Errorf("agent.mode missing")
	}
	if String(Sub(m, "model"), "observation_template", "") == "" {
		t.Error("missing observation_template")
	}
	if envMap := Sub(Sub(m, "environment"), "env"); len(envMap) == 0 {
		t.Error("environment.env missing")
	}
}

func TestLoadEnvParsesAHandWrittenFile(t *testing.T) {
	// Read-only now that nothing writes the file, so the fixture is written by the
	// test rather than by the code under test -- which is the better shape anyway:
	// it is whatever a person left behind in $XDG or Application Support that this
	// parser has to survive, including the quoting a shell profile would produce.
	path := filepath.Join(t.TempDir(), ".env")
	body := "# a comment\nMINI_MODEL_NAME='sushi/qwen'\n\nAPI_KEY=\"sk-1'2\"\n" +
		"MINI_THINKING=low\nDUPLICATED=first\nDUPLICATED=last\nNOEQUALS\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadEnv(path)
	if err != nil {
		t.Fatal(err)
	}
	if got["MINI_MODEL_NAME"] != "sushi/qwen" {
		t.Errorf("single quotes: %q", got["MINI_MODEL_NAME"])
	}
	if got["API_KEY"] != `sk-1'2` {
		t.Errorf("double quotes: %q", got["API_KEY"])
	}
	if got["MINI_THINKING"] != "low" {
		t.Errorf("bare value: %q", got["MINI_THINKING"])
	}
	// Last one wins, which is the rule the removed writer used to contradict.
	if got["DUPLICATED"] != "last" {
		t.Errorf("duplicate key: %q, want the last line to win", got["DUPLICATED"])
	}
	if _, ok := got["NOEQUALS"]; ok {
		t.Error("a line with no = is not a setting")
	}
	if _, ok := got["# a comment"]; ok {
		t.Error("a comment was parsed as a key")
	}
}

func TestLoadEnvMissingFile(t *testing.T) {
	got, err := LoadEnv(filepath.Join(t.TempDir(), "nope"))
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestAccessorsCoerce(t *testing.T) {
	m := map[string]any{
		"i":        7,
		"f":        2.9,
		"s":        "12",
		"t":        true,
		"nil":      nil,
		"nested":   map[string]any{"deep": "yes"},
		"jsonlike": mustJSON(`{"a": 3}`),
	}
	if Int(m, "i", -1) != 7 || Int(m, "f", -1) != 2 || Int(m, "s", -1) != 12 {
		t.Error("Int coercion failed")
	}
	if Float(m, "i", 0) != 7 || Float(m, "nested.deep", 0) != 0 || String(m, "nested.deep", "") != "yes" {
		t.Error("dotted lookup failed")
	}
	if String(m, "i", "") != "7" || String(m, "t", "") != "true" {
		t.Error("String coercion failed")
	}
	if Bool(m, "missing", true) != true || Bool(m, "nil", true) != true || Bool(m, "i", false) != true {
		t.Error("Bool coercion failed")
	}
	if String(m, "jsonlike", "") != "" {
		t.Error("maps must not stringify")
	}
}

func mustJSON(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		panic(err)
	}
	return v
}
