package ui

// Migration coverage: every command that used to be a slash word is reachable from
// the menu bar, and the input line reaches none of them.

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
)

// menuTree is the menu bar as built for the current selection. menus() reads
// sh.selected(), so a test that wants the checkmarks of a given session has to
// select it first.
func menuTree(sh *shell) *fyne.MainMenu { return sh.menus() }

// findItem walks the menu tree for a label, descending into submenus.
func findItem(m *fyne.MainMenu, label string) *fyne.MenuItem {
	var walk func(*fyne.Menu) *fyne.MenuItem
	walk = func(menu *fyne.Menu) *fyne.MenuItem {
		for _, it := range menu.Items {
			if it.Label == label {
				return it
			}
			if it.ChildMenu != nil {
				if sub := walk(it.ChildMenu); sub != nil {
					return sub
				}
			}
		}
		return nil
	}
	for _, top := range m.Items {
		if it := walk(top); it != nil {
			return it
		}
	}
	return nil
}

// TestModeMenuDrivesTheConfig is the replacement for /y /c /u: the menu writes the
// same live Config the gate reads, so the next action is governed by the mode that
// was chosen rather than by the one the session started in.
func TestModeMenuDrivesTheConfig(t *testing.T) {
	g := newTestWindow(t, "confirm", "test-model")
	sh := g.sh
	if sh.selected() != g {
		sh.selectTab(g)
	}
	if g.cfg.Mode.Get() != "confirm" {
		t.Fatalf("fixture mode = %s", g.cfg.Mode.Get())
	}
	m := menuTree(sh)
	ask := findItem(m, "Ask before running")
	run := findItem(m, "Run without asking")
	human := findItem(m, "Type the commands yourself")
	if ask == nil || run == nil || human == nil {
		t.Fatalf("the mode menu is missing an item: %+v", m)
	}
	if !ask.Checked || run.Checked || human.Checked {
		t.Error("the checkmark does not start on the current mode")
	}
	run.Action()
	if g.cfg.Mode.Get() != "yolo" {
		t.Errorf("mode after the menu = %s, want yolo", g.cfg.Mode.Get())
	}
	if got := transcriptText(g.v.root()); !strings.Contains(got, "Mode: yolo") {
		t.Errorf("the switch was not reported to the human:\n%s", got)
	}
	// The checkmark has to move with it, because that is the whole point of
	// having it: the human's question is "what is it doing right now".
	m2 := menuTree(sh)
	if findItem(m2, "Run without asking").Checked != true ||
		findItem(m2, "Ask before running").Checked != false {
		t.Error("the menu still marks the mode the session left")
	}
	// Selecting the current mode is a no-op that says nothing, rather than a
	// re-announcement of a fact the checkmark already shows.
	before := g.cfg.Mode.Get()
	findItem(m2, "Run without asking").Action()
	if g.cfg.Mode.Get() != before || strings.Contains(transcriptText(g.v.root()), "Mode: yolo\nMode") {
		t.Error("re-selecting the current mode made noise")
	}
}

// TestEveryCommandHasAMenuPath names the old slash words and fails if any of them
// is now unreachable, or reachable from the text field.
func TestEveryCommandHasAMenuPath(t *testing.T) {
	g := newTestWindow(t, "confirm", "test-model")
	sh := g.sh
	if sh.selected() != g {
		sh.selectTab(g)
	}
	m := menuTree(sh)
	for _, want := range []string{
		"Cancel turn", "Compact now", "Quit", "Mode", "Copy",
		"Next session", "Previous session", "Pause/resume this session",
		"Export this session's trajectory", "End this session",
		"Close session", "Show thinking", "Menus and keyboard shortcuts…",
	} {
		if findItem(m, want) == nil {
			t.Errorf("no menu item %q — its slash command has nowhere to live", want)
		}
	}
	// /t's chord and the View menu's item must agree, and the sheet must show
	// what is actually bound rather than a copy of it.
	help := chordHelp(m) + "\n" + menuMap(m)
	for _, want := range []string{"Cancel", "Compact", "Show thinking", "Pause", "Export"} {
		if !strings.Contains(help, want) {
			t.Errorf("the shortcut sheet omits %q:\n%s", want, help)
		}
	}
	if !strings.Contains(help, "Mode ▸ Ask before running") {
		t.Errorf("the sheet does not reach the mode submenu:\n%s", help)
	}
}

// TestGUIInputNeverRunsACommand is the negative half of the migration: each word
// that used to be a command is now ordinary text on every input path.
func TestGUIInputNeverRunsACommand(t *testing.T) {
	c := newConfig("confirm")
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{}}
	p := newGUIForTest(t, c, l)

	for _, word := range []string{"/y", "/c", "/u", "/t", "/m", "/h", "/compact", "/pause", "/resume", "/export", "/quit"} {
		got := askG(t, p, Question{Kind: AskConfirm, Title: confirmationTitle(1, "", ""), Cfg: c})
		p.typeText(word)
		p.enter()
		ans := <-got
		if !ans.Reject || ans.Text != word {
			t.Errorf("%s produced %+v, want it delivered as the human's own text", word, ans)
		}
		if c.Mode.Get() != "confirm" {
			t.Errorf("%s changed the mode", word)
		}
	}
	// The window also must not offer the old help block anywhere.
	if strings.Contains(transcriptText(p.v.root()), "switch to yolo mode") {
		t.Error("the slash help block is still reachable from the input")
	}
}

// TestShellQuitItemStillEnds covers the quit chord's menu equivalent, which is the
// only remaining path from the ready prompt to "this run is over" besides
// End this session.
func TestEndSessionAnswersOnlyAReadyPrompt(t *testing.T) {
	c := newConfig("confirm")
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{}}
	p := newGUIForTest(t, c, l)

	// Nothing pending: the window says so rather than pretending.
	if p.finishRun() {
		t.Error("finishRun ended a run that was not waiting")
	}
	// A confirm panel is not a ready prompt, and ending the run is not what a
	// "no more commands" answer means.
	got := askG(t, p, Question{Kind: AskConfirm, Title: confirmationTitle(1, "", ""), Cfg: c})
	if p.finishRun() {
		t.Error("finishRun answered a confirmation panel")
	}
	p.typeText("")
	p.enter()
	<-got

	task := askG(t, p, Question{Kind: AskNewTask, Title: newTaskTitle, Cfg: c})
	if !p.finishRun() {
		t.Fatal("finishRun did not answer the ready prompt")
	}
	if ans := <-task; !ans.Finish {
		t.Errorf("ready prompt answered with %+v", ans)
	}
}

// TestNewSessionIsACommandNotOnlyAButton pins the item, its chord, and the sheet
// line. The strip's "+" was the only way to open a session, so this was the one
// session action with no key - and, because the sheet is generated from these
// items, also the one action the window's own list of chords could not mention.
func TestNewSessionIsACommandNotOnlyAButton(t *testing.T) {
	g := newTestWindow(t, "confirm", "test-model")
	sh := g.sh
	it := findItem(menuTree(sh), "New session\u2026")
	if it == nil {
		t.Fatal("no New session item in the menu tree")
	}
	if it.Action == nil {
		t.Fatal("the item has no action")
	}
	want := primaryGlyph() + "N"
	if got := chordText(it.Shortcut); got != want {
		t.Errorf("New session chord = %q, want %q", got, want)
	}
	sheet := chordHelp(menuTree(sh))
	if !strings.Contains(sheet, "New session") || !strings.Contains(sheet, want) {
		t.Errorf("the generated sheet omits the command or its chord:\n%s", sheet)
	}

	// It reaches the same pane the "+" opens, rather than a second flavour of the
	// same question - and through a window that can open one, since the shell this
	// fixture builds has no opener and correctly says so instead of half-opening.
	it.Action()
	settle()
	if sh.picker != nil {
		t.Error("a window with no opener opened a pane anyway")
	}
}

// TestNewSessionCommandOpensTheSamePaneAsThePlus is the other half: the item's
// action is the strip's "+" behaviour, reached by the keyboard.
func TestNewSessionCommandOpensTheSamePaneAsThePlus(t *testing.T) {
	w, _ := emptyWindow(t, "/src/here")
	it := findItem(menuTree(w.sh), "New session\u2026")
	if it == nil {
		t.Fatal("no New session item in the menu tree")
	}
	it.Action()
	settle()
	if w.sh.picker == nil {
		t.Fatal("the menu command opened no new-session pane")
	}
	entry := findEntry(t, w.sh.picker.item.Content)
	if entry == nil {
		t.Fatal("the pane it opened has no directory entry")
	}
	if entry.Text != "/src/here" {
		t.Errorf("the pane suggested %q, want the directory mini started in", entry.Text)
	}
}
