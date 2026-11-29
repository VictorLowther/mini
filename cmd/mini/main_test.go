package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"uuid"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/host"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
	"github.com/VictorLowther/mini/ui"
)

func fixtureServer(t *testing.T, names ...string) *httptest.Server {
	t.Helper()
	return serveFixtures(t, nil, names...)
}

// serveFixtures is fixtureServer with an optional recorder: when roles is
// non-nil, every request's message roles are appended to it, so a test can
// assert what history a resumed run actually put on the wire.
func serveFixtures(t *testing.T, roles *[][]string, names ...string) *httptest.Server {
	t.Helper()
	var bodies [][]byte
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sushi", n))
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, b)
	}
	i := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if roles != nil {
			var req struct {
				Messages []struct {
					Role string `json:"role"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			got := make([]string, 0, len(req.Messages))
			for _, m := range req.Messages {
				got = append(got, m.Role)
			}
			*roles = append(*roles, got)
		}
		body := bodies[len(bodies)-1]
		if i < len(bodies) {
			body = bodies[i]
		}
		i++
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write(body)
	}))
}

func TestParseFlags(t *testing.T) {
	o, err := parseFlags([]string{
		"-t", "do the thing", "-y", "-m", "qwen", "--url", "http://h:1",
		"--max-tokens", "2048", "--thinking", "low",
		"-c", "mini", "-c", "agent.context_window=4",
		"-o", "/tmp/t.json", "--exit-immediately", "--print",
	})
	if err != nil {
		t.Fatal(err)
	}
	if o.task != "do the thing" || !o.yolo || o.modelName != "qwen" || o.url != "http://h:1" {
		t.Errorf("opts = %+v", o)
	}
	if o.maxTokens != 2048 || o.thinking != "low" || o.output != "/tmp/t.json" {
		t.Errorf("opts = %+v", o)
	}
	if !o.exitImmediately || !o.printMode {
		t.Errorf("bool flags = %+v", o)
	}
	if strings.Join(o.configSpecs, ",") != "mini,agent.context_window=4" {
		t.Errorf("configs = %v", o.configSpecs)
	}
}

func TestParseFlagsRejectsUnknown(t *testing.T) {
	if _, err := parseFlags([]string{"--nope"}); err == nil {
		t.Error("an unknown flag must fail")
	}
}

func TestBuildConfigWithoutSpecsUsesEmbeddedMini(t *testing.T) {
	t.Setenv("MINI_CONFIG_PATH", "")
	o, err := parseFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	merged, name, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if name != "mini" {
		t.Errorf("config name = %q", name)
	}
	cfg := agent.ConfigFromMap(sub(merged, "agent"))
	if cfg.Mode.Get() != "confirm" || cfg.ContextWindow != 262144 || cfg.SystemTemplate == "" {
		t.Errorf("agent config = %+v", cfg)
	}
	if config := sub(merged, "model"); config == nil {
		t.Error("model section missing")
	}
}

func TestBuildConfigSpecsOverlayTheDefault(t *testing.T) {
	// The opposite of what this test used to assert, and deliberately so: -c
	// used to *replace* the shipped defaults, which meant one key=value
	// discarded the whole embedded mini.yaml. The rule now is that the
	// embedded file is the source of defaults and is always the base layer
	// (docs/config-inventory.md §11.3), so an override changes one value and
	// leaves every other default standing.
	o, err := parseFlags([]string{"-c", "agent.context_window=7"})
	if err != nil {
		t.Fatal(err)
	}
	merged, name, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.ConfigFromMap(sub(merged, "agent"))
	if cfg.ContextWindow != 7 {
		t.Errorf("context_window = %d, want the override to win", cfg.ContextWindow)
	}
	if cfg.SystemTemplate == "" {
		t.Error("mini.yaml must have been merged in as the base layer")
	}
	// Untouched values still read as shipped, which is the point of layering.
	if cfg.Mode.Get() != "confirm" || !cfg.CompactEnabled {
		t.Errorf("untouched agent defaults drifted: %+v", cfg)
	}
	// A key=value is not the name of a configuration, so the display name
	// stays the one that actually names a file.
	if name != "mini" {
		t.Errorf("config name = %q, want \"mini\"", name)
	}
}

func TestBuildConfigSingleOverrideKeepsThePrompts(t *testing.T) {
	// The bug the overlay fixed, in the form it was hit: asking for one thing
	// and losing the system prompt, which arrives as a failure from
	// ConfigFromMap rather than as anything recognizable. This failed with
	// "the agent config needs system_template and instance_template" in a
	// live run, and the only reason nobody noticed is that README taught
	// everybody to write `-c mini.yaml` first.
	o, err := parseFlags([]string{"-c", "agent.mode=yolo"})
	if err != nil {
		t.Fatal(err)
	}
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.ConfigFromMap(sub(merged, "agent"))
	if cfg.Mode.Get() != "yolo" {
		t.Errorf("mode = %q, want yolo", cfg.Mode.Get())
	}
	if cfg.SystemTemplate == "" {
		t.Error("a lone -c must not discard the system prompt")
	}
}

func TestBuildConfigNamedSpecLayersOverTheDefaults(t *testing.T) {
	// Naming the built-in explicitly used to be NECESSARY, because any -c replaced
	// mini.yaml wholesale. It is now redundant -- the defaults are always the base
	// layer -- and it still works, which is the point: the recipe README taught is
	// harmless rather than an error, and the file form survives as long as the path
	// is one the user typed (config.FromSpec).
	o, err := parseFlags([]string{"-c", "mini", "-c", "agent.mode=yolo"})
	if err != nil {
		t.Fatal(err)
	}
	merged, name, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.ConfigFromMap(sub(merged, "agent"))
	if cfg.Mode.Get() != "yolo" || cfg.SystemTemplate == "" {
		t.Errorf("agent config = %+v", cfg)
	}
	if name != "mini" {
		t.Errorf("name = %q", name)
	}
}

func TestBuildConfigFromAnExplicitFile(t *testing.T) {
	// The other half of the same rule: a file on disk is configuration only when it
	// is named, and when named it layers over the defaults rather than replacing
	// them -- so a three-line personal config cannot delete the prompt templates.
	path := filepath.Join(t.TempDir(), "mine.yaml")
	if err := os.WriteFile(path, []byte("model:\n  max_tokens: 2048\n"), 0o644); err != nil {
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
	if got := config.Int(sub(merged, "model"), "max_tokens", 0); got != 2048 {
		t.Errorf("model.max_tokens = %d, want the named file's value", got)
	}
	if agent.ConfigFromMap(sub(merged, "agent")).SystemTemplate == "" {
		t.Error("naming a file discarded the built-in defaults; specs layer, they do not replace")
	}
}

func TestBuildConfigOverridesStillStack(t *testing.T) {
	// The surviving half of that recipe, and the behaviour that actually matters:
	// two key overrides stack in argv order over the built-in defaults.
	o, err := parseFlags([]string{"-c", "agent.context_window=32768", "-c", "agent.mode=yolo"})
	if err != nil {
		t.Fatal(err)
	}
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.ConfigFromMap(sub(merged, "agent"))
	if cfg.Mode.Get() != "yolo" || cfg.ContextWindow != 32768 || cfg.SystemTemplate == "" {
		t.Errorf("agent config = %+v", cfg)
	}
}

func TestBuildConfigCLIFlagsWin(t *testing.T) {
	o, err := parseFlags([]string{"-y", "-m", "chosen", "--url", "http://sushi:1234", "-t", "task text"})
	if err != nil {
		t.Fatal(err)
	}
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := agent.ConfigFromMap(sub(merged, "agent"))
	if cfg.Mode.Get() != "yolo" {
		t.Errorf("agent = %+v", cfg)
	}
	if str(sub(merged, "model"), "model_name") != "chosen" || str(sub(merged, "model"), "base_url") != "http://sushi:1234" {
		t.Errorf("model = %#v", sub(merged, "model"))
	}
	if str(sub(merged, "run"), "task") != "task text" {
		t.Errorf("run = %#v", sub(merged, "run"))
	}
}

func TestExitImmediatelySetsConfirmExitFalse(t *testing.T) {
	o, _ := parseFlags([]string{"--exit-immediately"})
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if agent.ConfigFromMap(sub(merged, "agent")).ConfirmExit {
		t.Error("--exit-immediately must disable the exit prompt")
	}
}

func TestExitCode(t *testing.T) {
	if got := exitCode(map[string]any{"exit_status": "Submitted"}, nil); got != 0 {
		t.Errorf("submitted exit code = %d", got)
	}
	if got := exitCode(map[string]any{"exit_status": "LimitsExceeded"}, nil); got != 1 {
		t.Errorf("limits exit code = %d", got)
	}
	if got := exitCode(nil, os.ErrClosed); got != 1 {
		t.Errorf("error exit code = %d", got)
	}
}

// TestProfileFlagsWritePprofFiles is the plan's CLI check for the
// investigation tooling: -cpuprofile and -memprofile must bracket the whole
// run and land as real pprof files (gzip-framed protobuf, what every pprof
// reader expects) whatever else the run does.
func TestProfileFlagsWritePprofFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MINI_STATE_DIR", t.TempDir())
	t.Setenv("MINI_GLOBAL_CONFIG_DIR", dir)
	t.Setenv("MINI_CONFIGURED", "true")
	t.Setenv("MINI_MODEL_NAME", "test-model")
	t.Setenv("MINI_SILENT_STARTUP", "1")
	srv := fixtureServer(t, "toolcall.sse", "submit.sse")
	defer srv.Close()

	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	stdout, err := os.CreateTemp(t.TempDir(), "mini-out")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()

	cpu := filepath.Join(dir, "cpu.pprof")
	heap := filepath.Join(dir, "heap.pprof")
	code := run([]string{"-p", "-y", "--exit-immediately", "-t", "profiled run",
		"--url", srv.URL, "-o", filepath.Join(dir, "traj.json"),
		"-cpuprofile", cpu, "-memprofile", heap}, devnull, stdout, os.Stderr)
	if code != 0 {
		t.Fatalf("exit code %d", code)
	}
	for _, path := range []string{cpu, heap} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		// The gzip frame is the only claim worth making without a decoder
		// import: content validation is pprof's own readers' job.
		if len(b) < 32 || b[0] != 0x1f || b[1] != 0x8b {
			t.Errorf("%s: %d bytes, magic %x: not a pprof profile", path, len(b), b[:min(2, len(b))])
		}
	}
}

// TestRunPrintModeEndToEnd is the plan's CLI check: --print, --yolo, a fake
// sushi, and a trajectory whose exit_status is Submitted.
func TestRunPrintModeEndToEnd(t *testing.T) {
	srv := fixtureServer(t, "toolcall.sse", "submit.sse")
	t.Cleanup(srv.Close)
	cfgDir := t.TempDir()
	t.Setenv("MINI_STATE_DIR", t.TempDir())
	t.Setenv("MINI_GLOBAL_CONFIG_DIR", cfgDir)
	t.Setenv("MINI_CONFIGURED", "true")
	t.Setenv("MINI_MODEL_NAME", "test-model")
	t.Setenv("MINI_SILENT_STARTUP", "1")
	out := filepath.Join(cfgDir, "out.traj.json")

	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	stdout, err := os.CreateTemp(t.TempDir(), "mini-out")
	if err != nil {
		t.Fatal(err)
	}
	code := run([]string{
		"-p", "-y",
		"-t", "run 'echo hi', verify, then submit",
		"--url", srv.URL,
		"-o", out,
		"--exit-immediately",
	}, devnull, stdout, os.Stderr)
	stdout.Close()
	if code != 0 {
		data, _ := os.ReadFile(stdout.Name())
		t.Fatalf("exit code %d, output:\n%s", code, data)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var traj struct {
		Info struct {
			ExitStatus string `json:"exit_status"`
			Submission string `json:"submission"`
			ModelStats struct {
				APICalls float64 `json:"api_calls"`
			} `json:"model_stats"`
			Config map[string]any `json:"config"`
		} `json:"info"`
		Messages         []map[string]any `json:"messages"`
		TrajectoryFormat string           `json:"trajectory_format"`
	}
	if err := json.Unmarshal(data, &traj); err != nil {
		t.Fatal(err)
	}
	if traj.Info.ExitStatus != "Submitted" || traj.Info.Submission != "Everything verified; the task is complete." {
		t.Errorf("info = %+v", traj.Info)
	}
	if traj.TrajectoryFormat != "mini-swe-agent-1.1" {
		t.Errorf("format = %s", traj.TrajectoryFormat)
	}
	// system, user, assistant, tool, assistant, exit: the completion turn
	// makes no tool call, so it has no observation.
	if len(traj.Messages) != 6 {
		t.Errorf("%d messages:\n%s", len(traj.Messages), string(data))
	}
	if traj.Info.ModelStats.APICalls != 2 {
		t.Errorf("api_calls = %v", traj.Info.ModelStats.APICalls)
	}
	for _, key := range []string{"agent", "agent_type", "model", "model_type", "environment", "environment_type"} {
		if _, ok := traj.Info.Config[key]; !ok {
			t.Errorf("info.config.%s missing", key)
		}
	}
	if traj.Info.Config["model_type"] != "mini/model.Sushi" {
		t.Errorf("model_type = %v", traj.Info.Config["model_type"])
	}
	// The tool message must be a real tool result for sushi's template.
	if traj.Messages[3]["role"] != "tool" || traj.Messages[3]["tool_call_id"] == nil {
		t.Errorf("tool message = %#v", traj.Messages[3])
	}
	// Reasoning round-trips: turn 1 streamed reasoning, so the second request's
	// history carries it (proved by the recorded stream containing it).
	if _, ok := traj.Messages[2]["reasoning_content"]; !ok {
		t.Errorf("assistant message lost reasoning_content: %#v", traj.Messages[2])
	}
}

// modelInfoFixtureServer is fixtureServer with a /v1/models answer, so a run
// can be pointed at a server that reports a context window (or one that does
// not, which is what fixtureServer's 404 already is).
func modelInfoFixtureServer(t *testing.T, modelInfo string, names ...string) *httptest.Server {
	t.Helper()
	var bodies [][]byte
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "sushi", n))
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, b)
	}
	i := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, modelInfo)
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		body := bodies[len(bodies)-1]
		if i < len(bodies) {
			body = bodies[i]
		}
		i++
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write(body)
	}))
}

// runToEndTraj runs --print to completion against srvURL and hands back the
// trajectory's info.config, where both halves of the context-window decision
// land: agent.context_window (what the loop compacted against) and
// model.context_window_source (who said so).
func runToEndTraj(t *testing.T, srvURL, out string, extraArgs ...string) map[string]any {
	t.Helper()
	t.Setenv("MINI_STATE_DIR", t.TempDir())
	t.Setenv("MINI_GLOBAL_CONFIG_DIR", t.TempDir())
	t.Setenv("MINI_CONFIGURED", "true")
	t.Setenv("MINI_MODEL_NAME", "test-model")
	t.Setenv("MINI_SILENT_STARTUP", "1")
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	stdout, err := os.CreateTemp(t.TempDir(), "mini-out")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	code := run(append([]string{
		"-p", "-y", "-m", "test-model", "--url", srvURL,
		"-t", "run 'echo hi', verify, then submit", "-o", out, "--exit-immediately",
	}, extraArgs...), devnull, stdout, os.Stderr)
	data, _ := os.ReadFile(out)
	if code != 0 {
		t.Fatalf("exit code %d, output:\n%s", code, data)
	}
	var traj struct {
		Info struct {
			Config map[string]any `json:"config"`
		} `json:"info"`
	}
	if err := json.Unmarshal(data, &traj); err != nil {
		t.Fatal(err)
	}
	return traj.Info.Config
}

func section(cfg map[string]any, name string) map[string]any {
	m, _ := cfg[name].(map[string]any)
	return m
}

// TestRunTakesTheContextWindowFromTheServer: the shipped config's
// context_window is a fallback, not the answer. A session running against a
// server serving 1M has to compact against 1M, or the trigger fires while the
// context still has three quarters of the window left.
func TestRunTakesTheContextWindowFromTheServer(t *testing.T) {
	srv := modelInfoFixtureServer(t,
		`{"object":"list","data":[{"id":"test-model","context_length":1048576,"loaded":true,"state":"ready"}]}`,
		"toolcall.sse", "submit.sse")
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "server.traj.json")
	cfg := runToEndTraj(t, srv.URL, out)

	if got := section(cfg, "agent")["context_window"]; got != float64(1048576) {
		t.Errorf("agent.context_window = %v, want the server's 1048576", got)
	}
	if got := section(cfg, "model")["context_window"]; got != float64(1048576) {
		t.Errorf("model.context_window = %v", got)
	}
	if got := section(cfg, "model")["context_window_source"]; got != model.ContextFromServer {
		t.Errorf("model.context_window_source = %v, want %q", got, model.ContextFromServer)
	}
}

// TestRunFallsBackToTheConfiguredWindow: the servers that answer /v1/models
// with nothing but ids are the OpenAI standard, not a bug - and a server that
// is not listening at all must not stop a run from starting either.
func TestRunFallsBackToTheConfiguredWindow(t *testing.T) {
	srv := fixtureServer(t, "toolcall.sse", "submit.sse") // 404s /v1/models
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "config.traj.json")
	cfg := runToEndTraj(t, srv.URL, out)

	want := agent.ConfigFromMap(nil).ContextWindow
	if want != 0 {
		t.Fatalf("the default local config is no longer 0; this test's premise moved (%d)", want)
	}
	// mini.yaml's own value, which the embedded config sets on purpose.
	if got := section(cfg, "agent")["context_window"]; got != float64(262144) {
		t.Errorf("agent.context_window = %v, want the configured 262144", got)
	}
	if got := section(cfg, "model")["context_window_source"]; got != model.ContextFromConfig {
		t.Errorf("model.context_window_source = %v, want %q", got, model.ContextFromConfig)
	}
}

// TestRunTakesAnExplicitlyConfiguredWindowOnlyWhenAsked: -c on the command
// line is the local fallback, and the server still outranks it - the operator
// who wants the config number wins by pointing at a server that does not say.
// TestServerWindowOutranksAConfiguredOverride: -c agent.context_window=... is
// the local fallback for a server that will not say, not a pin on the server's
// answer. The operator who wants a smaller working set uses
// compact_threshold_ratio, which keeps the trigger's relation to the real
// window honest.
func TestServerWindowOutranksAConfiguredOverride(t *testing.T) {
	srv := modelInfoFixtureServer(t,
		`{"object":"list","data":[{"id":"test-model","context_length":1048576}]}`,
		"toolcall.sse", "submit.sse")
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "override.traj.json")
	// No leading `-c mini`: the built-in defaults are the base layer now, and the
	// file/name spec forms are retired, so this is the only spelling left -- which is
	// also the one the test always meant.
	cfg := runToEndTraj(t, srv.URL, out, "-c", "agent.context_window=32768")

	if got := section(cfg, "agent")["context_window"]; got != float64(1048576) {
		t.Errorf("agent.context_window = %v, want the server's number to outrank the config", got)
	}
	if got := section(cfg, "model")["context_window_source"]; got != model.ContextFromServer {
		t.Errorf("model.context_window_source = %v, want %q", got, model.ContextFromServer)
	}
}

// TestConfigCommandsWriteTheStore replaces the test that asserted on the .env a
// `mini config set` wrote. The commands are the scriptable mirror of the pane, so
// they are asserted against the table the pane reads: same keys, same values, same
// precedence.
func TestConfigCommandsWriteTheStore(t *testing.T) {
	miniEnv(t)
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()

	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runConfigCommand(args, devnull, &out); err != nil {
			t.Fatalf("mini config %v: %v", args, err)
		}
		return out.String()
	}
	fails := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		err := runConfigCommand(args, devnull, &out)
		if err == nil {
			t.Fatalf("mini config %v succeeded, want an error", args)
		}
		return err.Error()
	}

	// The MINI_ spelling a decade of .env files taught people still works, and
	// lands on the dotted key the rest of the system uses.
	run("set", "MINI_MODEL_NAME", "qwen/test")
	if got := run("get", "model.model_name"); strings.TrimSpace(got) != "qwen/test" {
		t.Errorf("get model.model_name = %q", got)
	}
	run("set", "agent.compact_enabled", "false")
	if got := run("get", "agent.compact_enabled"); strings.TrimSpace(got) != "false" {
		t.Errorf("get agent.compact_enabled = %q", got)
	}

	// Validation happens on the way in, because a row that will not parse falls
	// back to its default silently and nobody would ever see the typo.
	if msg := fails("set", "agent.compact_enabled", "perhaps"); !strings.Contains(msg, "true or false") {
		t.Errorf("nonsense bool accepted: %q", msg)
	}
	if msg := fails("set", "agent.context_window", "wide"); !strings.Contains(msg, "whole number") {
		t.Errorf("nonsense int accepted: %q", msg)
	}
	// And the rejected write left nothing behind, rather than storing half.
	if got := run("get", "agent.compact_enabled"); strings.TrimSpace(got) != "false" {
		t.Errorf("a rejected write changed the row: %q", got)
	}
	if msg := fails("set", "undotted", "1"); !strings.Contains(msg, "dotted path") {
		t.Errorf("an unnameable key accepted: %q", msg)
	}

	// list covers everything remembered and does not print a credential. The
	// whole point of survey 6.15 was that this question could not be asked.
	run("set", "MINI_API_KEY", "sekret-value")
	all := run("list")
	for _, want := range []string{"model.model_name", "qwen/test", "agent.compact_enabled", "model.api_key"} {
		if !strings.Contains(all, want) {
			t.Errorf("list is missing %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "sekret-value") {
		t.Errorf("list printed a credential:\n%s", all)
	}
	if !strings.Contains(all, "(set, 12 characters)") {
		t.Errorf("list did not redact with its shape kept:\n%s", all)
	}

	// unset is the only route back to a shipped default, which is why it is a
	// command and not a manual SQL query (survey 6.16).
	run("unset", "agent.compact_enabled")
	fails("get", "agent.compact_enabled")
	if msg := fails("unset", "agent.compact_enabled"); msg == "" {
		t.Error("unsetting a key that is not there must say so")
	}

	if err := runConfigCommand([]string{"bogus"}, devnull, io.Discard); err == nil {
		t.Error("an unknown config command must fail")
	}
}

// TestConfigPathNamesTheStore is the one subcommand whose subject moved rather than
// vanished: the question it answers -- where is my state -- has a new answer, and a
// user told "the config file" and handed a database path is better served than one
// pointed at a file that no longer exists.
func TestConfigPathNamesTheStore(t *testing.T) {
	miniEnv(t)
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	var out bytes.Buffer
	if err := runConfigCommand([]string{"path"}, devnull, &out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != config.SessionDB() {
		t.Errorf("path = %q, want %q", out.String(), config.SessionDB())
	}
}

func TestConfigPathNoLongerSelectsAnything(t *testing.T) {
	// MINI_CONFIG_PATH and MINI_CONFIG_DIR are retired with the file layer
	// (docs/config-inventory.md 11.1). Setting them must be inert rather than
	// silently re-pointing the defaults at somebody's checkout -- the same reason
	// the search order went: a default that changes with the environment is not a
	// default.
	t.Setenv("MINI_CONFIG_PATH", "/somewhere/mini.yaml")
	t.Setenv("MINI_CONFIG_DIR", "/somewhere/else")
	merged, name, err := buildConfig(&options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if name != "mini" {
		t.Errorf("config name = %q, want the one built-in configuration", name)
	}
	if got := str(sub(merged, "agent"), "mode"); got != "confirm" {
		t.Errorf("agent.mode = %q; an environment variable influenced the defaults", got)
	}
}

func TestModelDefaultBaseURL(t *testing.T) {
	if model.DefaultBaseURL != "http://127.0.0.1:1234" {
		t.Errorf("sushi runs on 1234 here, got %s", model.DefaultBaseURL)
	}
}

func sub(m map[string]any, key string) map[string]any {
	if v, ok := m[key].(map[string]any); ok {
		return v
	}
	return nil
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// TestApplyConcurrencyChain covers the knob's precedence: default, then the
// stored preference a UI writes, then an explicit config value for this run.
// It restores the shared DefaultGate afterwards because the bound is
// process-wide state and no other test should inherit this one's opinion.
func TestApplyConcurrencyChain(t *testing.T) {
	t.Cleanup(func() { model.DefaultGate.SetLimit(model.DefaultMaxConcurrentRequests) })

	dir := t.TempDir()
	store, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// The chain runs through the real resolver now. Handing applyConcurrency a
	// literal map used to be the only way to test it, because the bespoke
	// stored-then-config ladder lived inside that function -- which is also why the
	// ladder was easy to get wrong and hard to see: it was a second precedence
	// order, parallel to the one buildConfig was building. So each rung below is a
	// buildConfig call, and the tier that answers is the tier the run answers with.
	resolve := func(t *testing.T, args ...string) {
		t.Helper()
		o, err := parseFlags(args)
		if err != nil {
			t.Fatal(err)
		}
		merged, _, err := buildConfig(o, store)
		if err != nil {
			t.Fatal(err)
		}
		applyConcurrency(o, store, sub(merged, "model"))
	}

	// 1. Nobody has said anything: the shipped default, and nothing written.
	resolve(t)
	if got := model.DefaultGate.Limit(); got != model.DefaultMaxConcurrentRequests {
		t.Errorf("default limit = %d, want %d", got, model.DefaultMaxConcurrentRequests)
	}
	if _, ok, _ := store.Setting(settingMaxConcurrentRequests); ok {
		t.Error("a default got stored; a preference nobody expressed must stay absent")
	}

	// 2. The stored preference wins over the shipped default. This is the pair the
	//    old \u00a71 corollary was about, and it only works because the ladder puts the
	//    embedded file last.
	if err := store.SetSettingValues(map[string]string{settingMaxConcurrentRequests: "2"}); err != nil {
		t.Fatal(err)
	}
	resolve(t)
	if got := model.DefaultGate.Limit(); got != 2 {
		t.Errorf("limit from the stored setting = %d, want 2", got)
	}

	// 3. And a -c spec wins over the stored preference: a script that asks for one
	//    request at a time means it for this run.
	resolve(t, "-c", "model.max_concurrent_requests=1")
	if got := model.DefaultGate.Limit(); got != 1 {
		t.Errorf("limit from the spec = %d, want 1", got)
	}

	// 4. Garbage in the settings row is not an opinion, and it must not crash a
	//    startup or wedge the gate at zero. The stored value reaches the map as
	//    text, so config.Int falls back to the shipped default for "lots" -- and
	//    the explicit guard catches the case where the fallback is itself a zero.
	for _, nonsense := range []string{"lots", "0", "-3"} {
		if err := store.SetSettingValues(map[string]string{settingMaxConcurrentRequests: nonsense}); err != nil {
			t.Fatal(err)
		}
		resolve(t)
		if got := model.DefaultGate.Limit(); got < 1 {
			t.Errorf("stored %q produced limit %d; the gate must never be closed", nonsense, got)
		}
	}

	// 5. The attribution the log line carries has to be right, or the whole
	//    function is a mystery generator: "why is the bound 1" is answered from the
	//    log, and a wrong source is worse than none.
	if err := store.SetSettingValues(map[string]string{settingMaxConcurrentRequests: "3"}); err != nil {
		t.Fatal(err)
	}
	o, _ := parseFlags(nil)
	merged, _, err := buildConfig(o, store)
	if err != nil {
		t.Fatal(err)
	}
	// First that the tier delivered the row at all -- the dotted key is what makes
	// settingsConfigLayer pick it up, and the name change in this commit is exactly
	// the kind of thing that silently turns a setting into an undotted no-op.
	if got := config.Int(sub(merged, "model"), "max_concurrent_requests", -1); got != 3 {
		t.Errorf("the stored setting reached the merged map as %d, want 3", got)
	}
	if got := concurrencySource(o, store, 3); got != "stored setting" {
		t.Errorf("source = %q, want the stored setting to claim its own value", got)
	}
	specs, _ := parseFlags([]string{"-c", "model.max_concurrent_requests=1"})
	if got := concurrencySource(specs, store, 1); got != "command-line spec" {
		t.Errorf("source = %q, want the spec to outrank the setting in the log too", got)
	}
	if got := concurrencySource(o, store, model.DefaultMaxConcurrentRequests); got != "shipped default" {
		t.Errorf("source = %q, want the default when neither tier answered", got)
	}
}

// The first-run wizard used to be gated on two environment variables read before
// the config was merged, so a saved config that names a model and a server asked
// for them again on every start - the very config it was about to use.
// needsFirstTimeSetup now asks the question the way the model client resolves it.
func TestNeedsFirstTimeSetup(t *testing.T) {
	t.Setenv("MINI_CONFIGURED", "")
	t.Setenv("MINI_MODEL_NAME", "")

	named := map[string]any{"model": map[string]any{
		"model_name": "sushi/mimo",
		"base_url":   "http://127.0.0.1:1234",
	}}
	unnamed := map[string]any{"model": map[string]any{"base_url": "http://127.0.0.1:1234"}}

	if needsFirstTimeSetup(named) {
		t.Error("ran setup despite a saved config that names the model")
	}
	if !needsFirstTimeSetup(unnamed) {
		t.Error("nothing names a model and setup was skipped")
	}

	// The environment naming a model has to be tested the way a run resolves it.
	// needsFirstTimeSetup receives a RESOLVED map, and resolution is where the env
	// tier lives (cmd/mini/envlayer.go); handing it a literal map that omits the
	// model and expecting the shell to fill the gap was asserting the old second
	// channel inside NewSushi, not the behaviour anyone depends on.
	t.Setenv("MINI_MODEL_NAME", "sushi/mimo")
	envNamed, _, err := buildConfig(&options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if needsFirstTimeSetup(envNamed) {
		t.Error("the environment names the model and setup still ran")
	}
	// The earlier assertion on `unnamed` is the converse, and it still holds with the
	// variable set: a literal map that names nothing asks, because the environment
	// enters through resolution and not through the client.
	if !needsFirstTimeSetup(unnamed) {
		t.Error("a literal map picked up the environment from below the ladder")
	}

	// The wizard lets every field be left blank on purpose, so completing it is
	// itself an answer: "stop asking", even with no model resolved.
	t.Setenv("MINI_MODEL_NAME", "")
	t.Setenv("MINI_CONFIGURED", "true")
	if needsFirstTimeSetup(unnamed) {
		t.Error("a completed wizard was ignored")
	}
}

// TestRestorePlanSkipsWhatTheWindowAlreadyHolds is the restore's policy on its own,
// with no store, server or canvas: a displayed session needs a tab unless something
// in this process is already driving it, because host refuses a second handle on one
// id rather than let a session be reaped twice and its jobs never swept.
func TestRestorePlanSkipsWhatTheWindowAlreadyHolds(t *testing.T) {
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mk := func(title string) session.Row {
		r := session.Row{ID: uuid.NewV7(), Title: title, Project: "/p", Kind: "top"}
		sess, err := st.Create(r)
		if err != nil {
			t.Fatal(err)
		}
		return sess.Row
	}
	primary := mk("the one the CLI opened")
	gone := mk("closed last time")
	child := mk("a helper that was open too")
	rows := []session.Row{primary, gone, child}

	plan := restorePlan(rows, primary.ID.String(), func(id uuid.UUID) bool { return id == child.ID })
	if len(plan) != 1 || plan[0].ID != gone.ID {
		t.Errorf("restore plan = %+v, want just %q", plan, gone.Title)
	}
	// Order is the strip's, because the point of restoring is that the window
	// comes back the way it was left.
	plan = restorePlan([]session.Row{gone, child}, "", nil)
	if len(plan) != 2 || plan[0].ID != gone.ID || plan[1].ID != child.ID {
		t.Errorf("restore plan lost the strip order: %+v", plan)
	}
	// And a session that was still displayed when the process died comes back
	// whatever its exit state - the row the plan is built from is selected by the
	// store for exactly that reason.
	if empty := restorePlan(nil, "", nil); len(empty) != 0 {
		t.Errorf("restore plan on nothing displayed = %+v, want empty", empty)
	}
}

// TestSessionGUICarriesWhatATabMustReplay pins the line that connects a resumed
// conversation to the window showing it. host loads the stored turns into the loop
// for every session it resumes - `mini -r`, the picker, the restore - and sessionGUI
// is how each of them reaches a tab. It used to carry the model and the identity but
// not the history, so only the CLI's own first session drew its transcript and every
// reopened or restored tab opened blank over a conversation the model could already
// see.
func TestSessionGUICarriesWhatATabMustReplay(t *testing.T) {
	msgs := []model.Message{
		{"role": "user", "content": "the task", "extra": map[string]any{"turn": int64(1)}},
		{"role": "assistant", "content": "the work it did", "extra": map[string]any{"cost": 1.0}},
	}
	hs := &host.Session{ID: uuid.NewV7(), ResumeMsgs: msgs, ResumeNote: "resumed session (2 turns)"}

	o := sessionGUI(hs, "mini")
	if len(o.Resume) != len(msgs) {
		t.Errorf("GUIOptions.Resume carried %d turns, want the stored %d", len(o.Resume), len(msgs))
	}
	if o.ResumeNote == "" {
		t.Error("the note naming the session that was loaded was dropped")
	}
	// A session with nothing to replay must say so by carrying nothing, rather
	// than showing whatever the process happened to resume last.
	if fresh := sessionGUI(&host.Session{ID: uuid.NewV7()}, "mini"); len(fresh.Resume) != 0 {
		t.Errorf("a new session arrived with %d turns to replay", len(fresh.Resume))
	}
}

// TestReopenCandidatesAreTopLevelAndTreeFresh is the picker's list at the source:
// rows for the conversations a human goes looking for and none for the helpers they
// made - a child is restored with its parent, not chosen beside it - and each row
// stamped with when its tree last moved rather than when its own row was written.
//
// The second half is the one that decides whether the list is usable: two attempts at
// the same task in the same checkout are chosen by recency, and the attempt that
// delegated the work an hour ago is the more recent one, whatever its own row says.
func TestReopenCandidatesAreTopLevelAndTreeFresh(t *testing.T) {
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	old := int64(1_700_000_000_000)
	parent, err := st.Create(session.Row{ID: uuid.NewV7(), Workdir: "/w", Project: "/p",
		ModelName: "test", Title: "the parent", UpdatedAt: old})
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := st.Create(session.Row{ID: uuid.NewV7(), Workdir: "/w", Project: "/q",
		ModelName: "test", Title: "no helpers", UpdatedAt: old + 1000})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.Create(session.Row{ID: uuid.NewV7(), ParentID: parent.ID.String(),
		Kind: session.KindSubagent, Workdir: "/w", Project: "/p", ModelName: "test",
		Title: "the helper", UpdatedAt: old + 60_000})
	if err != nil {
		t.Fatal(err)
	}

	r := &miniRun{Store: st}
	got := r.reopenCandidates()
	byID := map[string]ui.SessionSummary{}
	for _, row := range got {
		if row.ID == child.ID.String() {
			t.Fatalf("the picker offered %q, and a subagent is not a row to choose", row.Title)
		}
		byID[row.ID] = row
	}
	if len(got) != 2 {
		t.Fatalf("the picker offered %d rows, want the two top-level sessions", len(got))
	}
	if byID[parent.ID.String()].LastActive != old+60_000 {
		t.Errorf("the parent is stamped %v, want its child's %v",
			byID[parent.ID.String()].LastActive, old+60_000)
	}
	if byID[quiet.ID.String()].LastActive != quiet.UpdatedAt {
		t.Errorf("a session with no children lost its own time: %v", byID[quiet.ID.String()].LastActive)
	}
}

// TestReopenWithIsTheOpenSubagentsInStripOrder is the composition half of restoring a
// row: the tabs that were open with the parent come back with it, in the order the
// strip held them, and the ones the human had already closed do not.
func TestReopenWithIsTheOpenSubagentsInStripOrder(t *testing.T) {
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	parent, err := st.Create(session.Row{ID: uuid.NewV7(), Workdir: "/w", Project: "/p",
		ModelName: "test", Title: "the parent"})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(title string) *session.Session {
		kid, err := st.Create(session.Row{ID: uuid.NewV7(), ParentID: parent.ID.String(),
			Kind: session.KindSubagent, Workdir: "/w", Project: "/p", ModelName: "test",
			Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return kid
	}
	left := mk("closed before quitting")
	first := mk("leftmost")
	second := mk("rightmost")
	for _, pair := range []struct {
		sess *session.Session
		ord  int
	}{{second, 3}, {left, 2}, {first, 1}} {
		if err := st.SetShownOrder(pair.sess.ID.String(), pair.ord); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetShownOrder(left.ID.String(), 0); err != nil {
		t.Fatal(err)
	}

	r := &miniRun{Store: st}
	got := r.reopenWith(parent.ID.String())
	want := []string{first.ID.String(), second.ID.String()}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("reopenWith = %v, want the two open children in strip order %v", got, want)
	}
	// A session nobody displayed beside has nothing to bring back - and no error.
	if none := r.reopenWith(second.ID.String()); len(none) != 0 {
		t.Errorf("reopenWith on a childless id = %v, want empty", none)
	}
}

// TestConfigOnlyNamesRealSettings keeps the CLI's key vocabulary closed. A
// mis-capitalised key used to be accepted verbatim: the write did nothing and
// `get` printed the value unredacted, because redaction matches the canonical
// `model.api_key` and not `MODEL.API_KEY` (finding 15).
func TestConfigOnlyNamesRealSettings(t *testing.T) {
	miniEnv(t)
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()

	run := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := runConfigCommand(args, devnull, &out)
		return out.String(), err
	}
	if key, err := settingKey("  MODEL.API_KEY  "); err != nil || key != "model.api_key" {
		t.Fatalf("settingKey(MODEL.API_KEY) = %q, %v; want the canonical secret key", key, err)
	}
	if _, err := run("set", "MODEL.API_KEY", "sekret"); err != nil {
		t.Fatalf("set MODEL.API_KEY: %v", err)
	}
	got, err := run("get", "MODEL.API_KEY")
	if err != nil {
		t.Fatalf("get MODEL.API_KEY: %v", err)
	}
	if strings.Contains(got, "sekret") || !strings.Contains(got, "(set, 6 characters)") {
		t.Errorf("get through the alias printed %q; the credential must stay redacted", got)
	}
	for _, args := range [][]string{{"set", "foo.bar", "1"}, {"get", "foo.bar"}, {"unset", "foo.bar"}} {
		if _, err := run(args...); err == nil {
			t.Errorf("mini config %v accepted an invented key", args)
		}
	}
	listing, err := run("list")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listing, "foo.bar") {
		t.Errorf("an invented key reached the settings table:\n%s", listing)
	}
}

// TestSettingsPaneSaveReachesNewSessions is finding 35: a global setting saved
// in the window used to land in the table while the run kept serving new tabs
// from the map it resolved at startup. The save seam is the one windowInto
// hands to the settings pane, and the second session is opened in-process.
func TestSettingsPaneSaveReachesNewSessions(t *testing.T) {
	miniEnv(t)
	srv := fixtureServer(t)
	defer srv.Close()
	t.Setenv("MINI_MODEL_NAME", "test-model")
	t.Setenv("MINI_BASE_URL", srv.URL)
	t.Cleanup(func() { model.DefaultGate.SetLimit(model.DefaultMaxConcurrentRequests) })

	r := windowRun(t)
	var gui ui.GUIOptions
	r.windowInto(&gui, nil, ui.NewLogTarget(io.Discard))
	if mode := agent.ConfigFromMap(sub(r.configs(), "agent")).Mode.Get(); mode != "confirm" {
		t.Fatalf("mode before save = %q, want the shipped confirm", mode)
	}
	err := gui.SettingsEdits.SaveSettings("", map[string]string{
		"agent.mode":                    "yolo",
		"model.max_concurrent_requests": "1",
	}, nil)
	if err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if mode := agent.ConfigFromMap(sub(r.configs(), "agent")).Mode.Get(); mode != "yolo" {
		t.Errorf("mode after save = %q, want yolo", mode)
	}
	if got := model.DefaultGate.Limit(); got != 1 {
		t.Errorf("concurrency gate = %d after saving 1", got)
	}

	second, err := r.openSibling(t.TempDir())
	if err != nil {
		t.Fatalf("opening the second session: %v", err)
	}
	if second.Cfg == nil || second.Cfg.Mode.Get() != "yolo" {
		t.Errorf("the second session's mode = %v, want yolo", second.Cfg)
	}
	if second.Closer != nil {
		defer func() { _ = second.Closer() }()
	}
}

// TestConcurrencySourceNeedsTheParsedSpecValue stops a -c spec from taking
// credit for a limit it never supplied. "nope" cannot be parsed as an int, so
// config.Int falls back to the shipped default; the log must not claim the
// command-line spec set that default (finding 47).
func TestConcurrencySourceNeedsTheParsedSpecValue(t *testing.T) {
	o, err := parseFlags([]string{"-c", "model.max_concurrent_requests=nope"})
	if err != nil {
		t.Fatal(err)
	}
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	limit := config.Int(sub(merged, "model"), settingMaxConcurrentRequests, model.DefaultMaxConcurrentRequests)
	if limit != model.DefaultMaxConcurrentRequests {
		t.Fatalf("unparseable spec set the limit to %d, want the shipped default", limit)
	}
	if got := concurrencySource(o, nil, limit); got != "shipped default" {
		t.Errorf("source = %q, want the shipped default to claim its own value", got)
	}
	valid, err := parseFlags([]string{"-c", "model.max_concurrent_requests=2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := concurrencySource(valid, nil, 2); got != "command-line spec" {
		t.Errorf("source = %q, want a parsed spec to claim its value", got)
	}
}
