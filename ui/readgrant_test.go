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
		keys       string
		wantErr    bool
		wantFile   bool // the file itself allowed afterwards
		wantSibing bool // and a sibling in the same directory
	}{
		{"Enter runs once and asks again next time", "\n", false, false, false},
		{"/a allows the directory for the session", "/a\n", false, true, true},
		{"/f allows just the file", "/f\n", false, true, false},
		{"a typed comment still rejects", "not that path\n", true, false, false},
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
			h := newHarness(t, newConfig("confirm"), tt.keys, true)
			ih, err := New(h.ui, newConfig("confirm"), loop)
			if err != nil {
				t.Fatal(err)
			}
			actions := []model.Action{{Tool: model.ToolRead, Command: target, Args: map[string]any{"path": target}}}
			err = ih.BeforeExecute(context.Background(), actions, nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("BeforeExecute err = %v, wantErr %v (%s)", err, tt.wantErr, h.out.String())
			}
			if got, _ := policy.Check(target); (got == model.PathAllow) != tt.wantFile {
				t.Errorf("after %q, file verdict = %v, want allow=%v", tt.keys, got, tt.wantFile)
			}
			if got, _ := policy.Check(sibling); (got == model.PathAllow) != tt.wantSibing {
				t.Errorf("after %q, sibling verdict = %v, want allow=%v", tt.keys, got, tt.wantSibing)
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
	h := newHarness(t, newConfig("confirm"), "\n", true)
	ih, err := New(h.ui, newConfig("confirm"), loop)
	if err != nil {
		t.Fatal(err)
	}
	if err := ih.BeforeExecute(context.Background(),
		[]model.Action{{Tool: model.ToolRead, Command: target, Args: map[string]any{"path": target}}}, nil); err != nil {
		t.Fatal(err)
	}
	text := h.out.String()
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
	h := newHarness(t, newConfig("confirm"), "\n", true)
	ih, err := New(h.ui, newConfig("confirm"), loop)
	if err != nil {
		t.Fatal(err)
	}
	if err := ih.BeforeExecute(context.Background(), []model.Action{{Command: "rm -rf /tmp/x"}}, nil); err != nil {
		t.Fatal(err)
	}
	if text := h.out.String(); strings.Contains(text, "allows this directory") {
		t.Errorf("a command confirmation offered a path grant:\n%s", text)
	}
}
