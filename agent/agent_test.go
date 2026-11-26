package agent

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

func agentConfig(t *testing.T) *Config {
	t.Helper()
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	c := ConfigFromMap(config.Sub(m, "agent"))
	if c.SystemTemplate == "" {
		t.Fatalf("mini.yaml did not provide agent.system_template: %+v", c)
	}
	c.OutputPath = ""
	return c
}

func newLoop(t *testing.T, m model.Model, e env.Environment, mutate ...func(*Config)) *Loop {
	t.Helper()
	cfg := agentConfig(t)
	for _, fn := range mutate {
		fn(cfg)
	}
	return &Loop{Cfg: cfg, Model: m, Env: e}
}

// turn builds one canned assistant message with a single action.
func turn(content, command string) model.Message {
	return turnActions(content, model.Action{Command: command})
}

func turnActions(content string, actions ...model.Action) model.Message {
	return model.Message{
		"role":    "assistant",
		"content": content,
		"extra": map[string]any{
			"actions": actions,
			"cost":    1.0,
		},
	}
}

// done builds the canned completion turn: an assistant message that makes no
// tool call. Under the prompt contract that is the model putting its tools
// down, and the text becomes the submission.
func done(text string) model.Message {
	return model.Message{
		"role":    "assistant",
		"content": text,
		"extra":   map[string]any{"cost": 1.0},
	}
}

func run(t *testing.T, l *Loop, task string) (map[string]any, error) {
	t.Helper()
	return l.Run(context.Background(), task)
}

func TestSuccessfulCompletion(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("I'll echo a message", "echo 'hello world'"),
		done("Task completed successfully"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	info, err := run(t, l, "Echo hello world then finish")
	if err != nil {
		t.Fatal(err)
	}
	if info["exit_status"] != "Submitted" {
		t.Fatalf("exit_status = %v", info["exit_status"])
	}
	if info["submission"] != "Task completed successfully" {
		t.Errorf("submission = %q", info["submission"])
	}
	if l.NCalls != 2 {
		t.Errorf("n_calls = %d, want 2", l.NCalls)
	}
	// system, user, assistant, observation, assistant, exit: the submitting
	// turn makes no tool call, so there is nothing to execute and nothing to
	// observe - its text is the submission.
	if got := roles(l.messages); got != "system,user,assistant,user,assistant,exit" {
		t.Errorf("roles = %s", got)
	}
	if l.messages[3]["content"] != "<returncode>0</returncode>\n<output>\nhello world\n</output>" {
		t.Errorf("observation = %q", l.messages[3]["content"])
	}
	if l.Cost != 2.0 {
		t.Errorf("cost = %v, want 2.0", l.Cost)
	}
}

func TestHooksPathSubmitsWithoutObservation(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		done("done"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	stub := &stubHooks{}
	l.Hooks = stub
	info, err := run(t, l, "finish immediately")
	if err != nil {
		t.Fatal(err)
	}
	if info["exit_status"] != "Submitted" {
		t.Fatalf("info = %#v", info)
	}
	if stub.submitPrompts != 1 {
		t.Errorf("submit prompts = %d, want 1", stub.submitPrompts)
	}
	// The completion turn was never confirmed (there was nothing to confirm)
	// and produces no observation: no action ran, none is padded.
	if stub.beforeCalls != 0 {
		t.Errorf("BeforeExecute ran %d times for a turn with no actions", stub.beforeCalls)
	}
	if got := roles(l.messages); got != "system,user,assistant,exit" {
		t.Errorf("roles = %s", got)
	}
}

func roles(msgs []model.Message) string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		r, _ := m["role"].(string)
		out = append(out, r)
	}
	return strings.Join(out, ",")
}

func TestTimeoutHandling(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("Long sleep", "sleep 5"),
		done("recovered"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: time.Second})
	info, err := run(t, l, "Test timeout handling")
	if err != nil {
		t.Fatal(err)
	}
	if info["exit_status"] != "Submitted" || info["submission"] != "recovered" {
		t.Fatalf("info = %#v", info)
	}
	timedOut := 0
	for _, msg := range l.messages {
		if c, ok := msg["content"].(string); ok && strings.Contains(c, "timed out") {
			timedOut++
		}
	}
	if timedOut != 1 {
		t.Errorf("%d messages mention the timeout, want 1", timedOut)
	}
}

func TestTimeoutCapturesPartialOutput(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("Output then sleep", "echo $((111*9)); sleep 10"),
		done("recovered"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: time.Second})
	info, _ := run(t, l, "Test timeout with partial output")
	if info["submission"] != "recovered" {
		t.Fatalf("info = %#v", info)
	}
	var obs string
	for _, msg := range l.messages {
		if c, ok := msg["content"].(string); ok && strings.Contains(c, "timed out") {
			obs = c
		}
	}
	if !strings.Contains(obs, "999") {
		t.Errorf("partial output missing from observation: %q", obs)
	}
	if !strings.Contains(obs, "999") {
		t.Errorf("partial output missing: %q", obs)
	}
	// Rule 4: the timeout reaches the message extra as exception_type, the way
	// tests/environments/test_local.py asserts it.
	found := false
	for _, msg := range l.messages {
		if e, ok := msg["extra"].(map[string]any); ok && e["exception_type"] == "TimeoutExpired" {
			found = true
		}
	}
	if !found {
		t.Error("no observation message carries exception_type=TimeoutExpired")
	}
}

func TestMultipleStepsBeforeCompletion(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("Step 1", "echo 'first'"),
		turn("Step 2", "echo 'second'"),
		turn("Step 3", "echo 'third'"),
		done("completed all steps"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	info, _ := run(t, l, "Multi-step task")
	if info["exit_status"] != "Submitted" || info["submission"] != "completed all steps" || l.NCalls != 4 {
		t.Fatalf("info = %#v n_calls = %d", info, l.NCalls)
	}
}

func TestCustomTemplates(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("custom config works")}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second}, func(c *Config) {
		c.SystemTemplate = "You are a test assistant."
	})
	info, _ := run(t, l, "Test custom config")
	if info["submission"] != "custom config works" {
		t.Fatalf("info = %#v", info)
	}
	if l.messages[0]["content"] != "You are a test assistant." {
		t.Errorf("system = %v", l.messages[0]["content"])
	}
	// The task is what the model is given, with no wrapper around it: the
	// transcript shows this row, so a template standing here would let the two
	// disagree.
	if l.messages[1]["content"] != "Test custom config" {
		t.Errorf("first task row = %v, want the task verbatim", l.messages[1]["content"])
	}
}

func TestTemplateVarsReachTemplates(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("a", "echo one"), turn("b", "echo two"),
		done("x"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second}, func(c *Config) {
		c.SystemTemplate = `calls={{.n_model_calls}} cost={{.model_cost}} task={{.task}} system={{.system}} custom={{.custom}} chars={{ charlen "abcd" }}`
	})
	if _, err := l.Run(context.Background(), "T", map[string]any{"custom": "yes"}); err != nil {
		t.Fatal(err)
	}
	want := "calls=0 cost=0 task=T system=" + env.Uname()["system"] + " custom=yes chars=4"
	if got := l.messages[0]["content"]; got != want {
		t.Errorf("system template =\n%q\nwant\n%q", got, want)
	}
	vars := l.TemplateVars(map[string]any{"kwargs_only": "v"})
	for _, k := range []string{"n_model_calls", "model_cost", "elapsed_seconds", "system", "machine", "task", "cwd", "kwargs_only"} {
		if _, ok := vars[k]; !ok {
			t.Errorf("template var %q missing", k)
		}
	}
	// The whole process environment is merged in (rule 5).
	if vars["PATH"] == nil {
		t.Error("process environment must reach the template vars")
	}
}

func TestEmptyActionsSubmitTheRun(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("No actions here"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	info, _ := run(t, l, "Test empty actions")
	if info["exit_status"] != "Submitted" || info["submission"] != "No actions here" {
		t.Fatalf("info = %#v", info)
	}
	if l.NCalls != 1 {
		t.Errorf("n_calls = %d", l.NCalls)
	}
	// A turn with no actions is the submission itself: no second query, no
	// observation.
	if got := roles(l.messages); got != "system,user,assistant,exit" {
		t.Errorf("roles = %s, want no observation for an actionless turn", got)
	}
}

func TestRepeatedFormatErrorsTerminate(t *testing.T) {
	outputs := make([]model.Message, 5)
	for i := range outputs {
		outputs[i] = formatErrorTurn()
	}
	m := &model.Deterministic{CostPerCall: 1, Outputs: outputs}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second}, func(c *Config) { c.MaxConsecutiveFormatErrors = 2 })
	info, _ := run(t, l, "Test repeated format errors")
	if info["exit_status"] != "RepeatedFormatError" {
		t.Fatalf("exit_status = %v", info["exit_status"])
	}
	if l.NCalls != 2 {
		t.Errorf("n_calls = %d, want to stop at the 2nd consecutive error", l.NCalls)
	}
	// instance message, one user message per format error, then the exit.
	if got := roles(l.messages); got != "system,user,user,user,exit" {
		t.Errorf("roles = %s", got)
	}
}

// breakerHooks is the human at the ready prompt: each time the harness asks
// whether the run really ends it hands back the next piece of guidance, and once
// those are spent it agrees the run is over. It also records which exit row it
// was shown, which is how a test can tell a hand-back apart from an exit.
type breakerHooks struct {
	stubHooks
	guidance []error
	asked    int
	statuses []string
}

func (h *breakerHooks) OnSubmit(context.Context, model.Message) error {
	if len(h.guidance) > h.asked {
		err := h.guidance[h.asked]
		h.asked++
		return err
	}
	return nil
}

// guidance is what the window builds when a human types at the ready line: their
// own words, marked as typed, as an interrupt the loop appends and continues with.
func guidance(text string) error {
	return &model.Interrupt{Kind: model.KindUserInterruption, Messages: []model.Message{{
		"role":    "user",
		"content": text,
		"extra":   map[string]any{"interrupt_type": model.KindUserInterruption, model.UserTypedKey: true},
	}}}
}

func exitStatusOf(m model.Message) string {
	extra, _ := m["extra"].(map[string]any)
	status, _ := extra["exit_status"].(string)
	return status
}

func contentText(m model.Message) string {
	text, _ := m["content"].(string)
	return text
}

// TestRepeatedFormatErrorsHandTheSessionToTheHuman is the rule the breaker was
// missing: a model that cannot call its tools is not a run that has nothing left
// to do, and it used to end with an exit row while a human sat at a window that
// had been asked nothing - which in the GUI takes the program down with it.
// queueNotifierHooks is a front end that wants to know about a message before the
// loop takes it. It is deliberately also a check that QueueMessage announces
// *outside* its lock: the callback reads the transcript back through the loop, so
// if QueueMessage held l.mu across the notification this would hang rather than
// fail - which is the failure mode of a queued keystroke deadlocking the agent.
type queueNotifierHooks struct {
	stubHooks
	loop   *Loop
	seen   []model.Message
	queued int
}

func (h *queueNotifierHooks) OnMessageQueued(m model.Message) {
	h.seen = append(h.seen, m)
	h.queued = len(h.loop.Messages()) // takes the lock; deadlocks if QueueMessage holds it
}

// pricedTurn is an assistant reply carrying what a real server reports: the usage
// counts, including how much of the prompt the KV cache served, and the priced
// halves of the cost the model computed from them.
func pricedTurn(prompt, cached, completion int, costIn, costOut float64) model.Message {
	m := turn("working", "echo hi")
	e := model.Extra(m)
	e["cost"] = costIn + costOut
	e["cost_in"] = costIn
	e["cost_out"] = costOut
	e["model_stats"] = map[string]any{
		"prompt_tokens": float64(prompt), "completion_tokens": float64(completion),
		"total_tokens":          float64(prompt + completion),
		"prompt_tokens_details": map[string]any{"cached_tokens": float64(cached)},
	}
	return m
}

// TestRunTotalsAreCumulativeAndSplit pins what the footer prints. Two numbers were
// wrong there: the token figure was the last call's total_tokens dropped beside a
// to-date step count and cost, and the honest per-request prompt count cannot
// simply be summed and called "input", because every call re-sends the whole
// context. So the group now means "so far" throughout, prompt tokens are counted as
// traffic sent rather than as input size, and the money keeps an in/out split that
// is genuinely additive because it is billed per request.
func TestRunTotalsAreCumulativeAndSplit(t *testing.T) {
	// Two calls on a growing conversation: the second re-sent the first's whole
	// 1000-token prompt and added 100 tokens of its own. Summing prompt_tokens
	// would report 2100 read; 1100 is what the run actually made the model read,
	// and it is the basis the priced input half is computed on.
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		pricedTurn(1000, 0, 34, 0.001, 0.0002),
		pricedTurn(1100, 1000, 68, 0.0001, 0.0004),
		done("ok"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second}, func(c *Config) { c.ConfirmExit = false })
	if _, err := run(t, l, "Test the run totals"); err != nil {
		t.Fatal(err)
	}
	snap := l.Snapshot()
	if snap.TokensIn != 1100 {
		t.Errorf("TokensIn = %d, want 1100 - the re-sent prefix counted once, not twice", snap.TokensIn)
	}
	if snap.TokensOut != 102 {
		t.Errorf("TokensOut = %d, want 102 across both calls, not the last call's 68", snap.TokensOut)
	}
	if math.Abs(snap.CostIn-0.0011) > 1e-12 || math.Abs(snap.CostOut-0.0006) > 1e-12 {
		t.Errorf("cost split = %v in / %v out, want 0.0011 / 0.0006", snap.CostIn, snap.CostOut)
	}
	// The halves have to add up to the figure the limit is compared against, or
	// the footer shows a breakdown that is not the bill.
	if math.Abs(snap.Cost-(snap.CostIn+snap.CostOut+model.Extra(m.Outputs[2])["cost"].(float64))) > 1e-12 {
		t.Errorf("cost %v is not the sum of its parts (in %v out %v) plus the unsplit reply",
			snap.Cost, snap.CostIn, snap.CostOut)
	}
	// A run whose calls the server reported usage for is not an estimated
	// context, and the footer says which.
	if !snap.CtxReported {
		t.Errorf("reported usage behind the context figure, and it still said estimate: %+v", snap)
	}
}

func TestQueueMessageNotifiesAFrontEndThatWantsIt(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("ok")}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	hooks := &queueNotifierHooks{loop: l}
	l.Hooks = hooks

	msg := model.Message{
		"role":    "user",
		"content": "turn left",
		"extra":   map[string]any{"interrupt_type": "ParentMessage"},
	}
	l.QueueMessage(msg)

	if len(hooks.seen) != 1 {
		t.Fatalf("the front end was notified %d times, want once", len(hooks.seen))
	}
	if got, _ := hooks.seen[0]["content"].(string); got != "turn left" {
		t.Errorf("notice carried %q, want the queued message itself", got)
	}
	// Announced after the enqueue, and nothing delivered: the message is still
	// waiting for the next step boundary, which is the whole point.
	if got := len(l.Messages()); got != hooks.queued {
		t.Errorf("the notice saw %d messages in the history, now %d: it fired across the enqueue", got, hooks.queued)
	}
	if len(l.queued) != 1 {
		t.Fatalf("queued = %d, want the message still waiting", len(l.queued))
	}

	// One delivery, and the notice does not put it in the history twice.
	if got, _ := l.takeQueued(); len(got) != 1 {
		t.Errorf("drain returned %d messages, want 1", len(got))
	}
	if got, _ := l.takeQueued(); got != nil {
		t.Errorf("the queue re-delivered %d messages", len(got))
	}
}

// TestQueueMessageWorksWithoutANotifier is the optional half: a front end that
// says nothing about queued messages - print mode, every test stub, a subagent's
// bubblingHooks - must still be able to be spoken to.
func TestQueueMessageWorksWithoutANotifier(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("ok")}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Hooks = &stubHooks{}
	l.QueueMessage(model.Message{"role": "user", "content": "quiet"})
	if got, _ := l.takeQueued(); len(got) != 1 {
		t.Errorf("drain returned %d messages, want the queued one", len(got))
	}
}

func TestRepeatedFormatErrorsHandTheSessionToTheHuman(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		formatErrorTurn(), formatErrorTurn(), done("recovered"),
	}}
	hooks := &breakerHooks{guidance: []error{guidance("use bash with a command argument")}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second},
		func(c *Config) { c.MaxConsecutiveFormatErrors = 2 })
	l.Hooks = hooks
	info, err := run(t, l, "Test the breaker handing over")
	if err != nil {
		t.Fatal(err)
	}
	if got := info["exit_status"]; got != model.KindSubmitted {
		t.Fatalf("exit_status = %v, want the run to carry on and submit", got)
	}
	if hooks.asked != 1 {
		t.Errorf("the human was asked %d times, want one hand-back", hooks.asked)
	}
	msgs := l.Messages()
	if !hasContent(msgs, "2 tool calls in a row came back malformed") {
		t.Errorf("no note about the repeated failures: %s", dumpHistory(l))
	}
	if !hasContent(msgs, "use bash with a command argument") {
		t.Errorf("the guidance never reached the history: %s", dumpHistory(l))
	}
	for _, msg := range msgs {
		if exitStatusOf(msg) == model.KindRepeatedFormatErr {
			t.Errorf("the breaker still wrote its exit row: %s", dumpHistory(l))
		}
	}
	// system, instance, two format errors, the note, the guidance, the answer,
	// and the exit the run reached by submitting.
	if got := roles(msgs); got != "system,user,user,user,user,user,assistant,exit" {
		t.Errorf("roles = %s", got)
	}
}

// TestFormatErrorBreakerReArmsAfterGuidance is what stops the hand-back from
// being a slower way to die: the counter resets, so a model that fails again
// earns a second trip and a second question rather than ending on the spot - and
// a model that keeps failing keeps asking, which cannot spin because every trip
// past the first costs a keystroke.
func TestFormatErrorBreakerReArmsAfterGuidance(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		formatErrorTurn(), formatErrorTurn(),
		formatErrorTurn(), formatErrorTurn(),
		done("recovered at last"),
	}}
	hooks := &breakerHooks{guidance: []error{
		guidance("try again more carefully"),
		guidance("no: call bash, with a command"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second},
		func(c *Config) { c.MaxConsecutiveFormatErrors = 2 })
	l.Hooks = hooks
	info, err := run(t, l, "Test re-arming")
	if err != nil {
		t.Fatal(err)
	}
	if got := info["exit_status"]; got != model.KindSubmitted {
		t.Fatalf("exit_status = %v, want the run to survive two trips", got)
	}
	if hooks.asked != 2 {
		t.Errorf("the human was asked %d times, want one hand-back per trip", hooks.asked)
	}
	if !hasContent(l.Messages(), "call bash, with a command") {
		t.Error("the second piece of guidance never reached the history")
	}
}

// TestFormatErrorBreakerEndsWhenNobodyIsAsked keeps the batch behaviour, and the
// subagent's: host.childHooks answers the hand-back with nil because a
// conversation whose human is somebody else's cannot be parked waiting for a
// keystroke. A run that cannot be steered must still stop rather than query a
// model that is only producing errors forever.
func TestFormatErrorBreakerEndsWhenNobodyIsAsked(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		formatErrorTurn(), formatErrorTurn(), formatErrorTurn(),
	}}
	hooks := &breakerHooks{} // guidance spent: agrees the run ends
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second},
		func(c *Config) { c.MaxConsecutiveFormatErrors = 2 })
	l.Hooks = hooks
	info, _ := run(t, l, "Test the breaker ending anyway")
	if got := info["exit_status"]; got != model.KindRepeatedFormatErr {
		t.Fatalf("exit_status = %v, want the breaker to still end the run", got)
	}
	// The note is still posted, and still true: a human may have read it and
	// chosen to leave, and a child that was never asked reads the same sentence.
	if !hasContent(l.Messages(), "came back malformed") {
		t.Error("the run ended without saying why")
	}
	// system, instance, two format errors, the note, and the exit - which stays
	// last, because the human's answer here was to let the run end.
	if got := roles(l.Messages()); got != "system,user,user,user,user,exit" {
		t.Errorf("roles = %s, want the exit row to stay last", got)
	}
}

func TestFormatErrorCounterResetsOnSuccess(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		formatErrorTurn(),
		turn("listing", "echo hello"),
		formatErrorTurn(),
		done("ok"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second}, func(c *Config) { c.MaxConsecutiveFormatErrors = 2 })
	info, _ := run(t, l, "Test counter reset")
	if info["exit_status"] != "Submitted" || info["submission"] != "ok" {
		t.Fatalf("info = %#v", info)
	}
}

func formatErrorTurn() model.Message {
	return model.Message{
		"role":    "assistant",
		"content": "",
		"extra":   map[string]any{"format_error": true},
	}
}

// billedFormatErrorTurn is the real model's behaviour: the call is charged
// before parsing fails.
func billedFormatErrorTurn() model.Message {
	m := formatErrorTurn()
	model.Extra(m)["billed"] = true
	model.Extra(m)["cost"] = 1.0
	return m
}

func repeatTurn(m model.Message, n int) []model.Message {
	out := make([]model.Message, n)
	for i := range out {
		out[i] = m
	}
	return out
}

func TestUncaughtErrorEndsRun(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{{
		"role":    "assistant",
		"content": "",
		"extra":   map[string]any{"raise": "model exploded"},
	}}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	_, err := run(t, l, "Test uncaught")
	if err == nil || !strings.Contains(err.Error(), "model exploded") {
		t.Fatalf("err = %v", err)
	}
	last := l.messages[len(l.messages)-1]
	if last["role"] != "exit" {
		t.Fatalf("last = %#v", last)
	}
	extra := model.Extra(last)
	if extra["exit_status"] != "RuntimeError" || extra["exception_str"] != "model exploded" {
		t.Errorf("extra = %#v", extra)
	}
	if extra["traceback"] == "" || !strings.Contains(extra["traceback"].(string), "agent") {
		t.Errorf("traceback = %v", extra["traceback"])
	}
}

func TestSaveWritesTrajectoryAfterEachStep(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "nested", "traj.json")
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("a", "echo one"), done("two"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second}, func(c *Config) { c.OutputPath = out })
	run(t, l, "save test")

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var traj map[string]any
	if err := json.Unmarshal(data, &traj); err != nil {
		t.Fatal(err)
	}
	info := traj["info"].(map[string]any)
	if info["exit_status"] != "Submitted" || info["submission"] != "two" {
		t.Errorf("info = %#v", info)
	}
	if info["mini_version"] != "mini-go/"+Version {
		t.Errorf("mini_version = %v", info["mini_version"])
	}
	if traj["trajectory_format"] != "mini-swe-agent-1.1" {
		t.Errorf("trajectory_format = %v", traj["trajectory_format"])
	}
	stats := info["model_stats"].(map[string]any)
	if stats["api_calls"].(float64) != 2 || stats["instance_cost"].(float64) != 2 {
		t.Errorf("model_stats = %#v", stats)
	}
	cfg := info["config"].(map[string]any)
	for _, k := range []string{"agent", "agent_type", "model", "model_type", "environment", "environment_type"} {
		if _, ok := cfg[k]; !ok {
			t.Errorf("info.config.%s missing", k)
		}
	}
	if cfg["agent_type"] != "mini/agent.Loop" || cfg["model_type"] != "mini/model.Deterministic" || cfg["environment_type"] != "mini/env.Local" {
		t.Errorf("types = %v %v %v", cfg["agent_type"], cfg["model_type"], cfg["environment_type"])
	}
	agentCfg := cfg["agent"].(map[string]any)
	if agentCfg["system_template"] == "" || agentCfg["mode"] != "confirm" {
		t.Errorf("agent config = %#v", agentCfg)
	}
	envCfg := cfg["environment"].(map[string]any)
	if envCfg["timeout"].(float64) != 5 {
		t.Errorf("environment config = %#v", envCfg)
	}
	msgs := traj["messages"].([]any)
	if len(msgs) != 6 {
		t.Errorf("%d messages", len(msgs))
	}
	// The submitting turn's raw output must still be in the trajectory for the
	// model message.
	assistant := msgs[2].(map[string]any)
	if _, ok := assistant["extra"].(map[string]any)["actions"]; !ok {
		t.Errorf("assistant extra lost its actions: %#v", assistant["extra"])
	}
	if _, err := os.Stat(out + ".tmp"); !os.IsNotExist(err) {
		t.Error("the temporary file was left behind")
	}
}

func TestTurnCancellationInterruptsButKeepsTheRunAlive(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("long", "sleep 20"),
		done("back again"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 30 * time.Second})
	l.Hooks = &stubHooks{}
	go func() {
		time.Sleep(150 * time.Millisecond)
		l.CancelTurn()
	}()
	info, err := run(t, l, "cancel mid-command")
	if err != nil {
		t.Fatal(err)
	}
	if info["exit_status"] != "Submitted" {
		t.Fatalf("info = %#v", info)
	}
	// The completion turn ran nothing and earns no observation.
	if got := roles(l.messages); got != "system,user,assistant,user,user,assistant,exit" {
		t.Errorf("roles = %s", got)
	}
	if !strings.Contains(contents(l.messages)[4], "Temporary interruption caught") {
		t.Errorf("messages = %v", contents(l.messages))
	}
}

func TestWholeRunCancellationEndsTheLoop(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{turn("long", "sleep 20")}}
	l := newLoop(t, m, &env.Local{Timeout: 30 * time.Second})
	l.Hooks = &stubHooks{}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	_, err := l.Run(ctx, "cancel the whole run")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v (%T)", err, err)
	}
	if !strings.Contains(contents(l.messages)[4], "Temporary interruption caught") {
		t.Errorf("messages = %v", contents(l.messages))
	}
	if !strings.Contains(contents(l.messages)[3], "action was not executed") {
		t.Errorf("the partial observation is missing: %v", contents(l.messages))
	}
}

// --- stub hooks: the loop's contract with the interactive layer ---

type stubHooks struct {
	limitPrompts  int
	beforeCalls   int
	submitPrompts int
	rejectWith    error
	submitWith    error
	rejectOnce    bool
	liftLimits    bool
}

func (s *stubHooks) NextHumanCommand(context.Context) (string, bool) { return "", false }
func (s *stubHooks) OnInterrupt(ctx context.Context) error {
	return &model.Interrupt{Kind: model.KindUserInterruption, Messages: []model.Message{{
		"role":    "user",
		"content": "Temporary interruption caught.",
		"extra":   map[string]any{"interrupt_type": model.KindUserInterruption},
	}}}
}
func (s *stubHooks) OnMessage(model.Message) {}

func (s *stubHooks) BeforeExecute(context.Context, []model.Action, map[string]any) error {
	s.beforeCalls++
	err := s.rejectWith
	if s.rejectOnce {
		s.rejectWith = nil
	}
	return err
}

func (s *stubHooks) OnSubmit(context.Context, model.Message) error {
	s.submitPrompts++
	if s.submitWith != nil {
		return s.submitWith
	}
	return s.rejectWith
}

func TestRejectionSkipsExecutionButRecordsObservations(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("a", "echo not-run"),
		done("done"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Hooks = &stubHooks{
		rejectOnce: true,
		rejectWith: &model.Interrupt{
			Kind: model.KindUserInterruption,
			Messages: []model.Message{{
				"role":    "user",
				"content": "nope",
				"extra":   map[string]any{"interrupt_type": "UserRejection", model.UserTypedKey: true},
			}},
		},
	}
	info, err := run(t, l, "reject test")
	if err != nil {
		t.Fatal(err)
	}
	if info["exit_status"] != "Submitted" {
		t.Fatalf("info = %#v", info)
	}
	// instance, assistant, padded observation, rejection, assistant, exit:
	// the completion turn runs nothing, so it earns no observation.
	if got := roles(l.messages); got != "system,user,assistant,user,user,assistant,exit" {
		t.Errorf("roles = %s\nmessages: %v", got, contents(l.messages))
	}
	if !strings.Contains(l.messages[3]["content"].(string), "action was not executed") {
		t.Errorf("padded observation missing: %v", l.messages[3]["content"])
	}
	// The comment the hook supplied is the human's own message, verbatim: the
	// reason the batch stopped travelling in a narrated sentence is
	// docs/harness-turn-framing.md, and it is now carried by the observation
	// above instead.
	if got := l.messages[4]["content"].(string); got != "nope" {
		t.Errorf("rejection message = %q, want the comment verbatim", got)
	}
	if strings.Contains(l.messages[3]["content"].(string), "not-run") {
		t.Error("the rejected command must not have been executed")
	}
}

func contents(msgs []model.Message) []string {
	out := []string{}
	for _, m := range msgs {
		c, _ := m["content"].(string)
		out = append(out, stringOr(m["role"])+": "+c[:min(40, len(c))])
	}
	return out
}

func TestOnSubmitCanStartANewTask(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		done("first"),
		done("second"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	h := &newTaskHooks{once: true}
	l.Hooks = h
	info, err := run(t, l, "continue test")
	if err != nil {
		t.Fatal(err)
	}
	if info["submission"] != "second" {
		t.Errorf("info = %#v", info)
	}
	if got := l.messages[3]["content"].(string); got != "do it again" {
		t.Errorf("resumed turn = %q, want the human's words verbatim", got)
	}
}

// TestResumedTaskArrivesVerbatim is decision 4 of docs/harness-turn-framing.md:
// a task handed to a resumed run arrives as the human's own message, marked as
// such, and not inside a sentence the harness wrote about them. The old wrapper
// asserted a task boundary a resumed session does not have.
func TestResumedTaskArrivesVerbatim(t *testing.T) {
	m := &model.Deterministic{Outputs: []model.Message{done("all set")}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Resume([]model.Message{
		{"role": "system", "content": "sys", "extra": map[string]any{}},
		{"role": "user", "content": "the earlier turn", "extra": map[string]any{}},
		{"role": "assistant", "content": "done", "extra": map[string]any{}},
	})
	if _, err := run(t, l, "check the flaky test"); err != nil {
		t.Fatal(err)
	}
	var hit bool
	for _, msg := range l.messages {
		if s, _ := msg["content"].(string); strings.Contains(s, "The user added a new task") {
			t.Fatalf("the harness is narrating the human's turn again: %v", contents(l.messages))
		}
		if msg["role"] == "user" && msg["content"] == "check the flaky test" {
			hit = true
			if extra, _ := msg["extra"].(map[string]any); extra[model.UserTypedKey] != true {
				t.Error("the resumed task carries no authorship marker")
			}
		}
	}
	if !hit {
		t.Errorf("the task never arrived as its own message: %v", contents(l.messages))
	}
}

// TestRefusedObservationsReachTheHistory covers the loop's half of decision 3:
// when a hook stops a batch and says why, that reason is recorded as each call's
// result rather than left to a narrated user turn.
func TestRefusedObservationsReachTheHistory(t *testing.T) {
	m := &model.Deterministic{Outputs: []model.Message{
		turn("running", "echo never-ran"),
		done("bye"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Hooks = &stubHooks{rejectOnce: true, rejectWith: &model.Interrupt{
		Kind:         model.KindUserInterruption,
		Messages:     []model.Message{{"role": "user", "content": "no, use printf", "extra": map[string]any{"interrupt_type": "UserRejection", model.UserTypedKey: true}}},
		Observations: []env.Result{{ReturnCode: -1, ExceptionInfo: "action was not executed: refused by the user"}},
	}}
	if _, err := run(t, l, "refusal plumbing"); err != nil {
		t.Fatal(err)
	}
	if !hasContent(l.messages, "refused by the user") {
		t.Errorf("the refusal reason never became an observation: %v", contents(l.messages))
	}
	if !hasContent(l.messages, "no, use printf") {
		t.Error("the human's comment did not reach the history")
	}
	for _, msg := range l.messages {
		if s, _ := msg["content"].(string); strings.Contains(s, "The user rejected your commands") {
			t.Error("the loop narrated the refusal in the human's voice")
		}
	}
}

// hasContent reports whether any message in the history carries the text. The
// ui package has this helper; the agent tests did not need it until the refusal
// reason started travelling in the observation rather than the prompt.
func hasContent(msgs []model.Message, want string) bool {
	for _, m := range msgs {
		if s, _ := m["content"].(string); strings.Contains(s, want) {
			return true
		}
	}
	return false
}

type newTaskHooks struct {
	stubHooks
	once bool
}

func (h *newTaskHooks) OnSubmit(context.Context, model.Message) error {
	if !h.once {
		return nil
	}
	h.once = false
	return &model.Interrupt{Kind: model.KindUserInterruption, Messages: []model.Message{{
		"role":    "user",
		"content": "do it again",
		"extra":   map[string]any{"interrupt_type": "UserNewTask"},
	}}}
}

// TestFirstTaskRowSaysWhoWroteIt is the transcript's claim about the row a
// session opens with: it is a message, and it carries its author. Front ends used
// to read "no extra" as prompt plumbing and drop the row entirely, and the one
// place that could still show it showed the window's memory of the task instead of
// what was sent. A subagent's opening prompt came from its parent, so it must not
// arrive wearing the human's authorship.
func TestFirstTaskRowSaysWhoWroteIt(t *testing.T) {
	cases := []struct {
		name, origin, wantType string
		wantTyped              bool
	}{
		{"a task the human gave", "", model.KindUserNewTask, true},
		{"a prompt the parent wrote", "quantise the 70b", model.KindParentMessage, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newLoop(t, &model.Deterministic{Outputs: []model.Message{done("finished")}},
				&env.Local{Timeout: 5 * time.Second})
			l.Origin = tc.origin
			if _, err := run(t, l, "quantise the 70b"); err != nil {
				t.Fatal(err)
			}
			if len(l.messages) < 2 {
				t.Fatalf("%d rows, want the system prompt and the task", len(l.messages))
			}
			if role, _ := l.messages[0]["role"].(string); role != "system" {
				t.Fatalf("row 0 = %q, want the system prompt", role)
			}
			row := l.messages[1]
			if content, _ := row["content"].(string); content != "quantise the 70b" {
				t.Errorf("task row = %q, want the task verbatim", content)
			}
			extra := model.Extra(row)
			if extra["interrupt_type"] != tc.wantType {
				t.Errorf("interrupt_type = %v, want %q", extra["interrupt_type"], tc.wantType)
			}
			if typed, _ := extra[model.UserTypedKey].(bool); typed != tc.wantTyped {
				t.Errorf("user_typed = %v, want %v", extra[model.UserTypedKey], tc.wantTyped)
			}
		})
	}
}
