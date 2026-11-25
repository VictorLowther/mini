package ui

import (
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/help"
	"github.com/VictorLowther/mini/model"
)

func shellForTest(t *testing.T) *shell {
	t.Helper()
	cfg := newConfig("confirm")
	l := &agent.Loop{Cfg: cfg, Model: &model.Deterministic{}, Env: &env.Local{}}
	g := NewGUI(GUIOptions{Cfg: cfg, Loop: l, App: test.NewApp(), Post: newTestQueue(t).add})
	if g.sh == nil {
		t.Fatal("the fixture has no shell")
	}
	return g.sh
}

// TestGuideOffersEveryTopic is the cross-check between the two readers of one
// document: a topic in package help that never reaches the window is documentation
// only the terminal can find.
func TestGuideOffersEveryTopic(t *testing.T) {
	sh := shellForTest(t)
	names, bodies := sh.guideTopics()
	// overview + the generated keys sheet + every written section + settings.
	if want := len(help.Sections()) + 3; len(names) != want {
		t.Fatalf("the reader offers %d topics, want %d", len(names), want)
	}
	for _, n := range names {
		if strings.TrimSpace(bodies[n]) == "" {
			t.Errorf("topic %q opens on nothing", n)
		}
	}
	if len(names) != len(bodies) {
		t.Error("the chooser and the text disagree about how many topics exist")
	}
	for _, s := range help.Sections() {
		if !slices.Contains(names, s.Name) {
			t.Errorf("%s is in the guide but not in the window", s.Name)
		}
		if bodies[s.Name] != s.Body {
			t.Errorf("%s was edited on the way to the window", s.Name)
		}
	}
	// The settings reference must be the same generated text the CLI prints.
	if bodies["settings"] != config.SettingsGuide() {
		t.Error("the window's settings reference is not the one mini help settings prints")
	}
	// The shortcut sheet is generated from the live menu tree, so it has to agree
	// with it — the point of building it that way.
	keys := bodies[keysTopic]
	for _, menu := range []string{"Run", "Edit", "Session", "View", "Help"} {
		if !strings.Contains(keys, menu) {
			t.Errorf("the sheet omits the %s menu", menu)
		}
	}
	for _, want := range []string{"Mode ▸ Ask before running", "Compact now", "Cancel turn", "Using mini"} {
		if !strings.Contains(keys, want) {
			t.Errorf("the sheet omits %q:\n%s", want, keys)
		}
	}
	if !strings.Contains(keys, "Keyboard shortcuts") {
		t.Error("the sheet has no chord section")
	}
	// The chords shown have to be the chords bound. thinkingMods adds Control on
	// macOS so plain ⌘T stays free, and a sheet that dropped it would be telling
	// the reader a key that does nothing.
	wantChord := "Ctrl+T"
	if isMacOS {
		wantChord = "\u2303\u2318T"
	}
	if !strings.Contains(keys, wantChord) {
		t.Errorf("the sheet does not show the real thinking chord %q:\n%s", wantChord, keys)
	}
	if !strings.Contains(keys, "\u2325") {
		t.Error("the sheet lost the option glyph")
	}
}

// TestHelpMenuOpensOneTab is the whole point of the change: the help text lives in a
// tab the reader can size, scroll, and leave open beside the work — not in a modal
// sheet over the transcript.
func TestHelpMenuOpensOneTab(t *testing.T) {
	sh := shellForTest(t)
	before := len(sh.tabs.Items)

	m := sh.menus()
	guide := findItem(m, "Using mini…")
	shortcuts := findItem(m, "Menus and keyboard shortcuts…")
	if guide == nil || shortcuts == nil {
		t.Fatal("Help lost one of its items")
	}

	guide.Action()
	pane := sh.helpPane
	if pane == nil || pane.help == nil {
		t.Fatal("the guide did not open a tab")
	}
	if pane.item.Text != "Help" {
		t.Errorf("the tab is titled %q, want Help", pane.item.Text)
	}
	if len(sh.tabs.Items) != before+1 {
		t.Errorf("the strip grew by %d tabs, want 1", len(sh.tabs.Items)-before)
	}
	// A pane tab is not a session, and everything that reads the selection has to
	// be able to tell the difference — this is what keeps a help tab from being
	// counted as a live session or given the window title.
	if sh.sessionOf(pane.item) != nil {
		t.Error("the help tab resolved to a session")
	}
	// The invisible session's input must not keep the keyboard: focus left behind
	// in a tab that is no longer visible means typing goes somewhere the human
	// cannot see.
	sh.tabs.Select(pane.item)
	if got := sh.window.Canvas().Focused(); got != nil {
		t.Errorf("selecting the help tab left focus on %T", got)
	}

	// And nothing is floating over the window any more.
	if top := sh.window.Canvas().Overlays().Top(); top != nil {
		t.Error("help still opens as a modal popup")
	}

	// The other door must reuse the tab rather than stack a second one, and move
	// it to the topic that door promises.
	shortcuts.Action()
	if len(sh.tabs.Items) != before+1 {
		t.Errorf("the second Help item opened another tab: %d", len(sh.tabs.Items))
	}
	if sh.helpPane != pane {
		t.Error("the second Help item replaced the pane instead of moving it")
	}
	if pane.help.radio.Selected != keysTopic {
		t.Errorf("the shortcuts item left the reader on %q", pane.help.radio.Selected)
	}

	// Closing is the ordinary tab close, which clears the slot so the next Help
	// click opens a fresh one.
	sh.closeTab(pane.item)
	if sh.helpPane != nil {
		t.Error("closing the help tab left the slot occupied")
	}
	if len(sh.tabs.Items) != before {
		t.Errorf("the tab was not removed: %d vs %d", len(sh.tabs.Items), before)
	}
}

// TestGuideReaderSwapsThePane covers the one behaviour a two-pane reader has: choosing
// a topic replaces the text.
func TestGuideReaderSwapsThePane(t *testing.T) {
	sh := shellForTest(t)
	names, bodies := sh.guideTopics()
	radio, body := guideReader(names, bodies, "")
	if radio.Selected != help.OverviewName {
		t.Errorf("the reader opens on %q, want the overview", radio.Selected)
	}
	if !strings.Contains(body.Text, "local bash agent") {
		t.Errorf("the pane did not open on the overview:\n%.200s", body.Text)
	}
	if !body.Selectable || body.Wrapping != fyne.TextWrapWord {
		t.Error("the guide text is neither selectable nor wrapped, so it cannot be read or copied")
	}
	if body.TextStyle.Monospace {
		t.Error("prose opens in a monospace face")
	}
	radio.SetSelected(keysTopic)
	if !body.TextStyle.Monospace {
		t.Error("the chord sheet is not monospace, so its columns will not line up")
	}
	radio.SetSelected("modes")
	if body.TextStyle.Monospace {
		t.Error("the monospace face leaked out of the generated sheets")
	}
	for _, topic := range []string{keysTopic, "modes", "printing"} {
		radio.SetSelected(topic)
		want := strings.SplitN(strings.TrimSpace(bodies[topic]), "\n", 2)[0]
		if !strings.Contains(body.Text, want) {
			t.Errorf("choosing %s did not swap the pane", topic)
		}
		if strings.Contains(body.Text, "local bash agent") {
			t.Errorf("choosing %s left the previous topic in place", topic)
		}
	}
	// An unknown topic falls back to the first entry rather than blanking the pane.
	radio.SetSelected(names[0])
	if body.Text == "" {
		t.Error("re-selecting the overview blanked the pane")
	}
}

// TestHelpCoexistsWithThePickerSlot is why the guide has a slot of its own. A help
// tab and a settings editor are read together — the second is where you change the
// thing the first just explained — so Help must not displace, or be displaced by,
// the one-at-a-time picker pane.
func TestHelpCoexistsWithThePickerSlot(t *testing.T) {
	sh := shellForTest(t)
	pk := newPane("Picker", widget.NewLabel("rows"))
	sh.showPane(pk)
	before := len(sh.tabs.Items)

	shellItem := findItem(sh.menus(), "Using mini…")
	shellItem.Action()
	if sh.picker != pk {
		t.Error("opening the guide evicted the picker pane")
	}
	if sh.helpPane == nil {
		t.Fatal("the guide did not open")
	}
	if len(sh.tabs.Items) != before+1 {
		t.Errorf("the guide did not add a tab (%d, was %d)", len(sh.tabs.Items), before)
	}

	// And the other way round: a pane is still one-at-a-time *within its kind*
	// (showPane re-selects the one already open), which must not reach into the
	// guide's tab.
	if got := sh.showPane(pk); got != pk {
		t.Error("showPane replaced the pane it was asked to re-show")
	}
	if sh.helpPane == nil {
		t.Error("the guide was displaced by a picker being re-shown")
	}

	sh.closeTabFromStrip(sh.helpPane.item)
	if sh.helpPane != nil || sh.picker != pk {
		t.Error("closing the guide disturbed the picker")
	}
}
