package main

import (
	"context"
	"io"
	"testing"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/ui"
)

// scriptedUI is the smallest front end that can satisfy the loop's hooks. It
// renders nothing and answers no questions: the harness runs these sessions in
// yolo mode with confirm_exit off, so the only thing a front end owes the loop
// is a place for streamed text and messages to go. Tests that want to see what
// happened read the transcript, the session row or the trajectory the loop
// wrote, not this fake.
type scriptedUI struct{}

func (scriptedUI) Reasoning(string)      {}
func (scriptedUI) Content(string)        {}
func (scriptedUI) Message(model.Message) {}
func (scriptedUI) Ask(context.Context, ui.Question) (ui.Answer, error) {
	return ui.Answer{}, nil
}
func (scriptedUI) Interactive() bool { return false }

// runBuiltLoop installs a scripted front end on a session that buildRun (or the
// window's reopen seam) already assembled, then runs one task through the same
// loop and hooks a real front end would use. Writing the trajectory is left to
// the loop's own config so the document under test is one the agent produced.
func runBuiltLoop(t *testing.T, cfg *agent.Config, loop *agent.Loop, task, out string) map[string]any {
	t.Helper()
	cfg.Mode.Set("yolo")
	cfg.ConfirmExit = false
	cfg.OutputPath = out
	h, err := ui.New(scriptedUI{}, cfg, loop)
	if err != nil {
		t.Fatalf("installing hooks: %v", err)
	}
	loop.Hooks = h
	info, err := loop.Run(context.Background(), task)
	if err != nil {
		t.Fatalf("run %q: %v", task, err)
	}
	return info
}

// testSpecs is the argv-free spelling of the -c overrides a test needs. The
// ladder still reads them exactly as it reads a typed spec; only the flag
// parsing step is gone with the one-shot CLI.
func testSpecs(extra ...string) stringList {
	return append(stringList{}, extra...)
}

// runFresh builds and runs a new conversation. The returned run owns the store
// and process, so the caller closes it with closeStore.
func runFresh(t *testing.T, url, task, out string, extra ...string) (*miniRun, map[string]any) {
	t.Helper()
	o := &options{modelName: "test-model", url: url, configSpecs: testSpecs(extra...)}
	r, err := buildRun(o, devNullStdin(t), io.Discard, ui.NewLogTarget(io.Discard), true)
	if err != nil {
		t.Fatalf("buildRun: %v", err)
	}
	return r, runBuiltLoop(t, r.AgentCfg, r.Loop, task, out)
}

// emptyRun assembles the process without a conversation, which is what a bare
// window starts with. Resume is a GUI action: the caller reopens a row through
// this run's Proc rather than naming it on the command line.
func emptyRun(t *testing.T, url string, extra ...string) *miniRun {
	t.Helper()
	o := &options{modelName: "test-model", url: url, configSpecs: testSpecs(extra...)}
	r, err := buildRun(o, devNullStdin(t), io.Discard, ui.NewLogTarget(io.Discard), false)
	if err != nil {
		t.Fatalf("buildRun: %v", err)
	}
	return r
}

// runReopened continues an existing row through the window's reopen seam and
// runs one more task on it. The returned options carry the session the window
// would show; its Closer ends the session as closing a tab would.
func runReopened(t *testing.T, r *miniRun, id, task, out string) (ui.GUIOptions, map[string]any) {
	t.Helper()
	opts, err := r.reopenSession(id)
	if err != nil {
		t.Fatalf("reopenSession(%s): %v", id, err)
	}
	if opts.Closer != nil {
		t.Cleanup(func() { _ = opts.Closer() })
	}
	return opts, runBuiltLoop(t, opts.Cfg, opts.Loop, task, out)
}
