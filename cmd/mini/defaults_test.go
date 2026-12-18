package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The embedded mini.yaml is the single source of defaults, which is only worth
// believing if something enforces it. Before these tests, seventeen keys the code
// reads had no entry in the file and nothing anywhere recorded whether that was a
// decision or an oversight -- and an oversight resolves to a zero value that reads
// exactly like a chosen one.
//
// The settings to check are derived from the source rather than typed out here, so
// a config added next week with no shipped default fails on the run it was added
// in. Reads through a key computed at runtime would slip past the pattern below;
// there are none today, and the count guard exists so that stays a fact rather than
// a hope.

// configReadRE matches a literal key handed to a typed accessor --
// config.String(m, "mode", ...), config.Int(modelCfg, "max_tokens", 0) -- plus the
// Sub() calls that name a section rather than a leaf.
var configReadRE = regexp.MustCompile(`config\.(?:String|Int|Bool|Float|StringSlice|Sub)\([^,]+,\s*"([a-z0-9_]+)"`)

// deliberatelyAbsent is the "where it is reasonable" half of the rule. Every entry
// is a decision, and the test fails if one of them appears in the file: a key that
// leaves this list silently is a behaviour change, and a key that joins it silently
// is a default nobody chose.
var deliberatelyAbsent = map[string]string{
	"model_name": `absent is the first-run signal: needsFirstTimeSetup asks Model == "", so a shipped name means no fresh install ever sees the setup pane`,
	"api_key":    "a credential, in a file embedded in a binary that gets distributed",
	// Both are read as `if _, ok := cfg["temperature"]` and sent as pointers that
	// are omitted when unset. Giving them a value is not supplying a default, it is
	// starting to send a sampling temperature on every request and overriding
	// servers that were choosing one themselves. This is the sharpest edge in the
	// "default for everything" rule: here the absence IS the default.
	"temperature":         "presence-gated: a shipped value changes the request, not just the fallback",
	"parallel_tool_calls": "presence-gated: same mechanism, same consequence",
	"pricing":             "a property of the endpoint rather than of mini; a shipped price would be an invented one",
	"input_per_mtok":      "child of model.pricing, absent with it",
	"output_per_mtok":     "child of model.pricing, absent with it",
	// Their emptiness means "this run did not say", which no shipped default can spell.
	"output_path": "a filename for this invocation, not a preference",
	"cwd":         "the directory the session was opened in, which the file cannot know",
}

// nonConfigReads are keys the pattern above over-collects, because config.Float
// and friends are the repo's generic typed-map readers as well as its config
// readers: usage, extra and timings are per-turn data that happens to arrive in a
// map. They are listed rather than filtered out by variable name so that a NEW
// data-map read still has to be thought about here, and the reason is on the page
// rather than in a regex nobody can read.
var nonConfigReads = map[string]string{
	"completion_tokens":    "response usage, read from the usage map (agent.go:1881)",
	"cost":                 "per-turn stats, read from the message extra map",
	"cost_in":              "per-turn stats, read from the message extra map (agent.go:1873)",
	"cost_out":             "per-turn stats, read from the message extra map",
	"predicted_per_second": "server timing, read from the timings map (agent.go:1895)",
	// The resume seed reads a stored reply's usage to rebuild the footer, and the
	// compaction anchor reads the same map; both are per-call response data. Listed
	// because the accessors here are generic typed-map readers, so the pattern that
	// finds configuration also finds these -- and an unlisted one fails the build
	// until somebody decides which kind it is, which is exactly what happened when
	// the seed was added.
	"prompt_tokens": "response usage: the anchor for a resumed session's ctx figure",
}

// knownUnread defaults are rot the survey already recorded (6.8) rather than new
// drift: model_kwargs/drop_params has no reader anywhere and is scheduled for
// deletion. Listing it here means this test fails when the list *grows*, which is
// the regression worth catching, instead of failing on a bug already filed.
var knownUnread = map[string]bool{"model_kwargs": true, "drop_params": true}

func TestEmbeddedDefaultsCoverEveryReadKey(t *testing.T) {
	merged := embeddedDefaults(t)
	present := map[string]bool{}
	structureKeys(merged, present)
	reads := readKeysInSource(t)

	var missing, contradicted []string
	for name := range reads {
		if nonConfigReads[name] != "" {
			continue
		}
		switch {
		case present[name] && deliberatelyAbsent[name] != "":
			contradicted = append(contradicted, name)
		case present[name], deliberatelyAbsent[name] != "":
			// read, absent, and on the list: correct.
		default:
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(contradicted)
	if len(missing) > 0 {
		t.Errorf("settings the code reads with no shipped default, so they resolve to a zero value nobody chose: %s",
			strings.Join(missing, ", "))
	}
	if len(contradicted) > 0 {
		t.Errorf("keys recorded as deliberately absent that are now in the file -- either the decision changed or a default appeared by accident: %s",
			strings.Join(contradicted, ", "))
	}
}

// TestNoNewUnreadShippedDefaults is the same invariant backwards: a key in the
// defaults file that no code reads invites someone to edit it in faith.
func TestNoNewUnreadShippedDefaults(t *testing.T) {
	merged := embeddedDefaults(t)
	present := map[string]bool{}
	structureKeys(merged, present)
	reads := readKeysInSource(t)

	var unread []string
	for name := range present {
		if !reads[name] && !knownUnread[name] {
			unread = append(unread, name)
		}
	}
	sort.Strings(unread)
	if len(unread) > 0 {
		t.Errorf("shipped defaults no code reads: %s -- delete them, or read them and mean it",
			strings.Join(unread, ", "))
	}
}

func embeddedDefaults(t *testing.T) map[string]any {
	t.Helper()
	// Blank the declared tier before reading the defaults. Without this the test
	// measures whatever the process happens to have inherited, and it does inherit:
	// saveSetup calls os.Setenv by design (the window must see the provider it just
	// saved without a restart), so a setup test that ran earlier in this package
	// leaves MINI_MODEL_NAME set for everything that follows. Empty means unset in
	// that tier, so t.Setenv to "" both isolates the reading and restores it after.
	for _, name := range []string{"MINI_MODEL_NAME", "MINI_BASE_URL", "MINI_API_KEY",
		"MINI_THINKING", "MINI_MODEL_RETRY_STOP_AFTER_ATTEMPT"} {
		t.Setenv(name, "")
	}
	// An empty options is what a run with no -c gets, and the base layer is now
	// loaded unconditionally, so this is the shipped file and nothing else.
	merged, _, err := buildConfig(&options{}, nil)
	if err != nil {
		t.Fatalf("the embedded defaults did not load: %v", err)
	}
	return merged
}

// structureKeys collects every config key name at every depth, so membership can be
// checked without knowing which section a read site belongs to. It stops at
// environment.env on purpose: that map is the shell environment bundle (PAGER, LESS,
// ...), whose names are values from mini's point of view, not settings.
func structureKeys(m map[string]any, into map[string]bool) {
	for k, v := range m {
		into[k] = true
		sub, ok := v.(map[string]any)
		if !ok || k == "env" {
			continue
		}
		structureKeys(sub, into)
	}
}

func readKeysInSource(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		for _, m := range configReadRE.FindAllStringSubmatch(string(b), -1) {
			out[m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking the tree for config reads: %v", err)
	}
	// The sections themselves are part of the surface, because Sub() names
	// them. "run" is gone: its only key was the one-shot task the CLI passed,
	// and with no command-line task there is no run section left to ship.
	for _, section := range []string{"agent", "model", "environment"} {
		out[section] = true
	}
	if len(out) < 20 {
		t.Fatalf("found only %d config reads -- the pattern or the walk root is wrong, and this test would pass on nothing", len(out))
	}
	return out
}
