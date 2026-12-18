package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/help"
	"github.com/VictorLowther/mini/model"
)

func helpOut(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var o, e bytes.Buffer
	err := runHelpCommand(args, &o, &e)
	return o.String(), e.String(), err
}

func TestHelpIndexListsSubcommandsAndTopics(t *testing.T) {
	got, _, err := helpOut(t)
	if err != nil {
		t.Fatalf("mini help: %v", err)
	}
	for _, want := range []string{"mini config", "mini sessions", "mini help",
		"mini [flags]", "modes", "subagents", "compaction", "skills", "gui", "printing"} {
		if !strings.Contains(got, want) {
			t.Errorf("the index never mentions %q", want)
		}
	}
}

func TestHelpTopicAndUnknown(t *testing.T) {
	got, _, err := helpOut(t, "jobs")
	if err != nil || !strings.Contains(got, "Background jobs") {
		t.Fatalf("mini help jobs: %v %q", err, got)
	}
	if _, _, err := helpOut(t, "nonsense"); err == nil {
		t.Fatal("an unknown topic must fail")
	}
	if _, _, err := helpOut(t, "modes", "jobs"); err == nil {
		t.Fatal("two topics must fail rather than answer the first")
	}
}

// The generated topics are the ones worth guarding, because their whole point is
// that they are read from live tables. If either ever renders empty, the guide has
// silently stopped describing the program it ships with.
func TestGeneratedTopicsAreNotEmpty(t *testing.T) {
	fs := flagDefaults()
	// Go renders every name with one dash, long forms included, so the
	// assertions use the spelling the flag package actually prints. Both
	// directions matter here: a help topic that forgot a surviving flag is as
	// much a lie as one that still offers a removed one.
	names := map[string]bool{}
	for _, line := range strings.Split(fs, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "-") {
			names[strings.Fields(line)[0]] = true
		}
	}
	for _, want := range []string{"-c", "-cpuprofile", "-log-file", "-m", "-max-tokens",
		"-memprofile", "-model", "-thinking", "-url", "-version"} {
		if !names[want] {
			t.Errorf("the flag list is missing %s, which the binary accepts:\n%s", want, fs)
		}
	}
	for _, gone := range []string{"-p", "-print", "-y", "-yolo", "-t", "-task", "-r",
		"-resume", "-o", "-output", "-exit-immediately", "-goal"} {
		if names[gone] {
			t.Errorf("the flag list still offers removed flag %s:\n%s", gone, fs)
		}
	}
	got, _, err := helpOut(t, "flags")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "-max-tokens") {
		t.Error("mini help flags did not render the real FlagSet")
	}
	env, _, err := helpOut(t, "environment")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range envSettingLayer {
		if !strings.Contains(env, e.name) || !strings.Contains(env, e.path) {
			t.Errorf("%s is not documented where the environment tier is", e.name)
		}
	}
	// The bootstrap variables are the exception that proves the rule: they are
	// read, so they must be listed even though they are not in the settings table.
	for _, name := range []string{"MINI_STATE_DIR", "MINI_GLOBAL_CONFIG_DIR", "MINI_CONFIG_PATH", "MINI_CONFIG_DIR"} {
		if !strings.Contains(env, name) {
			t.Errorf("%s is read by mini but not documented", name)
		}
	}
}

// These three are the doc-vs-code invariants. Prose that names a mode, a tool or a
// menu that no longer exists is worse than no prose, because it is trusted.
func TestModesTopicNamesEveryMode(t *testing.T) {
	got := help.Body("modes")
	for _, m := range agent.InteractiveModes {
		if !strings.Contains(got, m) {
			t.Errorf("agent.mode %q is not documented in the modes topic", m)
		}
	}
}

// TestToolsTopicNamesEveryTool requires each advertised tool to have its own line
// in the topic's listing, not merely to be mentioned somewhere.
//
// The rule used to be a substring match, and it sat green while the topic listed
// five tools and omitted "read", because "read" is a substring of "reachable" and
// of "reads" in the surrounding prose. A doc-vs-code invariant that a stray
// syllable can satisfy is not an invariant, and the tools topic is exactly the
// prose a human trusts. Requiring an indented "<name>  <brief>" line also matches
// the topic's actual shape, so discussing a tool in prose no longer counts as
// documenting it. The text has to be the exact shipped brief, not just any
// words after the name: the brief is what the model reads on every turn.
func TestToolsTopicNamesEveryTool(t *testing.T) {
	got := help.Body("tools")
	for _, tl := range model.TopLevelTools() {
		if !listedTool(got, tl.Name, tl.Brief) {
			t.Errorf("tool %q brief %q is not in the tools topic", tl.Name, tl.Brief)
		}
	}
}

// listedTool reports whether body has a listing line whose name and brief are
// exactly the shipped ones.
func listedTool(body, name, brief string) bool {
	for _, line := range strings.Split(body, "\n") {
		field, rest, ok := strings.Cut(strings.TrimLeft(line, " \t"), " ")
		if !ok || field != name || strings.TrimSpace(rest) != brief {
			continue
		}
		return true
	}
	return false
}

func TestGuiTopicNamesEveryMenu(t *testing.T) {
	got := help.Body("gui")
	for _, menu := range []string{"Run", "Edit", "Session", "View", "Help"} {
		if !strings.Contains(got, menu) {
			t.Errorf("the window has a %s menu that the gui topic never mentions", menu)
		}
	}
}

// TestConfigAndSessionsHelpAreTheGuide is the promise the index makes: -h and
// `mini help <command>` print one text, not two that have to be edited together.
func TestConfigAndSessionsHelpAreTheGuide(t *testing.T) {
	var out bytes.Buffer
	if err := runConfigCommand([]string{"-h"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), help.Body("config")) {
		t.Error("mini config -h and mini help config disagree")
	}
	out.Reset()
	if err := runSessionsCommand([]string{"-h"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), strings.TrimSpace(help.Body("sessions"))) {
		t.Errorf("mini sessions -h and mini help sessions disagree:\n%s", out.String())
	}
}

func TestHelpNeedsNoStoreAndNoServer(t *testing.T) {
	// Reading the documentation must not require having configured anything: no
	// database is opened and no model is contacted.
	got, _, err := helpOut(t, "running")
	if err != nil {
		t.Fatalf("mini help running failed: %v", err)
	}
	// Pin the flags that still exist. A guide that taught a removed one-shot
	// invocation would send somebody looking for a flag the binary rejects.
	for _, want := range []string{"mini --version", "-m, --model NAME", "--url URL", "-c, --config KEY=VALUE"} {
		if !strings.Contains(got, want) {
			t.Errorf("mini help running no longer documents %q:\n%s", want, got)
		}
	}
}

// TestSettingsTopicCoversEveryShippedKey is the drift guard for the settings
// reference: the guide is generated from the same file that supplies the defaults, so
// a setting can be added, renamed or retyped in that file and this stays true — but a
// generator that stops walking the tree, or a key that becomes unreachable in the
// output, fails here rather than in someone's guess about what mini defaults to.
func TestSettingsTopicCoversEveryShippedKey(t *testing.T) {
	got, _, err := helpOut(t, "settings")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := config.Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	keys := 0
	for section, body := range merged {
		m, ok := body.(map[string]any)
		if !ok {
			continue
		}
		for key := range m {
			name := section + "." + key
			keys++
			if !strings.Contains(got, name+" =") {
				t.Errorf("%s ships a default but is not in the settings reference", name)
			}
		}
	}
	if keys < 15 {
		t.Fatalf("found only %d shipped settings across the sections — the walk or the file changed shape", keys)
	}
	// Every key needs its own note, not just one note somewhere in the output.
	lines := strings.Split(got, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "        ") ||
			!strings.Contains(line, " = ") {
			continue
		}
		name := strings.TrimSpace(strings.SplitN(line, " = ", 2)[0])
		// A heading is not an explanation: require enough prose to say what the
		// key controls and what its special values mean. The shortest shipped
		// note is well over this, so this catches degradation, not style.
		noted := 0
		for _, next := range lines[i+1:] {
			if strings.HasPrefix(next, "  ") && !strings.HasPrefix(next, "        ") {
				break // the next key; this one's note is over
			}
			if strings.HasPrefix(next, "        ") {
				noted += len(strings.TrimSpace(next))
			}
		}
		if noted < 100 {
			t.Errorf("%s ships a default but has only %d characters of explanation", name, noted)
		}
	}
	if !strings.Contains(got, "agent.mode") || !strings.Contains(got, "model.base_url") {
		t.Error("the settings reference is missing the keys people ask about first")
	}
	// The prose is the point of generating this rather than printing the map.
	for _, want := range []string{"Precedence, highest first", "mini config set", "append-only"} {
		if !strings.Contains(got, want) {
			t.Errorf("the settings reference lost %q", want)
		}
	}
}

// TestHelpNeedsNoDesignDocs is the drift guard for the promise that `mini help` is
// the user's documentation. A reader should not be sent to a survey, a design doc or
// an implementation file to learn what a setting or a topic means.
func TestHelpNeedsNoDesignDocs(t *testing.T) {
	for _, topic := range topics() {
		for _, line := range strings.Split(topic.Body, "\n") {
			// A setting's rendered value is data, not prose: the shipped system
			// prompt legitimately shows a path like src/main.go in an example.
			if strings.HasPrefix(line, "  ") && strings.Contains(line, " = ") {
				continue
			}
			for _, pointer := range []string{"docs/", "§", ".go", "survey", "the rest is in"} {
				if strings.Contains(line, pointer) {
					t.Errorf("help topic %q sends the reader to %q instead of explaining itself: %s",
						topic.Name, pointer, strings.TrimSpace(line))
				}
			}
		}
	}
}

// TestSettingsGuideCarriesComments guards the node walk specifically: the file's
// comments are the documentation, so if yaml stops handing them over the reference
// silently becomes a list of names and numbers.
func TestSettingsGuideCarriesComments(t *testing.T) {
	g := config.SettingsGuide()
	lines := strings.Split(g, "\n")
	noted := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "        ") {
			noted++
		}
	}
	if noted < 20 {
		t.Errorf("only %d indented comment lines survived the walk; the reference has become a key list", noted)
	}
	if !strings.Contains(g, "source of defaults") {
		t.Error("a known phrase from the file's own notes is absent")
	}
}
