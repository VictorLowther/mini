package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// Tool cards are specialized on the tool they answer: what a human needs from a
// `read` is which window came back, and what they need from an `agent` launch is
// which job was started. The full body stays on the block behind an Expand
// control, and print mode - which has no control to press - keeps rendering
// observation.lines() whole. None of it changes a byte the model is shown: the
// summaries are built from extra, which model/sushi.go strips from the request.

// readMessage is a completed `read` as the loop records it: no result file, the
// view on the row, and the card line the tool attached.
func readMessage(card string) model.Message {
	extra := map[string]any{
		"tool":       model.ToolRead,
		"command":    "read data.txt",
		"returncode": 0,
		"view":       "read 1-2 / 4 lines\nalpha\nbravo\n[continue with from=3]\n",
	}
	if card != "" {
		extra[model.ReadCardKey] = card
	}
	return model.Message{"role": "tool", "tool_call_id": "c1", "extra": extra}
}

func blockOf(m model.Message) block {
	b, show := messageBlock(m, "", func() {}, nil)
	if !show {
		panic("a tool result must produce a card")
	}
	return b
}

func TestReadCardCollapsesToItsWindow(t *testing.T) {
	o, ok := observationOf(readMessage("read data.txt, 1-2 / 4 lines"))
	if !ok {
		t.Fatal("a read result is not an observation")
	}
	if got := o.summary(); len(got) != 1 || got[0] != "read data.txt, 1-2 / 4 lines" {
		t.Errorf("short form = %q", got)
	}
	// The whole render is untouched, because that is what print mode paints and
	// what an expanded card paints: the summary is a second view of the same call,
	// never a replacement for it.
	full := strings.Join(o.lines(), "\n")
	for _, want := range []string{"$ read data.txt", "alpha", "bravo"} {
		if !strings.Contains(full, want) {
			t.Errorf("the full render lost %q:\n%s", want, full)
		}
	}

	b := blockOf(readMessage("read data.txt, 1-2 / 4 lines"))
	if !b.expandable() {
		t.Error("a collapsed read has hidden its body and offers no way back")
	}
	if got := strings.Join(b.collapsed().transcript, "\n"); strings.Contains(got, "alpha") {
		t.Errorf("the collapsed card painted the file's contents:\n%s", got)
	}
	if got := strings.Join(b.transcript, "\n"); !strings.Contains(got, "alpha") {
		t.Errorf("the block no longer holds the body the Expand control is for:\n%s", got)
	}
}

// A read that failed recorded no card line, and an error is not file contents:
// there is nothing worth hiding, so the card must stay whole.
func TestFailedReadCardStaysWhole(t *testing.T) {
	b := blockOf(model.Message{"role": "tool", "extra": map[string]any{
		"tool":           model.ToolRead,
		"command":        "read /etc/shadow",
		"returncode":     1,
		"exception_info": "permission denied",
	}})
	if b.shortForm() != nil {
		t.Errorf("a failed read was collapsed: %q", b.shortForm())
	}
	if b.expandable() {
		t.Error("a card showing everything offers to show more")
	}
}

// An agent card answers one question - which job is the child - and it has to
// keep answering it as the job moves. The short form is therefore derived at
// paint time from the block's live job state, not written once when the launch
// returned: a stored "running" would still be there an hour after the child
// finished.
func TestAgentCardIsTheJobItStarted(t *testing.T) {
	b := blockOf(model.Message{"role": "tool", "tool_call_id": "c1", "extra": map[string]any{
		"tool":       model.ToolAgent,
		"command":    "agent",
		"pending":    true,
		"job_id":     "j3",
		"subagent":   "quantise 70b",
		"returncode": 0,
	}})
	if b.job != "j3" {
		t.Fatalf("the card does not track the job: %q", b.job)
	}
	if got := strings.Join(b.shortForm(), " "); got != "job j3 · running" {
		t.Errorf("running short form = %q", got)
	}
	// The registry answers: it ended. The same block, the same one line, no
	// leftover claim about work in flight.
	settled := b
	settled.asked, settled.running = true, false
	if got := strings.Join(settled.shortForm(), " "); got != "job j3" {
		t.Errorf("settled short form = %q", got)
	}
	// The full card is still the job card it always was - state, age, log tail -
	// behind the Expand.
	if !b.expandable() {
		t.Error("an agent card collapsed to the same line it already showed")
	}
	// An agent call that never got a job (refused, or an older transcript) has
	// nothing to name and shows what it has.
	none := blockOf(model.Message{"role": "tool", "extra": map[string]any{
		"tool": model.ToolAgent, "command": "agent", "returncode": 1,
		"exception_info": "this session cannot spawn subagents",
	}})
	if none.shortForm() != nil {
		t.Errorf("a launch with no job collapsed to %q", none.shortForm())
	}
}

func TestJobKillCardNamesTheJobItEnded(t *testing.T) {
	kill := func(exit int, body string) block {
		return blockOf(model.Message{"role": "tool", "extra": map[string]any{
			"tool": model.ToolJobKill, "command": "job_kill j2", "returncode": exit, "view": body,
		}})
	}
	ok := kill(0, "j2: killed\n  stopped: python train.py --epochs 90\n")
	got := strings.Join(ok.shortForm(), "\n")
	if got != "j2: killed\n  stopped: python train.py --epochs 90" {
		t.Errorf("short form =\n%s", got)
	}
	if strings.Contains(got, "exit") || strings.Contains(got, "$ job_kill") {
		t.Errorf("the frame survived the collapse:\n%s", got)
	}

	// A kill that could not reach the process is the one case a skimming reader
	// must not miss, so the failure stays on the collapsed card with the reason.
	bad := kill(1, "j2: no such job in this session\n")
	if got := strings.Join(bad.shortForm(), "\n"); !strings.Contains(got, "exit 1") ||
		!strings.Contains(got, "no such job") {
		t.Errorf("a failed kill hid its exit status:\n%s", got)
	}

	// Nothing to report is still a card worth a line.
	quiet := kill(0, "")
	if got := strings.Join(quiet.shortForm(), "\n"); !strings.Contains(got, "job_kill j2") {
		t.Errorf("an empty kill result collapsed to nothing:\n%s", got)
	}
}

// The specialization is opt-in per tool. A `bash` call's output is the answer to
// why it ran; a `jobs` listing is the table the human asked for; `job_send`
// reports what it delivered. All three keep the card they have always had.
func TestCardsWithoutAShortFormArePaintedWhole(t *testing.T) {
	for _, tool := range []string{"", model.ToolBash, model.ToolJobs, model.ToolJobSend} {
		b := blockOf(model.Message{"role": "tool", "extra": map[string]any{
			"tool": tool, "command": "echo hi", "returncode": 0, "view": "hi\n",
		}})
		if s := b.shortForm(); s != nil {
			t.Errorf("tool %q was collapsed to %q", tool, s)
		}
		if b.expandable() {
			t.Errorf("tool %q grew an Expand control with nothing to expand", tool)
		}
		if got := strings.Join(b.transcript, "\n"); !strings.Contains(got, "hi") {
			t.Errorf("tool %q lost its output:\n%s", tool, got)
		}
	}
}

func TestHarnessCardCollapsesToItsEvent(t *testing.T) {
	skills := blockOf(model.Message{"role": "user",
		"content": "<system-notice id=\"skills\">\nThe skill list changed since this session started.\n\nNow available:\n- afero: file I/O behind an interface\n",
		"extra": map[string]any{
			"interrupt_type":           model.KindSkillsUpdate,
			model.SkillsUpdateNamesKey: []any{"afero", "wails"},
		}})
	if got := skills.collapsed().text; got != "Skills Updated: afero, wails" {
		t.Errorf("skill card = %q", got)
	}
	if !skills.expandable() {
		t.Error("the notice is hidden and nothing offers it back")
	}
	// Stored JSON is where []any comes from and the in-process form is []string;
	// both have to name the skills.
	liveSkills := blockOf(model.Message{"role": "user", "content": "The skill list changed...",
		"extra": map[string]any{
			"interrupt_type":           model.KindSkillsUpdate,
			model.SkillsUpdateNamesKey: []string{"afero"},
		}})
	if got := liveSkills.collapsed().text; got != "Skills Updated: afero" {
		t.Errorf("one-skill card = %q", got)
	}
	// A transcript from before the names were recorded cannot say which skills moved.
	oldSkills := blockOf(model.Message{"role": "user", "content": "The skill list changed...",
		"extra": map[string]any{"interrupt_type": model.KindSkillsUpdate}})
	if oldSkills.shortForm() != nil {
		t.Errorf("a skills update with no names collapsed to %q", oldSkills.shortForm())
	}

	two := blockOf(model.Message{"role": "user",
		"content": "2 background jobs ended while you were working on something else.\n----- job j3 -----\n...\n----- job j7 -----\n...",
		"extra": map[string]any{
			"interrupt_type":      model.KindJobUpdate,
			model.JobUpdateIDsKey: []any{"j3", "j7"},
		}})
	if got := two.collapsed().text; got != "Jobs Finished: j3, j7" {
		t.Errorf("job card = %q", got)
	}
	// Stored JSON is where []any comes from; the in-process form is []string, and
	// both have to name the jobs.
	live := blockOf(model.Message{"role": "user", "content": "A background job ended...",
		"extra": map[string]any{
			"interrupt_type":      model.KindJobUpdate,
			model.JobUpdateIDsKey: []string{"j9"},
		}})
	if got := live.collapsed().text; got != "Jobs Finished: j9" {
		t.Errorf("one-job card = %q", got)
	}

	// A transcript from before the ids were recorded cannot name the jobs, and a
	// card that said "a job ended" when it does not know which is worse than the
	// digest it replaced: it gets the whole message, as it always did.
	old := blockOf(model.Message{"role": "user", "content": "A background job ended...",
		"extra": map[string]any{"interrupt_type": model.KindJobUpdate, "job_updates": 1}})
	if old.shortForm() != nil {
		t.Errorf("a job update with no ids collapsed to %q", old.shortForm())
	}

	// What the human typed is never collapsed, whatever wrapper arrived with it.
	typed := blockOf(model.Message{"role": "user", "content": "stop and tell me where you got to",
		"extra": map[string]any{
			"interrupt_type":      model.KindJobUpdate,
			model.JobUpdateIDsKey: []string{"j3"},
			userTypedKey:          true,
		}})
	if typed.shortForm() != nil {
		t.Errorf("the human's own words were replaced by %q", typed.shortForm())
	}
}

// The GUI is where the choice to expand lives: the card paints its short form,
// the control says Expand, and one press trades it for the body and the word
// Collapse.
func TestGUIExpandControlTradesSummaryForBody(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	p := newGUIForTest(t, c, nil)
	b := blockOf(readMessage("read data.txt, 1-2 / 4 lines"))
	p.do(func() { p.v.appendBlock(b) })

	if view := p.transcript(); !strings.Contains(view, "read data.txt, 1-2 / 4 lines") {
		t.Errorf("the transcript did not paint the short form:\n%s", view)
	} else if strings.Contains(view, "alpha") {
		t.Errorf("the collapsed card painted the file:\n%s", view)
	}
	p.do(func() {
		// The End button a job card carries and this one are separate controls in
		// the same header row, so neither has to displace the other.
		expand := findCardButton(t, p.v.body, theme.MenuDropDownIcon())
		if expand == nil {
			t.Fatal("a collapsed card has no way to expand it")
		}
		if expand.Icon != theme.MenuDropDownIcon() {
			t.Error("Expand has no expand icon")
		}
	})

	tapButton(t, p, theme.MenuDropDownIcon())
	if view := p.transcript(); !strings.Contains(view, "alpha") ||
		!strings.Contains(view, "[continue with from=3]") {
		t.Errorf("expanding did not bring the body back:\n%s", view)
	}
	p.do(func() {
		if findCardButton(t, p.v.body, theme.MenuDropDownIcon()) != nil {
			t.Error("an expanded card still says Expand")
		}
		if collapse := findCardButton(t, p.v.body, theme.MenuDropUpIcon()); collapse == nil {
			t.Error("an expanded card cannot be collapsed again")
		} else if collapse.Icon != theme.MenuDropUpIcon() {
			t.Error("Collapse has no collapse icon")
		}
	})
	tapButton(t, p, theme.MenuDropUpIcon())
	if view := p.transcript(); strings.Contains(view, "alpha") {
		t.Errorf("collapsing again left the body on screen:\n%s", view)
	}
}

// A live card is rewritten from the registry every second, and that rewrite is
// not allowed to unprompt the human's choice in either direction: a collapsed
// agent card stays one line, and an expanded one keeps showing the tail it was
// opened on.
func TestCardRefreshRespectsTheExpandedChoice(t *testing.T) {
	c := newConfig("yolo")
	c.ConfirmExit = false
	p := newGUIForTest(t, c, nil)
	stub := newStub()
	path := t.TempDir() + "/j3.log"
	write := func(text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("step 1\n")
	stub.set("j3", JobCard{ID: "j3", State: "running", Running: true, OutputPath: path,
		Kind: "subagent", Steps: 4}, true)
	p.GUI.jobs = stub
	p.do(func() {
		p.v.appendBlock(blockOf(model.Message{"role": "tool", "tool_call_id": "c1", "extra": map[string]any{
			// The loop records a returncode even for a pending call, and
			// model.IsToolResult asks for it - a message without one is not an
			// observation at all.
			"tool": model.ToolAgent, "command": "agent", "pending": true,
			"job_id": "j3", "returncode": 0,
		}}))
	})

	p.do(func() {
		if !p.v.refreshJobCards() {
			t.Fatal("the agent's job was not treated as live")
		}
	})
	if view := p.transcript(); !strings.Contains(view, "job j3 · running") {
		t.Errorf("the running agent card is not its one line:\n%s", view)
	} else if strings.Contains(view, "step 1") {
		t.Errorf("the refresh unprompted the summary and painted the log:\n%s", view)
	}

	// Expanded, the same refresh paints the live tail - and follows it as the
	// job writes, which is what the card is for.
	tapButton(t, p, theme.MenuDropDownIcon())
	write("step 1\nstep 2\n")
	p.do(func() { p.v.refreshJobCards() })
	if view := p.transcript(); !strings.Contains(view, "step 2") {
		t.Errorf("an expanded job card stopped following its job:\n%s", view)
	}
}

// findCardButton finds a card control by its icon: the buttons carry no text,
// so the icon is the only thing a human or a test can recognise them by.
func findCardButton(t *testing.T, o fyne.CanvasObject, icon fyne.Resource) *widget.Button {
	t.Helper()
	if b, ok := o.(*widget.Button); ok && b.Icon == icon {
		return b
	}
	if c, ok := o.(*fyne.Container); ok {
		for _, ch := range c.Objects {
			if b := findCardButton(t, ch, icon); b != nil {
				return b
			}
		}
	}
	if v, ok := o.(interface{ CreateRenderer() fyne.WidgetRenderer }); ok {
		for _, ch := range v.CreateRenderer().Objects() {
			if b := findCardButton(t, ch, icon); b != nil {
				return b
			}
		}
	}
	return nil
}

// tapButton presses the card control a human would reach for, on the canvas
// thread, and lets anything it posts run.
func tapButton(t *testing.T, p *guiPane, icon fyne.Resource) {
	t.Helper()
	p.do(func() {
		b := findCardButton(t, p.v.body, icon)
		if b == nil {
			t.Fatal("card button with that icon is not on screen")
		}
		b.Tapped(&fyne.PointEvent{Position: b.Position()})
	})
}

// The end-to-end version: a scripted model asks for a real `read` of a real file,
// the loop records the result, and the window paints it. The tests above hand
// messageBlock a message shaped like a result; this is the check that the loop
// really shapes it that way, and that the card line it records for the human never
// appears in the text the model was given.
func TestGUIRealReadCallPaintsItsWindowNotItsBody(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("alpha\nbravo\ncharlie\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newConfig("yolo")
	c.ConfirmExit = false
	l := &agent.Loop{Cfg: c, Env: &env.Local{CWD: dir, Timeout: 10 * time.Second},
		Model: outputs(t, model.Message{
			"role":    "assistant",
			"content": "reading f.txt",
			"extra": map[string]any{"actions": []model.Action{{
				Tool: model.ToolRead, Command: "f.txt", ToolCallID: "c1",
				Args: map[string]any{"path": "f.txt"},
			}}, "cost": 1.0},
		}, submit("done"))}
	p := newGUIForTest(t, c, l)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { _, _ = l.Run(ctx, "read f.txt and finish"); close(done) }()

	waitFor(t, "the read card", func() bool {
		return strings.Contains(p.transcript(), "read f.txt, 1-3 / 3 lines")
	})
	if view := p.transcript(); strings.Contains(view, "alpha") {
		t.Errorf("a collapsed read painted the file's contents:\n%s", view)
	}
	// The card line is the row's, not the conversation's: `outputs` renders the
	// observation from returncode and output alone, and the model's own text still
	// carries the header the tool wrote.
	for _, m := range l.Messages() {
		extra, _ := m["extra"].(map[string]any)
		if _, ok := extra[model.ReadCardKey]; !ok {
			continue
		}
		if content, _ := m["content"].(string); strings.Contains(content, model.ReadCardKey) {
			t.Errorf("the card line reached the observation: %q", content)
		}
		break
	}

	tapButton(t, p, theme.MenuDropDownIcon())
	if view := p.transcript(); !strings.Contains(view, "alpha") || !strings.Contains(view, "charlie") {
		t.Errorf("expanding the real card did not bring the file back:\n%s", view)
	}
	<-done
}

// A short form that repeats the body hides nothing, and a control that reveals
// nothing is an affordance that lies about the card.
func TestNothingToHideMeansNoControl(t *testing.T) {
	b := block{kind: "tool", tool: model.ToolJobKill,
		transcript: []string{"j2: killed"}, short: []string{"j2: killed"}}
	if b.expandable() {
		t.Error("a card that hides nothing was given an Expand control")
	}
}

// TestGoalCardNamesTheChangeWithoutQuotingTheGoal: the human who just typed a
// destination into the goal pane needs to see that it took effect and reached the
// model, and needs neither the objective (which is on the map card) nor the notice
// prose (which is one press away).
func TestGoalCardNamesTheChangeWithoutQuotingTheGoal(t *testing.T) {
	set := blockOf(model.Message{"role": "user",
		"content": "<system-notice id=\"goal\">\nThe human has just set this session's destination...\n</system-notice>",
		"extra": map[string]any{
			"interrupt_type":       model.KindGoalUpdate,
			model.GoalUpdateSetKey: true,
		}})
	if got := set.collapsed().text; got != "Goal set \u2014 the model was sent to read the map" {
		t.Errorf("set-goal card = %q", got)
	}
	if !set.expandable() {
		t.Error("the notice the model was sent is hidden and nothing offers it back")
	}

	cleared := blockOf(model.Message{"role": "user",
		"content": "<system-notice id=\"goal\">\nThe human has just cleared...\n</system-notice>",
		"extra": map[string]any{
			"interrupt_type":       model.KindGoalUpdate,
			model.GoalUpdateSetKey: false,
		}})
	if got := cleared.collapsed().text; got != "Goal cleared \u2014 the model was sent to read the map" {
		t.Errorf("cleared-goal card = %q", got)
	}

	// A row from before the flag was recorded cannot claim either event, so it
	// keeps the whole message rather than guessing.
	old := blockOf(model.Message{"role": "user", "content": "The human changed the goal...",
		"extra": map[string]any{"interrupt_type": model.KindGoalUpdate}})
	if old.shortForm() != nil {
		t.Errorf("a goal update with no set/clear flag collapsed to %q", old.shortForm())
	}
}
