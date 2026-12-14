package ui

import (
	"fyne.io/fyne/v2/container"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// waitFor polls a condition until the deadline, so an assertion never races
// the toolkit goroutine.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		// The deferred work a test is waiting for arrives through the queue, so
		// polling without draining it would only ever see the state as of the
		// last synchronization point.
		drainPosts()
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// turnWithActions is an assistant message whose only content is one command:
// the shape a confirm-mode run hands the UI before executing anything.
func turnWithActions(cmd string) model.Message {
	return model.Message{
		"role":    "assistant",
		"content": "turn",
		"extra":   map[string]any{"actions": []model.Action{{Command: cmd, ToolCallID: "c"}}, "cost": 1.0},
	}
}

// normalizeTraj reduces a trajectory file to the bytes that must agree across
// frontends.
func normalizeTraj(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var traj map[string]any
	if err := json.Unmarshal(data, &traj); err != nil {
		t.Fatal(err)
	}
	stripVolatile(traj)
	if info, ok := traj["info"].(map[string]any); ok {
		if cfg, ok := info["config"].(map[string]any); ok {
			delete(cfg, "agent")
			delete(cfg, "environment")
		}
	}
	out, _ := json.Marshal(traj)
	return string(out)
}

// stripVolatile removes the fields that legitimately differ between runs.
func stripVolatile(v any) {
	switch t := v.(type) {
	case map[string]any:
		for _, k := range []string{"timestamp", "elapsed_seconds", "outputs", "response", "cwd", "base_url", "model", "output_path", "tcr_path"} {
			delete(t, k)
		}
		for _, child := range t {
			stripVolatile(child)
		}
	case []any:
		for _, child := range t {
			stripVolatile(child)
		}
	}
}

// guiPane is a test handle on the GUI. The headless driver executes fyne.Do
// work inline, so the handle serialises deliveries with one mutex: exactly
// one "update goroutine" at a time. mu is a pointer so copying the handle
// keeps every delivery and assertion on the same lock.
type guiPane struct {
	*GUI
	v  *guiView
	mu *sync.Mutex
	q  *postQueue
}

// postQueue is the harness's stand-in for the toolkit event loop.
//
// Fyne's real driver marshals fyne.Do onto the one thread that owns the canvas;
// the software test driver documents the same rule and then runs the closure
// wherever it was called from (test/driver.go:53-56). So a `post` that simply
// invokes fn hands the view's state to whatever goroutine posted it - and every
// deferred pass in the view is scheduled by time.AfterFunc, whose callbacks run
// on the Go timer goroutine. That is the whole race: not a production bug, but a
// test double that kept the ordering guarantee and silently dropped the thread
// affinity the code depends on. All 166 reports in this package had a timer
// goroutine on one side and the test goroutine on the other.
//
// So posts are queued rather than executed, and the test goroutine - the one the
// driver says owns the canvas - drains the queue at every synchronization point.
type postQueue struct {
	mu    sync.Mutex
	items []func()
}

func (q *postQueue) add(fn func()) {
	q.mu.Lock()
	q.items = append(q.items, fn)
	q.mu.Unlock()
}

// drain runs everything queued, in order, on the calling goroutine - including
// anything a queued closure posts itself, which is why this loops rather than
// popping a snapshot.
func (q *postQueue) drain() {
	for {
		q.mu.Lock()
		if len(q.items) == 0 {
			q.mu.Unlock()
			return
		}
		fn := q.items[0]
		q.items = q.items[1:]
		q.mu.Unlock()
		fn()
	}
}

// activeQueue is the pane under test. One GUI per test, and this package runs no
// test in parallel, so the queue a timer posts into is never ambiguous.
var activeQueue *postQueue

func drainPosts() {
	if q := activeQueue; q != nil {
		q.drain()
	}
}

func (p *guiPane) do(fn func()) {
	// Anything already deferred happened before this call, so it runs first;
	// anything this call posts runs before it returns, so a test can assert on
	// the result immediately, as it always could.
	drainPosts()
	p.mu.Lock()
	fn()
	p.mu.Unlock()
	drainPosts()
}

// attachPane wraps a GUI in the test pane. Any GUI built directly by a test
// needs one, and it must share the queue that was injected at construction -
// assigning g.post afterwards is the race the Post option exists to remove.
func attachPane(g *GUI, q *postQueue) *guiPane {
	return &guiPane{GUI: g, v: g.v, mu: new(sync.Mutex), q: q}
}

// newTestQueue returns the harness's stand-in event loop and makes it current
// for the duration of the test, so a deferred pass lands on the goroutine that
// owns the canvas instead of the timer that scheduled it.
func newTestQueue(t *testing.T) *postQueue {
	t.Helper()
	q := &postQueue{}
	previous := activeQueue
	activeQueue = q
	t.Cleanup(func() { activeQueue = previous })
	return q
}

func newGUIForTest(t *testing.T, c *agent.Config, l *agent.Loop) *guiPane {
	t.Helper()
	q := newTestQueue(t)
	g := NewGUI(GUIOptions{
		Cfg: c, Loop: l,
		Model:      &model.Sushi{Model: "test-model", BaseURL: "http://127.0.0.1:1"},
		ConfigName: "mini",
		App:        test.NewApp(),
		Post:       q.add,
	})
	if l != nil {
		h, err := New(g, c, l)
		if err != nil {
			t.Fatal(err)
		}
		l.Hooks = h
	}
	p := attachPane(g, q)
	g.v.paintGap = 0 // tests read the live area right after each chunk
	return p
}

// transcriptText renders the whole transcript (committed areas plus the live
// pair) as plain text: the scrollback, give or take the pixels.
func transcriptText(o fyne.CanvasObject) string {
	switch t := o.(type) {
	case *area:
		return transcriptText(t.header) + "\n" + transcriptText(t.body)
	case *widget.Card:
		return transcriptText(t.Content)
	case *widget.RichText:
		var b strings.Builder
		for _, s := range t.Segments {
			switch seg := s.(type) {
			case *widget.TextSegment:
				b.WriteString(seg.Text)
			case *widget.CodeBlockSegment:
				b.WriteString(seg.Text)
			}
		}
		return b.String()
	case *widget.Label:
		return t.Text
	case *widget.TextGrid:
		return t.Text()
	case *container.Scroll:
		return transcriptText(t.Content)
	case *container.Split:
		// A Split is a widget, not a container: its children are fields rather
		// than an Objects slice, so a walker that does not know the type stops
		// dead at a divider and reports an empty transcript. Both sides are read
		// because either can hold the thing an assertion is looking for - the
		// input area sits on one, the rail on the other.
		return transcriptText(t.Leading) + "\n" + transcriptText(t.Trailing)
	case *widget.Accordion:
		parts := make([]string, 0, len(t.Items)*2)
		for _, it := range t.Items {
			parts = append(parts, "["+it.Title+"]", transcriptText(it.Detail))
		}
		return strings.Join(parts, "\n")
	case *fyne.Container:
		parts := make([]string, 0, len(t.Objects))
		for _, c := range t.Objects {
			parts = append(parts, transcriptText(c))
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func (p *guiPane) transcript() string {
	var s string
	p.do(func() {
		// body holds the materialized window - committed rows and, at the end,
		// the live streaming row - so one walk covers committed and active.
		parts := make([]string, 0, len(p.v.body.Objects))
		for _, o := range p.v.body.Objects {
			parts = append(parts, transcriptText(o))
		}
		s = strings.Join(parts, "\n")
	})
	return s
}

func (p *guiPane) panel() string {
	var s string
	p.do(func() {
		parts := make([]string, 0, len(p.v.panel.Objects))
		for _, o := range p.v.panel.Objects {
			parts = append(parts, transcriptText(o))
		}
		s = strings.Join(parts, "\n")
	})
	return s
}

func (p *guiPane) status() string { var s string; p.do(func() { s = p.v.status.Text }); return s }
func (p *guiPane) value() string  { var s string; p.do(func() { s = p.v.editor.Text }); return s }
func (p *guiPane) panelShown() bool {
	var b bool
	p.do(func() { b = p.v.card.Visible() })
	return b
}

func (p *guiPane) typeText(s string) {
	p.do(func() {
		e := p.v.editor
		e.SetText(s)
		// SetText leaves the caret where it was; typed text continues at the
		// end, so place the caret there before the next keystroke.
		lines := strings.Split(s, "\n")
		e.CursorRow = len(lines) - 1
		e.CursorColumn = utf8.RuneCountInString(lines[len(lines)-1])
	})
}

func (p *guiPane) key(name fyne.KeyName) {
	p.do(func() { p.v.editor.TypedKey(&fyne.KeyEvent{Name: name}) })
}

func (p *guiPane) enter() { p.key(fyne.KeyReturn) }

func (p *guiPane) shiftEnter() {
	p.do(func() {
		p.v.editor.KeyDown(&fyne.KeyEvent{Name: desktop.KeyShiftLeft})
		p.v.editor.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn})
		p.v.editor.KeyUp(&fyne.KeyEvent{Name: desktop.KeyShiftLeft})
	})
}

func (p *guiPane) esc() { p.key(fyne.KeyEscape) }

func (p *guiPane) rune(r rune) { p.do(func() { p.v.editor.TypedRune(r) }) }

func (p *guiPane) shortcut(key fyne.KeyName, mods fyne.KeyModifier) {
	p.do(func() {
		p.v.editor.TypedShortcut(&desktop.CustomShortcut{KeyName: key, Modifier: mods})
	})
}

// askG runs a question from the test goroutine so the test can then answer it
// with synthetic key presses, exactly as the window would.
func askG(t *testing.T, p *guiPane, q Question) <-chan Answer {
	t.Helper()
	got := make(chan Answer, 1)
	go func() {
		ans, err := p.Ask(context.Background(), q)
		if err != nil {
			ans = Answer{}
		}
		got <- ans
	}()
	waitFor(t, "the question to reach the panel", func() bool {
		return p.HasQuestion() && p.panelShown()
	})
	return got
}

// TestRefusedPutsTheReasonInTheCallResult is the contract the harness now keeps
// with itself: a refused batch is reported once, per call, in the slot the model
// reads to find out what happened to a call - and a human who refused without
// typing anything gets no message at all rather than an empty turn.
func TestRefusedPutsTheReasonInTheCallResult(t *testing.T) {
	in := refused("refused by the user; do not re-run these commands unchanged", 2,
		userWords("no, use printf instead", "UserRejection")).(*model.Interrupt)
	if len(in.Observations) != 2 {
		t.Fatalf("two refused actions produced %d observations", len(in.Observations))
	}
	for i, r := range in.Observations {
		if r.ReturnCode != -1 {
			t.Errorf("observation %d returncode = %d, want -1", i, r.ReturnCode)
		}
		if !strings.Contains(r.ExceptionInfo, "do not re-run these commands unchanged") {
			t.Errorf("observation %d carries no reason: %q", i, r.ExceptionInfo)
		}
	}
	if len(in.Messages) != 1 {
		t.Fatalf("the human's comment became %d messages", len(in.Messages))
	}
	if got, _ := in.Messages[0]["content"].(string); got != "no, use printf instead" {
		t.Errorf("comment = %q, want it verbatim", got)
	}

	silent := refused("the user took the batch back", 1, userWords("   ", "UserRejection")).(*model.Interrupt)
	if len(silent.Messages) != 0 {
		t.Errorf("an empty refusal comment still produced %d messages", len(silent.Messages))
	}
	if len(silent.Observations) != 1 {
		t.Error("dropping the message must not drop the reason the calls did not run")
	}
}

func TestGUIConfirmPanelDrivesTheLoop(t *testing.T) {
	dir := t.TempDir()
	c := newConfig("confirm")
	c.OutputPath = filepath.Join(dir, "gui.traj.json")
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi", "echo done", withUsage(submit("done\n"), 1000, 34)),
		Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { _, _ = l.Run(ctx, "make a file then submit"); close(done) }()

	waitFor(t, "the first confirmation", func() bool {
		return p.HasQuestion() && p.panelShown()
	})
	q := p.PendingQuestion()
	if q.Kind != AskConfirm || len(q.Actions) != 1 || q.Actions[0].Command != "echo hi" {
		t.Fatalf("question = %+v", q)
	}
	panel := p.panel()
	for _, want := range []string{"echo hi", "Execute 1 action(s)?", "enter to confirm"} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel missing %q: %s", want, panel)
		}
	}
	p.enter() // empty editor + enter confirms

	waitFor(t, "the second confirmation", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskConfirm
	})
	p.enter()

	waitFor(t, "the exit confirmation", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskNewTask
	})
	if panel := p.panel(); !strings.Contains(panel, "Agent is ready") {
		t.Errorf("panel = %q", panel)
	}
	p.enter() // no-op: an empty enter re-asks, it never ends the run
	select {
	case <-done:
		t.Fatal("an empty enter at the exit prompt ended the run")
	case <-time.After(300 * time.Millisecond):
	}
	waitFor(t, "the exit prompt after the no-op enter", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskNewTask
	})
	p.finishRun()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never finished")
	}
	data, err := os.ReadFile(c.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	var traj map[string]any
	if err := json.Unmarshal(data, &traj); err != nil {
		t.Fatal(err)
	}
	info := traj["info"].(map[string]any)
	if info["exit_status"] != "Submitted" || info["submission"] != "done\n" {
		t.Errorf("info = %#v", info)
	}
	scroll := p.transcript()
	for _, want := range []string{"LLM output · in: 1000 out: 34", "exit 0", "hi"} {
		if !strings.Contains(scroll, want) {
			t.Errorf("transcript missing %q:\n%s", want, scroll)
		}
	}
}

// TestGUITypeToReject: prose at the confirm prompt is a rejection comment,
// a bare y is the confirm shortcut.
func TestGUITypeToReject(t *testing.T) {
	c := newConfig("confirm")
	c.ConfirmExit = false
	// The sentinel echo is an ordinary command now, so a no-action turn must
	// follow it to end the run.
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo not-run", submitCmd, submit("done")), Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()

	waitFor(t, "the confirmation", p.HasQuestion)
	p.typeText("use printf instead")
	p.enter()
	waitFor(t, "the second confirmation", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskConfirm
	})
	p.rune('y') // bare y on the empty editor confirms
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never finished")
	}
	// The comment reaches the history as the human's own message; the fact that
	// the call did not run, with the reason, reaches it as that call's result.
	// Neither one speaks in the other's voice.
	if !containsContent(l.Messages(), "use printf instead") {
		t.Errorf("the rejection comment never reached the history:\n%s", contentsOf(l.Messages()))
	}
	// (The reason is asserted in TestRefusedPutsTheReasonInTheCallResult and
	// TestRefusedObservationsReachTheHistory. This scripted model's observation
	// template renders rc and output only, so the reason is not visible in its
	// history - asserting it here would be a test that cannot fail.)
	if containsContent(l.Messages(), "The user rejected your commands") {
		t.Error("the harness is narrating a refusal as a message the user sent again")
	}
	if containsContent(l.Messages(), "|not-run") {
		t.Error("the rejected command ran")
	}
}

// TestGUINextTurnAtTheReadyLineIsTheHuman is the other half of the report: the
// next thing typed when the agent comes back to rest is the conversation going
// on, not a discrete task the harness announces. A session's turns build on each
// other, and the transcript should not imply otherwise.
func TestGUINextTurnAtTheReadyLineIsTheHuman(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = true
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi", submit("done"), "echo the follow-up", submit("done")),
		Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()

	waitFor(t, "the ready prompt", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskNewTask
	})
	p.typeText("now check it against the README")
	p.enter()
	// Waits for this turn's own text, not for a user card to exist: the session's
	// opening task is a user card now that it reaches the transcript as a message
	// instead of as the window's memory of the task, so any-user-card would be
	// satisfied before the typed turn arrived at all.
	waitFor(t, "the typed turn to reach the history", func() bool {
		return containsContent(l.Messages(), "now check it against the README")
	})
	if a := p.firstArea("harness"); a != nil {
		t.Errorf("the human's next turn was attributed to the harness: %q", headerText(a))
	}
	waitFor(t, "the follow-up turn to run", func() bool { return l.Snapshot().Calls >= 2 })
	// The counter reaches 2 when the follow-up call *begins*, not when it ends, so
	// the turn may still be running here - and ending mid-turn takes the no-prompt
	// path into the quit guard, which is right for a human and a timeout for a
	// test that never presses again. Wait for the prompt to be standing.
	// Same race as the one recorded for TestGUITrajectoryMatchesPrintMode in §7.
	waitFor(t, "the ready prompt after the follow-up", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskNewTask
	})
	p.finishRun()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("End session did not end the run\ntranscript:\n%s", p.transcript())
	}
}

// badCall is a turn the harness cannot let repeat forever: an assistant message
// whose tool call is malformed, so the parser refuses it and the loop counts it.
func badCall() model.Message {
	return model.Message{
		"role":    "assistant",
		"content": "",
		"extra":   map[string]any{"format_error": true, "billed": true, "cost": 1.0},
	}
}

// areaLabelFor names the side of the transcript the first area carrying text was
// put on: "user" for the human's own words, "harness" for the harness talking
// about an exchange.
func areaLabelFor(p *guiPane, text string) string {
	var label string
	p.do(func() {
		var walk func(o fyne.CanvasObject) bool
		walk = func(o fyne.CanvasObject) bool {
			if a, ok := o.(*area); ok {
				// transcriptText renders an area the same way p.transcript does,
				// header and body: a.stack alone misses the line the label is
				// attached to.
				if strings.Contains(transcriptText(o), text) {
					label = a.label
					return true
				}
			}
			if c, ok := o.(*fyne.Container); ok {
				for _, ch := range c.Objects {
					if walk(ch) {
						return true
					}
				}
			}
			return false
		}
		// The committed rows, which is where a message card lands - the same
		// starting point transcript() reads.
		for _, o := range p.v.body.Objects {
			if walk(o) {
				return
			}
		}
	})
	return label
}

// TestGUIRepeatedFailuresHandToTheUser is the GUI half of the breaker rule. A run
// whose tool calls kept failing wrote its own exit row, and a finished last
// session takes the window down with it (guiView.showRunDone) - so the program
// quit on a human who had been asked nothing at all. The breaker now stops the
// agent and hands it over instead: the transcript says why, the prompt asks for
// guidance, and what the human types is what the model reads next.
func TestGUIRepeatedFailuresHandToTheUser(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = true
	c.MaxConsecutiveFormatErrors = 2
	l := &agent.Loop{Cfg: c, Model: outputs(t, badCall(), badCall(), submit("steered")),
		Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "keep failing"); close(done) }()

	waitFor(t, "the guidance prompt", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskNewTask
	})
	select {
	case <-done:
		t.Fatalf("the run ended instead of handing over\nmessages:\n%s", contentsOf(l.Messages()))
	default:
	}
	if p.sh.quitting.Load() {
		t.Fatal("repeated tool call failures started to quit the program")
	}
	if title := p.PendingQuestion().Title; !strings.Contains(title, "repeated tool call failures") {
		t.Errorf("prompt = %q, want it to say the agent is stuck, not ready", title)
	}
	if got := p.transcript(); !strings.Contains(got, "came back malformed") {
		t.Errorf("the transcript never said why the agent stopped:\n%s", got)
	}
	// The note reports on the exchange, so it must not read as something the
	// human typed - that is how a harness apology becomes the user's problem.
	if got := areaLabelFor(p, "came back malformed"); got != "harness" {
		t.Errorf("the failure note was shown as %q, want the harness's own line", got)
	}

	p.typeText("call bash with a command argument")
	p.enter()
	// The run continues: the next thing the model sees is the human's guidance,
	// and the prompt that follows is the ordinary ready one, which is the proof
	// the breaker re-armed rather than ending on the next slip.
	waitFor(t, "the ready prompt after the guidance", func() bool {
		return p.HasQuestion() && strings.Contains(p.PendingQuestion().Title, "Agent is ready")
	})
	if !containsContent(l.Messages(), "call bash with a command argument") {
		t.Errorf("the guidance never reached the history:\n%s", contentsOf(l.Messages()))
	}
	p.finishRun()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("End session did not end the run\ntranscript:\n%s", p.transcript())
	}
}

func TestGUIEscCancelsTheTurn(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Model: outputs(t, "sleep 30"), Env: &env.Local{Timeout: 30 * time.Second}}
	p := newGUIForTest(t, c, l)
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()

	waitFor(t, "the command to start", func() bool { return l.Snapshot().Calls == 1 })
	p.esc()
	if scroll := p.transcript(); !strings.Contains(scroll, "cancelling this turn…") {
		t.Errorf("cancel note missing:\n%s", scroll)
	}
	waitFor(t, "the interruption prompt", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskInterrup
	})
	p.typeText("that took too long")
	p.enter()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("esc did not interrupt the running command\nmessages:\n%s", contentsOf(l.Messages()))
	}
	if !containsContent(l.Messages(), "that took too long") {
		t.Errorf("comment missing:\n%s", contentsOf(l.Messages()))
	}
	if containsContent(l.Messages(), "Interrupted by user:") {
		t.Error("the human's comment is being quoted back at the model in the harness's voice")
	}

	// And it is the human's own card. This is the reported bug: the comment
	// landed in a harness card because the view derived authorship from
	// interrupt_type with an allowlist of the human's kinds, so a kind that was
	// never enumerated defaulted to the harness's side.
	if p.firstArea("user") == nil {
		t.Errorf("the interruption comment did not render as a right-justified user card:\n%s", p.transcript())
	}
	if a := p.firstArea("harness"); a != nil {
		t.Errorf("the interruption comment was attributed to the harness: %q", headerText(a))
	}
}

// TestGUITranscriptSideFollowsAuthorship is the same rule as a table, because
// the interesting case is the one nobody has thought of yet: a human-typed
// message must read as the human's whether or not its interrupt_type appears
// below, and a harness report must not read as theirs however much it quotes
// them.
func TestGUITranscriptSideFollowsAuthorship(t *testing.T) {
	cases := []struct {
		name string
		b    block
		want string
	}{
		{"the first task", block{kind: "user", text: "do this"}, "user"},
		{"steering", block{kind: "user", subtype: "UserSteering", text: "check the README first"}, "user"},
		{"what gets typed at the ready line", block{kind: "user", subtype: "UserNewTask", text: "The user added a new task: fix it"}, "user"},
		{"a comment typed after an interrupt", block{kind: "user", subtype: "UserInterruption", typed: true, text: "that took too long"}, "user"},
		{"a rejection comment, verbatim as it is now stored", block{kind: "user", subtype: "UserRejection", typed: true, text: "no, use printf instead"}, "user"},
		{"the same rejection from an old transcript, where the harness wrote the sentence", block{kind: "user", subtype: "UserRejection", text: "Commands not executed. The user rejected your commands with the following message: nope"}, "harness"},
		{"a kind invented after this test was written", block{kind: "user", subtype: "SomeFutureKind", typed: true, text: "hi"}, "user"},
		{"a rejection the harness words", block{kind: "user", subtype: "UserRejection", text: "Commands not executed."}, "harness"},
		{"a cancellation the human never commented on", block{kind: "user", subtype: "UserInterruption", text: "Temporary interruption caught."}, "harness"},
		{"a format error", block{kind: "user", subtype: "FormatError", text: "no action parsed"}, "harness"},
		{"a job update", block{kind: "user", subtype: "JobUpdate", text: "the training run finished"}, "harness"},
		{"a parent agent's message to a child", block{kind: "user", subtype: "ParentMessage", text: "stop and report"}, "harness"},
	}
	for _, tc := range cases {
		got, align := messageKindLabel(tc.b)
		if got != tc.want {
			t.Errorf("%s: label = %q, want %q", tc.name, got, tc.want)
		}
		wantAlign := fyne.TextAlignLeading
		if tc.want == "user" {
			wantAlign = fyne.TextAlignTrailing
		}
		if align != wantAlign {
			t.Errorf("%s: align = %v, want %v", tc.name, align, wantAlign)
		}
	}
}

// TestGUIAuthorshipTravelsInTheMessage checks the carrier, not the reading: the
// marker has to ride the same model.Message the session store writes and replays,
// or the fix only covers the keystroke that made it.
func TestGUIAuthorshipTravelsInTheMessage(t *testing.T) {
	test.NewApp()

	spoken := userWords("that took too long", model.KindUserInterruption).(*model.Interrupt).Messages[0]
	b, show := messageBlock(spoken, "h", func() {}, nil)
	if !show {
		t.Fatal("the interruption comment was not shown at all")
	}
	if !b.typed {
		t.Errorf("the message reached the block with no authorship: extra = %#v", spoken["extra"])
	}
	if got, _ := messageKindLabel(b); got != "user" {
		t.Errorf("label = %q, want user", got)
	}

	reported := interruptUser("Temporary interruption caught.", model.KindUserInterruption).(*model.Interrupt).Messages[0]
	b2, _ := messageBlock(reported, "h", func() {}, nil)
	if b2.typed {
		t.Error("a harness report about a cancellation claims the human spoke it")
	}
	if got, _ := messageKindLabel(b2); got != "harness" {
		t.Errorf("label = %q, want harness", got)
	}
}

// TestGUIReclaimsFocusAfterClickingElsewhere: tapping a non-focusable object
// clears canvas focus (Fyne's behaviour), and the entry must take it back
// immediately - the "input box stopped accepting input" regression.
func TestGUIReclaimsFocusAfterClickingElsewhere(t *testing.T) {
	c := newConfig("confirm")
	p := newGUIForTest(t, c, &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}})
	p.do(func() { p.prepareTranscript() })
	p.do(func() { p.v.start() })
	focused := func() bool {
		var ok bool
		p.do(func() { ok = p.v.win.Canvas().Focused() == p.v.editor })
		return ok
	}
	if !focused() {
		t.Fatal("start() must leave the input focused")
	}
	p.v.win.Canvas().Focus(nil) // a tap on a bubble / scrollbar / blank space
	waitFor(t, "the entry to reclaim focus", focused)
}

// TestGUIEscAtIdleNeverQuits: leaving the window is /quit or the native quit
// hotkey only - esc must not open a prompt that swallows keystrokes, and the
// input box must keep accepting text (that is where new tasks are typed).
func TestGUIEscAtIdleNeverQuits(t *testing.T) {
	c := newConfig("confirm")
	p := newGUIForTest(t, c, &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}})
	p.do(func() { p.prepareTranscript() })
	p.esc()
	// esc must not start leaving: that is /quit or the native hotkey.
	if strings.Contains(p.transcript(), "Quit?") {
		t.Errorf("esc opened a quit prompt:\n%s", p.transcript())
	}
	p.rune('q')
	if p.value() != "q" {
		t.Errorf("typing was swallowed after esc: %q", p.value())
	}
}

// TestGUIPanelTakesNoCommands is the migration's own regression test. The window
// has a menu bar, so the slash words are not commands here any more: empty enter
// still confirms, and "/y" is what the human typed, which at a confirm panel means
// a rejection comment. A word in the box where someone explains themselves must
// never be read as consent.
func TestGUIPanelTakesNoCommands(t *testing.T) {
	c := newConfig("confirm")
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{}}
	p := newGUIForTest(t, c, l)

	got := askG(t, p, Question{Kind: AskConfirm, Title: confirmationTitle(1, "", ""), Cfg: c})
	p.typeText("")
	p.enter()
	if ans := <-got; ans.Reject {
		t.Errorf("empty enter must confirm, got %+v", ans)
	}

	got = askG(t, p, Question{Kind: AskConfirm, Title: confirmationTitle(1, "", ""), Cfg: c})
	p.typeText("/y")
	p.enter()
	if ans := <-got; !ans.Reject || ans.Text != "/y" {
		t.Errorf(`"/y" should now be ordinary text, got %+v`, ans)
	}
	if c.Mode.Get() == "yolo" {
		t.Error("typing /y at the panel switched the mode")
	}

	// /h used to print the help block into the transcript and leave the prompt
	// standing. Now it answers, because Help is a menu and the input is prose.
	got = askG(t, p, Question{Kind: AskConfirm, Title: confirmationTitle(1, "", ""), Cfg: c})
	p.typeText("/h")
	p.enter()
	if ans := <-got; ans.Text != "/h" {
		t.Errorf(`"/h" should answer as text, got %+v`, ans)
	}
	if strings.Contains(p.transcript(), "switch to yolo mode") {
		t.Error("the slash help block still prints in the window")
	}
}

// TestGUISlashInputIsOrdinaryText covers the live path: text that begins with "/"
// is steering, delivered to the model verbatim. It used to be a control surface,
// which made "/tmp/mini.log has the traceback" an unsendable sentence.
func TestGUISlashInputIsOrdinaryText(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}}
	l.Model = &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnWithActions("sleep 0.4"),
		submit("done"),
	}}
	p := newGUIForTest(t, c, l)
	if p.UsesSlashCommands() {
		t.Fatal("the window must report that it has no command line")
	}
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()
	waitFor(t, "the run to start", func() bool { return l.Running() })
	p.typeText("/tmp/mini.log has the error")
	p.enter()
	waitFor(t, "the text to land in the history", func() bool {
		return containsContent(l.Messages(), "/tmp/mini.log has the error")
	})
	<-done
}

// TestGUIMultilineIsAKeystroke: shift+enter inserts a newline, enter sends -
// there is no multi-line mode to be stuck in, and /m says so.
func TestGUIMultilineIsAKeystroke(t *testing.T) {
	c := newConfig("confirm")
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{}}
	p := newGUIForTest(t, c, l)
	got := askG(t, p, Question{Kind: AskTask, Title: TaskPrompt, Cfg: c})

	p.typeText("one")
	p.shiftEnter()
	if p.value() != "one\n" {
		t.Fatalf("shift+enter did not insert a newline: %q", p.value())
	}
	if !p.HasQuestion() {
		t.Fatal("shift+enter must not submit")
	}
	p.typeText("one\ntwo")
	p.enter()
	if ans := <-got; ans.Text != "one\ntwo" {
		t.Errorf("answer = %+v, want the multi-line text sent by enter", ans)
	}

	// /m is gone with the rest of the command line: multi-line input was never a
	// mode here, it is shift+enter, so the word is just text the human typed.
	got = askG(t, p, Question{Kind: AskTask, Title: TaskPrompt, Cfg: c})
	p.typeText("/m")
	p.enter()
	if ans := <-got; ans.Text != "/m" {
		t.Errorf(`"/m" should be ordinary text now, got %+v`, ans)
	}
}

// TestGUICommandAtPromptDoesNotDeadlock guards the regression that text shaped
// like an old command must leave the loop alive: it is answered, not swallowed,
// and a prompt nobody resolves is a hung window.
func TestGUICommandAtPromptDoesNotDeadlock(t *testing.T) {
	for _, cmd := range []string{"/y", "/c", "/u", "/h", "/t", "/m"} {
		t.Run(cmd, func(t *testing.T) {
			c := newConfig("confirm")
			c.ConfirmExit = false
			l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi", submit("done")), Env: &env.Local{Timeout: 10 * time.Second}}
			p := newGUIForTest(t, c, l)
			done := make(chan struct{})
			go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()
			waitFor(t, "the confirmation", p.HasQuestion)
			p.typeText(cmd)
			p.enter()
			for i := 0; i < 6 && !isClosed(done); i++ {
				if p.HasQuestion() {
					// Nothing typed here is a command any more, so every entry
					// is an answer and the scripted turn ends the run.
					p.enter()
				}
				time.Sleep(30 * time.Millisecond)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%q left the window deadlocked", cmd)
			}
		})
	}
}

func TestGUISteeringLandsInTheHistory(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}}
	l.Model = &model.Deterministic{CostPerCall: 1, ObsTemplate: "{{ .output.returncode }}|{{ .output.output }}", Outputs: []model.Message{
		turnWithActions("/sleep 0.4"),
		turnWithActions("echo first-turn"),
		submit("done"),
	}}
	p := newGUIForTest(t, c, l)
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()
	waitFor(t, "the run to start", func() bool { return l.Running() })
	p.typeText("check the README first")
	p.enter()
	// The waiting card is deliberately not asserted here. It is transient by
	// construction - the queue drains at the next Query, and this scripted run
	// reaches it in milliseconds - so a keystroke that lands after that boundary
	// never produces one, and the assertion raced about once in four under -race.
	// This test's subject is where the message lands in the history, which is
	// deterministic; the waiting region has its own test,
	// TestGUIQueuedMessagesWaitBelowTheWorkInFlight, which first waits for a
	// command to genuinely be running and so queues into a turn that cannot finish
	// underneath it.
	waitFor(t, "the run to finish", func() bool { return isClosed(done) })
	if !containsContent(l.Messages(), "check the README first") {
		t.Errorf("steering never reached the history:\n%s", contentsOf(l.Messages()))
	}
	var idxUser, idxNext int
	for i, msg := range l.Messages() {
		if msg["role"] == "user" && strings.Contains(msg["content"].(string), "README") {
			idxUser = i
		}
		if i > idxUser && idxUser > 0 && msg["role"] == "assistant" {
			idxNext = i
			break
		}
	}
	if idxNext == 0 || idxNext < idxUser {
		t.Errorf("steering must be delivered before the next model call:\n%s", contentsOf(l.Messages()))
	}
	if got := p.transcript(); strings.Contains(got, "pending user") {
		t.Errorf("the card was still marked pending after delivery:\n%s", got)
	}
	if got := p.transcript(); !strings.Contains(got, "check the README first") {
		t.Errorf("the delivered message never entered the stream:\n%s", got)
	}
	if got := strings.Count(p.transcript(), "check the README first"); got != 1 {
		t.Errorf("steering shows %d times, want the typed bubble only (commit must not duplicate it):\n%s", got, p.transcript())
	}
	if a := p.firstArea("user"); a == nil {
		t.Error("steering bubble is not a right-justified user area")
	}
}

// TestGUIWaitingRegionHoldsAndReleasesItsCards is the region's own contract, with
// no loop in the way: a queued card is marked, a delivered one is not, and two
// queued messages retire oldest-first - because the loop drains its queue in order,
// so pairing a delivery with the newest look-alike would leave the cards out of step
// with the messages.
func TestGUIWaitingRegionHoldsAndReleasesItsCards(t *testing.T) {
	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}, Model: &model.Deterministic{}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })

	queued := model.Message{"role": "user", "content": "steer",
		"extra": map[string]any{"interrupt_type": "UserSteering"}}
	first, _ := messageBlock(queued, "hdr", func() {}, nil)
	second := first
	second.text = "steer again"

	p.do(func() {
		p.v.appendPending(first)
		p.v.appendPending(second)
	})
	if p.v.pendingCount() != 2 {
		t.Fatalf("waiting = %d, want 2", p.v.pendingCount())
	}
	if len(p.v.committed) == 0 {
		t.Fatal("setup: nothing for the region to sit below")
	}
	scroll := p.transcript()
	if !strings.Contains(scroll, "pending user") {
		t.Errorf("no waiting card was marked:\n%s", scroll)
	}
	if !strings.Contains(scroll, "steer") {
		t.Errorf("the waiting cards show no text:\n%s", scroll)
	}

	// The thinking toggle rebuilds everything, and the waiting region is part of
	// everything: a card that kept the old visibility would be the one place /t
	// quietly fails.
	p.do(func() { p.v.rebuildAll() })
	if p.v.pendingCount() != 2 || !strings.Contains(p.transcript(), "pending user") {
		t.Errorf("a rebuild lost the waiting region:\n%s", p.transcript())
	}

	take := func(b block) bool {
		var got bool
		p.do(func() { got = p.v.takePending(b) })
		return got
	}
	// Delivery, oldest first. The delivered form carries no mark, and that is
	// what lets it match its waiting card while rendering as an ordinary one.
	delivered := first
	delivered.queued = false
	if !take(delivered) {
		t.Fatal("the delivered message matched no waiting card")
	}
	if p.v.pendingCount() != 1 {
		t.Errorf("waiting = %d after one delivery, want 1", p.v.pendingCount())
	}
	second.queued = false
	if !take(second) {
		t.Error("the second delivery did not clear its card")
	}
	if p.v.pendingCount() != 0 {
		t.Errorf("waiting = %d after both deliveries, want 0", p.v.pendingCount())
	}
	if strings.Contains(p.transcript(), "pending user") {
		t.Errorf("the region left a marked card behind:\n%s", p.transcript())
	}
	// A delivery with nothing waiting is not an error: a resumed session, or a
	// message queued before the view had a card for it.
	if take(delivered) {
		t.Error("takePending matched an empty region")
	}
}

// TestGUIQueuedMessagesWaitBelowTheWorkInFlight is the transcript's three
// regions, in order: completed cards, then the work actually in flight, then what
// is waiting on it.
//
// Queued messages used to be cut into the middle of the running turn - appended to
// the committed stream, above the live area, with a sentence beside them saying
// they had not been delivered. That made the transcript lie about the conversation:
// a message the model has not seen sat between two turns it has, and the only way
// to tell was to read the note. Now the position says it, the label says it, and
// nothing needs explaining. A parent's message to a running child (the harness's
// own queued row) waits in the same place, because to the transcript the two are
// the same thing: text the model has not been shown yet.
func TestGUIQueuedMessagesWaitBelowTheWorkInFlight(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second},
		Model: outputs(t, "sleep 1", withUsage(submit("done"), 120, 8))}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()

	waitFor(t, "the command to be running", func() bool {
		return strings.Contains(p.transcript(), "$ sleep 1")
	})
	// An active streaming turn on top of the running card, so the live row is
	// real and not merely absent.
	l.Handler.Reasoning("thinking-live")
	l.Handler.Content("prose-live")

	p.typeText("steer one")
	p.enter()
	l.QueueMessage(model.Message{"role": "user", "content": "parent says turn left",
		"extra": map[string]any{"interrupt_type": "ParentMessage"}})

	waitFor(t, "both waiting cards", func() bool {
		return strings.Contains(p.transcript(), "pending harness")
	})
	scroll := p.transcript()
	iLive, iWait := strings.Index(scroll, "prose-live"), strings.Index(scroll, "pending user")
	if iWait < 0 || iLive < 0 || iWait < iLive {
		t.Errorf("the waiting cards do not sit below the work in flight:\n%s", scroll)
	}
	if strings.Contains(scroll, "queued for the model") {
		t.Errorf("the delivery note is still being printed:\n%s", scroll)
	}
	p.do(func() {
		if len(p.v.pending) != 2 || len(p.v.committed) == 0 {
			t.Errorf("waiting = %d, committed = %d, want two waiting below the history",
				len(p.v.pending), len(p.v.committed))
		}
	})

	// Delivery: the command ends, the next Query drains the queue, and each card
	// loses the mark and joins the stream where its message sits - once, not
	// twice, and never still pending.
	waitFor(t, "the run to finish", func() bool { return isClosed(done) })
	end := p.transcript()
	if strings.Contains(end, "pending") {
		t.Errorf("a card stayed marked pending after delivery:\n%s", end)
	}
	p.do(func() {
		if len(p.v.pending) != 0 {
			t.Errorf("%d cards stayed in the waiting region", len(p.v.pending))
		}
	})
	for _, want := range []string{"steer one", "parent says turn left"} {
		if got := strings.Count(end, want); got != 1 {
			t.Errorf("%q shows %d times, want exactly one card:\n%s", want, got, end)
		}
	}
	// Position: both messages were meant to steer the turn that follows them, so
	// they enter the stream above it - not where the waiting card happened to be.
	if iSteer, iNext := strings.Index(end, "steer one"), strings.Index(end, "LLM output · in: 120 out: 8\ndone"); iSteer < 0 || iNext < 0 || iSteer > iNext {
		t.Errorf("the delivered messages did not enter the stream before the turn they steer:\n%s", end)
	}
}

// TestGUICardsLeaveScrollbarGutter: cards stop short of the scroll
// viewport's right edge. Fyne draws the transcript's vertical bar exactly
// there, and every scrollable card (tool grids, code tails, the docked live
// area) draws its own bar at its own right edge - without the inset they
// stack into one pixel column and grabbing the transcript bar is a coin
// flip on which scrollbar answers.
func TestGUICardsLeaveScrollbarGutter(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	g := scrollbarGutter()
	if g <= 0 {
		t.Fatal("theme reported no scrollbar size")
	}

	lines := make([]string, 12)
	for i := range lines {
		lines[i] = fmt.Sprintf("output line %d", i)
	}
	p.do(func() { p.v.appendBlock(block{kind: "tool", text: "out", transcript: lines}) })
	p.do(func() {
		bodyW := p.v.body.Size().Width
		if bodyW <= 0 {
			t.Fatal("the transcript body was never laid out")
		}
		for _, ref := range p.v.winRows {
			if w := ref.c.Size().Width; w > bodyW-g+0.5 {
				t.Errorf("row %d is %v wide in a %v body: no %v gutter for the scrollbar",
					ref.idx, w, bodyW, g)
			}
		}
	})

	// The live streaming row, now a row of the same scroll, keeps the same
	// clear strip.
	l.Handler.Content("streaming answer")
	p.do(func() {
		if !p.v.liveSeen || p.v.liveRow == nil {
			t.Fatal("the live row is not in the transcript scroll")
		}
		bodyW := p.v.body.Size().Width
		if w := p.v.liveRow.Size().Width; bodyW > 0 && w > bodyW-g+0.5 {
			t.Errorf("live row is %v wide in a %v body: no gutter", w, bodyW)
		}
	})
}

// TestGUIMockupLeavesScrollbarGutter holds the mockup window to the invariant
// above. The mockup renders through the production card code but lays its own
// column out, so it can put every card's right edge - and every scrollable
// card's own bar - exactly on top of the transcript scrollbar while the real app
// is fine. That is not cosmetic: the window exists so someone can judge the
// transcript's edges, and a reviewer who cannot tell which bar they are grabbing
// is judging the wrong thing. It got it wrong once, which is why it is pinned.
func TestGUIMockupLeavesScrollbarGutter(t *testing.T) {
	test.NewApp()

	m := newMockup()
	sc := container.NewVScroll(m.column)
	win := test.NewWindow(sc)
	win.Resize(fyne.NewSize(600, 800))

	g := scrollbarGutter()
	if g <= 0 {
		t.Fatal("theme reported no scrollbar size")
	}
	bodyW := sc.Size().Width
	if bodyW <= 0 {
		t.Fatal("the mockup's scroll was never laid out")
	}
	if len(m.cards) < 2 {
		t.Fatalf("the mockup rendered %d cards; it has stopped being a transcript", len(m.cards))
	}
	// A tool call is the card that grows a scrollbar of its own. If the samples
	// ever stop containing one, the whole test quietly stops proving anything.
	var sawScrolling bool
	for _, c := range m.cards {
		if c.label == "tool call" {
			sawScrolling = true
		}
	}
	if !sawScrolling {
		t.Error("no tool call card in the samples: nothing here has a scrollbar to collide with")
	}

	// The mockup is where the border controls get judged, so it must show
	// both icon states the window can put there.
	var sawEnd, sawExpand bool
	for _, c := range m.cards {
		for _, o := range c.area.actions.Objects {
			b, ok := o.(*widget.Button)
			if !ok {
				continue
			}
			switch {
			case b.Icon == theme.MediaStopIcon():
				sawEnd = true
			case b.Icon == theme.MenuDropDownIcon():
				sawExpand = true
			}
		}
	}
	if !sawEnd || !sawExpand {
		t.Errorf("mockup border controls: End=%v Expand=%v, want both", sawEnd, sawExpand)
	}

	for i, c := range m.cards {
		if c.area.Size().Width <= 0 {
			t.Errorf("card %d (%s) was never sized", i, c.label)
			continue
		}
		if right := c.area.Position().X + c.area.Size().Width; right > bodyW-g+0.5 {
			t.Errorf("card %d (%s) reaches x=%v in a %v viewport: it intrudes on the transcript scrollbar's %v gutter",
				i, c.label, right, bodyW, g)
		}
	}
}

// TestGUIStreamedTurnRendersLikeTheCommittedTurn: the live preview carries the
// header from its first chunk and the commit replaces it exactly once.
func TestGUIStreamedTurnRendersLikeTheCommittedTurn(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	msg := model.Message{
		"role":              "assistant",
		"content":           "I will list the files.",
		"reasoning_content": "the user wants a listing of the current directory",
		"extra":             map[string]any{"actions": []model.Action{{Command: "echo hi", ToolCallID: "c"}}, "cost": 1.0},
	}
	withUsage(msg, 1000, 34)
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second},
		Model: &model.Deterministic{CostPerCall: 1, ObsTemplate: "{{ .output.returncode }}", Outputs: []model.Message{msg}}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })

	l.Handler.Reasoning("the user wants a ")
	l.Handler.Reasoning("listing of the current directory")
	l.Handler.Content("I will list the files.")

	mid := p.transcript()
	if got := strings.Count(mid, "LLM output"); got != 1 {
		t.Errorf("the in-flight turn should carry the area it will commit with, got %d:\n%s", got, mid)
	}
	if !strings.Contains(mid, hiddenThinkingMarker("the user wants a listing of the current directory")) {
		t.Errorf("in-flight thinking state not announced:\n%s", mid)
	}
	if !strings.Contains(mid, "I will list the files.") {
		t.Errorf("streamed content missing:\n%s", mid)
	}

	p.Message(msg)
	after := p.transcript()
	for _, want := range []string{"I will list the files.", "LLM output · in: 1000 out: 34"} {
		if got := strings.Count(after, want); got != 1 {
			t.Errorf("%q appears %d times after committing, want 1:\n%s", want, got, after)
		}
	}
	if strings.Contains(after, "listing of the current directory") {
		t.Errorf("the live thinking area survived the commit:\n%s", after)
	}
}

// TestGUITranscriptVirtualizesToTheViewport is the idle-burn regression:
// Fyne walks the live object tree every repaint frame and the driver
// repaints at frame rate regardless, so a long replayed session must not
// materialize its whole history as widgets. Only blocks near the viewport
// may exist; scrolling moves the window and releases what it leaves, while
// the scrollbar still describes the whole session.
func TestGUITranscriptVirtualizesToTheViewport(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)

	p.do(func() {
		for i := 0; i < 40; i++ {
			lines := make([]string, 8)
			for j := range lines {
				lines[j] = fmt.Sprintf("row %d.%d", i, j)
			}
			p.v.appendBlock(block{kind: "tool", text: fmt.Sprintf("block %d", i), transcript: lines})
		}
		if len(p.v.committed) != 40 {
			t.Fatalf("committed = %d", len(p.v.committed))
		}
		if rows := len(p.v.body.Objects) - 2; rows >= 40 {
			t.Errorf("%d rows materialized for 40 blocks: the tree never shrinks below the archive", rows)
		}
		if p.v.winFirst == 0 {
			t.Errorf("window starts at the top while pinned to the tail (first=%d last=%d)", p.v.winFirst, p.v.winLast)
		}
		if got := p.v.body.MinSize().Height; got <= p.v.scroll.Size().Height {
			t.Errorf("virtual content height %v does not exceed the viewport %v: no session to scroll", got, p.v.scroll.Size().Height)
		}
	})
	view := p.transcript()
	if strings.Contains(view, "row 0.0") {
		t.Error("the top of a long history is still materialized while viewing the tail")
	}
	if !strings.Contains(view, "row 39.") {
		t.Errorf("the newest block is missing from the pinned view:\n%s", view)
	}

	// Scrolling to the top moves the window and releases the tail. Use the
	// wheel path, not ScrollToTop: fyne's ScrollToOffset assigns Offset
	// directly and never fires OnScrolled (ScrollToBottom and real input do).
	p.do(func() { p.v.scroll.Scrolled(&fyne.ScrollEvent{Scrolled: fyne.NewDelta(0, 100000)}) })
	p.do(func() {
		if p.v.winFirst != 0 {
			t.Errorf("after ScrollToTop, window first = %d, want 0", p.v.winFirst)
		}
		if p.v.winLast >= 40 {
			t.Errorf("the tail never left the window (last=%d)", p.v.winLast)
		}
	})
	view = p.transcript()
	if !strings.Contains(view, "row 0.") {
		t.Errorf("top blocks missing after scrolling up:\n%s", view)
	}
	if strings.Contains(view, "row 39.") {
		t.Error("bottom blocks still in view after scrolling to the top")
	}

	// Scrolling moves the window; it does not rebuild it. Back near the
	// bottom, then a bounded scroll-up: the rows that stay in view must be
	// the same widget objects - wholesale re-materialization is exactly the
	// churn that turned the first virtualizer's memory profile into 725MB.
	p.do(func() { p.v.scroll.ScrollToBottom() })
	var tail fyne.CanvasObject
	p.do(func() {
		last := p.v.winRows[len(p.v.winRows)-1]
		if last.idx != 39 {
			t.Fatalf("window tail = %d after ScrollToBottom, want 39", last.idx)
		}
		tail = last.c
	})
	p.do(func() { p.v.scroll.Scrolled(&fyne.ScrollEvent{Scrolled: fyne.NewDelta(0, 300)}) })
	p.do(func() {
		last := p.v.winRows[len(p.v.winRows)-1]
		if last.c != tail {
			t.Error("a 300px scroll rebuilt the rows still in view: the window must move at its edges")
		}
	})

	// And back down: the archive re-materializes on demand, intact.
	p.do(func() { p.v.scroll.ScrollToBottom() })
	if view := p.transcript(); !strings.Contains(view, "row 39.") {
		t.Errorf("the tail did not return on scroll-down:\n%s", view)
	}
}

// TestGUITallContentNeverGrowsTheWindow is the regression for the serious
// one: a turn taller than the window - streaming or committed - must not
// resize it. The streaming turn is a row of the transcript scroll itself:
// it grows the scrollable content, the pinned view follows its tail, and the
// content tree's MinSize (what the glfw driver's fitContent would grow the
// window toward) stays far below the window's height.
func TestGUITallContentNeverGrowsTheWindow(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	tall := strings.Repeat("a streamed line of prose that keeps coming\n", 200)
	msg := model.Message{
		"role":    "assistant",
		"content": tall,
		"extra":   map[string]any{"actions": []model.Action{{Command: "echo hi", ToolCallID: "c"}}, "cost": 1.0},
	}
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second},
		Model: &model.Deterministic{CostPerCall: 1, ObsTemplate: "{{ .output.returncode }}", Outputs: []model.Message{msg}}}
	p := newGUIForTest(t, c, l)
	open := p.v.rootC.Size()
	if open.Height < 600 {
		t.Fatalf("the content must be laid out at the window's size, got %v", open)
	}
	height := func() float32 { return p.v.rootC.Size().Height }

	// A turn far taller than the whole window streams into the transcript
	// scroll itself: it grows the content the region scrolls, never the
	// region, and the pinned view follows its tail.
	l.Handler.Content(tall)
	p.do(func() {
		if !p.v.liveSeen {
			t.Error("the tall streaming row is not materialized in the transcript window")
		}
		if h := p.v.body.MinSize().Height; h <= p.v.scroll.Size().Height {
			t.Errorf("scroll content height %v does not exceed the viewport %v: the tall turn vanished",
				h, p.v.scroll.Size().Height)
		}
		if p.v.scroll.Offset.Y <= 0 {
			t.Errorf("the pinned transcript did not follow the stream (offset %v)", p.v.scroll.Offset.Y)
		}
		if min := p.v.rootC.MinSize().Height; min > height() {
			t.Errorf("the content tree's minimum is %v px, over the window's %v: fitContent would force it open", min, height())
		}
	})

	// Committing the same tall turn as a transcript card changes nothing:
	// the scroll region already absorbed it, window min still bounded.
	p.Message(msg)
	p.do(func() {
		if min := p.v.rootC.MinSize().Height; min > height() {
			t.Errorf("after the commit, content min height %v px exceeds the window's %v", min, height())
		}
	})
	if got := p.v.rootC.Size(); got != open {
		t.Errorf("the window's content resized to %v from %v without the user touching it", got, open)
	}
}

// TestGUILiveRowDoesNotResizeTranscript: the size of the scroll region is a
// function of the window, not of what streams through it. The dock era let a
// growing live area push the transcript viewport's top edge around mid-turn -
// the scrollbar jumping under the reader. Stream a tall turn (thinking and
// output) and commit it: the viewport height never moves while the scrollable
// content grows.
func TestGUILiveRowDoesNotResizeTranscript(t *testing.T) {
	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}, Model: &model.Deterministic{}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })
	var vp0, content0 float32
	p.do(func() {
		vp0 = p.v.scroll.Size().Height
		content0 = p.v.body.MinSize().Height
	})
	if vp0 <= 0 {
		t.Fatal("no transcript viewport geometry to hold constant")
	}

	l.Handler.Reasoning("pondering\n" + strings.Repeat("x\n", 60))
	l.Handler.Content("answering\n" + strings.Repeat("y\n", 60))
	p.do(func() {
		if got := p.v.scroll.Size().Height; got != vp0 {
			t.Errorf("streaming resized the transcript viewport from %v to %v", vp0, got)
		}
		if h := p.v.body.MinSize().Height; h <= content0 {
			t.Errorf("scroll content did not grow with the stream: %v -> %v", content0, h)
		}
		if !p.v.liveSeen {
			t.Error("the live row is not in the transcript window while streaming")
		}
	})

	p.Message(model.Message{"role": "assistant", "content": "answering\n" + strings.Repeat("y\n", 60),
		"reasoning_content": "pondering\n" + strings.Repeat("x\n", 60),
		"extra":             map[string]any{"cost": 1.0}})
	p.do(func() {
		if got := p.v.scroll.Size().Height; got != vp0 {
			t.Errorf("the commit resized the transcript viewport from %v to %v", vp0, got)
		}
		if p.v.liveSeen {
			t.Error("the live row survived its commit")
		}
	})
}

// TestGUILiveMarkdownRendersAsItStreams: the whole point of the incremental
// parse - a streamed reply shows rendered markdown, not raw syntax. Headings
// and emphasis never show their markers, and an unterminated fence previews
// as code until it closes into a folded card.
func TestGUILiveMarkdownRendersAsItStreams(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)

	l.Handler.Content("## Plan\n\nIntro **bold** text\n\n```go\nfmt.Println(1)\n")
	mid := p.transcript()
	for _, raw := range []string{"## ", "**", "```"} {
		if strings.Contains(mid, raw) {
			t.Errorf("raw markdown %q visible mid-stream:\n%s", raw, mid)
		}
	}
	for _, want := range []string{"Plan", "bold", "fmt.Println(1)"} {
		if !strings.Contains(mid, want) {
			t.Errorf("live render missing %q:\n%s", want, mid)
		}
	}

	// Closing the fence turns the preview into the folded card; opening and
	// closing do not double-render.
	l.Handler.Content("```\n\nAll done.")
	after := p.transcript()
	if !strings.Contains(after, "[go · 1 line]") {
		t.Errorf("closed fence did not become a code card:\n%s", after)
	}
	if !strings.Contains(after, "All done.") || strings.Contains(after, "```") {
		t.Errorf("tail after fence close wrong:\n%s", after)
	}
	if n := strings.Count(after, "fmt.Println(1)"); n != 1 {
		t.Errorf("code line rendered %d times, want 1:\n%s", n, after)
	}
}

// TestGUIThinkingStateIsLegible: hidden by default with its size named,
// expanded by the toggle, always labelled.
func TestGUIThinkingStateIsLegible(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	reasoning := strings.Repeat("pondering ", 30)
	// The turn makes no tool call, which is the contract's way of ending the
	// run; the test only cares how the committed thinking renders.
	msg := model.Message{
		"role":              "assistant",
		"content":           "the plan",
		"reasoning_content": reasoning,
		"extra":             map[string]any{"cost": 1.0},
	}
	withUsage(msg, 1000, 34)
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second},
		Model: &model.Deterministic{CostPerCall: 1, ObsTemplate: "{{ .output.returncode }}", Outputs: []model.Message{msg}}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.status(), "thinking: off") {
		t.Errorf("footer does not report the thinking state:\n%s", p.status())
	}
	if !strings.Contains(p.transcript(), hiddenThinkingMarker(reasoning)) {
		t.Errorf("hidden thinking is not announced:\n%s", p.transcript())
	}
	if strings.Contains(p.transcript(), "pondering") {
		t.Error("thinking text leaked while hidden")
	}

	p.shortcut(fyne.KeyT, thinkingMods())
	if !strings.Contains(p.status(), "thinking: on") {
		t.Errorf("footer still says thinking is off:\n%s", p.status())
	}
	scroll := p.transcript()
	if !strings.Contains(scroll, "thinking · in: 1000 out: 34") || !strings.Contains(scroll, "pondering") {
		t.Errorf("toggling did not re-render the turn:\n%s", scroll)
	}
	if strings.Contains(scroll, "hidden") {
		t.Errorf("the hidden marker survived the toggle:\n%s", scroll)
	}
}

// TestGUIResumeReplaysStoredTranscript: the replay shares messageBlock with
// live turns, so the system prompt stays hidden, the task the session opened
// with shows, and the observation renders from its result file.
func TestGUIResumeReplaysStoredTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "1.log")
	if err := os.WriteFile(path, []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newConfig("confirm")
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{}}
	p := newGUIForTest(t, c, l)
	p.SetSessionID("01a1dead-beef-7000-8000-000000000000")
	p.Resume([]model.Message{
		{"role": "system", "content": "sys prompt"},
		{"role": "user", "content": "the task that opened the session",
			"extra": map[string]any{"interrupt_type": model.KindUserNewTask,
				userTypedKey: true, "turn": int64(2)}},
		{"role": "assistant", "content": "I will echo", "extra": map[string]any{"turn": int64(2)}},
		{"role": "tool", "content": `{"returncode": 0, "output": "hi\n"}`, "tool_call_id": "c",
			"extra": map[string]any{"command": "echo hi", "returncode": 0, "tcr_path": path, "turn": int64(3)}},
	}, "resumed session 01a1dead (4 turns)")
	p.do(func() { p.prepareTranscript() })

	all := p.transcript()
	if strings.Contains(all, "sys prompt") {
		t.Errorf("the system prompt replayed into the transcript:\n%s", all)
	}
	for _, want := range []string{
		// The row a session opens with is the human's first message, and a replay
		// that lost it is the bug this fixture was written to keep fixed.
		"the task that opened the session",
		"I will echo", "$ echo hi", "resumed session 01a1dead (4 turns)",
		"session 01a1dead-beef-7000-8000-000000000000",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("replay missing %q:\n%s", want, all)
		}
	}
}

// TestGUITrajectoryMatchesPrintMode: the same scripted model through the GUI
// and through --print must produce the same trajectory.
func TestGUITrajectoryMatchesPrintMode(t *testing.T) {
	commands := []any{"echo hi", "echo same", submit("done")}

	guiPath := filepath.Join(t.TempDir(), "gui.json")
	c1 := newConfig("confirm")
	c1.OutputPath = guiPath
	l1 := &agent.Loop{Cfg: c1, Model: outputs(t, commands...), Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c1, l1)
	// Cancellable, and cancelled on the way out whatever the assertions did: this
	// run is driven straight through Loop.Run rather than through the shell, so the
	// window's own quit path has no cancel handle on it - a test that fails partway
	// would otherwise leave the loop parked on a prompt with nothing left to answer
	// it, and wedge the whole package rather than report one failure.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { _, _ = l1.Run(ctx, "T"); close(done) }()
	waitFor(t, "the first confirmation", p.HasQuestion)
	p.enter()
	waitFor(t, "the second confirmation", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskConfirm
	})
	p.enter()
	waitFor(t, "the exit confirmation", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskNewTask
	})
	p.enter() // no-op on every frontend; the print side's last line is EOF
	// Answering re-asks the prompt, and between those two there is a moment with
	// no question pending. /quit typed in that window takes the no-prompt path -
	// which is the right thing for a human, and a hang for a test that then waits
	// on a run nobody told to stop - so wait for the prompt to be standing again.
	// Its sibling, TestGUINextTurnAtTheReadyLineIsTheHuman, already did this.
	waitFor(t, "the ready prompt back after the no-op enter", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskNewTask
	})
	p.finishRun()
	waitFor(t, "the run to finish", func() bool { return isClosed(done) })

	printPath := filepath.Join(t.TempDir(), "print.json")
	c2 := newConfig("confirm")
	c2.OutputPath = printPath
	l2, _ := pair(t, c2, commands, &env.Local{Timeout: 10 * time.Second}, "\n\n\n", true)
	if _, err := l2.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}

	a := normalizeTraj(t, guiPath)
	b := normalizeTraj(t, printPath)
	if a != b {
		t.Errorf("trajectories differ\n gui: %s\nprint: %s", a, b)
	}
}

// TestGUITranscriptIsAShellSessionNotJSON: command output renders as exit
// code plus text, never the model's JSON view.
func TestGUITranscriptIsAShellSessionNotJSON(t *testing.T) {
	dir := t.TempDir()
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo one; echo two; exit 3", submit("done")),
		Env: &env.Local{CWD: dir, Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	scroll := p.transcript()
	for _, want := range []string{"$ echo one; echo two; exit 3", "exit 3", "\none\n", "\ntwo\n"} {
		if !strings.Contains(scroll, want) {
			t.Errorf("transcript missing %q:\n%s", want, scroll)
		}
	}
	for _, notWant := range []string{`"returncode"`, `"output"`, `"raw_output"`, "  in " + dir} {
		if strings.Contains(scroll, notWant) {
			t.Errorf("transcript shows %q where it adds nothing:\n%s", notWant, scroll)
		}
	}
}

// TestGUIToolCardScrollsPastTenLines: a tool card grows to about ten lines
// and no more - a taller result scrolls inside its card instead of pushing
// the transcript around it. A short result is exactly its content.
func TestGUIToolCardScrollsPastTenLines(t *testing.T) {
	lineH := float32(0)
	{
		one := transcriptGrid([]string{"a"}).(*container.Scroll).Content.(*widget.RichText)
		lineH = one.MinSize().Height
	}
	short := transcriptGrid([]string{"1", "2", "3"}).(*container.Scroll)
	if got := short.MinSize().Height; got > 3*lineH+1 {
		t.Errorf("3-line card min height = %v, want ~%v: short results must not pad to the cap", got, 3*lineH)
	}

	long := transcriptGrid(make([]string, 40)).(*container.Scroll)
	if got, capH := long.MinSize().Height, 10*lineH; got > capH+1 {
		t.Errorf("40-line card min height = %v, want the 10-line cap %v", got, capH)
	}
	if content := long.Content.(*widget.RichText).MinSize().Height; content <= long.MinSize().Height {
		t.Errorf("40-line content height %v is not above its %v viewport: nothing would scroll",
			content, long.MinSize().Height)
	}
	// The single-widget promise behind the cap: the body is one text widget, so
	// capping is one MinSize, not a walk over materialized rows - and it is the
	// selectable RichText the cards need, so the cap never costs the reader a
	// copy. See TestGUICardTextSelectsAndCopies, which checks the promise that
	// matters rather than this type assertion.
	if _, ok := long.Content.(*widget.RichText); !ok {
		t.Errorf("card content = %T, want a single selectable RichText", long.Content)
	}
}

// TestGUILiveCardsAreCreatedAndGrownPerTurn: each turn grows its own live
// area, and each commit leaves those cards behind and starts the next turn
// fresh - never one pair that accumulates the whole session.
func TestGUILiveCardsAreCreatedAndGrownPerTurn(t *testing.T) {
	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}, Model: &model.Deterministic{}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })

	msg1 := model.Message{"role": "assistant", "content": "first answer",
		"extra": map[string]any{"actions": []model.Action{{Command: "echo hi", ToolCallID: "c"}}, "cost": 1.0}}
	l.Handler.Content("first ans")
	if got := strings.Count(p.transcript(), "LLM output"); got != 1 {
		t.Fatalf("turn 1 streaming: output areas = %d, want 1:\n%s", got, p.transcript())
	}
	p.Message(msg1)
	after1 := p.transcript()
	if !strings.Contains(after1, "first answer") || strings.Contains(after1, "first ans\n") {
		t.Errorf("commit must replace the live text, not append:\n%s", after1)
	}

	p.Message(model.Message{"role": "tool", "content": "ignored", "tool_call_id": "c",
		"extra": map[string]any{"command": "echo hi", "returncode": 0}})
	if got := strings.Count(p.transcript(), "bash"); got != 1 {
		t.Fatalf("tool areas = %d, want 1:\n%s", got, p.transcript())
	}

	msg2 := model.Message{"role": "assistant", "content": "second answer",
		"extra": map[string]any{"actions": []model.Action{{Command: "echo done", ToolCallID: "c"}}, "cost": 1.0}}
	l.Handler.Content("second ans")
	mid := p.transcript()
	if got := strings.Count(mid, "LLM output"); got != 2 {
		t.Errorf("turn 2 streaming: output areas = %d, want committed + live:\n%s", got, mid)
	}
	if !strings.Contains(mid, "first answer") {
		t.Errorf("turn 1's committed card vanished when turn 2 streamed:\n%s", mid)
	}
	p.Message(msg2)
	end := p.transcript()
	if got := strings.Count(end, "LLM output"); got != 2 {
		t.Errorf("after the last commit output areas = %d, want 2 (no accumulation):\n%s", got, end)
	}
	if !strings.Contains(end, "second answer") || strings.Contains(end, "second ans\n") {
		t.Errorf("turn 2 did not commit in place of its live area:\n%s", end)
	}
}

// liveText is what the streaming row is holding right now, read from the live
// area itself - the same source a retired card is written from.
func liveText(p *guiPane) (reasoning, content string) {
	p.do(func() {
		if p.v.live == nil {
			return
		}
		if p.v.live.thinking != nil {
			reasoning = p.v.live.thinking.src
		}
		if p.v.live.content != nil {
			content = p.v.live.content.src
		}
	})
	return
}

// typeRune delivers one real keystroke to the input. typeText does not: SetText
// changes the text without taking the typed-rune path a finger takes, so a rule that
// fires on typing cannot be tested through it.
func (p *guiPane) typeRune(r rune) {
	p.do(func() { p.v.editor.TypedRune(r) })
}

// TestGUIResumeNoteIsTransient: the banner naming the session that was loaded is
// worth one read, and then it is in the way. It goes out on the first keystroke -
// before the message it prompted is even submitted - and retiring it must take
// nothing else with it, which is why the removal goes through the rebuild that
// re-indexes the materialized rows.
func TestGUIResumeNoteIsTransient(t *testing.T) {
	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}, Model: &model.Deterministic{}}
	p := newGUIForTest(t, c, l)
	p.do(func() {
		p.prepareTranscript()
		p.v.noteLocalTransient("resumed session 01hx (12 turns)")
		p.v.appendBlock(block{kind: "user", text: "the message that came after"})
	})
	if got := p.transcript(); !strings.Contains(got, "resumed session 01hx") {
		t.Fatalf("setup: the banner is not on screen:\n%s", got)
	}

	p.typeRune('w')
	got := p.transcript()
	if strings.Contains(got, "resumed session 01hx") {
		t.Errorf("the banner survived the first keystroke:\n%s", got)
	}
	if !strings.Contains(got, "the message that came after") {
		t.Errorf("retiring the banner took a real card with it:\n%s", got)
	}
	// Nothing is left to retire, and a second keystroke must not evict whatever
	// row now sits at the old index.
	p.typeRune('o')
	p.typeRune('r')
	if !strings.Contains(p.transcript(), "the message that came after") {
		t.Errorf("later keystrokes removed cards that are not the banner:\n%s", p.transcript())
	}
}

// TestGUIResumeDoesNotReplayTheOldEnding: an exit row is a boundary between runs,
// not a turn in the conversation. Replaying it showed every resumed session a card
// reading "✓ RuntimeError / context canceled" - which is what pressing the last
// session's quit button had recorded, and a fresh window opening on a supposed
// failure is a lie about the state the human is inheriting. A session resumed
// twice carried one such row per ending.
func TestGUIResumeDoesNotReplayTheOldEnding(t *testing.T) {
	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}, Model: &model.Deterministic{}}
	p := newGUIForTest(t, c, l)
	p.Resume([]model.Message{
		{"role": "user", "content": "task=T", "extra": map[string]any{"interrupt_type": "UserNewTask"}},
		{"role": "assistant", "content": "the work it did", "extra": map[string]any{"cost": 1.0}},
		{"role": "exit", "content": "context canceled",
			"extra": map[string]any{"exit_status": "RuntimeError", "submission": ""}},
	}, "resumed session 01hx (3 turns)")
	p.do(func() { p.prepareTranscript() })

	got := p.transcript()
	if !strings.Contains(got, "the work it did") {
		t.Errorf("the replay lost the conversation:\n%s", got)
	}
	if strings.Contains(got, "RuntimeError") || strings.Contains(got, "context canceled") {
		t.Errorf("the previous run's ending was replayed as a card:\n%s", got)
	}
	p.do(func() {
		for _, b := range p.v.committed {
			if b.kind == "exit" {
				t.Errorf("an exit card reached the transcript: %q", b.text)
			}
		}
	})
}

// withUsage gives a canned turn the token counts a real server reports, so a test
// that cares what a card's header shows asserts on the numbers a live run renders
// rather than on an absence.
func withUsage(m model.Message, in, out int) model.Message {
	model.Extra(m)["model_stats"] = map[string]any{
		"prompt_tokens": float64(in), "completion_tokens": float64(out),
		"total_tokens": float64(in + out),
	}
	return m
}

// TestGUIInterruptedTurnStartsTheNextOneFresh is the esc-mid-thinking bug, and it
// has two halves that were the same root cause.
//
// The streamed buffers belong to one model call, but they were retired only when
// an *assistant* row committed. A turn cut off mid-generation never produces one,
// so the next call's chunks appended to the previous turn's text and the following
// card streamed "previous turnthis turn" - thinking and output visibly accumulating
// into the card already on screen instead of starting a new one.
//
// The other half was the blank card: committing the interrupting row finalized the
// live area by reading those buffers from the toolkit goroutine, while the next
// assistant row cleared them on the agent one. Whichever got there first decided
// whether the interrupted turn kept its text, so the turn the human had just
// watched think out loud could be replaced by an empty card.
func TestGUIInterruptedTurnStartsTheNextOneFresh(t *testing.T) {
	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}, Model: &model.Deterministic{}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })

	l.Handler.Reasoning("thinking-one")
	l.Handler.Content("content-one")

	// What arrives instead of the assistant row is the human's interruption.
	p.Message(model.Message{"role": "user", "content": "steer here",
		"extra": map[string]any{"interrupt_type": model.KindUserInterruption, userTypedKey: true}})

	after := p.transcript()
	if !strings.Contains(after, "content-one") {
		t.Errorf("the interrupted turn's streamed text vanished:\n%s", after)
	}
	if got := areaLabelFor(p, "steer here"); got != "user" {
		t.Errorf("the interrupting prompt was shown as %q, want the human's own card", got)
	}
	// A turn that stopped mid-sentence says so: kept as its own card it otherwise
	// reads as an answer that chose to be short, and which of the two it was is
	// exactly what the human needs to know before typing again. Both halves of
	// the turn carry it, because being cut off is one event.
	for _, want := range []string{"thinking · interrupted", "LLM output · interrupted"} {
		if !strings.Contains(after, want) {
			t.Errorf("the retired card is not marked (%q missing):\n%s", want, after)
		}
	}

	l.Handler.Reasoning("thinking-two")
	l.Handler.Content("content-two")

	if r, ct := liveText(p); r != "thinking-two" || ct != "content-two" {
		t.Errorf("the new turn is streaming %q/%q, want only its own text", r, ct)
	}
	if got := p.transcript(); strings.Contains(got, "content-onecontent-two") {
		t.Errorf("one card carries both turns:\n%s", got)
	}
	// The retired turn and the live one: two output cards, neither merged.
	if got := strings.Count(p.transcript(), "LLM output"); got != 2 {
		t.Errorf("output areas = %d, want the interrupted card plus the new live one:\n%s",
			got, p.transcript())
	}

	p.Message(model.Message{"role": "assistant", "content": "second answer",
		"extra": map[string]any{"actions": []model.Action{{Command: "echo done", ToolCallID: "z"}}, "cost": 1.0}})
	end := p.transcript()
	if !strings.Contains(end, "second answer") || strings.Count(end, "LLM output") != 2 {
		t.Errorf("the commit did not take the live card's place:\n%s", end)
	}
	// The mark belongs to the turn that was cut off, and to nothing else: a turn
	// that committed normally must not arrive wearing it.
	if strings.Contains(end[strings.Index(end, "second answer"):], "interrupted") {
		t.Errorf("the committed turn was marked interrupted:\n%s", end)
	}
}

// streamModel streams through the Handler the way Sushi does, and can hold the
// call open until the turn is cancelled - which is how a test presses esc while
// thinking is genuinely on screen.
type streamModel struct {
	*model.Deterministic
	hold  bool
	calls int
	// started fires from inside Query. A test that needs to know the loop is
	// mid-step waits on this rather than guessing from a published counter:
	// Query is only ever reached from inside step, so the signal establishes
	// the step bracket causally, and it establishes it without asking the
	// thing the test is about to assert on.
	started chan struct{}
}

func (m *streamModel) Query(ctx context.Context, msgs []model.Message, h *model.Handler) (model.Message, error) {
	m.calls++
	if m.started != nil {
		select {
		case m.started <- struct{}{}:
		default: // one signal per test: later calls are not the interesting step
		}
	}
	tag := string(rune('0' + m.calls))
	if h != nil && h.Reasoning != nil {
		h.Reasoning("thinking-" + tag)
		h.Content("content-" + tag)
	}
	if m.hold && m.calls == 1 {
		<-ctx.Done()
		return model.Message{}, ctx.Err()
	}
	return m.Deterministic.Query(ctx, msgs, h)
}

// TestGUIEscDuringThinkingHandoversIsItsOwnTurn drives the same defect through
// the real path: esc pressed while the model is streaming, the interruption
// prompt answered, and the run carried on. Everything the human watched has to
// stay where it was - the aborted turn as its own card, their prompt as a user
// card - and the next turn has to arrive in cards of its own.
func TestGUIEscDuringThinkingHandoversIsItsOwnTurn(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	base := &model.Deterministic{CostPerCall: 1,
		ObsTemplate: "{{ .output.returncode }}|{{ .output.output }}",
		Outputs: []model.Message{
			{"role": "assistant", "content": "second turn",
				"extra": map[string]any{"actions": []model.Action{{Command: "echo hi", ToolCallID: "a1"}}, "cost": 1.0}},
			submit("done"),
		}}
	l := &agent.Loop{Cfg: c, Model: &streamModel{Deterministic: base, hold: true},
		Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })
	// A viewport with room for the task card AND the row streaming under it: the
	// transcript materializes the window the scroll shows, so a default-size test
	// canvas would leave the working edge below the fold and unreadable here.
	p.do(func() { p.v.rootC.Resize(fyne.NewSize(420, 640)) })

	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()

	waitFor(t, "turn 1 streaming on screen", func() bool {
		return strings.Contains(p.transcript(), "content-1")
	})
	p.esc()
	waitFor(t, "the interruption prompt", func() bool {
		return p.HasQuestion() && p.PendingQuestion().Kind == AskInterrup
	})
	p.typeText("steer here")
	p.enter()
	waitFor(t, "the run to finish", func() bool { return isClosed(done) })

	end := p.transcript()
	if got := areaLabelFor(p, "steer here"); got != "user" {
		t.Errorf("the prompt after esc was shown as %q, want the human's own card:\n%s", got, end)
	}
	if !strings.Contains(end, "content-1") {
		t.Errorf("the interrupted turn lost what it had streamed:\n%s", end)
	}
	if strings.Contains(end, "content-1content-2") {
		t.Errorf("turn 2 streamed into turn 1's card:\n%s", end)
	}
	// The thinking marker counts the turn it belongs to, not the session: it
	// reads "[thinking hidden: N chars]", and 20 was the tell that two turns had
	// been merged into one card.
	if strings.Contains(end, "thinking hidden: 20 chars") {
		t.Errorf("one thinking card counted both turns:\n%s", end)
	}
}

// TestGUITaskIsARightJustifiedUserEntry: the un-built instance row never
// shows; the task typed into the input box reads as the first user bubble.
func TestGUITaskIsARightJustifiedUserEntry(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Model: outputs(t, submit("done")), Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	if _, err := l.Run(context.Background(), "fix the flaky test"); err != nil {
		t.Fatal(err)
	}
	scroll := p.transcript()
	if !strings.Contains(scroll, "fix the flaky test") {
		t.Errorf("task entry missing:\n%s", scroll)
	}
	if strings.Contains(scroll, "task=fix") {
		t.Errorf("the rendered instance template leaked into the transcript:\n%s", scroll)
	}
	if card := p.firstArea("user"); card == nil {
		t.Fatal("no user area")
	}
}

// TestGUIEmptyTurnHasNoBubble: a tool-call-only assistant turn carries no
// prose, so it must not render an empty bubble - its result is the tool call.
func TestGUIEmptyTurnHasNoBubble(t *testing.T) {
	if cards := blockCards(block{kind: "assistant", text: "", reasoning: ""}, false); len(cards) != 0 {
		t.Errorf("empty assistant turn rendered %d bubbles, want 0", len(cards))
	}
	// with reasoning only, the thinking bubble shows but not an empty output.
	one := blockCards(block{kind: "assistant", text: "", reasoning: "hmm"}, false)
	if len(one) != 1 || one[0].(*area).label != "thinking" {
		t.Errorf("reasoning-only turn rendered %d bubbles, want just thinking", len(one))
	}
}

// TestGUIAreaHeadersAndAlignment is the design spec in one test: every
// message kind gets its own outlined speech-bubble area under a header naming
// the kind, its state word, the turn's token split and its generation time
// (zeros omitted), in the body's own font; text the human typed trails on the
// right, harness-authored feedback and everything else stays left.
func TestGUIAreaHeadersAndAlignment(t *testing.T) {
	if got := cardHeaderText("", "LLM output", "", metrics{In: 1000, Out: 254, Tokens: 1254, Elapsed: 1.5}); got != "LLM output · in: 1000 out: 254 · 1.5s" {
		t.Errorf("header = %q", got)
	}
	// No money on a card, at any size. Pricing is per million tokens, so a
	// turn's cost prints as "$0.00" more often than not, and "$0.00" beside a
	// card that just read 40k tokens is read as "free" rather than as "rounded
	// down". Cost is the footer's to show, where the total has grown past that.
	if got := cardHeaderText("", "LLM output", "", metrics{Out: 254, Elapsed: 1.5}); strings.Contains(got, "$") {
		t.Errorf("a card header priced its turn: %q", got)
	}
	// A half the server did not report is left out, not zero-filled: "in: 0"
	// would claim the model read nothing.
	if got := cardHeaderText("", "LLM output", "", metrics{Out: 34}); got != "LLM output · out: 34" {
		t.Errorf("one-half header = %q", got)
	}
	// A stored row from before the split had halves at all still shows its total,
	// labelled so it cannot be mistaken for one of them.
	if got := cardHeaderText("", "LLM output", "", metrics{Tokens: 1254}); got != "LLM output · 1254 tok" {
		t.Errorf("total-only header = %q", got)
	}
	// A card's mark is its own word, slotted between the kind and the metrics:
	// the label stays the message kind, because the bubble's outline and its
	// colour are keyed to it, and a mark that changed the kind would move the
	// card into a different vocabulary to save one word.
	if got := cardHeaderText("", "LLM output", interruptedMark, metrics{Out: 12}); got != "LLM output · interrupted · out: 12" {
		t.Errorf("marked header = %q", got)
	}
	// A waiting card's word runs into the kind, because it is a word about the
	// kind: the header has to read "pending user", not "user · pending", which
	// would scan as a user turn that had a state appended to it.
	if got := cardHeaderText(pendingPrefix, "user", "", metrics{}); got != "pending user" {
		t.Errorf("pending header = %q", got)
	}
	if got := cardHeaderText("", "user", "", metrics{}); got != "user" {
		t.Errorf("zero-metric header = %q, want just the kind", got)
	}

	user := blockCards(block{kind: "user", text: "do this"}, false)
	if len(user) != 1 {
		t.Fatalf("user entry became %d areas", len(user))
	}
	uc := user[0].(*area)
	if got := headerText(uc); got != "user" {
		t.Errorf("user header = %q", got)
	}
	if _, outline, _ := bubblePaint(uc); !opaque(outline) {
		t.Error("user bubble outline must be opaque: a hue with no alpha paints an invisible frame")
	}
	if fill, _, _ := bubblePaint(uc); !sameColor(fill, theme.Color(theme.ColorNameBackground)) {
		t.Error("a bubble's interior must be the plain theme surface - the outline carries the kind now")
	}
	wrap, align := bodyTextProps(uc.body)
	if wrap != fyne.TextWrapWord {
		t.Error("user body must wrap words")
	}
	if !uc.bubble.mine {
		t.Error("user bubble must point its tail to our side")
	}
	if align != fyne.TextAlignTrailing {
		t.Error("user text is not right-justified")
	}

	// Harness-authored feedback with the same role stays on the left under a
	// distinct kind name, colour and bubble side.
	hb := blockCards(block{kind: "user", text: "Commands not executed. The user rejected your commands with the following message: use printf", subtype: "UserRejection"}, false)
	hc := hb[0].(*area)
	if got := headerText(hc); got != "harness" {
		t.Errorf("harness header = %q", got)
	}
	if hc.bubble.mine {
		t.Error("harness feedback must not sit on the user's side")
	}
	_, ho, _ := bubblePaint(hc)
	_, uo, _ := bubblePaint(uc)
	if sameColor(ho, uo) {
		t.Error("harness and user bubbles need distinguishable outlines")
	}
	// The interiors must NOT differ: one surface for every kind is the whole
	// point of moving the colour into the frame.
	hf, _, _ := bubblePaint(hc)
	uf, _, _ := bubblePaint(uc)
	if !sameColor(hf, uf) {
		t.Error("kind colours must not leak back into the bubble interiors")
	}
	if _, al := bodyTextProps(hc.body); al != fyne.TextAlignLeading {
		t.Error("harness feedback must be left-justified")
	}

	asst := blockCards(block{kind: "assistant", text: "out", reasoning: "why", stats: metrics{Tokens: 7}}, true)
	if len(asst) != 2 {
		t.Fatalf("assistant turn became %d areas, want thinking + LLM output", len(asst))
	}
	if got := headerText(asst[0].(*area)); got != "thinking · 7 tok" {
		t.Errorf("thinking header = %q", got)
	}
	if got := headerText(asst[1].(*area)); got != "LLM output · 7 tok" {
		t.Errorf("output header = %q", got)
	}
	if _, al := bodyTextProps(asst[1].(*area).body); al != fyne.TextAlignLeading {
		t.Error("LLM output must stay left-justified")
	}

	tool := blockCards(block{kind: "tool", transcript: []string{"$ echo hi", "exit 0"}}, false)
	if got := headerText(tool[0].(*area)); got != "bash" {
		t.Errorf("legacy tool header = %q, want the implicit bash", got)
	}
	read := blockCards(block{kind: "tool", tool: model.ToolRead, transcript: []string{"file.txt"}}, false)
	if got := headerText(read[0].(*area)); got != "read" {
		t.Errorf("read header = %q, want the tool's name", got)
	}
	if got := read[0].(*area).label; got != "tool call" {
		t.Errorf("read card's kind = %q, want the stable tool-call kind", got)
	}

	// The header is the body's plain font: no bold, no size override.
	if seg := uc.header.Segments[0].(*widget.TextSegment); seg.Style.TextStyle.Bold || seg.Style.SizeName != "" {
		t.Error("area header must use the body's font, unstyled")
	}

	// And no kind colour either, for every kind: the outline is the marker, and
	// a coloured header would repeat it where it competes with the text. Pinned
	// because areaColor takes a kind label and ignores it - which reads as
	// unfinished work unless a test says it is a decision. The day a per-kind
	// header hue is wanted, that function is the one place to make it and this
	// assertion is the thing that has to change on purpose.
	for _, a := range []*area{uc, hc, asst[0].(*area), asst[1].(*area), tool[0].(*area)} {
		if got := headerColor(a); got != theme.ColorNameForeground {
			t.Errorf("header of %q is %q, want the plain foreground", headerText(a), got)
		}
	}
}

// TestGUICardGapsAreUniform pins the new rule: spacing the live turn once got
// from a bare VBox now applies deliberately between every pair of cards.
func TestGUICardGapsAreUniform(t *testing.T) {
	test.NewApp()
	if cardGap() != theme.Padding() {
		t.Fatalf("gap = %v, want theme padding %v", cardGap(), theme.Padding())
	}

	live := newLiveArea()
	live.setText("why", "out", true)
	if len(live.box.Objects) != 2 {
		t.Fatalf("live turn has %d cards, want thinking + output", len(live.box.Objects))
	}
	live.box.Resize(fyne.NewSize(300, live.box.MinSize().Height))
	liveGap := live.box.Objects[1].Position().Y -
		(live.box.Objects[0].Position().Y + live.box.Objects[0].Size().Height)

	cards := blockCards(block{kind: "assistant", reasoning: "why", text: "out"}, true)
	row := container.New(cardStackLayout{trailing: true}, cards...)
	row.Resize(fyne.NewSize(300, row.MinSize().Height))
	rowGap := cards[1].Position().Y - (cards[0].Position().Y + cards[0].Size().Height)

	if liveGap != cardGap() || rowGap != cardGap() {
		t.Errorf("gaps: live=%v committed=%v want %v", liveGap, rowGap, cardGap())
	}
	last := cards[len(cards)-1]
	if tail := row.MinSize().Height - (last.Position().Y + last.Size().Height); tail != cardGap() {
		t.Errorf("row's trailing gap = %v, want %v", tail, cardGap())
	}
}

// TestGUIAreaTitleSitsInTheBorder pins the space-saving shape: the title is
// painted over the bubble's top stroke on an opaque patch, and the body starts
// where the title ends instead of below a header row of its own.
func TestGUIAreaTitleSitsInTheBorder(t *testing.T) {
	test.NewApp()
	a := areaCard("", "note", "note", "", metrics{}, plainRT("line one\nline two"), fyne.TextAlignLeading)
	w := test.NewWindow(a)
	defer w.Close()
	w.Resize(fyne.NewSize(400, 200))

	if len(a.content.Objects) != 1 || a.content.Objects[0] != a.body {
		t.Fatal("the body still shares a row with the title")
	}
	trim, ok := a.stack.Objects[len(a.stack.Objects)-1].(*fyne.Container)
	if !ok || len(trim.Objects) != 4 {
		t.Fatal("the card has no title strip over its border")
	}
	bg, ok := trim.Objects[0].(*canvas.Rectangle)
	if !ok {
		t.Fatal("the title has no opaque patch to break the outline with")
	}
	if !sameColor(bg.FillColor, bubbleSurface()) {
		t.Error("the title patch is not the card's own surface colour")
	}
	if bg.Size().Height < a.header.Size().Height {
		t.Error("the title patch does not cover the whole header")
	}
	if bodyTop := a.content.Position().Y + a.body.Position().Y; bodyTop < a.header.Position().Y+a.header.Size().Height {
		t.Errorf("body starts at y=%v, under a header ending at y=%v", bodyTop, a.header.Position().Y+a.header.Size().Height)
	}
	lineY := a.bubble.shape.Points[0].Y
	if center := a.header.Position().Y + a.header.Size().Height/2; lineY < center-1 || lineY > center+1 {
		t.Errorf("top stroke at y=%v, title centred at y=%v", lineY, center)
	}

	// Controls share the title's centring, and carry no text label.
	btn := widget.NewButtonWithIcon("", theme.MenuDropDownIcon(), nil)
	a.setActions(btn)
	acts := trim.Objects[3].(*fyne.Container)
	if len(acts.Objects) != 1 || acts.Objects[0] != btn || btn.Text != "" {
		t.Fatal("the border control is not the icon-only button it was given")
	}
	lineY = a.bubble.shape.Points[0].Y
	btnY := acts.Position().Y + btn.Position().Y + btn.Size().Height/2
	if lineY < btnY-1 || lineY > btnY+1 {
		t.Errorf("top stroke at y=%v, button centred at y=%v", lineY, btnY)
	}
	if a.header.Position().X < 10 {
		t.Errorf("title starts only %v from the left edge; the frame needs a visible run", a.header.Position().X)
	}
	if right := acts.Position().X + acts.Size().Width; right > a.Size().Width-10 {
		t.Errorf("button ends only %v from the right edge; the frame needs a visible run", a.Size().Width-right)
	}
}

// TestGUIBubbleOutlinesPaint is the only check that a colour decision became a
// painted line. Setting StrokeColor on a polygon is not the same as drawing a
// frame, and there are two ways to get it wrong with every field looking right:
// a hue with no alpha (the accent literals are three-field composites, so A
// silently defaults to 0), and a stroke width that rounds under a pixel. The
// first cut of tinted fills rendered effectively invisible for exactly this
// class of reason, so this renders a real area through a painter and reads the
// pixels back - and it also pins the redesign itself: the hue must form a ring
// around the card, never a surface inside it.
func TestGUIBubbleOutlinesPaint(t *testing.T) {
	test.NewApp()

	uc := blockCards(block{kind: "user", text: "hello there my friend"}, false)[0].(*area)
	win := test.NewWindow(uc)
	win.Resize(fyne.NewSize(260, 70))
	img := win.Canvas().Capture()
	bd := img.Bounds()

	if w := uc.bubble.shape.StrokeWidth; w < 1 {
		t.Errorf("stroke width = %v, want at least a point (a hairline frame is the invisible bubble again)", w)
	}

	want := bubbleAccent["user"]
	edge, centre := 0, 0
	x1, x2 := bd.Min.X+bd.Dx()*2/5, bd.Min.X+bd.Dx()*3/5
	y1, y2 := bd.Min.Y+bd.Dy()*2/5, bd.Min.Y+bd.Dy()*3/5
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			if !sameColor(img.At(x, y), want) {
				continue
			}
			if x >= x1 && x < x2 && y >= y1 && y < y2 {
				centre++
			} else {
				edge++
			}
		}
	}
	if edge == 0 {
		t.Error("the outline painted nothing: not one pixel of the kind's accent hue reached the canvas")
	}
	if centre > 0 {
		t.Errorf("%d accent pixels sit in the middle of the card: the interior is filled with the kind colour again", centre)
	}
	// A frame is a small fraction of the card's pixels. If the hue ever covers
	// most of the area, whoever did it put the colour back in the background.
	if total := bd.Dx() * bd.Dy(); edge*4 > total {
		t.Errorf("%d accent pixels is more than a quarter of the card (%d): that is a fill, not an outline", edge, total)
	}
}

func headerText(a *area) string {
	return a.header.Segments[0].(*widget.TextSegment).Text
}

func headerColor(a *area) fyne.ThemeColorName {
	return a.header.Segments[0].(*widget.TextSegment).Style.ColorName
}

// bubblePaint returns how an area's bubble will paint: interior colour,
// outline colour and outline weight. Tests used to read FillColor alone,
// because the fill *was* the kind marker; now the fill is the theme surface for
// every kind and reading it proves nothing, so the assertions sit on the stroke
// - which is also where an invisible bubble would come from this time.
func bubblePaint(a *area) (fill, outline color.Color, stroke float32) {
	sh := a.bubble.shape
	return sh.FillColor, sh.StrokeColor, sh.StrokeWidth
}

// sameColor compares two colours by their painted values, not their types: a
// theme lookup and a literal NRGBA of the same hue must read as equal.
func sameColor(x, y color.Color) bool {
	if x == nil || y == nil {
		return x == nil && y == nil
	}
	xr, xg, xb, xa := x.RGBA()
	yr, yg, yb, ya := y.RGBA()
	return xr == yr && xg == yg && xb == yb && xa == ya
}

// opaque reports whether a colour will actually paint: the failure this file
// keeps recording is a colour that is set correctly and drawn invisibly.
func opaque(c color.Color) bool {
	if c == nil {
		return false
	}
	_, _, _, a := c.RGBA()
	return a == 0xffff
}

// firstArea finds a committed area by kind label.
func (p *guiPane) firstArea(label string) *area {
	var found *area
	p.do(func() {
		var walk func(o fyne.CanvasObject) bool
		walk = func(o fyne.CanvasObject) bool {
			if a, ok := o.(*area); ok {
				if a.label == label {
					found = a
					return true
				}
				o = a.stack
			}
			if c, ok := o.(*fyne.Container); ok {
				for _, ch := range c.Objects {
					if walk(ch) {
						return true
					}
				}
			}
			return false
		}
		for _, o := range p.v.body.Objects {
			if walk(o) {
				return
			}
		}
	})
	return found
}

// TestGUIShowErrorPresentsTheFailure: a setup failure still gets a window -
// the only surface the user chose - instead of an unexplained exit.
func TestGUIShowErrorPresentsTheFailure(t *testing.T) {
	q := newTestQueue(t)
	g := NewGUI(GUIOptions{App: test.NewApp(), Post: q.add})
	p := attachPane(g, q)
	if code := g.ShowError(errors.New("no model set. Pass -m NAME or run `mini config setup`.")); code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	scroll := p.transcript()
	if !strings.Contains(scroll, "mini: no model set") {
		t.Errorf("error missing from the window:\n%s", scroll)
	}
	if !strings.Contains(scroll, "close the window or press "+quitKeyName()+" to leave") {
		t.Errorf("leaving instructions missing:\n%s", scroll)
	}
}

// TestGUIShowRunDoneLifecycle covers the two endings: clean finishes append
// "run finished", failures keep the window with its leaving instructions.
func TestGUIShowRunDoneLifecycle(t *testing.T) {
	c := newConfig("yolo")
	p := newGUIForTest(t, c, &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}})
	// finish posts showRunDone: with the serialized post that is a direct
	// call, so never invoke it while holding the pane lock (fyne.Do would
	// merely queue it in production; sync.Mutex is not reentrant).
	p.finish(map[string]any{"exit_status": "Submitted"}, nil)
	if !strings.Contains(p.transcript(), "run finished: Submitted") {
		t.Errorf("clean finish note missing:\n%s", p.transcript())
	}

	c2 := newConfig("yolo")
	p2 := newGUIForTest(t, c2, &agent.Loop{Cfg: c2, Model: &model.Deterministic{}, Env: &env.Local{}})
	p2.finish(nil, context.Canceled)
	scroll := p2.transcript()
	if !strings.Contains(scroll, "run ended: context canceled") {
		t.Errorf("failed run must show the error:\n%s", scroll)
	}
	if !strings.Contains(scroll, "press "+quitKeyName()+" to leave") {
		t.Errorf("leaving instructions missing:\n%s", scroll)
	}
}

// TestGUIRunningCardIsPaintedAtIssueTime is the regression the user hit: a long
// foreground command produced nothing on screen until it returned, so an
// ordinary two-minute build was indistinguishable from a hung UI and they
// stopped a session that was working. The card has to exist while the command
// runs, not when its result lands.
// toolCards is the committed tool cards, with their lifecycle states, which is
// what this test asserts on: the transcript's rendered text cannot tell a card that
// was upgraded from one that was duplicated.
func toolCards(p *guiPane) []block {
	var out []block
	p.do(func() {
		for _, b := range p.v.committed {
			if b.kind == "tool" {
				out = append(out, b)
			}
		}
	})
	return out
}

// TestGUIToolCardIsPaintedAtIssueTime is the promise the running card existed to
// keep, in its new shape: a call is visible from the moment it is issued, before
// the job backing it exists, and the same card carries the result when it lands.
// It used to live in a panel at the bottom of the window, where a long command's
// output could fill the screen and cover the tab strip; now it is one card in the
// column, and one card only.
func TestGUIToolCardIsPaintedAtIssueTime(t *testing.T) {
	c := newConfig("yolo")
	// No exit prompt: this test wants the run to finish at the submission, and
	// confirm_exit would park the loop on a question nobody is answering.
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Model: outputs(t, "sleep 0.7 && echo late", submit("done")),
		Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()

	waitFor(t, "the tool card while the command is still in flight", func() bool {
		for _, b := range toolCards(p) {
			if strings.Contains(strings.Join(b.transcript, "\n"), "sleep 0.7") &&
				(b.state == "created" || b.state == "running") {
				return true
			}
		}
		return false
	})
	// And nothing else came up to say it: the panel belongs to questions now.
	if p.panelShown() {
		t.Error("an in-flight call put a panel in the window")
	}

	waitFor(t, "the run to finish", func() bool { return isClosed(done) })
	waitFor(t, "the result to land in that card", func() bool {
		cards := toolCards(p)
		return len(cards) == 1 && cards[0].state == "finished"
	})
	if cards := toolCards(p); len(cards) != 1 {
		t.Errorf("%d tool cards for one call: %+v", len(cards), cards)
	}
	for _, b := range toolCards(p) {
		if strings.Contains(strings.Join(b.transcript, "\n"), "issued") {
			t.Errorf("the card never left its created state: %v", b.transcript)
		}
	}
}

// TestGUIRunningCardYieldsToAPrompt pins the priority: the running card and a
// question share the panel, and a prompt the human has not answered yet is
// strictly more urgent than a status. Silently replacing a confirm question with
// a running card would strand the run behind a panel that no longer asks.
func TestGUIRunningCardYieldsToAPrompt(t *testing.T) {
	c := newConfig("confirm")
	l := &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })

	asked := make(chan struct{})
	go func() {
		_, _ = p.Ask(context.Background(), Question{Kind: AskConfirm, Title: "confirm one command"})
		close(asked)
	}()
	waitFor(t, "the prompt to reach the panel", p.HasQuestion)
	// The issued step now tries to paint its running card over the prompt.
	p.IssueCalls([]model.Action{{Command: "echo later"}})
	p.do(func() {}) // drain the posted closures, both ways

	if got := p.panel(); !strings.Contains(got, "confirm one command") {
		t.Errorf("the running card displaced the prompt; panel reads:\n%s", got)
	} else if strings.Contains(got, "running") {
		t.Errorf("the prompt was overwritten:\n%s", got)
	}
	p.enter() // empty answer confirms a pending AskConfirm
	<-asked
}

// selector is the part of Fyne's internal selection a test has to drive by hand:
// widget.selectable is unexported, so the only way in from outside package widget
// is the child object every selectable text widget puts in its own renderer.
type selector interface {
	MouseDown(*desktop.MouseEvent)
	Dragged(*fyne.DragEvent)
	DragEnd()
	TypedShortcut(fyne.Shortcut)
	SelectedText() string
}

// selectionOf finds a selectable text widget's selection child.
func selectionOf(t *testing.T, w fyne.CanvasObject) selector {
	t.Helper()
	for _, o := range test.WidgetRenderer(w.(fyne.Widget)).Objects() {
		if s, ok := o.(selector); ok {
			return s
		}
	}
	t.Fatalf("%T has no selectable child: Selectable was not set, or Fyne moved the selection widget", w)
	return nil
}

// dragSelect selects text across an already-laid-out text widget with the mouse
// and returns what the widget says is selected.
//
// Two traps this sidesteps, both of which reported the feature broken when it was
// fine: the widget must be sized and refreshed first, because a RichText with
// stale row bounds collapses every position onto one character; and Dragged must
// carry the pointer's *position*, not just the delta, because the selection tracks
// the pointer and an anchor-to-anchor drag selects nothing.
func dragSelect(t *testing.T, w fyne.CanvasObject, width, fromX, toX float32) string {
	t.Helper()
	w.Resize(fyne.NewSize(width, 60))
	w.Refresh()
	s := selectionOf(t, w)
	s.MouseDown(&desktop.MouseEvent{Button: desktop.MouseButtonPrimary,
		PointEvent: fyne.PointEvent{Position: fyne.NewPos(fromX, 4)}})
	s.Dragged(&fyne.DragEvent{PointEvent: fyne.PointEvent{Position: fyne.NewPos(toX, 4)},
		Dragged: fyne.Delta{DX: toX - fromX, DY: 0}})
	s.DragEnd()
	return s.SelectedText()
}

// TestGUICardTextSelectsAndCopies drives a real selection through the widget the
// transcript cards actually build.
//
// It exists because the first attempt at this feature was wrong in a way its own
// test could not see: it swapped monoBlock to a selectable Label, asserted that
// monoBlock returned a selectable Label, and passed - while the cards kept
// rendering through transcriptGrid, which built its own RichText. Selection did
// not exist on RichText then at all, so nothing the user clicked could be copied
// and every test stayed green. A test that checks the widget a helper returns is a
// test of the helper; this one goes to the card, selects in it the way a mouse
// does, and asks the clipboard what arrived.
func TestGUICardTextSelectsAndCopies(t *testing.T) {
	c := newConfig("yolo")
	p := newGUIForTest(t, c, &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}})
	// A span of real length, not the whole line: the point is that a mouse
	// gesture produces a selection at all and that copy moves it. The exact
	// column a headless layout resolves x=112 to depends on the scroll's
	// measured width, and pinning it would make this test about Fyne's metrics.
	want := "echo"

	p.do(func() {
		sc, ok := transcriptGrid([]string{"$ echo path/to/the/thing", "path/to/the/thing"}).(*container.Scroll)
		if !ok {
			t.Fatal("transcriptGrid is not a scroller")
		}
		rt, ok := sc.Content.(*widget.RichText)
		if !ok {
			t.Fatalf("card body is %T, want a selectable *widget.RichText", sc.Content)
		}
		if !rt.Selectable {
			t.Fatal("card body RichText is not Selectable")
		}
		if !rt.Segments[0].(*widget.TextSegment).Style.TextStyle.Monospace {
			t.Error("card body lost monospace")
		}

		got := dragSelect(t, rt, 320, 2, 72)
		if len([]rune(got)) < 5 {
			t.Fatalf("selection was %q: a one-character span means the gesture is not reaching the text", got)
		}
		if !strings.Contains(got, want) {
			t.Fatalf("mouse selection gave %q, want it to contain %q", got, want)
		}
		// And copy moves it: the same handler ⌘C reaches once mouse-down has taken
		// focus onto the selection.
		selectionOf(t, rt).TypedShortcut(&fyne.ShortcutCopy{})
		if cb := p.sh.app.Clipboard().Content(); !strings.Contains(cb, want) {
			t.Errorf("clipboard holds %q, want %q", cb, want)
		}
	})
}

// TestGUIMarkdownCardSelectsRenderedText is the point of the selectable RichText:
// a styled paragraph used to be either its formatting or the clipboard, and the
// mouse now gives up the text as rendered - emphasis included, markers excluded.
func TestGUIMarkdownCardSelectsRenderedText(t *testing.T) {
	c := newConfig("yolo")
	p := newGUIForTest(t, c, &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}})
	text := "the build passed cleanly and `make test` ran every suite in the repo today"

	p.do(func() {
		cards := blockCards(block{kind: "assistant", text: text}, false)
		a, ok := cards[0].(*area)
		if !ok {
			t.Fatalf("assistant card is %T, want an area", cards[0])
		}
		rt, ok := a.body.(*widget.RichText)
		if !ok {
			t.Fatalf("body is %T, want the markdown RichText", a.body)
		}
		if !rt.Selectable {
			t.Fatal("the markdown body is not Selectable")
		}
		got := dragSelect(t, rt, 320, 2, 300)
		if !strings.Contains(got, "build passed cleanly") {
			t.Fatalf("selection gave %q, want the paragraph's prose", got)
		}
		for _, marker := range []string{"`", "*", "_"} {
			if strings.Contains(got, marker) {
				t.Errorf("selection carried the markdown marker %q instead of the rendered text: %q", marker, got)
			}
		}
	})
}

// TestGUICopyMenuCopiesAndReturnsFocus covers Edit ▸ Copy on a live card, which is
// the only copy path that works once a card's selection has taken the focus: glfw
// hands a shortcut to the focused widget and stops, so neither the input nor a
// canvas-level handler would ever see ⌘C here.
func TestGUICopyMenuCopiesAndReturnsFocus(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c,
		Model: outputs(t, submit("the **build** passed cleanly after the flaky test was rewritten today")),
		Env:   &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(p.transcript(), "build passed cleanly") {
		t.Fatalf("the assistant card never reached the transcript:\n%s", p.transcript())
	}

	var copyItem *fyne.MenuItem
	for _, m := range p.v.win.MainMenu().Items {
		for _, it := range m.Items {
			if it.Label == "Copy" {
				copyItem = it
			}
		}
	}
	if copyItem == nil {
		t.Fatal("no Edit > Copy menu item: ⌘C cannot reach a card holding the focus")
	}
	if copyItem.Shortcut == nil || copyItem.Shortcut.ShortcutName() != "Copy" {
		t.Errorf("Copy's chord is %v, want the platform copy shortcut", copyItem.Shortcut)
	}

	// firstArea posts, so it must run outside the do() below: the pane's mutex is
	// not reentrant, and calling it while holding the lock self-deadlocks.
	a := p.firstArea("LLM output")
	if a == nil {
		t.Fatal("no LLM output area to select in")
	}
	p.do(func() {
		rt, ok := a.body.(*widget.RichText)
		if !ok {
			t.Fatalf("live card body is %T, want the markdown RichText", a.body)
		}
		p.v.win.Canvas().Focus(p.v.editor) // typing works before the drag
		if got := dragSelect(t, rt, 300, 2, 220); !strings.Contains(got, "build passed cleanly") {
			t.Fatalf("live card selection gave %q", got)
		}
		copyItem.Action()

		if cb := p.sh.app.Clipboard().Content(); !strings.Contains(cb, "build passed cleanly") {
			t.Errorf("Copy put %q on the clipboard", cb)
		} else if strings.Contains(cb, "**") {
			t.Errorf("Copy took the markers, not the rendering: %q", cb)
		}
		// The keyboard has to come back: a card holding focus swallows every
		// keystroke, and the input being typeable is not optional.
		if p.v.win.Canvas().Focused() != fyne.Focusable(p.v.editor) {
			t.Errorf("focus stayed on %v after Copy; typing would be swallowed", p.v.win.Canvas().Focused())
		}
		// The promise behind handing the focus back: the next keystroke is a
		// message, not a swallowed one.
		p.v.editor.TypedRune('x')
		if !strings.HasSuffix(p.v.editor.Text, "x") {
			t.Errorf("the input did not take the next keystroke after Copy: %q", p.v.editor.Text)
		}
	})
}

// bodyTextProps reads the two properties every card body must carry: word
// wrapping, and the alignment that keeps a user's own message right-justified.
// Every body is a RichText now, so alignment lives on its text segments.
func bodyTextProps(o fyne.CanvasObject) (fyne.TextWrap, fyne.TextAlign) {
	rt, ok := o.(*widget.RichText)
	if !ok {
		return 0, 0
	}
	for _, seg := range rt.Segments {
		if ts, ok := seg.(*widget.TextSegment); ok {
			return rt.Wrapping, ts.Style.Alignment
		}
	}
	return rt.Wrapping, fyne.TextAlignLeading
}

// TestGUICardBodiesAreSelectable is the assertion the user asked for, and the
// one the first fix could not make: every card in the transcript has to yield its
// text to the mouse, not only the running card. It goes through blockCards - the
// function that decides what each card is built from - rather than through the
// helpers, because the last attempt failed precisely by testing a helper that no
// card called.
func TestGUICardBodiesAreSelectable(t *testing.T) {
	kinds := []struct {
		what string
		blk  block
	}{
		{"tool output", block{kind: "tool", transcript: []string{"$ echo hi", "hi", "exit 0"}}},
		{"assistant prose", block{kind: "assistant", text: "the build passed cleanly"}},
		{"thinking", block{kind: "assistant", text: "out", reasoning: "because the flag was set", stats: metrics{Tokens: 3}}},
		{"user message", block{kind: "user", text: "please rerun the tests"}},
		{"system message", block{kind: "system", text: "context compacted"}},
		{"note", block{kind: "note", text: "cancelling this turn"}},
		{"error", block{kind: "error", text: "panic: something broke"}},
		{"compaction", block{kind: "compaction", title: "compacted", text: "summary of earlier turns"}},
	}
	for _, k := range kinds {
		objs := blockCards(k.blk, true)
		if len(objs) == 0 {
			t.Fatalf("%s rendered nothing", k.what)
		}
		var body fyne.CanvasObject
		switch o := objs[0].(type) {
		case *area:
			body = o.body
		case fyne.CanvasObject:
			body = o
		}
		// Cards whose body is a scroll or an accordion hold the text inside;
		// dig one level so the check is about the text, not the container.
		if sc, ok := body.(*container.Scroll); ok {
			body = sc.Content
		}
		rt, ok := body.(*widget.RichText)
		if !ok {
			t.Errorf("%s: body is %T, want a *widget.RichText", k.what, body)
			continue
		}
		if !rt.Selectable {
			t.Errorf("%s: body is not Selectable, so its text cannot be copied out", k.what)
		}
	}
}

// A retry starts a new model attempt. Text the failed attempt streamed belongs
// to a discarded answer and must not be the prefix of the one that follows.
func TestGUIRetryStartsWithAnEmptyStream(t *testing.T) {
	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}}
	p := newGUIForTest(t, c, l)
	p.do(func() { p.prepareTranscript() })

	l.Handler.Reasoning("abandoned thinking")
	l.Handler.Content("abandoned answer")
	if _, content := liveText(p); content != "abandoned answer" {
		t.Fatalf("precondition: live text = %q", content)
	}

	p.RetryNotice(1, 3, errors.New("transient failure"), time.Second)
	drainPosts() // the posted clear lands behind the chunks already promised
	if reasoning, content := p.StreamText(); reasoning != "" || content != "" {
		t.Errorf("stream buffers still hold the failed attempt: %q/%q", reasoning, content)
	}
	l.Handler.Reasoning("kept thinking")
	l.Handler.Content("kept answer")
	if reasoning, content := liveText(p); reasoning != "kept thinking" || content != "kept answer" {
		t.Errorf("live text = %q/%q, want only the retried answer", reasoning, content)
	}
}

// The window's ask has the same race: a wake-up cancels the prompt at the
// instant a human answers it. Both select cases can be ready, and the answer
// has to win whichever one the runtime chose.
func TestGUIAskKeepsAnAnswerThatRacesWithWork(t *testing.T) {
	c := newConfig("confirm")
	l := &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}}
	p := newGUIForTest(t, c, l)
	original := p.sh.post
	var mu sync.Mutex
	var wake context.CancelFunc
	// The question is published before its panel is posted. Resolve and cancel
	// inside that post so Ask reaches its select with BOTH cases ready: a plain
	// select then picks one at random, which is exactly the race being fixed.
	p.sh.post = func(fn func()) {
		original(fn)
		mu.Lock()
		cancel, queued := wake, wake != nil
		wake = nil
		mu.Unlock()
		if queued {
			p.resolve(Answer{Text: "yes"})
			cancel()
		}
	}
	type result struct {
		answer Answer
		err    error
	}
	for i := 0; i < 32; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		mu.Lock()
		wake = cancel
		mu.Unlock()
		got := make(chan result, 1)
		go func() {
			ans, err := p.Ask(ctx, Question{Kind: AskConfirm, Title: "run it?", Cfg: c})
			got <- result{ans, err}
		}()
		select {
		case r := <-got:
			if r.err != nil || r.answer.Text != "yes" {
				t.Fatalf("Ask returned %+v, %v; want the typed answer", r.answer, r.err)
			}
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatal("Ask did not return after the answer and cancellation")
		}
	}
}
