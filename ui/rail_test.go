package ui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/VictorLowther/mini/model"
)

// The rail and its two dividers are promises about geometry and about honesty when
// there is nothing to show, so they are tested as geometry and as text: what the
// clamps do to real sizes, and what a region says when it is empty.

// railDivider builds the same assembly the shell builds, at a size a test can name.
func railDivider() (*container.Split, *fyne.Container, *rail) {
	r := newRail(&shell{})
	split := container.NewHSplit(container.NewVBox(), nil)
	side := container.New(&railSide{split: split}, r.content())
	split.Trailing = side
	split.SetOffset(defaultSplitOffset)
	return split, side, r
}

// TestInputOpensAtThreeLines is the promise behind inputMinLines, checked as
// pixels: the entry's height is at least three lines of this theme's text, and the
// divider that decides it is the one nobody has touched.
func TestInputOpensAtThreeLines(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	v := a.v
	if v.inputSplit == nil {
		t.Fatal("the session view has no input divider")
	}
	if got := v.inputSplit.Offset; got != defaultSplitOffset {
		t.Errorf("an untouched input divider sits at %.2f; 1.0 is what leaves the entry at its minimum", got)
	}
	want := float32(inputMinLines) * railLineHeight()
	if got := v.editor.Size().Height; got < want {
		t.Errorf("the input opened %.0f tall, want at least %.0f (%d lines)", got, want, inputMinLines)
	}
}

// TestInputCannotBeDraggedBelowThreeLines states the same floor from the other
// side: dragging the divider at the input is what grows it, and dragging it the
// other way stops rather than eating the conversation.
func TestInputCannotBeDraggedBelowThreeLines(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	v := a.v
	v.inputSplit.SetOffset(0)
	v.inputSplit.Resize(v.inputSplit.Size())
	want := float32(inputMinLines) * railLineHeight()
	if got := v.editor.Size().Height; got < want {
		t.Errorf("offset 0 squeezed the input to %.0f tall; the floor is %.0f", got, want)
	}
	// And dragging it the other way grows the entry itself, not the empty space
	// under it. This is the assertion that a weaker one missed: a VBox resizes every
	// child to its own MinSize and discards the slack, so the region was growing
	// while the entry stayed three lines tall - which looks, on screen, like the
	// input sliding upward instead of resizing.
	// Back to the untouched position before measuring growth: offset 0 above left
	// the entry occupying most of the window, which is a splitter behaving normally
	// (the clamp floors each side at its own minimum; it does not cap the other).
	v.inputSplit.SetOffset(defaultSplitOffset)
	v.inputSplit.Resize(fyne.NewSize(v.inputSplit.Size().Width+2, v.inputSplit.Size().Height))
	before := v.editor.Size().Height
	v.inputSplit.SetOffset(0.8)
	v.inputSplit.Resize(fyne.NewSize(v.inputSplit.Size().Width+1, v.inputSplit.Size().Height))
	grown := v.editor.Size().Height
	if grown < before+50 {
		t.Errorf("dragging the divider left the entry %.0f tall (was %.0f); the entry must absorb the slack",
			grown, before)
	}
	if v.row.Size().Height != grown {
		t.Errorf("the input region is %.0f tall but the entry is %.0f: the difference is dead space",
			v.row.Size().Height, grown)
	}
}

// TestRailCapKeepsTheConversationReadable is the 80-column floor. It is enforced by
// clamping the divider at layout time (railCap) rather than by claiming a minimum,
// because a minimum on this side would become the window's minimum and the driver
// would grow the OS window to meet it - the effect panelScroll exists to avoid.
func TestRailCapKeepsTheConversationReadable(t *testing.T) {
	split, side, _ := railDivider()
	split.Resize(fyne.NewSize(1200, 700))
	floor := eightyColumns()

	// Drag the rail as wide as it will go. A drag sets the offset, the split then
	// resizes the rail to match, and that resize is what runs the cap - so asking
	// for offset 0 must end at the clamp rather than at a vanished transcript.
	_ = side
	split.SetOffset(0)

	if got := split.Leading.Size().Width; got < floor {
		t.Errorf("rail dragged wide left the conversation %.0f wide, want at least %.0f", got, floor)
	}
	if got := split.Trailing.Size().Width; got > 1200-floor {
		t.Errorf("the rail grew to %.0f, past what an %.0f-column transcript leaves", got, floor)
	}
	if split.Offset == 0 {
		t.Error("the cap did not move the divider back off a zero-width transcript")
	}

	// A window narrower than the floor plus the rail must still work: the cap asks
	// for what exists rather than for what it would like, so nothing collapses.
	split.Resize(fyne.NewSize(420, 500))
	if got := split.Leading.Size().Width; got <= 0 {
		t.Errorf("a narrow window collapsed the conversation to %.0f wide", got)
	}
}

// railLister is a registry that can answer the rail's question. It is separate from
// stubJobs on purpose: the per-card and per-set questions are different
// capabilities, and a stub that answers both would hide a front end that only asks
// one of them.
type railLister struct{ cards []JobCard }

func (r railLister) JobCard(id string) (JobCard, bool) {
	for _, c := range r.cards {
		if c.ID == id {
			return c, true
		}
	}
	return JobCard{ID: id}, false
}
func (r railLister) LiveJobs() (int, error) {
	n := 0
	for _, c := range r.cards {
		if c.Running {
			n++
		}
	}
	return n, nil
}
func (r railLister) JobCards() []JobCard { return r.cards }

// TestRailNamesWhyARegionIsEmpty: the rail never hides itself, so an empty region is
// a state a human sees every session and each one has to say which it is. "Nothing
// is running" and "I cannot ask" are different facts and neither is a blank box.
func TestRailNamesWhyARegionIsEmpty(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.rail = newRail(a.sh)
	a.sh.rail.refresh()
	// A test GUI has no registry attached, so the honest answer is that it cannot
	// ask - which must not be dressed up as "nothing is running".
	text := transcriptText(a.sh.rail.content())
	for _, want := range []string{"cannot say what is running", "No map yet", "No skills installed"} {
		if !strings.Contains(text, want) {
			t.Errorf("the rail did not say %q; it said:\n%s", want, text)
		}
	}
	// A window with no registry attached must say that, not claim nothing runs.
	b := newTestWindow(t, "yolo", "beta")
	b.jobs = nil
	b.refreshLiveJobs()
	r := newRail(b.sh)
	if got, _ := r.jobLines(b); !strings.Contains(transcriptText(got), "cannot say what is running") {
		t.Errorf("without a registry the rail claimed: %q", transcriptText(got))
	}
	// With one attached and empty, it says the honest thing instead.
	c := newTestWindow(t, "yolo", "gamma")
	c.jobs = railLister{}
	c.refreshLiveJobs()
	if got, _ := newRail(c.sh).jobLines(c); !strings.Contains(transcriptText(got), "Nothing is running") {
		t.Errorf("with an empty registry the rail claimed: %q", transcriptText(got))
	}
	// A running job appears; a finished-but-unreported one appears; a delivered
	// one retires behind a count, so the region shows the present, not the session's
	// whole history.
	c.jobs = railLister{cards: []JobCard{
		{ID: "aa", Running: true, Label: "build", Elapsed: seconds(42)},
		{ID: "bb", State: "completed", Notified: true, Label: "test"},
		{ID: "cc", State: "completed", Label: "old"},
	}}
	c.refreshLiveJobs()
	shown := transcriptText(mustObj(newRail(c.sh).jobLines(c)))
	for _, want := range []string{"build", "test", "1 finished earlier"} {
		if !strings.Contains(shown, want) {
			t.Errorf("job rail missing %q, showed:\n%s", want, shown)
		}
	}
	if strings.Contains(shown, "old") {
		t.Errorf("a delivered job stayed in the rail:\n%s", shown)
	}
}

// TestRailRefreshIgnoresAnUnchangedSecond reads the discipline that lets the tick
// call this once a second: a session that has not moved does not rebuild.
func TestRailRefreshIgnoresAnUnchangedSecond(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.rail = newRail(a.sh)
	a.sh.rail.refresh()
	first := a.sh.rail.last
	a.sh.rail.refresh()
	if a.sh.rail.last != first {
		t.Error("an idle second produced different rail content")
	}
}

func TestDividerRatioRoundTrip(t *testing.T) {
	s := newMemSettings()
	if _, chosen := loadRatio(s, settingRailOffset); chosen {
		t.Error("a fresh store reports a divider the human chose")
	}
	if r, _ := loadRatio(s, settingRailOffset); r != defaultSplitOffset {
		t.Errorf("an unset divider reads %.2f, want the trailing-at-minimum default", r)
	}
	// A position nobody dragged is not a preference, so it must not be written:
	// pinning it now would freeze this version's opening layout in place forever
	// (the rule saveWindowSize already applies to the window).
	saveRatio(s, settingRailOffset, defaultSplitOffset)
	if _, stored := s.rows[settingRailOffset]; stored {
		t.Error("an untouched default was stored as a preference")
	}
	saveRatio(s, settingInputOffset, 0.75)
	if got, chosen := loadRatio(s, settingInputOffset); !chosen || got != 0.75 {
		t.Errorf("a dragged divider read back %.4f (chosen=%v), want 0.75", got, chosen)
	}
	// Out of range is a corrupted row, not an extreme preference.
	for _, junk := range []string{"3", "-1", "nan-ish"} {
		bad := newMemSettings(settingRailOffset, junk)
		if r, chosen := loadRatio(bad, settingRailOffset); chosen || r != defaultSplitOffset {
			t.Errorf("stored %q read back %.2f (chosen=%v); nonsense must fall back", junk, r, chosen)
		}
	}
}

// seconds is a duration spelled the way the tests around it spell time.
func seconds(n int) time.Duration { return time.Duration(n) * time.Second }

// mustObj unwraps the object a rail renderer returns alongside its key.
func mustObj(o fyne.CanvasObject, _ string) fyne.CanvasObject { return o }

// TestNarrowWindowKeepsTheChosenRatio is the other half of the floor: when the
// window cannot afford eighty columns and a rail, the divider must stay exactly
// where the human put it rather than snapping to the rail's minimum, which is what
// a naive clamp computes (floor of 1.0) and what reads as the layout being
// forgotten.
func TestNarrowWindowKeepsTheChosenRatio(t *testing.T) {
	split, side, _ := railDivider()
	split.Resize(fyne.NewSize(600, 700))
	split.SetOffset(0.6)
	side.Resize(fyne.NewSize(240, 700))
	if got := split.Offset; got != 0.6 {
		t.Errorf("a 600-wide window moved the divider from 0.600 to %.3f", got)
	}
}

// TestRailContentNeverMovesTheDivider is the bug where populating the rail widened
// it and then grew the window: a body whose MinSize is as wide as its text became
// the rail's minimum, the split's minimum, and so the window's, and glfw grows an OS
// window to meet a minimum it cannot fit.
//
// The body here is deliberately the transcript's unwrapped monoRT rather than the
// rail's own railMono: rail text is truncated, which caps its minimum on its own, so
// only an unbounded widget proves the rail's side is what refuses to inherit - which
// is what makes the guarantee hold for whatever section is added next.
func TestRailContentNeverMovesTheDivider(t *testing.T) {
	split, side, _ := railDivider()
	split.Resize(fyne.NewSize(1200, 700))
	split.SetOffset(0.7)
	before := split.Trailing.Size().Width

	long := "active survey nine peer harnesses for the progress tool and land on a map"
	long += " instead of a list, then reconcile it against one window and one scroll column"
	wide := monoRT([]string{long, long, long})
	if got := wide.MinSize().Width; got < 1200 {
		t.Fatalf("sample is only %.0f wide; this test needs a body wider than the split", got)
	}
	body := container.NewVScroll(wide)
	body.SetMinSize(fyne.NewSize(0, float32(railLedgerRows)*railLineHeight()))
	side.Objects[0] = body
	side.Resize(fyne.NewSize(before, 700))

	if got := split.Trailing.Size().Width; got != before {
		t.Errorf("populating the rail moved the divider: %.0f -> %.0f", before, got)
	}
	if got := split.MinSize().Width; got > 1000 {
		t.Errorf("the rail's content pushed the split's minimum to %.0f; the window would grow to meet it", got)
	}
}

// TestRailPopulatesOnAttachWithoutATick: a reopened window has to show the map and
// the skills on its first frame. Both read the loop in memory, so a single refresh
// at attach is enough, and waiting for the tick instead produced a rail that looked
// like it had failed to load for a second after every restart.
func TestRailPopulatesOnAttachWithoutATick(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	b := openSession(t, a, "yolo", "beta")
	// No tick has run since b attached, and selection is what the rail follows.
	if b.label() == "" {
		t.Fatal("test setup gave the second session no label")
	}
	if a.sh.rail.last == "" {
		t.Error("the rail said nothing after attaching a session; it refreshes at attach now")
	}
	if got := transcriptText(a.sh.rail.content()); strings.Contains(got, "No session is open") {
		t.Errorf("the rail still claims no session is open after one attached:\n%s", got)
	}
}

// TestRailJobSectionUpdatesWithoutATick covers the other half: the job list comes
// from the store, so it arrives off-thread and the rail must repaint when it lands,
// rather than waiting for the next second.
func TestRailJobSectionUpdatesWithoutATick(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.jobs = railLister{cards: []JobCard{{ID: "aa", Running: true, Label: "make -j8"}}}
	a.refreshLiveJobsSoon()
	// The read is off the canvas by design, so the assertion waits for the rail to
	// catch up rather than sleeping: a rail that only fills in on the next tick is
	// the bug this guards, and the fix is asynchronous either way.
	waitFor(t, "the rail to show the running job", func() bool {
		return strings.Contains(transcriptText(a.sh.rail.content()), "make -j8")
	})
	got := transcriptText(a.sh.rail.content())
	if !strings.Contains(got, "make -j8") {
		t.Errorf("the rail did not show the running job after its read landed:\n%s", got)
	}
}

// Subagents no longer arrive as tabs. They are sessions in the window, so their
// transcript is still live, but the strip holds only top-level conversations
// until the Agents tree is clicked.
func TestSubagentAttachesWithoutATab(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sessionID = "top-1"
	child := openWithOptions(t, a, GUIOptions{
		SessionID: "child-1", ParentID: "top-1", Kind: "subagent", TabLabel: "survey",
	})
	if child.shown || slices.Contains(a.sh.tabs.Items, child.item) {
		t.Fatal("a new subagent took a tab")
	}
	if !slices.Contains(a.sh.sessions, child) {
		t.Fatal("the subagent is not in the window, so the Agents tree cannot see it")
	}
	root, kids := a.sh.agentTree()
	if root != a || len(kids) != 1 || kids[0].gui != child {
		t.Fatalf("agents tree = root %v, children %v", root.label(), len(kids))
	}

	// The tree toggles tab membership, not the session.
	a.sh.toggleAgentTab(child)
	if !child.shown || !slices.Contains(a.sh.tabs.Items, child.item) {
		t.Fatal("clicking the child did not show its transcript")
	}
	if a.sh.tabs.Selected() != child.item {
		t.Error("showing a child did not select its transcript")
	}
	key := a.sh.rail.agentsKey()
	a.sh.selectTab(a)
	if got := a.sh.rail.agentsKey(); got != key {
		t.Errorf("clicking away from the child changed the Agents tree:\n%s\n%s", key, got)
	}
	a.sh.toggleAgentTab(child)
	if child.shown || slices.Contains(a.sh.tabs.Items, child.item) {
		t.Fatal("clicking the child again did not hide its transcript")
	}
	if !slices.Contains(a.sh.sessions, child) {
		t.Fatal("hiding the child removed the session instead of only its tab")
	}
}

// The Agents tree is keyed on the top-level session, so selecting a child and
// going back leaves it byte-identical even when the other three sections move.
func TestAgentsTreeIsStableAcrossSelection(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sessionID = "top-2"
	child := openWithOptions(t, a, GUIOptions{
		SessionID: "child-2", ParentID: "top-2", Kind: "subagent", TabLabel: "worker",
	})
	a.sh.toggleAgentTab(child)
	a.sh.rail.refresh()
	before := transcriptText(a.sh.rail.agents.card)
	last := a.sh.rail.lastAgents
	a.sh.selectTab(child)
	a.sh.rail.refresh()
	if got := a.sh.rail.lastAgents; got != last {
		t.Errorf("the Agents section was rebuilt when the child was selected")
	}
	if got := transcriptText(a.sh.rail.agents.card); got != before {
		t.Errorf("the Agents tree changed when the child was selected:\n%s\n%s", before, got)
	}
}

// Background jobs is about commands the human or model backgrounded. A
// subagent has its own place in the tree now and must not appear twice.
func TestRailJobSectionOmitsSubagents(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.jobs = railLister{cards: []JobCard{
		{ID: "j1", Running: true, Label: "build", Kind: "bash"},
		{ID: "j2", Running: true, Label: "survey", Kind: "subagent", Steps: 4, Tokens: 100},
	}}
	a.refreshLiveJobs()
	got := transcriptText(mustObj(a.sh.rail.jobLines(a)))
	if !strings.Contains(got, "build") {
		t.Errorf("the command is missing: %q", got)
	}
	if strings.Contains(got, "survey") {
		t.Errorf("a subagent stayed in Background jobs: %q", got)
	}
	if !strings.Contains(got, "under Agents") {
		t.Errorf("the rail did not say where subagents went: %q", got)
	}
}

// The three section dividers exist, start at usable shares, and remember where
// the human put them without storing shares nobody chose.
// Every rail section gives its spare height to its body. The Agents tree used
// to sit at its own minimum while its divider moved, because the old VBox kept
// the slack for itself; the same flaw applied to all four panels.
func TestRailSectionBodiesFillTheirSpace(t *testing.T) {
	test.NewApp()
	r := newRail(&shell{settings: newMemSettings()})
	for name, card := range map[string]*widget.Card{
		"Agents":          r.agents.card,
		"Background jobs": r.jobs.card,
		"Map":             r.ledger.card,
		"Skills read":     r.skills.card,
	} {
		border, ok := card.Content.(*fyne.Container)
		if !ok || len(border.Objects) != 2 {
			t.Fatalf("%s section is not a Border layout with one body", name)
		}
		body := border.Objects[0]
		w := test.NewWindow(card)
		w.Resize(fyne.NewSize(240, 300))
		if body.Size().Height <= body.MinSize().Height {
			t.Errorf("%s body stayed at %.0f (its minimum); the section was resized to %.0f",
				name, body.Size().Height, card.Content.Size().Height)
		}
		if got, want := body.Position().Y+body.Size().Height, card.Content.Size().Height; got > want {
			t.Errorf("%s body ends at y=%.0f, past its content's %.0f", name, got, want)
		}
		w.Close()
	}
}

func TestRailSectionsResizeAndRemember(t *testing.T) {
	s := newMemSettings()
	r := newRail(&shell{settings: s})
	content := r.content()
	split, ok := content.(*container.Split)
	if !ok {
		t.Fatalf("rail content is %T, want a vertical split", content)
	}
	if len(r.sectionSplits) != 3 {
		t.Fatalf("the rail has %d section dividers, want 3", len(r.sectionSplits))
	}
	if got := r.sectionSplits[0].Offset; got != 0.25 {
		t.Errorf("an untouched Agents divider is at %.2f, want 0.25", got)
	}
	r.sectionSplits[0].SetOffset(0.4)
	r.sectionSplits[1].SetOffset(0.5)
	r.sectionSplits[2].SetOffset(0.7)
	r.saveSectionOffsets()
	if got := railSectionRatio(s, settingRailAgentsOffset, 0.25); got != 0.4 {
		t.Errorf("the Agents divider read back %.2f, want 0.4", got)
	}
	if got := railSectionRatio(s, settingRailMapOffset, 0.5); got != 0.7 {
		t.Errorf("the Map divider read back %.2f, want 0.7", got)
	}
	_ = split
}

// A hidden child cannot be left with a question on an invisible surface. Its
// first prompt brings the tab back, so the Agents tree hides transcripts, never
// the human's chance to answer.
func TestHiddenChildsPromptShowsItsTab(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sessionID = "top-3"
	child := openWithOptions(t, a, GUIOptions{
		SessionID: "child-3", ParentID: "top-3", Kind: "subagent", TabLabel: "helper",
	})
	if child.shown {
		t.Fatal("precondition: the child started hidden")
	}
	asked := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer close(asked)
		_, _ = child.Ask(ctx, Question{Kind: AskConfirm, Title: "run this?"})
	}()
	waitFor(t, "the hidden child's tab to appear", func() bool { return child.shown })
	if a.sh.tabs.Selected() != child.item {
		t.Error("the prompt did not select the child's transcript")
	}
	cancel()
	<-asked
}

// The top-level agent is a row in the tree, not just the invisible parent of
// the child rows. Clicking it returns to the top-level transcript and clears
// the helpers' tabs, without ever taking the top-level tab away.
func TestAgentsTreeShowsRootAndItsClickClosesChildren(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sessionID = "top-4"
	one := openWithOptions(t, a, GUIOptions{
		SessionID: "child-4a", ParentID: "top-4", Kind: "subagent", TabLabel: "first",
	})
	two := openWithOptions(t, a, GUIOptions{
		SessionID: "child-4b", ParentID: "top-4", Kind: "subagent", TabLabel: "second",
	})
	tree := a.sh.rail.agentsTree
	if tree.Root != agentsRootID {
		t.Fatalf("tree root is %q, want %q", tree.Root, agentsRootID)
	}
	if got := tree.ChildUIDs(tree.Root); len(got) != 2 {
		t.Fatalf("tree children = %v, want both subagents", got)
	}
	if got := tree.ChildUIDs(""); len(got) != 0 {
		t.Errorf("the tree has phantom nodes outside its root: %v", got)
	}

	a.sh.showAgentTab(one)
	a.sh.showAgentTab(two)
	if !a.shown || !one.shown || !two.shown {
		t.Fatal("precondition: three tabs in the strip")
	}
	tree.OnSelected(agentsRootID)
	if !a.shown || !slices.Contains(a.sh.tabs.Items, a.item) {
		t.Error("clicking the root closed the top-level transcript")
	}
	if one.shown || two.shown {
		t.Error("clicking the root left subagent tabs open")
	}
	if a.sh.tabs.Selected() != a.item {
		t.Error("clicking the root did not select the top-level transcript")
	}
	for _, child := range []*GUI{one, two} {
		if !slices.Contains(a.sh.sessions, child) {
			t.Error("clicking the root removed a subagent session instead of hiding its tab")
		}
	}
}

// A grown Map panel gives its spare height to the route, not to empty space
// under it. The summary stays pinned at the bottom.
func TestMapListGrowsWithThePanel(t *testing.T) {
	test.NewApp()
	doc := model.Ledger{Objective: "finish the survey",
		Items: []model.LedgerItem{{Content: "read the other checkout", Status: model.LedgerPending}}}
	body := mapBody(doc, false)
	w := test.NewWindow(body)
	defer w.Close()
	w.Resize(fyne.NewSize(240, 300))

	border, ok := body.(*fyne.Container)
	if !ok {
		t.Fatal("map body is not a border container")
	}
	var list *container.Scroll
	for _, o := range border.Objects {
		if scroll, ok := o.(*container.Scroll); ok {
			list = scroll
		}
	}
	if list == nil {
		t.Fatal("the map's live route is not a scrolling list")
	}
	if list.Size().Height <= list.MinSize().Height {
		t.Errorf("route stayed at %.0f, its minimum, in a %.0f-tall map", list.Size().Height, border.Size().Height)
	}
}

// The shared growing body is what keeps a region's live widget - the map's
// route, the skill list - from being stacked at its minimum under a VBox.
func TestRailGrowingBodyGivesTheLiveWidgetTheSlack(t *testing.T) {
	test.NewApp()
	head := widget.NewLabel("head")
	live := widget.NewLabel("live")
	body := railGrowingBody(head, nil, live)
	w := test.NewWindow(body)
	defer w.Close()
	w.Resize(fyne.NewSize(240, 300))
	if live.Size().Height <= live.MinSize().Height {
		t.Errorf("live widget stayed at %.0f, its minimum, in a %.0f-tall body",
			live.Size().Height, body.Size().Height)
	}
	if bottom := head.Position().Y + head.Size().Height; bottom > live.Position().Y {
		t.Errorf("header ends at y=%.0f over a live widget starting at y=%.0f", bottom, live.Position().Y)
	}
}

// The Agents pane is a history from the sessions table, not a list of the
// GUIs currently attached. A finished helper still gets a row, in descending
// creation order, and a live GUI only decorates the row with the same id.
func TestAgentsTreeListsStoredSubagentsNewestFirst(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sessionID = "top-5"
	a.sh.agents = func(parent string) []AgentSummary {
		return []AgentSummary{
			{ID: "child-old", Title: "old", CreatedAt: 1},
			{ID: "child-new", Title: "new", CreatedAt: 2},
			{ID: "child-oldest", Title: "oldest", CreatedAt: 0},
		}
	}
	live := openWithOptions(t, a, GUIOptions{
		SessionID: "child-old", ParentID: "top-5", Kind: "subagent", TabLabel: "old",
	})
	a.sh.refreshAgents("top-5")

	root, kids := a.sh.agentTree()
	if root != a {
		t.Fatalf("tree root is %v, want the top-level session", root.label())
	}
	want := []string{"child-new", "child-old", "child-oldest"}
	if len(kids) != len(want) {
		t.Fatalf("tree has %d rows, want %d", len(kids), len(want))
	}
	for i, id := range want {
		if kids[i].id != id {
			t.Errorf("row %d is %q, want %q", i, kids[i].id, id)
		}
	}
	if kids[0].gui != nil || kids[0].name() != "new" {
		t.Errorf("finished helper is not a history row: %+v", kids[0])
	}
	if kids[1].gui != live {
		t.Error("the live GUI did not decorate its stored row")
	}

	tree := a.sh.rail.agentsTree
	got := tree.ChildUIDs(tree.Root)
	if len(got) != len(want) {
		t.Fatalf("tree renders %d children, want %d", len(got), len(want))
	}
	for i, id := range want {
		if got[i] != id {
			t.Errorf("tree child %d is %q, want %q", i, got[i], id)
		}
	}
}

// Clicking a finished subagent's row restores its transcript for examination.
// It opens a tab and selects it, but does not start a new run on that session.
func TestAgentsTreeClickRestoresAFinishedSubagent(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sessionID = "top-6"
	a.sh.agents = func(string) []AgentSummary {
		return []AgentSummary{{ID: "child-finished", Title: "finished helper", CreatedAt: 1}}
	}
	a.sh.restorer = func(id string) ([]GUIOptions, error) {
		return []GUIOptions{{
			SessionID: id, ParentID: "top-6", Kind: "subagent", TabLabel: "finished helper",
			Resume: []model.Message{
				{"role": "user", "content": "the old task"},
				{"role": "assistant", "content": "the old answer"},
			},
		}}, nil
	}
	a.sh.refreshAgents("top-6")

	a.sh.rail.agentsTree.OnSelected("child-finished")
	var restored *GUI
	waitFor(t, "the finished subagent's transcript", func() bool {
		restored = a.sh.sessionByID("child-finished")
		return restored != nil && restored.shown && a.sh.tabs.Selected() == restored.item
	})
	if restored.loop != nil {
		t.Error("restoring for examination started a new run")
	}
	view := transcriptText(restored.v.body)
	if !strings.Contains(view, "the old task") || !strings.Contains(view, "the old answer") {
		t.Errorf("restored transcript was not replayed:\n%s", view)
	}
	if !restored.v.atBottom() {
		t.Error("restored transcript did not land on its newest row")
	}
}
