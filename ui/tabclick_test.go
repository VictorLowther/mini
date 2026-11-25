package ui

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

// The strip is the only part of this window that answers to a mouse, and every
// other test in the package drives it with Select, SelectIndex or a direct call to
// createTab/closeTab - which is the contract *after* the toolkit has decided what
// was clicked. These tests click. They go through the canvas hit-test, so they see
// the tab bar as a pointer sees it: a row of narrow buttons, each with a close icon
// drawn inside it, and a "+" bolted to the end.

// stripTabButtons are the tab buttons in the order the strip shows them.
func stripTabButtons(t *testing.T, tabs *container.DocTabs) []fyne.CanvasObject {
	t.Helper()
	r := test.WidgetRenderer(tabs)
	if r == nil {
		t.Fatal("the strip has no renderer, so it was never shown")
	}
	bar, ok := r.Objects()[0].(*fyne.Container)
	if !ok {
		t.Fatalf("the strip's first object is a %T, want its bar", r.Objects()[0])
	}
	for _, o := range bar.Objects {
		if sc, ok := o.(*container.Scroll); ok {
			return sc.Content.(*fyne.Container).Objects
		}
	}
	t.Fatal("the strip's bar holds no scroller")
	return nil
}

// stripPlus is the "+" button DocTabs builds for CreateTab.
func stripPlus(t *testing.T, tabs *container.DocTabs) *widget.Button {
	t.Helper()
	for _, o := range test.WidgetRenderer(tabs).Objects()[0].(*fyne.Container).Objects {
		if box, ok := o.(*fyne.Container); ok {
			if b, ok := box.Objects[0].(*widget.Button); ok {
				return b
			}
		}
	}
	t.Fatal("the strip's bar holds no + button")
	return nil
}

func absoluteOf(o fyne.CanvasObject) fyne.Position {
	return fyne.CurrentApp().Driver().AbsolutePositionForObject(o)
}

// centerOf is where a pointer aims to click the middle of an object.
func centerOf(o fyne.CanvasObject) fyne.Position {
	sz := o.Size()
	return absoluteOf(o).Add(fyne.NewPos(sz.Width/2, sz.Height/2))
}

// closeIconOf is the spot the tab's own × is drawn - inside the tab button, at its
// right-hand edge, and live as soon as the pointer is over the tab.
func closeIconOf(o fyne.CanvasObject) fyne.Position {
	return absoluteOf(o).Add(fyne.NewPos(o.Size().Width-8, o.Size().Height/2))
}

// windowThatCanOpen is a window with a working directory seam, which is what the
// real one has: without it the "+" has nothing to answer with.
func windowThatCanOpen(t *testing.T) *GUI {
	t.Helper()
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.opener = func(dir string) (GUIOptions, error) {
		return GUIOptions{Dir: dir, TabLabel: "in " + dir}, nil
	}
	a.sh.window.Resize(fyne.NewSize(700, 500))
	drainPosts()
	return a
}

func selectedTitle(t *testing.T, tabs *container.DocTabs) string {
	t.Helper()
	got := tabs.Selected()
	if got == nil {
		t.Fatal("the strip has nothing selected")
	}
	return got.Text
}

// TestGUITabClickSelectsTheTabClicked is the baseline the rest of the file assumes:
// a click on a tab's label brings its session forward.
func TestGUITabClickSelectsTheTabClicked(t *testing.T) {
	a := windowThatCanOpen(t)
	b := openSession(t, a, "yolo", "beta")
	c := a.sh.window.Canvas()

	test.TapCanvas(c, centerOf(stripTabButtons(t, a.sh.tabs)[1]))
	drainPosts()
	if a.sh.selected() != b {
		t.Errorf("clicking the second tab left %v in front", a.sh.selected())
	}
	// The marker comes off the tab the human arrived at, and the keyboard followed.
	if a.sh.tabs.Selected() != b.item {
		t.Error("the strip is not showing the tab that was clicked")
	}
	if c.Focused() != b.v.editor {
		t.Error("the clicked tab did not take the keyboard")
	}
}

// TestGUITabClickOnTheCloseIconRaisesABackgroundTab is the failure the strip was
// built to avoid: DocTabs draws a tab's × inside the tab button, over the right
// third of it, and shows it the moment the pointer hovers - so a click meant to
// *look at* a background session lands on that session's close icon often enough to
// matter. It used to end the conversation, or (with a run in flight) refuse and
// explain itself in a transcript that was not on screen, which looked like a dead
// tab. Now a × on a tab you are not looking at raises the tab.
func TestGUITabClickOnTheCloseIconRaisesABackgroundTab(t *testing.T) {
	a := windowThatCanOpen(t)
	b := openSession(t, a, "yolo", "beta")
	c := a.sh.window.Canvas()

	tabs := stripTabButtons(t, a.sh.tabs)
	test.MoveMouse(c, centerOf(tabs[1])) // a pointer hovers before it clicks
	drainPosts()
	a.sh.closeTabFromStrip(a.sh.tabs.Items[1])
	drainPosts()

	if len(a.sh.sessions) != 2 {
		t.Fatalf("%d sessions left: a click on a background tab ended one", len(a.sh.sessions))
	}
	if a.sh.selected() != b {
		t.Error("the click neither raised the tab nor left the front tab alone")
	}
	if got := labels(a.sh.tabs.Items); len(got) != 2 {
		t.Errorf("strip = %v, want both tabs still standing", got)
	}
	// The same press on the tab now in front is the deliberate close it always was.
	a.sh.closeTabFromStrip(b.item)
	drainPosts()
	if len(a.sh.sessions) != 1 {
		t.Errorf("%d sessions left, want the front tab's × to close it", len(a.sh.sessions))
	}
}

// TestGUICloseOfAWorkingSessionSaysSoWhereItCanBeRead: the two-press guard is only
// honest if the note that refuses the first press is on screen. It is a transcript
// note, so the press that arms it has to bring the transcript with it.
func TestGUICloseOfAWorkingSessionSaysSoWhereItCanBeRead(t *testing.T) {
	a := windowThatCanOpen(t)
	busy := openWithOptions(t, a, GUIOptions{
		TabLabel: "beta", Jobs: &busyJobs{live: 1},
	})
	c := a.sh.window.Canvas()
	tabs := stripTabButtons(t, a.sh.tabs)
	test.MoveMouse(c, centerOf(tabs[1]))
	a.sh.closeTabFromStrip(busy.item)
	drainPosts()
	if a.sh.selected() != busy {
		t.Fatal("the working session's tab was not raised, so its refusal is invisible")
	}
	// Now in front, the first press arms and the second closes.
	a.sh.closeTabFromStrip(busy.item)
	drainPosts()
	if len(a.sh.sessions) != 2 {
		t.Errorf("%d sessions left, want an armed first press to close nothing", len(a.sh.sessions))
	}
	a.sh.closeTabFromStrip(busy.item)
	drainPosts()
	if len(a.sh.sessions) != 1 {
		t.Errorf("%d sessions left, want the second press to close it", len(a.sh.sessions))
	}
}

// TestGUIPlusOpensANewSessionBesideAnotherPane is the other half of the report. One
// slot held every pane, and the way to keep it to one was to ignore the second
// request: with the settings editor open, the "+" raised the settings editor and
// returned nothing at all. Each kind of pane is registered on its own now, so the
// "+" answers the question it was pressed for whatever else is open.
func TestGUIPlusOpensANewSessionBesideAnotherPane(t *testing.T) {
	a := windowThatCanOpen(t)
	a.sh.settingsEdits = newFakeSettings()
	a.sh.settingsForm = settingsTestForm()
	a.sh.resolveProject = func(path string) string { return path }
	a.sh.openSettings()
	drainPosts()
	if got := selectedTitle(t, a.sh.tabs); got != "settings" {
		t.Fatalf("Session ▸ Settings opened %q", got)
	}

	c := a.sh.window.Canvas()
	test.TapCanvas(c, centerOf(stripPlus(t, a.sh.tabs)))
	drainPosts()
	if got := selectedTitle(t, a.sh.tabs); got != "new session" {
		t.Errorf("the + showed %q, want the new-session form beside the settings editor", got)
	}
	if a.sh.picker == nil || a.sh.picker.kind != newSessionKind {
		t.Error("the + did not register the form it opened")
	}
	// The settings pane is still there: a door opening must not close another.
	if a.sh.pane(settingsKind) == nil {
		t.Error("opening the + closed the settings pane")
	}
	if got := labels(a.sh.tabs.Items); !slices.Contains(got, "settings") {
		t.Errorf("strip = %v, want the settings tab kept", got)
	}
}

// TestGUISameDoorTwiceRaisesItsOwnTab keeps the rule the one slot was really for -
// never two copies of one form - now that the slot no longer decides it.
func TestGUISameDoorTwiceRaisesItsOwnTab(t *testing.T) {
	a := windowThatCanOpen(t)
	a.sh.setup = func(SetupProvider) error { return nil }
	before := len(a.sh.tabs.Items)

	a.sh.openSetup()
	a.sh.openSetup()
	drainPosts()
	if len(a.sh.tabs.Items) != before+1 {
		t.Fatalf("strip = %v, want one wizard tab", labels(a.sh.tabs.Items))
	}
	if a.sh.pane(setupKind) == nil {
		t.Fatal("the wizard is not registered")
	}

	// The "+" twice: one form, and the half-typed directory survives the second
	// press, because raising the open form is not the same as rebuilding it.
	c := a.sh.window.Canvas()
	test.TapCanvas(c, centerOf(stripPlus(t, a.sh.tabs)))
	drainPosts()
	first := a.sh.pane(newSessionKind)
	if first == nil {
		t.Fatal("the + opened no form")
	}
	findEntry(t, first.item.Content).SetText("/tmp/kept")
	test.TapCanvas(c, centerOf(stripPlus(t, a.sh.tabs)))
	drainPosts()
	if a.sh.pane(newSessionKind) != first {
		t.Error("a second press of the + replaced the form already open")
	}
	if got := findEntry(t, first.item.Content).Text; got != "/tmp/kept" {
		t.Errorf("the form reads %q, want the directory typed into it", got)
	}
	if got := labels(a.sh.tabs.Items); len(got) != before+2 {
		t.Errorf("strip = %v, want the wizard and one new-session form", got)
	}
}

// TestGUIEveryPaneTabClosesItsOwnPane is the hazard a registry has to answer for:
// a pane tab that nothing points at cannot be released, and its in-flight read keeps
// painting a tab nobody can close. Every pane in the strip resolves from its tab.
func TestGUIEveryPaneTabClosesItsOwnPane(t *testing.T) {
	a := windowThatCanOpen(t)
	a.sh.setup = func(SetupProvider) error { return nil }
	a.sh.settingsEdits = newFakeSettings()
	a.sh.settingsForm = settingsTestForm()
	a.sh.resolveProject = func(path string) string { return path }
	a.sh.candidates = func() []SessionSummary { return candidateRows(2) }
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		return []GUIOptions{{Cfg: newConfig("yolo"), TabLabel: id, SessionID: id}}, nil
	}
	a.sh.openSettings()
	a.sh.openSetup()
	a.sh.reopenPicker()
	a.sh.openGuide("gui")
	drainPosts()
	want := len(a.sh.tabs.Items)
	if want != 1+4 {
		t.Fatalf("strip = %v, want the session plus four panes", labels(a.sh.tabs.Items))
	}

	for len(a.sh.tabs.Items) > 1 {
		item := a.sh.tabs.Items[len(a.sh.tabs.Items)-1]
		pane := a.sh.paneOf(item)
		if pane == nil {
			t.Fatalf("the strip holds a tab nothing can close: %v", labels(a.sh.tabs.Items))
		}
		a.sh.closeTabFromStrip(item)
		drainPosts()
		if a.sh.pane(pane.kind) != nil {
			t.Errorf("closing %q left it registered", pane.kind)
		}
	}
	if len(a.sh.sessions) != 1 {
		t.Errorf("%d sessions left, want the panes to have taken none with them", len(a.sh.sessions))
	}
	if a.sh.picker != nil || a.sh.helpPane != nil {
		t.Error("a convenience pointer outlived its pane")
	}
	if got := labels(a.sh.tabs.Items); len(got) != 1 {
		t.Errorf("strip = %v, want the session alone", got)
	}
}

// TestGUITabClicksHoldTheirInvariants walks the strip the way a human does -
// clicking, opening panes, closing them - and checks after every press that what the
// strip holds and what the shell believes are still the same window.
func TestGUITabClicksHoldTheirInvariants(t *testing.T) {
	a := windowThatCanOpen(t)
	a.sh.setup = func(SetupProvider) error { return nil }
	a.sh.candidates = func() []SessionSummary { return candidateRows(2) }
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		return []GUIOptions{{Cfg: newConfig("yolo"), TabLabel: id, SessionID: id}}, nil
	}
	openSession(t, a, "yolo", "beta")
	c := a.sh.window.Canvas()

	check := func(where string) {
		t.Helper()
		for _, g := range a.sh.sessions {
			if g.item == nil || slices.Index(a.sh.tabs.Items, g.item) < 0 {
				t.Fatalf("%s: a session has no tab (strip %v)", where, labels(a.sh.tabs.Items))
			}
		}
		for _, p := range a.sh.panes {
			if slices.Index(a.sh.tabs.Items, p.item) < 0 {
				t.Fatalf("%s: the %q pane is registered without a tab", where, p.kind)
			}
			if a.sh.paneOf(p.item) != p {
				t.Fatalf("%s: two panes answer to the same tab", where)
			}
		}
		if sel := a.sh.tabs.Selected(); sel != nil {
			if g := a.sh.sessionOf(sel); g == nil && a.sh.paneOf(sel) == nil {
				t.Fatalf("%s: the front tab %q is neither a session nor a pane", where, sel.Text)
			}
		}
	}

	presses := []func(){
		func() { test.TapCanvas(c, centerOf(stripPlus(t, a.sh.tabs))) },
		func() { a.sh.openGuide("gui") },
		func() { a.sh.reopenPicker() },
		func() { a.sh.openSetup() },
		func() {
			// The rightmost tab a pointer can actually reach: a strip wider than
			// the window scrolls, and a tab outside the viewport is not on screen.
			for i := len(stripTabButtons(t, a.sh.tabs)) - 1; i >= 0; i-- {
				at := centerOf(stripTabButtons(t, a.sh.tabs)[i])
				if !insideStrip(a.sh.tabs, at) {
					continue
				}
				test.TapCanvas(c, at)
				return
			}
		},
		func() {
			items := a.sh.tabs.Items
			if len(items) > 1 {
				a.sh.closeTabFromStrip(items[len(items)-1])
			}
		},
	}
	for i, press := range presses {
		press()
		drainPosts()
		check(fmt.Sprintf("press %d", i))
		if len(a.sh.sessions) == 0 {
			t.Fatalf("step %d left the window with no session at all", i)
		}
	}
}

// insideStrip reports whether a point is over the scrolling part of the tab bar -
// the only part of a tab a pointer can press.
func insideStrip(tabs *container.DocTabs, at fyne.Position) bool {
	for _, o := range test.WidgetRenderer(tabs).Objects()[0].(*fyne.Container).Objects {
		if sc, ok := o.(*container.Scroll); ok {
			p := absoluteOf(sc)
			sz := sc.Size()
			return at.X >= p.X && at.X <= p.X+sz.Width && at.Y >= p.Y && at.Y <= p.Y+sz.Height
		}
	}
	return false
}

// heldStore is a Displayed that answers no write until the test lets it: the shape of
// a store waiting on the write lock, which session.Open lets last up to thirty seconds
// (busy_timeout) because the file is shared with every other mini process.
type heldStore struct {
	mu      sync.Mutex
	entered chan string
	leave   chan struct{}
}

func (h *heldStore) SetShownOrder(id string, order int) error {
	h.entered <- id
	<-h.leave
	h.mu.Lock()
	defer h.mu.Unlock()
	return nil
}

// mustReturn is the assertion the tab bar needed: this call has to finish now, while
// something else is parked in the store. A canvas thread that waits on the store is a
// window that stops answering clicks, and the stall looks exactly like a dead button.
func mustReturn(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Errorf("%s waited on the store, so the window could not answer the mouse", what)
	}
}

// TestGUIPaintPathNeverAsksTheStore holds the store open and repaints what a
// streaming turn repaints: the footer, whose live-job count used to be a query on
// every flush. The count comes from the last read the tick did off the canvas.
func TestGUIPaintPathNeverAsksTheStore(t *testing.T) {
	a := windowThatCanOpen(t)
	b := openSession(t, a, "yolo", "beta")
	// Only a session with an id has a place to remember, so the write has
	// something to write.
	a.sessionID, b.sessionID = "sess-alpha", "sess-beta"
	held := &heldStore{entered: make(chan string, 8), leave: make(chan struct{})}
	a.sh.display = held
	a.sh.recordDisplayed()

	mustReturn(t, "the tab order write", func() { a.sh.recordDisplayed() })
	select {
	case <-held.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the tab order never reached the store, so the write was not just deferred")
	}

	// The store is held by the writer now. Painting the footer is the streaming
	// path's every-80ms work, and the strip is what the human is reaching for.
	jobs := &heldJobs{entered: make(chan struct{}, 8), leave: held.leave}
	a.jobs, b.jobs = jobs, jobs
	mustReturn(t, "the footer", func() { a.v.refreshStatus(); b.v.refreshStatus() })
	mustReturn(t, "the tab labels", func() { a.refreshLabel(a.liveJobs()); b.refreshLabel(b.liveJobs()) })
	mustReturn(t, "a tab click", func() { a.sh.selectTab(b) })
	// The literal case the report named: a turn streaming thought, which flushes
	// the live area and the footer inside it a dozen times a second.
	mustReturn(t, "a streaming flush", func() {
		a.Reasoning("still thinking, and the strip still answers\n")
		drainPosts()
	})

	close(held.leave)
	a.sh.flushDisplayed()
	if got := b.v.status.Text; got == "" {
		t.Error("the footer painted nothing")
	}
}

// heldJobs is a registry that blocks whoever queries it.
type heldJobs struct {
	entered chan struct{}
	leave   chan struct{}
}

func (h *heldJobs) JobCard(string) (JobCard, bool) {
	h.entered <- struct{}{}
	<-h.leave
	return JobCard{}, false
}

func (h *heldJobs) LiveJobs() (int, error) {
	h.entered <- struct{}{}
	<-h.leave
	return 0, nil
}

// TestGUITickReadsOffTheCanvas is the same hazard from the other side: the per-second
// tick reads a job row per card and the tail of every live log, and it must do that
// somewhere other than the thread that answers the mouse.
func TestGUITickReadsOffTheCanvas(t *testing.T) {
	a := windowThatCanOpen(t)
	held := &heldStore{entered: make(chan string, 8), leave: make(chan struct{})}
	a.sh.display = held
	jobs := &heldJobs{entered: make(chan struct{}, 8), leave: held.leave}
	a.jobs = jobs
	a.v.appendBlock(block{kind: "tool", tcid: "c1", job: "j1", state: "running",
		transcript: []string{"job j1 is still running"}})
	// The live card is itself the reason to tick: the ask list is built on the
	// canvas from what the transcript is tracking, with no read to answer first.
	a.sh.tick()
	select {
	case <-jobs.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the tick never asked the registry, so it was not watching the card")
	}
	// The store is held by the tick's read. The window is still the window.
	mustReturn(t, "a second tick", func() { a.sh.tick() })
	mustReturn(t, "a tab click", func() { a.sh.selectTab(a) })
	close(held.leave)
	settle()
}
