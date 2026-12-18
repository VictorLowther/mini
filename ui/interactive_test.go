package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

func newConfig(mode string, whitelist ...string) *agent.Config {
	return &agent.Config{
		Mode:             agent.NewModeValue(mode),
		WhitelistActions: whitelist,
		ConfirmExit:      true,
		SystemTemplate:   "sys",
	}
}

// pair wires a loop, the interactive hooks and the scripted UI together. The
// replies are the answers a human would have given, in the order the questions
// are asked; asserting on the questions and the loop outcome is the whole test.
func pair(t *testing.T, c *agent.Config, turns []any, e env.Environment, replies ...scriptedReply) (*agent.Loop, *harness) {
	t.Helper()
	h := newHarness(replies...)
	l := &agent.Loop{Cfg: c, Model: outputs(t, turns...), Env: e}
	i, err := New(h.ui, c, l)
	if err != nil {
		t.Fatal(err)
	}
	l.Hooks = i
	return l, h
}

// outputs replays the canned turns: a string becomes one assistant turn with
// a single bash action running that command, and a model.Message (built with
// submit, for instance) is replayed verbatim.
func outputs(t *testing.T, turns ...any) *model.Deterministic {
	var msgs []model.Message
	for i, turn := range turns {
		switch v := turn.(type) {
		case string:
			msgs = append(msgs, model.Message{
				"role":    "assistant",
				"content": "turn " + string(rune('a'+i)),
				"extra":   map[string]any{"actions": []model.Action{{Command: v, ToolCallID: "c"}}, "cost": 1.0},
			})
		case model.Message:
			msgs = append(msgs, v)
		default:
			t.Fatalf("turn %d has unsupported type %T", i, turn)
		}
	}
	return &model.Deterministic{CostPerCall: 1, Outputs: msgs, ObsTemplate: "{{ .output.returncode }}|{{ .output.output }}"}
}

// submit returns the canned turn that, under the prompt contract, ends the
// run: an assistant message that makes no tool call. Its text is the
// submission.
func submit(text string) model.Message {
	return model.Message{
		"role":    "assistant",
		"content": text,
		"extra":   map[string]any{"cost": 1.0},
	}
}

// submitCmd is the old sentinel echo. Under the no-tool-call contract it is
// just an ordinary command; tests still type or run it to prove nothing
// special happens to it.
const submitCmd = "echo COMPLETE_TASK_AND_SUBMIT_FINAL_OUTPUT\n"

func kinds(h *harness) string { return strings.Join(h.ui.kinds, ",") }

// containsExceptionInfo looks at the observation extra, where the padding
// marker lives rather than in the rendered content.
func containsExceptionInfo(msgs []model.Message, want string) bool {
	for _, m := range msgs {
		if e, ok := m["extra"].(map[string]any); ok {
			if s, _ := e["exception_info"].(string); strings.Contains(s, want) {
				return true
			}
		}
	}
	return false
}

func containsContent(msgs []model.Message, want string) bool {
	for _, m := range msgs {
		if c, ok := m["content"].(string); ok && strings.Contains(c, want) {
			return true
		}
	}
	return false
}

func contentsOf(msgs []model.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		role, _ := m["role"].(string)
		content, _ := m["content"].(string)
		if i := strings.IndexByte(content, '\n'); i >= 0 {
			content = content[:i]
		}
		b.WriteString(role + "|" + content + "\n")
	}
	return b.String()
}

func TestEnterConfirms(t *testing.T) {
	c := newConfig("confirm")
	l, h := pair(t, c, []any{"echo hi", submit("done")}, &env.Local{},
		answered(Answer{}), answered(Answer{Finish: true}))
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	if kinds(h) != "confirm,new-task" {
		t.Errorf("questions = %s", kinds(h))
	}
	if len(h.ui.titles) == 0 || !strings.Contains(h.ui.titles[0], "Execute 1 action(s)?") {
		t.Errorf("prompt = %v", h.ui.titles)
	}
	if !containsContent(l.Messages(), "hi") {
		t.Errorf("messages = %s", contentsOf(l.Messages()))
	}
}

func TestTypedTextRejectsAndReappearsInHistory(t *testing.T) {
	c := newConfig("confirm")
	l, h := pair(t, c, []any{"echo not-run", submit("first\n")}, &env.Local{},
		answered(Answer{Reject: true, Text: "no, use printf instead"}),
		answered(Answer{}), answered(Answer{Finish: true}))
	info, err := l.Run(context.Background(), "T")
	if err != nil {
		t.Fatal(err)
	}
	want := "no, use printf instead"
	if !containsContent(l.Messages(), want) {
		t.Errorf("rejection comment missing:\n%s", contentsOf(l.Messages()))
	}
	// The refusal is recorded as the call's own result *before* the human's
	// comment, not after it: a user message landing between tool_results breaks
	// provider replay for some backends. (The reason text itself is asserted in
	// TestRefusedPutsTheReasonInTheCallResult and the agent's
	// TestRefusedObservationsReachTheHistory - this scripted model's observation
	// template renders rc and output only, so asserting it here would only
	// prove that a template can print what it does not include.)
	msgs := l.Messages()
	comment, refusal := -1, -1
	for i, m := range msgs {
		txt, _ := m["content"].(string)
		switch {
		case m["role"] == "user" && strings.Contains(txt, want):
			comment = i
		case m["role"] == "tool" && strings.HasPrefix(txt, "-1"):
			refusal = i
		}
	}
	if comment < 0 || refusal < 0 {
		t.Fatalf("missing refusal or comment in\n%s", contentsOf(msgs))
	}
	if refusal > comment {
		t.Errorf("the refusal observation (%d) lands after the user message (%d): replay would break", refusal, comment)
	}
	if kinds(h) != "confirm,new-task,new-task" {
		t.Errorf("questions = %s", kinds(h))
	}
	if containsContent(l.Messages(), "|not-run") {
		t.Error("the rejected command ran anyway")
	}
	if !containsExceptionInfo(l.Messages(), "action was not executed") {
		t.Errorf("padded observation missing:\n%s", contentsOf(l.Messages()))
	}
	if info["exit_status"] != "Submitted" || info["submission"] != "first\n" {
		t.Errorf("info = %#v", info)
	}
	// The rejection comment reaches the model as the human's own user message,
	// not as a sentence the harness wrote on their behalf.
	var asUser bool
	for _, m := range l.Messages() {
		if m["role"] == "user" && strings.Contains(m["content"].(string), want) {
			asUser = true
		}
	}
	if !asUser {
		t.Error("the rejection text never reached the model")
	}
}

func TestWhitelistedActionsNeverPrompt(t *testing.T) {
	// Both entries are written to match a whole command, which is what a
	// whitelist entry now has to do. `echo .*` used to be the example here, and
	// it is the shape that makes a whole-command rule meaningless - it matches
	// any command that merely starts with "echo ".
	c := newConfig("confirm", `echo \w+`, `cat \S+`)
	l, h := pair(t, c, []any{"echo safe", submit("done")}, &env.Local{},
		answered(Answer{Finish: true}))
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kinds(h), "confirm") {
		t.Errorf("echo .* was whitelisted yet a confirmation was asked: %s", kinds(h))
	}
}

func TestWhitelistDoesNotMatchMidCommand(t *testing.T) {
	// The left edge. Go's MatchString is unanchored, so without a leading "^"
	// a bare "ls" would approve "echo leak; ls /tmp" on the strength of its
	// last word.
	c := newConfig("confirm", "ls")
	c.ConfirmExit = false
	l, h := pair(t, c, []any{"echo leak; ls /tmp", submit("done")}, &env.Local{},
		answered(Answer{}))
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(kinds(h), "confirm") {
		t.Fatal("a whitelist pattern matched a command mid-string that it does not describe")
	}
}

func TestHumanModeSkipsTheModel(t *testing.T) {
	c := newConfig("human")
	c.ConfirmExit = false
	// Human mode answers the typed command itself; the model is consulted only
	// once the human's commands run out, for the scripted turn that ends the run.
	l, _ := pair(t, c, []any{submit("done")}, &env.Local{},
		answered(Answer{Text: "echo COMPLETE_TASK_AND_SUBMIT_FINAL_OUTPUT"}))
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	if l.NCalls != 1 {
		t.Errorf("the model must be reached only for the final submission turn, n_calls = %d", l.NCalls)
	}
	if !containsContent(l.Messages(), "User command: \n```bash\necho COMPLETE_TASK_AND_SUBMIT_FINAL_OUTPUT\n```") {
		t.Errorf("messages:\n%s", contentsOf(l.Messages()))
	}
}

func TestSubmittedWithTypedTaskContinuesTheRun(t *testing.T) {
	c := newConfig("yolo")
	l, _ := pair(t, c, []any{submit("done"), submit("second")}, &env.Local{},
		answered(Answer{Text: "and now do it again"}), answered(Answer{Finish: true}))
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	if !containsContent(l.Messages(), "and now do it again") {
		t.Errorf("new task message missing:\n%s", contentsOf(l.Messages()))
	}
	if containsContent(l.Messages(), "The user added a new task") {
		t.Error("the next turn is being announced as a discrete task again")
	}
	if !containsContent(l.Messages(), "second") {
		t.Error("the run did not continue after the new task")
	}
}

func TestEnterAtExitPromptReprompts(t *testing.T) {
	// Enter at the end of a turn is a no-op, not a quit signal: the run survived
	// two empty enters and only an explicit finish ended it.
	c := newConfig("yolo")
	l, h := pair(t, c, []any{submit("first\n")}, &env.Local{},
		answered(Answer{}), answered(Answer{}), answered(Answer{Finish: true}))
	info, err := l.Run(context.Background(), "T")
	if err != nil {
		t.Fatal(err)
	}
	if info["exit_status"] != "Submitted" || info["submission"] != "first\n" {
		t.Errorf("info = %#v", info)
	}
	if kinds(h) != "new-task,new-task,new-task" {
		t.Errorf("questions = %s, want a re-prompt per empty enter", kinds(h))
	}
	if len(h.ui.titles) == 0 || !strings.Contains(h.ui.titles[0], newTaskTitle) {
		t.Errorf("the exit prompt was not re-asked: %v", h.ui.titles)
	}
}

func TestEOFAtExitPromptEndsTheRunInsteadOfLooping(t *testing.T) {
	// Re-prompting with nobody left to answer would spin forever: an exhausted
	// answer queue at the exit prompt ends the run cleanly.
	c := newConfig("yolo")
	l, h := pair(t, c, []any{submit("first\n")}, &env.Local{}, answered(Answer{}))
	_, err := l.Run(context.Background(), "T")
	if err == nil {
		t.Fatal("an unanswerable exit prompt did not end the run")
	}
	if kinds(h) != "new-task,new-task" {
		t.Errorf("questions = %s, want the re-prompt that found nobody to answer", kinds(h))
	}
}

func TestConfirmExitFalseNeverPrompts(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l, h := pair(t, c, []any{submit("done")}, &env.Local{})
	info, _ := l.Run(context.Background(), "T")
	if info["exit_status"] != "Submitted" {
		t.Errorf("info = %#v", info)
	}
	if len(h.ui.kinds) != 0 {
		t.Errorf("unexpected prompts: %s", kinds(h))
	}
}

func TestInterruptIsRecordedWhenCancelled(t *testing.T) {
	c := newConfig("yolo")
	l, _ := pair(t, c, []any{"sleep 20"}, &env.Local{Timeout: 30 * time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	if _, err := l.Run(ctx, "T"); err == nil {
		t.Fatal("expected the cancelled run to end with an error")
	}
	if !containsContent(l.Messages(), "Temporary interruption caught") {
		t.Errorf("interruption message missing:\n%s", contentsOf(l.Messages()))
	}
}

// TestUnanswerablePromptEndsTheRunInsteadOfLooping: a confirmation nobody can
// answer must stop the run, not reject the same batch forever.
func TestUnanswerablePromptEndsTheRunInsteadOfLooping(t *testing.T) {
	c := newConfig("confirm")
	l, _ := pair(t, c, []any{"echo hi", submit("done")}, &env.Local{})
	_, err := l.Run(context.Background(), "T")
	if err == nil || !strings.Contains(err.Error(), errNoScriptedAnswer.Error()) {
		t.Fatalf("err = %v, want %v", err, errNoScriptedAnswer)
	}
	if l.NCalls > 1 {
		t.Errorf("n_calls = %d, want the run to stop at the first prompt", l.NCalls)
	}
}

// The gate is about starting work. Reading the registry and ending a job that
// already started must not cost a prompt - least of all job_kill, which is what
// you reach for when something is wrong and burning the GPU right now.
func TestJobToolsSkipTheConfirmationGate(t *testing.T) {
	// First prove the gate is armed in this configuration, so the negative
	// result below means something.
	l, h := pair(t, newConfig("confirm"), []any{"echo hi", submit("done")},
		&env.Local{Timeout: 5 * time.Second},
		answered(Answer{}), answered(Answer{Finish: true}))
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(kinds(h), "confirm") {
		t.Fatalf("bash did not prompt in confirm mode: kinds=%q", kinds(h))
	}

	kill := model.Message{
		"role": "assistant", "content": "stop it",
		"extra": map[string]any{"actions": []model.Action{
			{Tool: model.ToolJobs, ToolCallID: "c1"},
			{Tool: model.ToolJobKill, Command: "j1", ToolCallID: "c2"},
		}, "cost": 1.0},
	}
	l2, h2 := pair(t, newConfig("confirm"), []any{kill, submit("done")},
		&env.Local{Timeout: 5 * time.Second}, answered(Answer{Finish: true}))
	if _, err := l2.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	if k := kinds(h2); strings.Contains(k, "confirm,") || strings.Contains(k, ",confirm") || k == "confirm" {
		t.Errorf("the job tools prompted: kinds=%q", k)
	}
	// And they still ran: the loop answered both calls.
	if got := len(observationsOf(l2)); got != 2 {
		t.Errorf("observations = %d, want one per job tool call", got)
	}
}

func observationsOf(l *agent.Loop) []model.Message {
	var out []model.Message
	for _, m := range l.Messages() {
		if model.IsToolResult(m) {
			out = append(out, m)
		}
	}
	return out
}

// The read gate, as a table. What is being pinned is the division of labour: the
// policy says ask, the gate asks; the policy says deny, the gate stays out of it
// because the tool refuses and a prompt would offer a yes the policy forbids.
func TestReadGateAsksOnlyWhatThePolicyAsksFor(t *testing.T) {
	dir := t.TempDir()
	inside := filepath.Join(dir, "in.txt")
	outside := filepath.Join(t.TempDir(), "out.txt")
	for _, f := range []string{inside, outside} {
		if err := os.WriteFile(f, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readOf := func(path string) model.Action {
		return model.Action{Tool: model.ToolRead, Command: path, Args: map[string]any{"path": path}}
	}

	tests := []struct {
		name    string
		mode    string
		outside string
		path    string
		wantAsk bool
		wantWhy string
	}{
		{"inside the workspace is free", "confirm", "ask", inside, false, ""},
		{"outside asks in confirm mode", "confirm", "ask", outside, true, "outside the working directory"},
		{"yolo asks nothing, whatever the policy says", "yolo", "ask", outside, false, ""},
		{"human mode asks nothing", "human", "ask", outside, false, ""},
		{"allow mode reads it silently", "confirm", "allow", outside, false, ""},
		{"deny mode is the tool's business, not a prompt", "confirm", "deny", outside, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy, err := model.NewPathPolicy(dir, nil, nil, nil, tt.outside)
			if err != nil {
				t.Fatal(err)
			}
			h := &Interactive{
				Cfg:  newConfig(tt.mode),
				Loop: &agent.Loop{Env: &env.Local{CWD: dir}, Paths: policy},
			}
			ask, why := h.shouldAsk(readOf(tt.path))
			if ask != tt.wantAsk {
				t.Errorf("shouldAsk(%s) = %v (%q), want %v", tt.path, ask, why, tt.wantAsk)
			}
			if tt.wantWhy != "" && !strings.Contains(why, tt.wantWhy) {
				t.Errorf("reason = %q, want it to mention %q", why, tt.wantWhy)
			}
		})
	}

	// A session with no policy configured must not gain a prompt just because a
	// new tool exists.
	h := &Interactive{Cfg: newConfig("confirm"), Loop: &agent.Loop{Env: &env.Local{CWD: dir}}}
	if ask, why := h.shouldAsk(readOf(outside)); ask {
		t.Errorf("an unconfigured policy prompted: %q", why)
	}
}
