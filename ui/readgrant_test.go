package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// The prompt's standing-grant keys. Without them the only way to stop being asked
// about a directory is to edit YAML mid-run, which is the reason crush and zero
// both grew an "always allow" answer - and the reason both had to decide what it
// covers, since a file grant that silently becomes a directory grant (qwen-code,
// rule-parser.ts:672-684) is a permission the human never granted.
func TestReadGrantKeysAtThePrompt(t *testing.T) {
	work := t.TempDir()
	elsewhere := t.TempDir()
	target := filepath.Join(elsewhere, "notes.txt")
	if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		answer     Answer
		wantErr    bool
		wantFile   bool // the file itself allowed afterwards
		wantSibing bool // and a sibling in the same directory
	}{
		{"Enter runs once and asks again next time", Answer{}, false, false, false},
		{"/a allows the directory for the session", Answer{Reject: true, Text: "/a"}, false, true, true},
		{"/f allows just the file", Answer{Reject: true, Text: "/f"}, false, true, false},
		{"a typed comment still rejects", Answer{Reject: true, Text: "not that path"}, true, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy, err := model.NewPathPolicy(work, nil, nil, nil, "ask")
			if err != nil {
				t.Fatal(err)
			}
			sibling := filepath.Join(elsewhere, "other.txt")
			if err := os.WriteFile(sibling, []byte("y\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			// Each case starts from "this is outside, so it asks".
			if v, _ := policy.Check(target); v != model.PathAsk {
				t.Fatalf("precondition: verdict = %v, want ask", v)
			}
			loop := &agent.Loop{Env: &env.Local{CWD: work}, Paths: policy}
			h := newHarness(answered(tt.answer))
			ih, err := New(h.ui, newConfig("confirm"), loop)
			if err != nil {
				t.Fatal(err)
			}
			actions := []model.Action{{Tool: model.ToolRead, Command: target, Args: map[string]any{"path": target}}}
			err = ih.BeforeExecute(context.Background(), actions, nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("BeforeExecute err = %v, wantErr %v (prompt %v)", err, tt.wantErr, h.ui.titles)
			}
			if got, _ := policy.Check(target); (got == model.PathAllow) != tt.wantFile {
				t.Errorf("after %+v, file verdict = %v, want allow=%v", tt.answer, got, tt.wantFile)
			}
			if got, _ := policy.Check(sibling); (got == model.PathAllow) != tt.wantSibing {
				t.Errorf("after %+v, sibling verdict = %v, want allow=%v", tt.answer, got, tt.wantSibing)
			}
		})
	}
}

// The keys must be named to the human, and named honestly: a grant that says
// "for this session" cannot read like a setting.
func TestReadGrantPromptNamesItsOwnScope(t *testing.T) {
	work, elsewhere := t.TempDir(), t.TempDir()
	target := filepath.Join(elsewhere, "n.txt")
	if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err := model.NewPathPolicy(work, nil, nil, nil, "ask")
	if err != nil {
		t.Fatal(err)
	}
	loop := &agent.Loop{Env: &env.Local{CWD: work}, Paths: policy}
	h := newHarness(answered(Answer{}))
	ih, err := New(h.ui, newConfig("confirm"), loop)
	if err != nil {
		t.Fatal(err)
	}
	if err := ih.BeforeExecute(context.Background(),
		[]model.Action{{Tool: model.ToolRead, Command: target, Args: map[string]any{"path": target}}}, nil); err != nil {
		t.Fatal(err)
	}
	text := strings.Join(h.ui.titles, "\n")
	for _, want := range []string{"/a", "/f", "rest of this session", "agent.read_allow"} {
		if !strings.Contains(text, want) {
			t.Errorf("prompt did not say %q:\n%s", want, text)
		}
	}
}

// A bash prompt must not grow the path keys: `/a` means nothing for a command,
// and an affordance that cannot be honoured is a lie in a prompt.
func TestGrantKeysAbsentForCommands(t *testing.T) {
	work := t.TempDir()
	policy, err := model.NewPathPolicy(work, nil, nil, nil, "ask")
	if err != nil {
		t.Fatal(err)
	}
	loop := &agent.Loop{Env: &env.Local{CWD: work}, Paths: policy}
	h := newHarness(answered(Answer{}))
	ih, err := New(h.ui, newConfig("confirm"), loop)
	if err != nil {
		t.Fatal(err)
	}
	if err := ih.BeforeExecute(context.Background(), []model.Action{{Command: "rm -rf /tmp/x"}}, nil); err != nil {
		t.Fatal(err)
	}
	if text := strings.Join(h.ui.titles, "\n"); strings.Contains(text, "allows this directory") {
		t.Errorf("a command confirmation offered a path grant:\n%s", text)
	}
}

// A grant answers the read's question, not every question behind it. A batch
// that also holds a command must still ask about that command.
func TestReadGrantDoesNotApproveTheRestOfTheBatch(t *testing.T) {
	work, elsewhere := t.TempDir(), t.TempDir()
	target := filepath.Join(elsewhere, "notes.txt")
	if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err := model.NewPathPolicy(work, nil, nil, nil, "ask")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := policy.Check(target); v != model.PathAsk {
		t.Fatalf("precondition: verdict = %v, want ask", v)
	}
	cfg := newConfig("confirm")
	loop := &agent.Loop{Env: &env.Local{CWD: work}, Paths: policy}
	h := newHarness(answered(Answer{Reject: true, Text: "/a"}), answered(Answer{}))
	ih, err := New(h.ui, cfg, loop)
	if err != nil {
		t.Fatal(err)
	}
	actions := []model.Action{
		{Tool: model.ToolRead, Command: target, Args: map[string]any{"path": target}},
		{Tool: model.ToolBash, Command: "echo later", Args: map[string]any{"command": "echo later"}},
	}
	if err := ih.BeforeExecute(context.Background(), actions, nil); err != nil {
		t.Fatalf("BeforeExecute err = %v (prompts %v)", err, h.ui.titles)
	}
	if len(h.ui.kinds) != 2 {
		t.Errorf("asked %d questions, want the read and the command: %s", len(h.ui.kinds), kinds(h))
	}
	if v, _ := policy.Check(target); v != model.PathAllow {
		t.Errorf("the grant was not applied: verdict = %v", v)
	}
	if got := strings.Count(strings.Join(h.ui.titles, "\n"), "Execute 2 action(s)?"); got != 2 {
		t.Errorf("the batch was announced %d times, want the prompt again after the grant: %v", got, h.ui.titles)
	}
}

// A child's question is bubbled through the parent's hooks, which belong to the
// parent's loop. Offering /a there would grant the parent a path it never asked
// to read, while leaving the child's policy untouched.
func TestBubbledQuestionCannotGrantTheParent(t *testing.T) {
	work, elsewhere := t.TempDir(), t.TempDir()
	target := filepath.Join(elsewhere, "notes.txt")
	if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err := model.NewPathPolicy(work, nil, nil, nil, "ask")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := policy.Check(target); v != model.PathAsk {
		t.Fatalf("precondition: verdict = %v, want ask", v)
	}
	loop := &agent.Loop{Env: &env.Local{CWD: work}, Paths: policy}
	h := newHarness(answered(Answer{Reject: true, Text: "/a"}))
	ih, err := New(h.ui, newConfig("confirm"), loop)
	if err != nil {
		t.Fatal(err)
	}
	action := model.Action{Tool: model.ToolRead, Command: target, Args: map[string]any{"path": target}}
	err = ih.BeforeExecute(context.Background(), []model.Action{action}, map[string]any{"bubbled": true})
	if err == nil {
		t.Fatal("a bubbled /a answer was accepted as a grant")
	}
	if got, _ := policy.Check(target); got == model.PathAllow {
		t.Error("the parent's path policy was widened by a child's question")
	}
	if strings.Contains(strings.Join(h.ui.titles, "\n"), "/a allows this directory") {
		// The prompt must not offer a key that cannot take effect.
		t.Errorf("bubbled prompt offered a standing grant: %v", h.ui.titles)
	}
}
