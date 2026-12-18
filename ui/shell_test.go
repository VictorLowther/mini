package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// Two sessions in one window is the whole point of the shell, and every test in
// this file asserts a collision that the pre-shell GUI could not avoid: the plan
// named it directly ("leave streamState shared and a background session writes
// into the transcript the human is reading", docs/parallel-sessions.md §7 step
// 7.2). They drive two GUIs that share one window, one queue and one tick, exactly
// as two open tabs do.

// newTestWindow builds the window's first session with a scripted model of its
// own; the second and later sessions come from openSession.
func newTestWindow(t *testing.T, mode, modelName string) *GUI {
	t.Helper()
	q := newTestQueue(t)
	cfg := newConfig(mode)
	l := &agent.Loop{Cfg: cfg, Model: &model.Deterministic{}, Env: &env.Local{}}
	g := NewGUI(GUIOptions{
		Cfg: cfg, Loop: l, Model: &model.Sushi{Model: modelName},
		ConfigName: "mini", App: test.NewApp(), Post: q.add,
	})
	attachPane(g, q)
	return g
}

// settle drains the post queue long enough for a deferred pass - the timer hop the
// focus reclaim uses - to have been queued and run. A negative assertion needs it:
// "nothing stole the focus" only means something once every reclaim that could
// have fired has had its turn.
func settle() {
	for range 20 {
		drainPosts()
		time.Sleep(5 * time.Millisecond)
	}
	drainPosts()
}

// openSession adds another session to the same window, through the same entry
// point a spawned subagent arrives by.
func openSession(t *testing.T, a *GUI, mode, modelName string) *GUI {
	return openWithOptions(t, a, GUIOptions{
		Cfg: newConfig(mode), Model: &model.Sushi{Model: modelName},
	})
}

// openWithOptions opens a session with the caller's own wiring; the "+" and a
// spawn both arrive here, so a test that needs a directory, a closer or a busy job
// registry can ask for one. Zero fields get the same scripted defaults every other
// test session uses.
func openWithOptions(t *testing.T, a *GUI, o GUIOptions) *GUI {
	t.Helper()
	if o.Cfg == nil {
		o.Cfg = newConfig("yolo")
	}
	if o.Model == nil {
		o.Model = &model.Sushi{Model: "beta"}
	}
	if o.Loop == nil {
		o.Loop = &agent.Loop{Cfg: o.Cfg, Model: &model.Deterministic{}, Env: &env.Local{}}
	}
	g, err := a.sh.openSession(o)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	drainPosts()
	return g
}

// busyJobs is a registry with work still burning in it, which is how a test says
// "this session is not safe to close" without running a turn for five seconds.
type busyJobs struct{ live int }

func (b *busyJobs) JobCard(string) (JobCard, bool) { return JobCard{}, false }
func (b *busyJobs) LiveJobs() (int, error)         { return b.live, nil }

// TestGUISessionsStreamIntoTheirOwnTranscripts is the hazard the step was named
// for: one shared streamState interleaves two turns, and the merged text lands in
// whichever tab repaints first.
func TestGUISessionsStreamIntoTheirOwnTranscripts(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openSession(t, a, "yolo", "beta")

	a.Reasoning("alpha thinking")
	a.Content("alpha prose")
	b.Reasoning("beta thinking")
	b.Content("beta prose")
	drainPosts()

	if r, c := a.StreamText(); r != "alpha thinking" || c != "alpha prose" {
		t.Errorf("alpha's live buffers = %q/%q, want its own text only", r, c)
	}
	if r, c := b.StreamText(); r != "beta thinking" || c != "beta prose" {
		t.Errorf("beta's live buffers = %q/%q, want its own text only", r, c)
	}

	// The turn landing is where the mixing would become permanent: each message
	// supersedes its own session's live area and commits under its own header.
	a.Message(withUsage(model.Message{"role": "assistant", "content": "alpha answer",
		"extra": map[string]any{"cost": 1.0}}, 1000, 34))
	b.Message(withUsage(model.Message{"role": "assistant", "content": "beta answer",
		"extra": map[string]any{"cost": 2.0}}, 2000, 68))
	drainPosts()

	ta, tb := transcriptText(a.v.root()), transcriptText(b.v.root())
	if !strings.Contains(ta, "alpha answer") || strings.Contains(ta, "beta") {
		t.Errorf("alpha's transcript =\n%s\nwant its own answer and nothing of beta's", ta)
	}
	if !strings.Contains(tb, "beta answer") || strings.Contains(tb, "alpha") {
		t.Errorf("beta's transcript =\n%s\nwant its own answer and nothing of alpha's", tb)
	}
	// Two turns in flight report two different numbers: the header reads the loop
	// it belongs to, not the process. Asserted on the token split because cost
	// left the cards - a card prices nothing, so a crossed cost here is no longer
	// a thing this can catch; a crossed token count is the same class of bug.
	if !strings.Contains(ta, "in: 1000 out: 34") || strings.Contains(ta, "in: 2000") {
		t.Errorf("alpha's header carries someone else's tokens: %q", ta)
	}
	if !strings.Contains(tb, "in: 2000 out: 68") || strings.Contains(tb, "in: 1000") {
		t.Errorf("beta's header carries someone else's tokens: %q", tb)
	}
}

// TestGUISessionAnswersItsOwnQuestion is the safety half of the split. Before it,
// one pending slot meant a keystroke at one session could approve another's
// command - the exact failure §5.5 exists to prevent - and one ask queue meant an
// unrelated repository's confirmation waited behind a prompt nobody was looking at.
func TestGUISessionAnswersItsOwnQuestion(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openSession(t, a, "confirm", "beta")

	asked := make(chan Answer, 1)
	go func() {
		ans, err := b.Ask(context.Background(), Question{Kind: AskConfirm,
			Title: "run rm -rf build/?", Cfg: b.cfg})
		if err != nil {
			asked <- Answer{Text: "ask failed: " + err.Error()}
			return
		}
		asked <- ans
	}()
	waitFor(t, "beta's question to reach beta's panel", func() bool { return b.HasQuestion() })

	if a.HasQuestion() {
		t.Error("alpha reports beta's question as its own")
	}
	if q := a.PendingQuestion(); q.Title != "" {
		t.Errorf("alpha's pending question = %q, want none", q.Title)
	}
	// The panel is per session: a prompt raised in the background tab must not
	// cover the transcript the human is reading, and must not be invisible in its
	// own tab either.
	if a.v.card.Visible() {
		t.Error("the visible session shows a prompt it was never asked")
	}
	if !b.v.card.Visible() {
		t.Error("beta's question never reached beta's panel")
	}

	// Typing at the visible session runs through *its* state machine: alpha has no
	// run in flight, so it answers for itself in its own transcript, and the
	// answer beta's asker is parked on stays unanswered - which is §5.5's safety
	// property, previously one shared slot away from being void.
	a.v.handleInput("check the README first")
	if b.PendingQuestion().Title != "run rm -rf build/?" {
		t.Fatalf("beta's question changed to %q", b.PendingQuestion().Title)
	}
	if got := transcriptText(a.v.root()); !strings.Contains(got, "the run has ended") {
		t.Errorf("alpha did not answer for itself, its transcript is:\n%s", got)
	}

	b.resolve(Answer{Text: "not that way", Reject: true})
	select {
	case ans := <-asked:
		if !ans.Reject || ans.Text != "not that way" {
			t.Errorf("beta's asker got %+v, want the rejection it was given", ans)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("beta's asker never woke - its answer went to the wrong session")
	}
	if b.HasQuestion() || a.HasQuestion() {
		t.Error("a question outlived its answer")
	}
}

// TestGUIWindowChromeFollowsTheVisibleTab covers the two per-window side effects a
// background session used to be free to cause: retitling the window with its mode,
// and taking the keyboard back for its own input.
func TestGUIWindowChromeFollowsTheVisibleTab(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openSession(t, a, "confirm", "beta")
	win := a.sh.window

	a.v.refreshStatus()
	if got := win.Title(); got != "mini · yolo" {
		t.Fatalf("title = %q, want the visible session's mode", got)
	}

	// Beta's tick runs while alpha is on screen: its own footer updates, the window
	// title and alpha's footer do not.
	mine := a.v.status.Text
	b.v.refreshStatus()
	if got := win.Title(); got != "mini · yolo" {
		t.Errorf("a background session retitled the window to %q", got)
	}
	if a.v.status.Text != mine {
		t.Errorf("beta's tick rewrote alpha's footer: %q", a.v.status.Text)
	}
	if b.v.status.Text == "" {
		t.Error("beta's own footer never updated")
	}

	a.sh.selectTab(b)
	if got := win.Title(); got != "mini · confirm" {
		t.Errorf("after selecting beta the title is %q, want its mode", got)
	}
	if win.Canvas().Focused() != fyne.Focusable(b.v.editor) {
		t.Errorf("focus after selecting beta = %v, want beta's input", win.Canvas().Focused())
	}

	// And a background input may not reclaim the caret when its own focus was
	// legitimately dropped - that is how a hidden tab eats keystrokes. The human
	// clicks tab B's label, the click lands on nothing focusable, focus goes nil,
	// and both tabs' deferred reclaims are now in the queue. B's may fire (it is
	// the visible session); A's must not.
	//
	// This is a net rather than a proof: Fyne's own FocusManager already declines
	// to focus content under a hidden ancestor, so the driver cannot reproduce the
	// transition window the isCurrent clause covers. What it can assert is that no
	// sequence of legitimate clicks leaves the caret in an unseen transcript.
	a.sh.selectTab(a)
	a.v.editor.FocusLost()
	a.sh.tabs.Select(b.item)
	win.Canvas().Unfocus()
	settle()
	if f := win.Canvas().Focused(); f == fyne.Focusable(a.v.editor) {
		t.Error("the hidden tab reclaimed the caret; the visible one cannot be typed into")
	}
}

// TestGUIChildSessionIsAttendedInItsOwnTab is step 7.4 from the front end's side:
// a spawn opens a tab, and from that moment the child's prompts are the child's
// own. It is also the ordering test - OpenSession is called from another
// goroutine, as a spawn calls it, and the child must be attendable before the
// window has had a turn to draw it.
func TestGUIChildSessionIsAttendedInItsOwnTab(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")

	cfg := newConfig("confirm")
	l := &agent.Loop{Cfg: cfg, Model: &model.Deterministic{}, Env: &env.Local{}}
	opened := make(chan error, 1)
	var kid *GUI
	go func() {
		g, err := a.OpenSession(GUIOptions{
			Cfg: cfg, Loop: l, Model: &model.Sushi{Model: "beta"}, TabLabel: "worker",
		})
		kid = g
		opened <- err
	}()
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
	// The route to a human exists the instant the session does, and the widgets
	// have not been built yet: the tab is posted, the hooks are not.
	if kid == nil || kid.loop.Hooks == nil {
		t.Fatal("the child was opened without a route to a human")
	}
	if kid.item != nil {
		t.Error("the tab was built off the toolkit goroutine")
	}
	drainPosts()

	if n := len(a.sh.sessions); n != 2 {
		t.Fatalf("%d sessions in the window, want 2", n)
	}
	items := a.sh.tabs.Items
	if len(items) != 2 || items[1].Text != "worker" {
		t.Fatalf("strip = %v, want the child labelled by the name its parent gave it", labels(items))
	}

	// The child asks; the parent's transcript, panel and pending slot stay clean.
	asked := make(chan Answer, 1)
	go func() {
		ans, err := kid.Ask(context.Background(), Question{Kind: AskConfirm,
			Title: "run rm -rf build/?", Cfg: kid.cfg})
		if err != nil {
			asked <- Answer{Text: "ask failed: " + err.Error()}
			return
		}
		asked <- ans
	}()
	waitFor(t, "the child's tab to be marked as waiting",
		func() bool { return items[1].Text == "⚠ worker" })
	if a.HasQuestion() {
		t.Error("a child with its own tab bubbled its prompt into its parent")
	}
	if !kid.v.card.Visible() {
		t.Error("the child's prompt never reached the child's panel")
	}
	if got := transcriptText(a.v.root()); strings.Contains(got, "rm -rf") {
		t.Errorf("the parent's transcript carries a child's prompt:\n%s", got)
	}

	kid.resolve(Answer{})
	select {
	case ans := <-asked:
		if ans.Reject || ans.Text != "" {
			t.Errorf("the child's asker got %+v, want the plain approval it was given", ans)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the child's asker never woke")
	}
	if got := items[1].Text; got != "worker" {
		t.Errorf("the marker outlived the answer: label is %q", got)
	}
}

// labels spells the strip out for a failure message; a []TabItem prints as
// pointers, which tells nobody which label went wrong.
func labels(items []*container.TabItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Text
	}
	return out
}

// TestGUIPickerTabOpensASessionWhereTheHumanAsked is step 7.3: the "+" cannot
// build a session on the canvas thread, so it puts a form in the strip and the
// session opens - and takes its tab with it - after the commit. Enter in the entry
// is the path a keyboard-first user takes, so that is what the test presses.
func TestGUIPickerTabOpensASessionWhereTheHumanAsked(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	// The opener is called off the canvas thread, so its answer travels by channel:
	// a captured string here is the race, not the code under test.
	asked := make(chan string, 1)
	a.sh.opener = func(dir string) (GUIOptions, error) {
		asked <- dir
		return GUIOptions{Dir: dir, TabLabel: "second repo"}, nil
	}

	// DocTabs' "+" button appends what CreateTab returns and selects it; the
	// contract is reproduced here because the button itself is renderer-internal.
	item := a.sh.createTab()
	if item == nil {
		t.Fatal("the + gave no tab")
	}
	a.sh.tabs.Append(item)
	a.sh.tabs.SelectIndex(len(a.sh.tabs.Items) - 1)
	if len(a.sh.sessions) != 1 {
		t.Fatalf("a picker is not a session, but %d sessions are registered", len(a.sh.sessions))
	}

	entry := findEntry(t, item.Content)
	// The entry holds what the human typed and Enter submits it; open() reads the
	// field rather than the callback's argument, exactly as a real keystroke does.
	entry.SetText("/tmp/second/checkout")
	entry.OnSubmitted(entry.Text)
	// The opening runs on a goroutine, so wait for the session and then let the
	// posted widgets land.
	select {
	case got := <-asked:
		if got != "/tmp/second/checkout" {
			t.Fatalf("opener got %q, want the directory that was typed", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the typed directory never reached the opener")
	}
	waitFor(t, "the new session's tab", func() bool { return len(a.sh.sessions) == 2 })
	if got := labels(a.sh.tabs.Items); len(got) != 2 || got[1] != "second repo" {
		t.Errorf("strip = %v, want the picker gone and the new session in its place", got)
	}
	if a.sh.selected() != a.sh.sessions[1] {
		t.Error("the tab the human asked for is not the one on screen")
	}
}

// TestGUITabCloseStopsItsOwnSessionOnly is decision 13's per-session authority
// surface in the strip: × ends one conversation, its jobs and its children, and
// never a sibling.
func TestGUITabCloseStopsItsOwnSessionOnly(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	closed := make(chan string, 2)
	b := openWithOptions(t, a, GUIOptions{
		TabLabel: "beta",
		Closer:   func() error { closed <- "beta"; return nil },
	})
	if len(a.sh.tabs.Items) != 2 {
		t.Fatalf("strip = %v, want two tabs", labels(a.sh.tabs.Items))
	}

	a.sh.closeTab(b.item)
	select {
	case got := <-closed:
		if got != "beta" {
			t.Errorf("closed %q, want beta", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the closed session's own closer never ran")
	}
	if len(a.sh.sessions) != 1 || a.sh.selected() != a {
		t.Errorf("%d sessions left, selected %v; want alpha alone", len(a.sh.sessions), a.sh.selected())
	}
	if got := labels(a.sh.tabs.Items); len(got) != 1 || got[0] != "alpha" {
		t.Errorf("strip = %v, want the closed tab removed", got)
	}

	// The last tab is the window: closing it leaves nothing to type into.
	a.sh.closeTab(a.item)
	if len(a.sh.sessions) != 0 || len(a.sh.tabs.Items) != 0 {
		t.Errorf("after the last close: %d sessions, %d tabs", len(a.sh.sessions), len(a.sh.tabs.Items))
	}
}

// TestGUITabCloseGuardsAWorkingSession is why × is not simply a removal: closing
// cascades to a session's jobs and children, so a stray click must not end a run
// that is twenty minutes into a training job. The second press inside the window
// is the human meaning it.
func TestGUITabCloseGuardsAWorkingSession(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	closed := make(chan string, 1)
	b := openWithOptions(t, a, GUIOptions{
		TabLabel: "busy", Jobs: &busyJobs{live: 1},
		Closer: func() error { closed <- "busy"; return nil },
	})

	a.sh.closeTab(b.item)
	if len(a.sh.sessions) != 2 {
		t.Fatal("a working session closed on the first press")
	}
	select {
	case got := <-closed:
		t.Fatalf("the session was stopped (%q) while the close was still being confirmed", got)
	default:
	}
	if got := transcriptText(b.v.root()); !strings.Contains(got, "still working") {
		t.Errorf("the guard said nothing to the session being closed:\n%s", got)
	}

	a.sh.closeTab(b.item)
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the second press did not close the session")
	}
	if len(a.sh.sessions) != 1 {
		t.Errorf("%d sessions left after the confirming press", len(a.sh.sessions))
	}
}

// TestGUISelectOffsetCycles: the chords exist because a narrow window scrolls tab
// labels out of sight, and a cycle that dead-ends at the edge is not a cycle.
func TestGUISelectOffsetCycles(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openSession(t, a, "yolo", "beta")
	c := openSession(t, a, "yolo", "gamma")

	a.sh.selectOffset(1)
	if a.sh.selected() != b {
		t.Errorf("+1 from alpha selected %v", a.sh.selected().label())
	}
	a.sh.selectOffset(1)
	if a.sh.selected() != c {
		t.Errorf("+1 from beta selected %v", a.sh.selected().label())
	}
	a.sh.selectOffset(1)
	if a.sh.selected() != a {
		t.Errorf("+1 from the last tab did not wrap to the first")
	}
	a.sh.selectOffset(-1)
	if a.sh.selected() != c {
		t.Errorf("-1 from the first tab did not wrap to the last")
	}
}

// findEntry digs the directory entry out of a widget tree the way the keyboard
// would reach it.
func findEntry(t *testing.T, o fyne.CanvasObject) *widget.Entry {
	t.Helper()
	if e, ok := o.(*widget.Entry); ok {
		return e
	}
	if c, ok := o.(*fyne.Container); ok {
		for _, ch := range c.Objects {
			if e := findEntry(t, ch); e != nil {
				return e
			}
		}
	}
	if v, ok := o.(interface{ CreateRenderer() fyne.WidgetRenderer }); ok {
		for _, ch := range v.CreateRenderer().Objects() {
			if e := findEntry(t, ch); e != nil {
				return e
			}
		}
	}
	return nil
}

// TestGUIWorkingIsWorkNotRunState pins the guard's whole predicate. A loop parked on
// a prompt has not returned from Run, so loopRunning() is true for a session whose
// only activity is waiting for a human - and every such window used to demand a
// second press to leave, which trained nobody to read the warning. Waiting on a
// person, or holding at a step boundary, is idle; a step executing, a job that has
// not reported, or work still owed a delivery is not.
func TestGUIWorkingIsWorkNotRunState(t *testing.T) {
	// A session that never ran.
	fresh := newTestWindow(t, "yolo", "alpha")
	if fresh.working() {
		t.Error("a session with no run was counted as working")
	}

	// Parked at the ready line: the run is inside OnSubmit, waiting for a task.
	c := newConfig("yolo")
	c.ConfirmExit = true
	l := &agent.Loop{Cfg: c, Model: outputs(t, submit("done")), Env: &env.Local{Timeout: 10 * time.Second}}
	parked := newGUIForTest(t, c, l)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _, _ = l.Run(ctx, "T") }()
	waitFor(t, "the ready prompt", func() bool {
		return parked.HasQuestion() && parked.PendingQuestion().Kind == AskNewTask
	})
	if !parked.loopRunning() {
		t.Fatal("setup: this case is only interesting while Run has not returned")
	}
	if parked.working() {
		t.Error("a session waiting for a task at the ready line was counted as working")
	}

	// Parked at a confirmation: a batch is staged, but the decision is the
	// human's, and leaving now executes nothing they had not approved.
	cc := newConfig("confirm")
	lc := &agent.Loop{Cfg: cc, Model: outputs(t, "echo hi"), Env: &env.Local{Timeout: 10 * time.Second}}
	awaiting := newGUIForTest(t, cc, lc)
	go func() { _, _ = lc.Run(ctx, "T") }()
	waitFor(t, "the confirmation", func() bool {
		return awaiting.HasQuestion() && awaiting.PendingQuestion().Kind == AskConfirm
	})
	if awaiting.working() {
		t.Error("a session waiting on a confirmation was counted as working")
	}

	// A step in flight: this is the case the guard exists for.
	ch := newConfig("yolo")
	inCall := make(chan struct{}, 1)
	lh := &agent.Loop{Cfg: ch,
		Model: &streamModel{Deterministic: &model.Deterministic{}, hold: true, started: inCall},
		Env:   &env.Local{Timeout: 10 * time.Second}}
	busy := newGUIForTest(t, ch, lh)
	runCtx, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	go func() { _, _ = lh.Run(runCtx, "T") }()
	// The model itself reports the call is entered, which proves the step bracket
	// is open without reading the predicate under test - and waiting on a published
	// counter would race the other way, passing before the loop had a turn to
	// cancel at all.
	select {
	case <-inCall:
	case <-time.After(5 * time.Second):
		t.Fatal("the model call never began")
	}
	if !busy.working() {
		t.Error("a session inside a model call was counted as idle")
	}

	// Work handed off that has not reported, while the loop itself waits.
	jobs := openWithOptions(t, fresh, GUIOptions{TabLabel: "bg", Jobs: &busyJobs{live: 1}})
	if !jobs.working() {
		t.Error("a session with a live background job was counted as idle")
	}
}

// TestGUIPausedSessionIsIdleOnlyOnceTheTurnEnds is why the guard asks the loop
// whether a step is executing rather than trusting the pause flag. /pause means
// "finish what is running, then hold", so a session that is paused with a command
// still burning has work in flight and leaving it kills that command; only once the
// turn ends and the loop sits at its boundary is it waiting on a human, which is
// idle by the same rule as the ready line. Reading paused as idle outright would
// have let one keystroke end a twenty-minute run that merely had the hold set.
func TestGUIPausedSessionIsIdleOnlyOnceTheTurnEnds(t *testing.T) {
	c := newConfig("yolo")
	l := &agent.Loop{Cfg: c, Model: outputs(t, "sleep 1", submit("done")),
		Env: &env.Local{Timeout: 10 * time.Second}}
	p := newGUIForTest(t, c, l)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _, _ = l.Run(ctx, "T") }()
	waitFor(t, "the command to be running", func() bool { return l.InTurn() })

	p.setPause(true)
	if !p.paused() {
		t.Fatal("the hold did not take")
	}
	if !p.working() {
		t.Error("a paused session was called idle while its command was still running")
	}

	// The turn finishes, the loop parks at its boundary, and now nothing is in
	// flight: it is waiting for /resume, which is a human, not work.
	waitFor(t, "the loop to reach its boundary", func() bool { return !p.working() })
	if !l.Running() {
		t.Error("the run ended instead of holding at the boundary")
	}
}

// TestQuitStopsPostingDuringShutdown is the race behind the exit crash: after
// app.Quit drains Fyne's queue, fyne.Do runs a closure inline on the goroutine
// that posted it. Every cancelled session posts its Ask cleanup at once, and
// Fyne's Darwin scroller subscriber map has no lock. Nothing painted then
// reaches the screen.
func TestQuitStopsPostingDuringShutdown(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	sh := newShell(GUIOptions{App: a})

	calls := 0
	sh.post(func() { calls++ })
	if calls != 1 {
		t.Fatalf("post before quit was dropped: %d calls", calls)
	}
	sh.quitting.Store(true)
	sh.post(func() { calls++ })
	if calls != 1 {
		t.Fatalf("post after quit ran %d times; it must not touch the canvas", calls)
	}
}

// TestGUIQuitLeavesAnIdleWindowInOnePress is the consequence the maintainer asked
// for: an idle session - run ended, or parked waiting for input - is at a clean
// termination point, so quitting must not ask.
func TestGUIQuitLeavesAnIdleWindowInOnePress(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openWithOptions(t, a, GUIOptions{TabLabel: "ended", Jobs: &busyJobs{live: 0}})
	if a.working() || b.working() {
		t.Fatal("setup: these sessions have nothing in flight")
	}
	a.sh.quit()
	if !a.sh.quitting.Load() {
		t.Error("quitting an idle window asked for a second press")
	}
}

// TestGUIQuitGuardsWorkInFlight: with a tab per session, one ⌘Q can end several
// conversations, so the batched cancel is armed like a tab's × - the first press
// reports what is in flight, in the transcript of every session that has work, and
// the second within the window goes through.
func TestGUIQuitGuardsWorkInFlight(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openWithOptions(t, a, GUIOptions{TabLabel: "busy", Jobs: &busyJobs{live: 2}})

	a.sh.quit()
	if a.sh.quitting.Load() {
		t.Fatal("the window quit on the first press with a session working")
	}
	if len(a.sh.sessions) != 2 {
		t.Fatalf("%d sessions after the refusal, want both left alone", len(a.sh.sessions))
	}
	if got := transcriptText(b.v.root()); !strings.Contains(got, "still working") ||
		!strings.Contains(got, "1 of 2 sessions working") {
		t.Errorf("the working session was not told what is waiting on it:\n%s", got)
	}
	if got := transcriptText(a.v.root()); strings.Contains(got, "still working") {
		t.Errorf("an idle session was warned about work it has none of:\n%s", got)
	}

	a.sh.quit()
	if !a.sh.quitting.Load() {
		t.Error("the second press did not leave")
	}
}

// TestGUITabLabelCarriesWorkInFlight is the roster's virtue kept: decision 15 moved
// "see every session at once" into the labels, so a subagent with a twenty-minute
// handoff running must not read the same as one that has gone quiet.
func TestGUITabLabelCarriesWorkInFlight(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	jobs := &busyJobs{}
	b := openWithOptions(t, a, GUIOptions{TabLabel: "worker", Jobs: jobs})
	if got := b.item.Text; got != "worker" {
		t.Fatalf("label = %q, want the plain name while nothing runs", got)
	}

	jobs.live = 2
	b.refreshLabel(b.refreshLiveJobs())
	if got := b.item.Text; got != "worker · 2 jobs" {
		t.Errorf("label = %q, want the work in flight", got)
	}
	jobs.live = 1
	b.refreshLabel(b.refreshLiveJobs())
	if got := b.item.Text; got != "worker · 1 job" {
		t.Errorf("label = %q, want the singular", got)
	}

	// A prompt waiting still outranks the count: the marker is the thing that has
	// to be seen, and the jobs are already going.
	waiting := make(chan Answer, 1)
	go func() {
		ans, _ := b.Ask(context.Background(), Question{Kind: AskConfirm, Title: "continue?", Cfg: b.cfg})
		waiting <- ans
	}()
	waitFor(t, "the worker's tab to be marked", func() bool { return strings.HasPrefix(b.item.Text, "⚠") })
	if got := b.item.Text; got != "⚠ worker · 1 job" {
		t.Errorf("label = %q, want the marker and the count together", got)
	}
	b.resolve(Answer{})
	<-waiting
	if got := b.item.Text; got != "worker · 1 job" {
		t.Errorf("label = %q after the answer, want the marker gone and the count kept", got)
	}
}

// TestGUITabLabelIsClippedToWidth is the strip's width budget. A resumed
// session's name is its stored title, which is the first line of whatever the
// human typed to start it - up to 200 runes (session.cappedFirstLine) - and a tab
// that wide pushes every other tab into DocTabs' overflow, so one long task
// hides the roster of the whole window.
func TestGUITabLabelIsClippedToWidth(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	task := "Please fix the bug in the auth middleware where the session cookie is " +
		"not refreshed on token rotation, and then add a regression test."
	got := openWithOptions(t, a, GUIOptions{TabLabel: task}).item.Text

	if n := len([]rune(got)); n > maxTabLabel {
		t.Errorf("tab = %q, %d runes wide; the strip budget is %d", got, n, maxTabLabel)
	}
	if !strings.HasPrefix(got, "Please fix the bug") {
		t.Errorf("tab = %q, want the front of the name, which is what identifies it", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("tab = %q, want the cut marked so a clipped name reads as clipped", got)
	}

	// Under budget the name is passed through exactly: the clip exists for the
	// runaway prompt, not to rewrite every tab in the window.
	if short := openWithOptions(t, a, GUIOptions{TabLabel: "survey"}).item.Text; short != "survey" {
		t.Errorf("tab = %q, want a short name untouched", short)
	}
}

// TestGUITabNameFallsBackWhenClippedToNothing covers the case the fold makes
// reachable: a name that is only whitespace - a subagent whose spawner left the
// name blank - clips away to nothing, and a tab with no text at all says less
// than the fallbacks do. The candidate chain has to keep walking.
func TestGUITabNameFallsBackWhenClippedToNothing(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")

	dir := filepath.Join(t.TempDir(), "checkout")
	if got := openWithOptions(t, a, GUIOptions{TabLabel: "   ", Dir: dir}).item.Text; got != "checkout" {
		t.Errorf("tab = %q, want the repository once the blank name is folded away", got)
	}
	// With no usable directory either, the model name carries the tab.
	if got := openWithOptions(t, a, GUIOptions{TabLabel: "\t\n"}).item.Text; got != "beta" {
		t.Errorf("tab = %q, want the model name once both the name and the directory are gone", got)
	}
	// And with nothing at all, the tab still says something.
	if got := (&GUI{}).label(); got != "session" {
		t.Errorf("label() = %q, want the last-resort name", got)
	}
}

// TestGUITabDecorationsOutsideTheClip pins which half of a tab's text the budget
// governs. The marker and the job count say what state a session is in, and they
// are added outside the name's allowance: saving one rune of a task the human
// cannot read at this width anyway, by dropping the sign that a prompt is
// waiting unanswered, trades the cosmetic problem for the real one.
func TestGUITabDecorationsOutsideTheClip(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openWithOptions(t, a, GUIOptions{TabLabel: strings.Repeat("task ", 20), Jobs: &busyJobs{live: 2}})
	b.refreshLiveJobs()
	b.setAttention(true)

	got := b.item.Text
	if !strings.HasPrefix(got, "⚠ ") {
		t.Errorf("tab = %q, want the attention marker kept", got)
	}
	if !strings.HasSuffix(got, "· 2 jobs") {
		t.Errorf("tab = %q, want the work in flight kept", got)
	}
	name := strings.TrimSuffix(strings.TrimPrefix(got, "⚠ "), " · 2 jobs")
	if n := len([]rune(name)); n > maxTabLabel {
		t.Errorf("name part %q is %d runes, over the %d budget", name, n, maxTabLabel)
	}
	if strings.Contains(name, "\n") || strings.Contains(name, "  ") {
		t.Errorf("name part %q is not folded onto one line", name)
	}
}

// TestClipLabelCutsOnRunes is the helper's own contract. The strings reaching it
// are user text - an initial prompt, a model-chosen subagent name - so the
// budget counts characters and not bytes, and a cut through a multi-byte rune
// would write mojibake into the one place the human uses to tell sessions apart.
func TestClipLabelCutsOnRunes(t *testing.T) {
	for _, tt := range []struct {
		name, in, want string
	}{
		{"short", "worker", "worker"},
		{"at budget", "exactly-twenty-abcde", "exactly-twenty-abcde"},
		{"one over", "exactly-twenty-abcdef", "exactly-twenty-abcd…"},
		{"marks the cut", strings.Repeat("x", 200), strings.Repeat("x", 19) + "…"},
		{"folds newlines", "first line\nsecond line\ttabbed", "first line second l…"},
		{"trims padding", "   padded    name   ", "padded name"},
		{"no mark after a space", "one two three four five", "one two three four…"},
		{"astral rune", strings.Repeat("\U0001F680", 30) + " done", strings.Repeat("\U0001F680", 19) + "…"},
	} {
		got := clipLabel(tt.in)
		if got != tt.want {
			t.Errorf("%s: clipLabel(%q) = %q, want %q", tt.name, tt.in, got, tt.want)
		}
		if n := len([]rune(got)); n > maxTabLabel {
			t.Errorf("%s: clipLabel produced %d runes, over the %d budget", tt.name, n, maxTabLabel)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: clipLabel(%q) = %q, which is not valid UTF-8", tt.name, tt.in, got)
		}
	}

	// A wide-script name gets the same character allowance, not a smaller one
	// carved out of its bytes.
	cjk := "日本語のセッションタイトルは長くできますよ"
	if got := clipLabel(cjk); !utf8.ValidString(got) || len([]rune(got)) != maxTabLabel {
		t.Errorf("clipLabel(%q) = %q, want %d valid runes", cjk, got, maxTabLabel)
	}
}

// TestGUIPauseHoldsItsOwnSession is the pause surface, and the per-session half of
// it: holding one conversation must not silently park the tab next to it, which is
// the same class of bug as one shared streamState. That the hold *works* - the loop
// stopping at its boundary and carrying on when released - is agent's
// TestPauseHoldsAtTheStepBoundary.
func TestGUIPauseHoldsItsOwnSession(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openWithOptions(t, a, GUIOptions{TabLabel: "worker"})

	a.setPause(true)
	if !a.loop.Paused() {
		t.Fatal("alpha is not held")
	}
	if b.loop.Paused() {
		t.Error("holding alpha parked the session in the next tab")
	}
	if got := a.item.Text; got != "⏸ alpha" {
		t.Errorf("tab = %q, want the hold visible", got)
	}
	a.v.refreshStatus()
	if !strings.Contains(a.v.status.Text, "paused") {
		t.Errorf("footer = %q, want it to say so too", a.v.status.Text)
	}

	// esc cannot interrupt a step that is not running; saying it cancelled one
	// would be a lie, and the hold would vanish with the lie.
	a.v.esc()
	if !a.loop.Paused() {
		t.Error("esc quietly released the hold")
	}
	if got := transcriptText(a.v.root()); !strings.Contains(got, "held at its step boundary") {
		t.Errorf("esc said nothing about the hold:\n%s", got)
	}

	a.togglePause()
	if a.loop.Paused() {
		t.Error("resuming did not release the session")
	}
	if got := a.item.Text; got != "alpha" {
		t.Errorf("tab = %q after resuming, want the marker gone", got)
	}
	a.togglePause()
	if !a.loop.Paused() {
		t.Error("pausing did not hold the session")
	}
	a.setPause(false)
	drainPosts()
}

// jobLister is a registry holding one handed-off run, still burning until a card's
// End control stops it.
//
// The live flag is guarded because the ender runs on the goroutine the button
// spawns - which is how it must run, since Kill waits through the unwind - while the
// card and the tick read it from the toolkit goroutine. An unguarded bool here is
// the race, not the code under test.
type jobLister struct {
	id      string
	mu      sync.Mutex
	live    bool
	elapsed time.Duration // what the registry reports; a running job's card text
}

func (j *jobLister) running() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.live
}

func (j *jobLister) stop() {
	j.mu.Lock()
	j.live = false
	j.mu.Unlock()
}

func (j *jobLister) JobCard(id string) (JobCard, bool) {
	if id != j.id {
		return JobCard{}, false
	}
	state := "killed"
	if j.running() {
		state = "running"
	}
	j.mu.Lock()
	elapsed := j.elapsed
	j.mu.Unlock()
	return JobCard{ID: id, Running: j.running(), State: state, Label: "train", Elapsed: elapsed}, true
}

func (j *jobLister) LiveJobs() (int, error) {
	if j.running() {
		return 1, nil
	}
	return 0, nil
}

// committedForTest gives a session's view one block to render, exactly as
// appendBlock would have left it.
func (g *GUI) committedForTest(b block) {
	g.v.committed = []block{b}
	g.v.blockH = []float32{estimateBlockHeight(b)}
}

// newRowForTest materializes row i the way the virtualizer does.
func (g *GUI) newRowForTest(i int) fyne.CanvasObject { return g.v.newRow(i) }

// findArea digs the first card out of a materialized row, the way the strip
// reaches one.
func findArea(o fyne.CanvasObject) *area {
	if a, ok := o.(*area); ok {
		return a
	}
	if c, ok := o.(*fyne.Container); ok {
		for _, ch := range c.Objects {
			if a := findArea(ch); a != nil {
				return a
			}
		}
	}
	return nil
}

// jobCardBlock is the committed shape a handed-off call leaves behind: a tool card
// whose body is the live job's lines, tagged with the registry id it tracks.
func jobCardBlock(id string) block {
	return block{kind: "tool", title: "train", job: id,
		transcript: []string{"$ python train.py", "job " + id + " is still running (10s)  out=train.log"}}
}

// TestGUIJobCardEndsItsOwnJob is the human's way out of §5.10's deliberate residue:
// a job that outlived its turn is visible on a card, and now it is also endable
// without ending the session or arguing the model into calling job_kill.
func TestGUIJobCardEndsItsOwnJob(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	reg := &jobLister{id: "j1", live: true}
	ended := make(chan string, 4)
	b := openWithOptions(t, a, GUIOptions{
		TabLabel: "worker", Jobs: reg,
		JobEnd: func(id string) error { ended <- id; reg.stop(); return nil },
	})
	b.committedForTest(jobCardBlock("j1"))

	row := b.newRowForTest(0)
	ar := findArea(row)
	if ar == nil {
		t.Fatal("the job card materialized as no card at all")
	}
	if len(ar.actions.Objects) != 1 {
		t.Fatalf("a running job's card carries %d controls, want its End button", len(ar.actions.Objects))
	}
	btn := ar.actions.Objects[0].(*widget.Button)
	if btn.Text != "" {
		t.Errorf("card button carries the text %q; the icon is the affordance", btn.Text)
	}
	if btn.Icon != theme.MediaStopIcon() {
		t.Error("the End control has no stop icon")
	}

	// First press arms and touches nothing: the run is not ours to end by accident.
	// With no label to change, the warning icon is the confirmation.
	btn.OnTapped()
	if btn.Icon != theme.WarningIcon() {
		t.Error("after the first press the button did not switch to the warning icon")
	}
	select {
	case id := <-ended:
		t.Fatalf("the job was ended on the first press (%q)", id)
	default:
	}

	btn.OnTapped()
	select {
	case id := <-ended:
		if id != "j1" {
			t.Errorf("ended job %q, want the id this card tracks", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the second press never reached the registry")
	}
	// A job that is no longer running gets no control, so the card cannot offer an
	// action that would do nothing. The card learns the job ended from the refresh
	// the End press asks for once the registry has answered - which is off the
	// canvas, so the test waits for it rather than for a sleep.
	var card *area
	waitFor(t, "the ended job's card to lose its control", func() bool {
		card = findArea(b.newRowForTest(0))
		return card != nil && len(card.actions.Objects) == 0
	})
}

// TestGUIExportWritesEachSessionsOwnTrajectory is the export surface: /export acts
// on the session in the tab it was typed in, takes an optional path, and reports
// where the file went. A window with no exporter says so rather than writing
// something to a path nobody chose.
func TestGUIExportWritesEachSessionsOwnTrajectory(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sessionID = "11111111-1111-7000-8000-000000000000"
	dir := t.TempDir()
	type call struct{ id, path string }
	requests := make(chan call, 4)
	a.sh.exporter = func(id, path string) (string, error) {
		requests <- call{id, path}
		return filepath.Join(dir, "mini-"+id[:8]+".traj.json"), nil
	}

	a.export("")
	sel := <-requests
	if sel.id != a.sessionID || sel.path != "" {
		t.Errorf("export asked for %+v, want this session with no path of its own", sel)
	}
	waitFor(t, "the first export's note", func() bool {
		return strings.Contains(transcriptText(a.v.root()), "mini-11111111.traj.json")
	})

	// A second tab exports itself, not the session whose tab the port was made on.
	b := openWithOptions(t, a, GUIOptions{TabLabel: "worker"})
	b.sessionID = "22222222-2222-7000-8000-000000000000"
	chosen := filepath.Join(dir, "chosen.json")
	b.export(chosen)
	sel = <-requests
	if sel.id != b.sessionID || sel.path != chosen {
		t.Errorf("worker's export asked for %+v, want its own id and the given path", sel)
	}
	// The second tab is not the visible one, so its note cannot be checked by
	// reading painted rows; wait for it in the view's own block list instead.
	waitFor(t, "the worker's export note", func() bool {
		for _, blk := range b.v.committed {
			if blk.kind == "note" && strings.Contains(blk.text, "mini-22222222") {
				return true
			}
		}
		return false
	})

	// A window that cannot export says so, and writes nothing.
	quiet := newTestWindow(t, "yolo", "beta")
	quiet.sessionID = "33333333"
	quiet.export("")
	if got := transcriptText(quiet.v.root()); !strings.Contains(got, "cannot export") {
		t.Errorf("an unbacked export said:\n%s", got)
	}
}

// TestGUIRunningCardStreamsTheCallsOutput is the "running" state for a foreground
// command: the loop names the result file before executing, the card that call was
// issued into starts tailing it, and each tick that brings new output rewrites that
// one card in place. A two-minute build should show what it has printed, not a
// label that says something is happening.
func TestGUIRunningCardStreamsTheCallsOutput(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	v := a.v
	v.rootC.Resize(fyne.NewSize(420, 320))
	log := filepath.Join(t.TempDir(), "1.log")
	if err := os.WriteFile(log, []byte("compiling alpha.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	v.issueCard(block{kind: "tool", title: "make", tcid: "c1", cmd: "make -j8",
		state: "created", transcript: []string{"$ make -j8", "issued"}})
	v.markCardRunning(model.Action{Command: "make -j8", ToolCallID: "c1"}, log)
	if got := transcriptText(v.root()); !strings.Contains(got, "compiling alpha.go") {
		t.Errorf("the running card never showed the output:\n%s", got)
	}
	if got := transcriptText(v.root()); strings.Contains(got, "issued") {
		t.Errorf("the card stayed in its created state:\n%s", got)
	}

	// More output arrives; the tick follows it without rebuilding the window.
	if err := os.WriteFile(log, []byte("compiling alpha.go\nlinking beta\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The transition (a card gaining a file to tail, and so a handle for its
	// text) may rebuild once; what must not happen again is the *steady state*
	// rebuilding every second.
	drainPosts()
	if len(v.winRows) == 0 || v.winRows[0].body == nil {
		t.Fatal("setup: the live card has no in-place text handle")
	}
	rows, first := len(v.winRows), v.winRows[0].c
	if !v.refreshJobCards() {
		t.Error("a card with a live result file reported nothing running")
	}
	drainPosts()
	if got := transcriptText(v.root()); !strings.Contains(got, "linking beta") {
		t.Errorf("the second tail never reached the card:\n%s", got)
	}
	// The tick that brought it must not have rebuilt the window: that rebuild is
	// the once-a-second jump, and a card that can only be rebuilt moves the scroll
	// offset under a reader who never touched it.
	if len(v.winRows) != rows || v.winRows[0].c != first {
		t.Errorf("streaming rebuilt the window (%d rows, first row replaced: %v)",
			len(v.winRows), v.winRows[0].c != first)
	}
}

// TestGUISubagentCardReportsProgress is what a parent needs to see about a child it
// cannot read: how far it has got. The transcript is one click away in the child's
// own tab; the card answers "is it working, and what is it costing".
func TestGUISubagentCardReportsProgress(t *testing.T) {
	card := JobCard{ID: "j7", Kind: "subagent", Running: true, Elapsed: 90 * time.Second,
		Label: "survey", OutputPath: "/dev/null", Steps: 12, Tokens: 48213, Cost: 0.14}
	out := strings.Join(jobCardLines(card, true), "\n")
	if !strings.Contains(out, "12 steps") || !strings.Contains(out, "48213 tokens") || !strings.Contains(out, "$0.14") {
		t.Errorf("the subagent card says nothing useful about progress:\n%s", out)
	}
	// A bash job's card keeps its own shape: no invented step counts.
	bash := JobCard{ID: "j8", Kind: "bash", Running: true, Elapsed: 5 * time.Second, OutputPath: "/dev/null"}
	if got := strings.Join(jobCardLines(bash, true), "\n"); strings.Contains(got, "steps") {
		t.Errorf("a plain command's card claims step counts it cannot know:\n%s", got)
	}
}

// TestGUIDuplicateCommandsInOneBatchGetOwnCards is what parallel execution asks
// of the view. When a provider sends no tool-call ids the only way to pair a
// result with its card is the command text, and taking the newest match merges a
// whole batch of identical commands into one card: the siblings sit there saying
// "issued" forever and every result but the last is overwritten. Results arrive in
// issue order, so oldest-unanswered is the pairing that lines each result up with
// the call that produced it.
func TestGUIDuplicateCommandsInOneBatchGetOwnCards(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	v := a.v

	// Distinct per-call markers that cannot collide with anything the window
	// chrome itself renders, so counting them in the transcript text is a real
	// test of "one card each" rather than of what the status bar happens to say.
	marks := []string{"result-aa", "result-bb", "result-cc"}
	for range marks {
		v.issueCard(block{kind: "tool", title: "make", cmd: "make -j8",
			state: "created", transcript: []string{"$ make -j8", "issued"}})
	}
	for _, mk := range marks {
		v.commitBlock(block{kind: "tool", cmd: "make -j8",
			transcript: []string{"$ make -j8", mk}})
	}

	got := transcriptText(v.root())
	for i, mk := range marks {
		if c := strings.Count(got, mk); c != 1 {
			t.Errorf("%q (result of call %d) appears %d times, want exactly 1: a batch of identical commands merged into one card", mk, i, c)
		}
	}
	if c := strings.Count(got, "issued"); c != 0 {
		t.Errorf("%d cards still claim the call was only issued, want 0", c)
	}
	// And they stayed in issue order, which is the pairing the loop promises.
	if !strings.Contains(got, "result-aa") ||
		strings.Index(got, "result-aa") > strings.Index(got, "result-bb") ||
		strings.Index(got, "result-bb") > strings.Index(got, "result-cc") {
		t.Errorf("results are out of issue order:\n%s", got)
	}
}

// TestGUIResultNeverBindsToAnEarlierTurnsCard keeps the guard the walk-back
// relies on: pairing by command text stops at the first card that is not an open
// card for the same command, so a stale unanswered card from a previous batch -
// separated by anything else in the transcript - cannot collect this batch's
// result.
func TestGUIResultNeverBindsToAnEarlierTurnsCard(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	v := a.v

	v.issueCard(block{kind: "tool", title: "make", cmd: "make", state: "created",
		transcript: []string{"$ make", "issued"}})
	// Something else lands between the two batches, so the old card is no longer
	// part of a contiguous run of matching calls.
	v.commitBlock(block{kind: "assistant", title: "note", text: "in between"})
	v.issueCard(block{kind: "tool", title: "make", cmd: "make", state: "created",
		transcript: []string{"$ make", "issued"}})

	i := v.openCard(block{kind: "tool", cmd: "make"})
	if i != 2 {
		t.Fatalf("openCard chose %d, want the newest card (2) - an earlier turn's card must not answer this call", i)
	}
}

// displayRecorder is the store half of the strip's memory: it records what the
// window said about which sessions it was holding, in what order.
type displayRecorder struct {
	mu     sync.Mutex
	orders map[string]int
}

func (d *displayRecorder) SetShownOrder(id string, order int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.orders == nil {
		d.orders = map[string]int{}
	}
	d.orders[id] = order
	return nil
}

func (d *displayRecorder) get(id string) (int, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.orders[id]
	return v, ok
}

// TestGUITabOrderAndArrowsFollowTheVisibleStrip is the restart complaint: a
// revealed child is appended to the strip but keeps its attach position, so a
// write from sessions and arrow keys that walk sessions both disagree with the
// tabs on screen.
func TestGUITabOrderAndArrowsFollowTheVisibleStrip(t *testing.T) {
	d := &displayRecorder{}
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.display = d
	a.sessionID = "sess-primary"
	b := openWithOptions(t, a, GUIOptions{Kind: "subagent", TabLabel: "beta", SessionID: "sess-beta"})
	c := openWithOptions(t, a, GUIOptions{Kind: "subagent", TabLabel: "gamma", SessionID: "sess-gamma"})
	if got := len(a.sh.tabs.Items); got != 1 {
		t.Fatalf("setup: %d tabs before reveal, want only the parent", got)
	}
	// Reveal in the reverse of attach order: the strip becomes alpha, gamma, beta.
	a.sh.showAgentTab(c)
	a.sh.showAgentTab(b)
	a.sh.flushDisplayed()
	for id, want := range map[string]int{"sess-primary": 1, "sess-gamma": 2, "sess-beta": 3} {
		if got, ok := d.get(id); !ok || got != want {
			t.Errorf("%s shown_order = %v (%v), want strip position %d", id, got, ok, want)
		}
	}

	a.sh.selectTab(c)
	a.sh.selectOffset(1)
	if a.sh.selected() != b {
		t.Errorf("+1 from gamma selected %v, want the tab to its right", a.sh.selected().label())
	}
	a.sh.selectOffset(1)
	if a.sh.selected() != a {
		t.Errorf("+1 from the last tab selected %v, want a wrap to alpha", a.sh.selected().label())
	}
	a.sh.selectOffset(-1)
	if a.sh.selected() != b {
		t.Errorf("-1 from alpha selected %v, want the last tab", a.sh.selected().label())
	}
}

func TestGUITabStateIsRecordedAndCleared(t *testing.T) {
	d := &displayRecorder{}
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.display = d
	// Production gives every session its id through sessionGUI, so the strip's
	// first tab is a numbered position too; without it the numbers below would
	// not be the ones a real window writes.
	a.sessionID = "sess-primary"
	first := openWithOptions(t, a, GUIOptions{TabLabel: "one", SessionID: "sess-one"})
	second := openWithOptions(t, a, GUIOptions{TabLabel: "two", SessionID: "sess-two"})
	a.sh.flushDisplayed() // the write happens off the canvas, which is the point

	for id, want := range map[string]int{"sess-primary": 1, "sess-one": 2, "sess-two": 3} {
		if got, ok := d.get(id); !ok || got != want {
			t.Errorf("%s shown_order = %v (%v), want position %d", id, got, ok, want)
		}
	}

	// Closing the first must both clear it and renumber what remains, so the
	// record never holds two tabs at position 2 or resurrects the one that was
	// shut.
	a.sh.closeTab(first.item)
	a.sh.flushDisplayed()
	if got, ok := d.get("sess-one"); !ok || got != 0 {
		t.Errorf("closed session kept shown_order %v (%v), want 0", got, ok)
	}
	if got, ok := d.get(second.sessionID); !ok || got != 2 {
		t.Errorf("remaining tab = %v (%v), want renumbered up to position 2", got, ok)
	}
}

func TestGUISessionWithoutAnIDIsNotWritten(t *testing.T) {
	d := &displayRecorder{}
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.display = d
	openWithOptions(t, a, GUIOptions{TabLabel: "anonymous"})
	a.sh.flushDisplayed()
	// A session with no row yet has no position to remember. Writing 0 would be a
	// claim that no window holds it, which is the wrong answer and the kind that
	// silently deletes a session from the next launch.
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.orders) != 0 {
		t.Errorf("the window wrote display state it did not have: %v", d.orders)
	}
}

// TestSessionRowsCarryTheColumnsAndTellRowsApart is the picker's naming rule in one
// place. A row carries what it was called, which checkout it belongs to, and when its
// tree last moved - as three separate columns, because a single composed label puts
// every timestamp at a different place down the list - and never its address: a UUID
// is the identifier nobody can pick out of a list by remembering it.
func TestSessionRowsCarryTheColumnsAndTellRowsApart(t *testing.T) {
	stamp := time.Date(2026, 11, 19, 14, 3, 0, 0, time.Local).UnixMilli()
	rows := sessionRows([]SessionSummary{
		// aaa and ccc are indistinguishable on all three columns: same title, same
		// checkout, same minute - which is the pair that needs the id, and needs it
		// on both sides so neither is addressable by a rule the other does not.
		{ID: "aaaa1111", Title: "fix the flaky test", Project: "/src/mini",
			UpdatedAt: stamp - 60000, LastActive: stamp},
		{ID: "bbbb2222", Title: "two", Project: "/other", UpdatedAt: stamp},
		{ID: "cccc3333", Title: "fix the flaky test", Project: "/src/mini", LastActive: stamp},
		{ID: "dddd4444", Project: "/p"},
		{ID: "eeee5555", Title: "no checkout", Project: "  "},
	})
	if len(rows) != 5 {
		t.Fatalf("sessionRows made %d rows, want one per summary", len(rows))
	}
	if rows[0].Name != "fix the flaky test [aaaa1111]" || rows[2].Name != "fix the flaky test [cccc3333]" {
		t.Errorf("the colliding pair came back as %q and %q", rows[0].Name, rows[2].Name)
	}
	// A row nobody else matches keeps its name unmarked: an id appended to every
	// label to solve two collisions is noise on the other forty-eight.
	if rows[1].Name != "two" {
		t.Errorf("a unique row was marked anyway: %q", rows[1].Name)
	}
	// The tree's time wins, and the row's own update is the fallback rather than
	// blank: a parent whose helper moved a minute later is the newer session.
	if rows[0].LastActive != stamp {
		t.Errorf("row 1 carries %v, want the tree's %v", rows[0].LastActive, stamp)
	}
	if rows[1].LastActive != stamp {
		t.Errorf("with no activity recorded the row should fall back to its own update, got %v", rows[1].LastActive)
	}
	if got := rows[3].stamp(); got != "unknown" {
		t.Errorf("a row with no time at all reads %q, want it said so rather than invented", got)
	}
	if got := rows[3].stamp(); strings.Contains(got, "1970") {
		t.Errorf("an unknown time rendered as the epoch: %q", got)
	}
	// A checkout path keeps its END, because that is the half that says which
	// repository it is: a column of "/Users/victor/src/l..." distinguishes nothing.
	deep := sessionRows([]SessionSummary{{ID: "f1", Title: "t",
		Project: "/Users/victor/src/llm_stuff/mini/nested/deeper", UpdatedAt: stamp}})
	if got := deep[0].Dir; !strings.HasSuffix(got, "deeper") || !strings.HasPrefix(got, "\u2026") {
		t.Errorf("the project column came back as %q, want the tail of the path", got)
	}
	if got := []rune(deep[0].Dir); len(got) > pickerDirBudget+1 {
		t.Errorf("the project column is %d runes, over the %d budget", len(got), pickerDirBudget)
	}
	// A path inside the budget is left exactly as stored - the filter matches on
	// what the column shows, so rewriting what a human can read would break search.
	kept := sessionRows([]SessionSummary{{ID: "f2", Title: "t", Project: "/src/mini", UpdatedAt: stamp}})
	if kept[0].Dir != "/src/mini" {
		t.Errorf("a short path was rewritten to %q", kept[0].Dir)
	}
	// The two blanks a stored row can genuinely have.
	if rows[3].Name != "(untitled)" {
		t.Errorf("an untitled session reads %q, want it named as such", rows[3].Name)
	}
	if rows[4].Dir != "no project" {
		t.Errorf("a session with no checkout reads %q", rows[4].Dir)
	}
	// And the filter finds a row by any column it shows.
	if !strings.Contains(rows[0].text(), "/src/mini") || !strings.Contains(rows[0].text(), "2026-11-19") {
		t.Errorf("row text %q cannot be searched by what it displays", rows[0].text())
	}
}

// candidateRows is a picker's worth of sessions, n deep.
func candidateRows(n int) []SessionSummary {
	rows := make([]SessionSummary, n)
	stamp := time.Date(2026, 11, 19, 14, 3, 0, 0, time.Local).UnixMilli()
	for i := range rows {
		rows[i] = SessionSummary{
			ID:         fmt.Sprintf("01a1f6ef-959d-728b-98ba-%012d", i),
			Title:      fmt.Sprintf("session %d", i),
			Project:    "/src/checkout",
			UpdatedAt:  stamp - int64(i)*60000,
			LastActive: stamp - int64(i)*60000,
		}
	}
	return rows
}

// pickerScroller finds the scroller holding the open picker's row list, and fails
// without it: the list being inside one is what these assertions are about, and a
// picker that stopped wrapping its rows should say so here rather than by a min-size
// number nobody can read.
func pickerScroller(t *testing.T, sh *shell) *container.Scroll {
	t.Helper()
	var found *container.Scroll
	var walk func(fyne.CanvasObject)
	walk = func(o fyne.CanvasObject) {
		switch v := o.(type) {
		case *container.Scroll:
			if _, ok := v.Content.(*fyne.Container); ok {
				found = v
			}
			walk(v.Content)
		case *fyne.Container:
			for _, child := range v.Objects {
				walk(child)
			}
		}
	}
	walk(sh.picker.item.Content)
	if found == nil {
		t.Fatal("the candidate list is not inside a scroller, so its length decides the window's height")
	}
	return found
}

// TestGUIReopenPickerTakesTheSlot is the wiring, not the pixels: opening the picker
// takes the strip's single picker slot, and restoring a listed session arrives at the
// restorer with that session's id and lands its tab.
func TestGUIReopenPickerTakesTheSlot(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	var asked []string
	a.sh.candidates = func() []SessionSummary {
		return []SessionSummary{{ID: "sess-gone", Title: "the one that closed", Project: "/p"}}
	}
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		asked = append(asked, id)
		return []GUIOptions{{Cfg: newConfig("yolo"), TabLabel: "back again", SessionID: id}}, nil
	}

	a.sh.reopenPicker()
	if a.sh.picker == nil {
		t.Fatal("the reopen picker did not take the strip's picker slot")
	}
	settle() // the candidate read is posted back to the canvas
	// A second call reuses the open picker rather than stacking a second one.
	before := len(a.sh.tabs.Items)
	a.sh.reopenPicker()
	if len(a.sh.tabs.Items) != before {
		t.Errorf("the picker stacked: %d tabs", len(a.sh.tabs.Items))
	}

	a.sh.restoreSessions([]SessionRow{{ID: "sess-gone", Name: "the one that closed"}}, a.sh.held())
	waitFor(t, "the reopened session to reach the strip", func() bool {
		return len(a.sh.sessions) == 2
	})
	if len(asked) != 1 || asked[0] != "sess-gone" {
		t.Errorf("restorer was called with %v, want [sess-gone]", asked)
	}
	// And the restored tab records its own position, which is what lets the next
	// window find it.
	if got := a.sh.sessions[1].sessionID; got != "sess-gone" {
		t.Errorf("the reopened tab has no session id: %q", got)
	}
}

// TestGUIRestoreOpensTheSubagentsThatWereOpen is the reason the picker's seam answers
// with a set. A human who checks a conversation expects the strip they left: the
// top-level session and every helper tab that was open beside it. A child that this
// window is already showing is not reopened - host refuses a second handle on
// purpose - and skipping it is the correct answer, not a failure to report.
func TestGUIRestoreOpensTheSubagentsThatWereOpen(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.sessions[0].sessionID = "already-here"
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		return []GUIOptions{
			{Cfg: newConfig("yolo"), TabLabel: "parent", SessionID: "p1"},
			{Cfg: newConfig("yolo"), TabLabel: "worker one", SessionID: "c1"},
			{Cfg: newConfig("yolo"), TabLabel: "worker two", SessionID: "c2"},
			{Cfg: newConfig("yolo"), TabLabel: "the tab already open", SessionID: "already-here"},
		}, nil
	}

	a.sh.restoreSessions([]SessionRow{{ID: "p1", Name: "parent"}}, a.sh.held())
	waitFor(t, "the parent and both of its open children to reach the strip", func() bool {
		return len(a.sh.sessions) == 4
	})
	got := []string{a.sh.sessions[1].sessionID, a.sh.sessions[2].sessionID, a.sh.sessions[3].sessionID}
	if got[0] != "p1" || got[1] != "c1" || got[2] != "c2" {
		t.Errorf("the tabs arrived as %v, want p1, c1, c2 - parent first, children in the order the set named", got)
	}
	if len(a.sh.sessions) != 4 {
		t.Errorf("%d sessions are registered, want the duplicate skipped rather than stacked", len(a.sh.sessions))
	}
	// Every tab that came back has a run driven into it, or it reads to its own
	// input as a session that ended (shell.startSession).
	for _, g := range a.sh.sessions[1:] {
		if g.runDone == nil {
			t.Errorf("the restored tab %q has no run", g.sessionID)
		}
	}
}

// TestGUIRestoreCarriesPastASessionThatWillNotOpen: one conversation locked by
// another process says nothing about the ones either side of it. The batch is what
// the human asked for, so the rest of it arrives and the refusal is named in the
// transcript they are looking at - the rule cmd/mini's startup restore learned the
// same way.
func TestGUIRestoreCarriesPastASessionThatWillNotOpen(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		if id == "locked" {
			return nil, errors.New("open in another mini process")
		}
		return []GUIOptions{{Cfg: newConfig("yolo"), TabLabel: id, SessionID: id}}, nil
	}

	a.sh.restoreSessions([]SessionRow{
		{ID: "locked", Name: "the one still held"},
		{ID: "free", Name: "the one that is not"},
	}, a.sh.held())
	waitFor(t, "the session that could open to reach the strip", func() bool {
		return len(a.sh.sessions) == 2
	})
	if a.sh.sessions[1].sessionID != "free" {
		t.Errorf("the batch opened %q instead of carrying on to the one that would", a.sh.sessions[1].sessionID)
	}
	settle()
	if got := transcriptText(a.v.root()); !strings.Contains(got, "the one still held") ||
		!strings.Contains(got, "another mini process") {
		t.Errorf("the refusal was not named where the human is looking:\n%s", got)
	}
}

// TestGUIReopenedTabReplaysItsStoredTranscript is the other half of Session >
// Reopen. host hands a reopened conversation back with its turns already loaded -
// that is what makes the model continue the conversation instead of starting a new
// one - and the human's half of the same fact is seeing them: a tab that opens with
// a header and no cards is a resume that lost the conversation, which is what
// quitting and reopening the window used to do to every restored tab.
func TestGUIReopenedTabReplaysItsStoredTranscript(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	stored := []model.Message{
		{"role": "system", "content": "the system prompt"},
		{"role": "user", "content": "the task it opened with"},
		{"role": "user", "content": "fix the flaky test", "extra": map[string]any{"turn": int64(2)}},
		{"role": "assistant", "content": "it was a race in the fixture", "extra": map[string]any{"cost": 0.5}},
	}
	// The loop is what a reopened session always arrives with: host.Reopen
	// assembles one from the stored row before the tab is built (host/spawn.go:170).
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		return []GUIOptions{{Cfg: newConfig("yolo"), TabLabel: "back again", SessionID: id,
			Loop:   &agent.Loop{Cfg: newConfig("yolo"), Model: &model.Deterministic{}, Env: &env.Local{}},
			Resume: stored, ResumeNote: "resumed session " + id}}, nil
	}

	a.sh.restoreSessions([]SessionRow{{ID: "sess-gone", Name: "the one that closed"}}, a.sh.held())
	waitFor(t, "the reopened session to reach the strip", func() bool {
		return len(a.sh.sessions) == 2
	})
	g := a.sh.sessions[1]
	settle()
	g.v.rootC.Resize(fyne.NewSize(420, 320))
	drainPosts()

	got := transcriptText(g.v.root())
	for _, want := range []string{"the task it opened with", "fix the flaky test", "it was a race in the fixture"} {
		if !strings.Contains(got, want) {
			t.Errorf("the reopened tab never drew %q:\n%s", want, got)
		}
	}
	// The same filter the first session's replay applies: the system prompt stays
	// out of the transcript whoever opened the session. The opening task row does
	// not - it is the one row that used to be mistaken for plumbing because it
	// arrived with no extra, and a session whose first message is missing from its
	// own transcript reads as a session that started with the model speaking.
	if strings.Contains(got, "the system prompt") {
		t.Errorf("the system prompt reached the reopened tab:\n%s", got)
	}
}

// TestGUIReopenPickerScrollsPastItsViewport covers the two things the picker did not
// do with a long list: the window grew to fit every row, and there was no way to
// reach the ones past the bottom of the screen.
//
// The mechanism is Fyne's: a column of rows reports a MinSize the height of all of
// them, a tab strip's MinSize is the maximum of every tab it holds - including an
// unselected picker - and the glfw window clamps Resize *up* to its content's
// MinSize (internal/driver/glfw/window.go:91). So 200 candidates was a 7000px window
// on a 1080p screen, with the Restore button off the end of it. A scroller's own
// MinSize is a constant, so the strip keeps the floor the transcripts set it at and
// the rows scroll inside the height the window already had.
func TestGUIReopenPickerScrollsPastItsViewport(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		return []GUIOptions{{Cfg: newConfig("yolo"), TabLabel: "back again", SessionID: id}}, nil
	}
	a.sh.candidates = func() []SessionSummary { return candidateRows(200) }
	a.sh.reopenPicker()
	settle()

	// The quantity the window is resized against, with the picker open - and its
	// width too, because a row of columns can inflate in either direction. The
	// list's own labels truncate and the heading wraps for exactly this.
	min := a.sh.window.Canvas().Content().MinSize()
	if min.Height > defaultWindowSize.Height {
		t.Errorf("the open picker demands %v of window height, more than the %v it opens at",
			min.Height, defaultWindowSize.Height)
	}
	if min.Width > defaultWindowSize.Width {
		t.Errorf("the open picker demands %v of window width, more than the %v it opens at",
			min.Width, defaultWindowSize.Width)
	}

	sc := pickerScroller(t, a.sh)
	// The list is longer than its viewport, which is what makes the scroller carry
	// something rather than merely clip the overflow away.
	a.sh.picker.item.Content.Resize(fyne.NewSize(420, 300))
	if sc.Content.MinSize().Height <= sc.Size().Height {
		t.Errorf("the viewport (%v) already holds the whole list (%v): this is not a scrolling test",
			sc.Size().Height, sc.Content.MinSize().Height)
	}
	// And the last row is reachable.
	sc.ScrollToBottom()
	if sc.Offset.Y <= 0 {
		t.Errorf("the candidate list could not scroll: offset %v with %v of content in %v of viewport",
			sc.Offset.Y, sc.Content.MinSize().Height, sc.Size().Height)
	}
}

// TestGUIRestoredTabReplaysItsStoredTranscript is the quit-and-resume case, which
// reaches the strip through OpenSession rather than the picker: the CLI reads the
// sessions the window was displaying and gives each one back its tab
// (cmd/mini/main.go restoreDisplayed). Same rule, asserted separately because the
// two paths start the tab differently - one selects it, one starts it by id - and
// the one a human hits without asking for anything is the one that must not open
// blank.
func TestGUIRestoredTabReplaysItsStoredTranscript(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	stored := []model.Message{
		{"role": "user", "content": "quantise the 70b", "extra": map[string]any{"turn": int64(1)}},
		{"role": "assistant", "content": "running the exporter now", "extra": map[string]any{"cost": 0.25}},
	}
	// An exit row is what quitting wrote, and the next window must not open on it
	// as though the session had just ended in front of the human.
	stored = append(stored, model.Message{"role": "exit", "content": "context canceled",
		"extra": map[string]any{"exit_status": "RuntimeError"}})

	g := openWithOptions(t, a, GUIOptions{
		TabLabel: "back from the dead", SessionID: "sess-restored",
		Resume: stored, ResumeNote: "resumed session sess-restored (3 turns)",
	})
	a.sh.startSession(g)
	settle()
	g.v.rootC.Resize(fyne.NewSize(420, 320))
	drainPosts()

	got := transcriptText(g.v.root())
	for _, want := range []string{"quantise the 70b", "running the exporter now"} {
		if !strings.Contains(got, want) {
			t.Errorf("the restored tab never drew %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "RuntimeError") || strings.Contains(got, "context canceled") {
		t.Errorf("the restored tab opened on the last window's ending:\n%s", got)
	}
}

// TestGUIFirstTabReplaysWhatItsOptionsCarry is the remaining caller of the same
// rule, and the reason the CLI no longer needs its own line for it: a window built
// around a resumed session draws that session's turns as the first thing it does,
// because the turns arrived with the session rather than from the one call site
// that happened to have them.
func TestGUIFirstTabReplaysWhatItsOptionsCarry(t *testing.T) {
	q := newTestQueue(t)
	c := newConfig("yolo")
	g := NewGUI(GUIOptions{
		Cfg: c, Loop: &agent.Loop{Cfg: c, Model: &model.Deterministic{}, Env: &env.Local{}},
		Model: &model.Sushi{Model: "alpha"}, ConfigName: "mini",
		App: test.NewApp(), Post: q.add,
		Resume: []model.Message{
			{"role": "user", "content": "the task I gave it", "extra": map[string]any{"turn": int64(1)}},
			{"role": "assistant", "content": "the work already done", "extra": map[string]any{"cost": 2.0}},
		},
		ResumeNote: "resumed session 01hx (2 turns)",
	})
	p := attachPane(g, q)
	p.do(func() { p.prepareTranscript() })

	got := p.transcript()
	for _, want := range []string{"the task I gave it", "the work already done"} {
		if !strings.Contains(got, want) {
			t.Errorf("the first tab never drew %q:\n%s", want, got)
		}
	}
}

// TestGUIPickerCancelClosesTheTabAndLetsGo is requirement 1 at the strip: Cancel
// closes the tab, frees the slot, and ends the view - it is not a decorative button,
// and it is not merely a tab switch. The in-flight candidate read is the resource
// that proves the point: the fetch runs on its own goroutine, so a picker cancelled
// before it lands must not come back to life over a pane the human has left.
func TestGUIPickerCancelClosesTheTabAndLetsGo(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		return []GUIOptions{{Cfg: newConfig("yolo"), TabLabel: id, SessionID: id}}, nil
	}
	// A candidate read that only answers when the test says so: this is the race
	// between a slow store and an impatient human.
	fetch := make(chan struct{})
	a.sh.candidates = func() []SessionSummary {
		<-fetch
		return candidateRows(5)
	}

	a.sh.reopenPicker()
	if a.sh.picker == nil {
		t.Fatal("the picker never took the slot")
	}
	if len(a.sh.tabs.Items) != 2 {
		t.Fatalf("strip = %v, want the session and the picker", labels(a.sh.tabs.Items))
	}

	// Cancel with nothing checked - the state the human is actually in.
	cancel := findButton(t, a.sh.picker.item.Content, "Cancel")
	if cancel == nil {
		t.Fatal("the picker has no Cancel button")
	}
	test.Tap(cancel)
	if a.sh.picker != nil {
		t.Error("Cancel left the picker in the slot, so a second one could never open")
	}
	if got := labels(a.sh.tabs.Items); len(got) != 1 || got[0] != "alpha" {
		t.Errorf("strip = %v after Cancel, want the picker gone", got)
	}
	if a.sh.selected() != a.sh.sessions[0] {
		t.Error("Cancel did not put the human back on a session")
	}

	// The late read lands on a pane that is gone: nothing repopulates, nothing
	// panics, and the slot stays free.
	close(fetch)
	settle()
	if a.sh.picker != nil {
		t.Error("the in-flight fetch resurrected the closed picker")
	}
	// And the slot being free means a fresh picker opens normally afterwards.
	a.sh.reopenPicker()
	if a.sh.picker == nil || len(a.sh.tabs.Items) != 2 {
		t.Errorf("a picker could not be reopened after Cancel: %v tabs", len(a.sh.tabs.Items))
	}
	// Closing the same pane twice is a double press, not a crash.
	a.sh.closePicker()
	a.sh.closePicker()
}

// TestSetGoalIsOnTheSessionMenu pins placement, not existence.
//
// Existence is already checked: a menu item built and never appended leaves an
// unused local, which is a compile error - that was found the hard way while
// adding this command, and it means the test is not the guard people would
// assume it is. What the compiler cannot see is the item landing on the *wrong*
// menu, which compiles, runs, and simply is not where a human looks for a
// per-session action. Verified by mutation: moving `Set goal…` to Edit fails
// this test with the Session menu's actual contents named.
//
// The second assertion is the one with no other defence. The shortcut sheet is
// generated from these items, so a command that is placed correctly but
// unreachable from the keyboard still shows up there - and a command that is in
// neither is documentation the window makes a promise about and does not keep.
func TestSetGoalIsOnTheSessionMenu(t *testing.T) {
	p := newTestWindow(t, "confirm", "test-model")
	var session *fyne.Menu
	for _, top := range p.sh.menus().Items {
		if top.Label == "Session" {
			session = top
		}
	}
	if session == nil {
		t.Fatal("no Session menu")
	}
	item := findMenuItem(session.Items, "Set goal…")
	if item == nil {
		var got []string
		for _, it := range session.Items {
			got = append(got, it.Label)
		}
		t.Fatalf("Session ▸ Set goal… is missing; the menu holds %v", got)
	}
	if item.Action == nil {
		t.Error("Set goal… has no action")
	}
	if sheet := shortcutsSheet(p.sh.menus()); !strings.Contains(sheet, "Set goal") {
		t.Error("Set goal… is in the menu but not in the shortcut sheet the window shows")
	}
}

// Compact now is a session action, so its chord sits in the option family next
// to the mode chords, and the generated sheet shows the chord that is bound.
func TestCompactNowChordMatchesItsMenuAndSheet(t *testing.T) {
	g := newTestWindow(t, "confirm", "test-model")
	it := findItem(menuTree(g.sh), "Compact now")
	if it == nil || it.Action == nil {
		t.Fatal("no Compact now action to bind a chord to")
	}
	if got, want := chordText(it.Shortcut), chordText(&desktop.CustomShortcut{KeyName: fyne.Key4, Modifier: fyne.KeyModifierAlt}); got != want {
		t.Errorf("Compact now chord = %q, want %q", got, want)
	}
	sheet := chordHelp(menuTree(g.sh))
	if !strings.Contains(sheet, fmt.Sprintf("  %-7s  Compact now", chordText(it.Shortcut))) {
		t.Errorf("the shortcut sheet omits the compact chord:\n%s", sheet)
	}
}

// Export reads the store, so it must not hold the caller (the menu's action on
// the canvas thread) while it does. The note arrives later, once the write is
// known to have happened.
func TestGUIExportRunsOffTheCanvasThread(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sessionID = "44444444-4444-7000-8000-000000000000"
	dir := t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	a.sh.exporter = func(id, path string) (string, error) {
		close(started)
		<-release
		return filepath.Join(dir, "later.json"), nil
	}
	returned := make(chan struct{})
	go func() { a.export(""); close(returned) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the exporter was never called")
	}
	select {
	case <-returned:
	default:
		t.Fatal("export blocked its caller on the exporter")
	}
	close(release)
	waitFor(t, "the finished export's note", func() bool {
		return strings.Contains(transcriptText(a.v.root()), "later.json")
	})
}

func TestModeChangeSavesTheSessionRules(t *testing.T) {
	a := newTestWindow(t, "confirm", "alpha")
	var saved map[string]any
	calls := 0
	g := openWithOptions(t, a, GUIOptions{
		Cfg: newConfig("confirm"),
		RuleSaver: func(rules map[string]any) error {
			calls++
			saved = rules
			return nil
		},
	})
	a.sh.tabs.Select(g.item)
	a.sh.setMode("yolo")

	if calls != 1 {
		t.Fatalf("saved %d times, want once", calls)
	}
	if got := saved["mode"]; got != "yolo" {
		t.Errorf("saved mode = %v, want yolo", got)
	}
}
