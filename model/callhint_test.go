package model

import (
	"errors"
	"strings"
	"testing"
)

// reject is the message a malformed call actually leaves the model with: the
// rendered format error, not the Go error's "FormatError" text.
func reject(t *testing.T, set ToolSet, name, arguments string) string {
	t.Helper()
	_, err := parseToolCallActions(
		[]map[string]any{{"function": map[string]any{"name": name, "arguments": arguments}}},
		"{{ .error }}", set, map[string]any{"finish_reason": "tool_calls"})
	if err == nil {
		t.Fatalf("%s %s: expected a rejection", name, arguments)
	}
	var in *Interrupt
	if !errors.As(err, &in) || len(in.Messages) == 0 {
		t.Fatalf("%s %s: %v is not a format interrupt", name, arguments, err)
	}
	text, _ := in.Messages[0]["content"].(string)
	return text
}

// TestRejectionTeachesTheRepair is the point of this file: a refusal the harness
// can pattern-match mechanically has to carry the correction, because "Unknown
// tool 'python'." names a symptom and leaves the model to guess the cure - and
// guessing three times in a row used to end the run.
func TestRejectionTeachesTheRepair(t *testing.T) {
	set := TopLevelTools()
	// The list itself is pinned by TestToolSetRenderingsAgree; what belongs in
	// this test is the sentence, so the names are joined from the same set the
	// rejection is built from rather than written out a second time.
	offered := "The tools you were offered are: " + strings.Join(set.Names(), ", ") + "."
	for _, tt := range []struct {
		name, args, want, wantNot string
	}{
		{"python", `{"code":"print(1)"}`, offered, ""},
		// A near miss is worth naming outright; it is the one guess the harness
		// can make with real confidence.
		{"jobkill", `{"id":"j1"}`, "Did you mean `job_kill`?", ""},
		{"Bash", `{"command":"ls"}`, "Did you mean `bash`?", ""},
		{"bash ", `{"command":"ls"}`, "Did you mean `bash`?", ""},
		// A missing key gets the object that would have satisfied it.
		{"bash", `{"timeout_s":60}`, `Call it with arguments {"command": <string>}`, ""},
		// A tool that takes either-of-two has no required key, and "{}" would
		// have taught the model that its arguments did not matter.
		{"job_kill", `{}`, `"all": true|false`, ""},
		// Bad JSON says what the shape should have been exactly once: the call
		// failed twice, and repeating the hint is noise that displaces the
		// conversation.
		{"bash", `command=ls`, "Call it with arguments", ""},
	} {
		text := reject(t, set, tt.name, tt.args)
		if !strings.Contains(text, tt.want) {
			t.Errorf("%s %s: rejection = %q, want it to contain %q", tt.name, tt.args, text, tt.want)
		}
		if tt.wantNot != "" && strings.Contains(text, tt.wantNot) {
			t.Errorf("%s: rejection = %q, want no %q", tt.name, text, tt.wantNot)
		}
	}

	// A hint counts once per call, however many things were wrong with it.
	text := reject(t, set, "bash", `command=ls`)
	if n := strings.Count(text, "Call it with arguments"); n != 1 {
		t.Errorf("rejection repeats the shape %d times: %q", n, text)
	}
	// A key that is present but empty is not this parser's problem: it was told
	// to run an empty command, and inventing a new rejection here would change
	// which calls are accepted rather than what a rejected one says.
	if _, err := parseToolCallActions(
		[]map[string]any{{"function": map[string]any{"name": "bash", "arguments": `{"command":""}`}}},
		"{{ .error }}", set, map[string]any{"finish_reason": "tool_calls"}); err != nil {
		t.Errorf("empty command rejected: %v", err)
	}
}

// TestSubagentHintNeverOffersWhatWasWithheld is the \u00a75.6 rule seen from the error
// side: a subagent that reaches for the spawn tool must be told the set it was
// actually given, and must not be pointed at `agent` as a near miss.
func TestSubagentHintNeverOffersWhatWasWithheld(t *testing.T) {
	sub := SubagentTools()
	text := reject(t, sub, "agent", `{"name":"x"}`)
	if want := "The tools you were offered are: " + strings.Join(sub.Names(), ", ") + "."; !strings.Contains(text, want) {
		t.Errorf("rejection = %q, want the subagent's own set", text)
	}
	if strings.Contains(text, "Did you mean `agent`") {
		t.Errorf("rejection = %q, want no suggestion of a tool it cannot have", text)
	}
}

// TestNearestSuggestsOnlyPlausibleTypos is the guessing bound. A confident wrong
// tool is worse than the bare list, so only names close to what was written are
// offered, and a name from a different universe gets nothing.
func TestNearestSuggestsOnlyPlausibleTypos(t *testing.T) {
	set := TopLevelTools()
	for _, tt := range []struct {
		wrote string
		want  []string
	}{
		{"bash", []string{"bash"}},         // case only
		{" ba sh", []string{"bash"}},       // whitespace only: folded, still close
		{"bsh", []string{"bash"}},          // one edit
		{"jobkills", []string{"job_kill"}}, // one edit
		{"python", nil},                    // nothing nearby
		{"", nil},                          // the empty name is not a typo
	} {
		if got := set.nearest(tt.wrote, 2); !equalStrings(got, tt.want) {
			t.Errorf("nearest(%q) = %v, want %v", tt.wrote, got, tt.want)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestToolShapeIsDerivedAndStable pins the two properties that make the hint
// worth generating instead of writing: it comes from the schema the request
// carried, and it does not shuffle. An unstable message would break the
// assertions and, worse, read as a different tool on every turn.
func TestToolShapeIsDerivedAndStable(t *testing.T) {
	for _, tool := range TopLevelTools() {
		shape := tool.shape()
		for range 50 {
			if again := tool.shape(); again != shape {
				t.Fatalf("%s shape is not stable: %q then %q", tool.Name, shape, again)
			}
		}
		props, required := tool.parameters()
		if len(props) == 0 && shape != "{}" {
			t.Errorf("%s shape = %q, want {} for a parameterless tool", tool.Name, shape)
		}
		for _, key := range required {
			// A required key is spelled as the JSON it wants, because that is
			// the object the model has to write.
			if !strings.Contains(shape, `"`+key+`":`) {
				t.Errorf("%s shape %q lost its required key %q", tool.Name, shape, key)
			}
		}
		for key := range props {
			// An optional one only has to be named.
			if !strings.Contains(shape, key) {
				t.Errorf("%s shape %q lost its optional key %q", tool.Name, shape, key)
			}
		}
	}
	if got := (Tool{Name: "jobs", Schema: JOBS_TOOL}).shape(); !strings.Contains(got, `"id"`) {
		t.Errorf("jobs shape = %q, want its one optional key named", got)
	}
	// A tool assembled without a parameters block yields no shape and no panic:
	// this code runs on the error path of a call the model already got wrong.
	if got := (Tool{Name: "bare"}).shape(); got != "{}" {
		t.Errorf("bare tool shape = %q, want {}", got)
	}
	if got := (Tool{Name: "bare", Schema: map[string]any{"function": "not a map"}}).shape(); got != "{}" {
		t.Errorf("malformed schema shape = %q, want {}", got)
	}
}
