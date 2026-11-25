package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/skills"
)

// installSkill writes one skill into a fresh root and returns the root and the
// skill's directory.
func installSkill(t *testing.T, name, desc string) (root, dir string) {
	t.Helper()
	root = t.TempDir()
	dir = filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: " + name + "\ndescription: " + desc + "\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, dir
}

func findMenuItem(items []*fyne.MenuItem, label string) *fyne.MenuItem {
	for _, it := range items {
		if it.Label == label {
			return it
		}
	}
	return nil
}

// TestSkillsMenuTicksWhatWasRead drives a real session in which the model opens a
// skill with its bash tool, and asks the only question the menu exists to answer.
func TestSkillsMenuTicksWhatWasRead(t *testing.T) {
	root, dir := installSkill(t, "reproduce", "Reproduce a reported bug before touching code.")
	cfg := newConfig("yolo")
	cfg.ConfirmExit = false
	l := &agent.Loop{Cfg: cfg, Env: &env.Local{Timeout: 10 * time.Second}}
	l.Model = &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnWithActions("cat " + filepath.Join(dir, "SKILL.md")),
		submit("done"),
	}}
	l.Skills = skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}})
	p := newGUIForTest(t, cfg, l)

	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not finish")
	}
	drainPosts()

	items := p.sh.skillItems()
	head := findMenuItem(items, "1 of 1 read in this session")
	if head == nil {
		var labels []string
		for _, it := range items {
			labels = append(labels, it.Label)
		}
		t.Fatalf("the header does not count the read skill. items: %v", labels)
	}
	goItem := findMenuItem(items, "reproduce")
	if goItem == nil {
		t.Fatal("the skill is not listed in the submenu")
	}
	if !goItem.Checked {
		t.Error("a skill whose SKILL.md was cat-ed is not ticked")
	}
	// The bar the window actually has, not a fresh skillItems() call: the tick is
	// only worth anything if it reached the menu the human opens.
	ticked := findMenuItem(installedSkillsSubmenu(t, p.sh), "reproduce")
	if ticked == nil || !ticked.Checked {
		t.Errorf("the installed menu did not pick up the read skill: %+v", ticked)
	}
}

// TestSkillsMenuShowsAnUnreadSkill is the half that matters for judging whether a
// skill set is earning its tokens: offered, and not used.
func TestSkillsMenuShowsAnUnreadSkill(t *testing.T) {
	root, _ := installSkill(t, "wails", "Use when a Go desktop app is built with Wails.")
	cfg := newConfig("yolo")
	cfg.ConfirmExit = false
	l := &agent.Loop{Cfg: cfg, Env: &env.Local{Timeout: 10 * time.Second}}
	l.Model = &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnWithActions("echo hello"),
		submit("done"),
	}}
	l.Skills = skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}})
	p := newGUIForTest(t, cfg, l)
	done := make(chan struct{})
	go func() { _, _ = l.Run(context.Background(), "T"); close(done) }()
	<-done
	drainPosts()

	items := p.sh.skillItems()
	if findMenuItem(items, "0 of 1 read in this session") == nil {
		t.Error("an unused skill should still be counted as not read")
	}
	it := findMenuItem(items, "wails")
	if it == nil || it.Checked {
		t.Errorf("wails should be listed and unticked: %+v", it)
	}

	// Clicking it reports the path and the description the model was shown, which
	// is the information a human needs in order to act on the answer.
	it.Action()
	note := p.transcript()
	for _, want := range []string{"wails", "user", filepath.Join(root, "wails", "SKILL.md"), "Wails"} {
		if !strings.Contains(note, want) {
			t.Errorf("the skill note is missing %q:\n%s", want, note)
		}
	}
	if !strings.Contains(note, "not read in this session") {
		t.Error("the note does not say the skill went unused")
	}
}

func TestSkillsMenuWithNothingInstalled(t *testing.T) {
	p := newTestWindow(t, "confirm", "test-model")
	items := p.sh.skillItems()
	if findMenuItem(items, "No skills installed") == nil {
		t.Fatalf("an empty catalog should say so: %+v", items[0].Label)
	}
	for _, it := range items {
		if !it.Disabled {
			t.Errorf("%q offers an action there is nothing to act on", it.Label)
		}
	}
}

// TestSkillsSubmenuIsOnTheSessionMenu guards the placement: the state belongs to a
// session, so the submenu has to sit where the other per-session commands are, and
// it has to appear in the shortcut sheet too.
func TestSkillsSubmenuIsOnTheSessionMenu(t *testing.T) {
	p := newTestWindow(t, "confirm", "test-model")
	m := p.sh.menus()
	var session *fyne.Menu
	for _, top := range m.Items {
		if top.Label == "Session" {
			session = top
		}
	}
	if session == nil {
		t.Fatal("no Session menu")
	}
	var found *fyne.MenuItem
	for _, it := range session.Items {
		if it.Label == "Skills" {
			found = it
		}
	}
	if found == nil {
		t.Fatal("Session ▸ Skills is missing")
	}
	if found.ChildMenu == nil || len(found.ChildMenu.Items) == 0 {
		t.Error("Session ▸ Skills has no contents")
	}
	if !strings.Contains(menuMap(m), "Skills (") {
		t.Error("the shortcut sheet does not show the Skills submenu")
	}
}

// installedSkillsSubmenu reads the Skills submenu out of the bar the window was
// actually given. Asserting on skillItems() directly cannot catch the bug this file
// exists for: that call recomputes the answer, so it is never stale.
func installedSkillsSubmenu(t *testing.T, sh *shell) []*fyne.MenuItem {
	t.Helper()
	if sh.bar == nil {
		t.Fatal("no menu bar has been installed on this window")
	}
	for _, m := range sh.bar.Items {
		if m.Label != "Session" {
			continue
		}
		for _, it := range m.Items {
			if it.Label == "Skills" {
				if it.ChildMenu == nil {
					t.Fatal("Session ▸ Skills has no submenu")
				}
				return it.ChildMenu.Items
			}
		}
	}
	t.Fatal("the installed bar has no Session menu")
	return nil
}

func submenuLabels(items []*fyne.MenuItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Label)
	}
	return out
}

func skillLoop(t *testing.T, root string) *agent.Loop {
	t.Helper()
	cfg := newConfig("yolo")
	return &agent.Loop{
		Cfg: cfg, Model: &model.Deterministic{}, Env: &env.Local{},
		Skills: skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}}),
	}
}

// TestSkillsSubmenuDescribesTheOpenSession is the report: two conversations open, and
// Session ▸ Skills still said "No session is open". It did because the bar is built in
// newShell, when the window has no sessions yet, and nothing rebuilt it when the first
// tab arrived - the answer on show was the one that was true before either existed.
func TestSkillsSubmenuDescribesTheOpenSession(t *testing.T) {
	root, _ := installSkill(t, "go", "Go code")
	a := newTestWindow(t, "yolo", "alpha")
	// The catalog appears after the bar was built, which is exactly the ordering
	// that used to freeze the submenu on its startup answer.
	a.loop.Skills = skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}})
	openSession(t, a, "yolo", "beta")
	drainPosts()

	if len(a.sh.sessions) != 2 {
		t.Fatalf("%d sessions open, want two", len(a.sh.sessions))
	}
	items := installedSkillsSubmenu(t, a.sh)
	if findMenuItem(items, "No session is open") != nil {
		t.Errorf("the menu says no session is open while two are: %v", submenuLabels(items))
	}
	if findMenuItem(items, "0 of 1 read in this session") == nil {
		t.Errorf("the installed submenu does not describe the session in front: %v",
			submenuLabels(items))
	}
	if findMenuItem(items, "go") == nil {
		t.Errorf("the installed submenu does not list the session's skill: %v",
			submenuLabels(items))
	}
}

// TestSkillsSubmenuFollowsTheSelectedSession is what a snapshot has to keep up with:
// each session advertises its own catalog, and the menu describes whoever is in front.
func TestSkillsSubmenuFollowsTheSelectedSession(t *testing.T) {
	rootGo, _ := installSkill(t, "go", "Go code")
	rootWails, _ := installSkill(t, "wails", "Wails apps")
	a := newTestWindow(t, "yolo", "alpha")
	a.loop.Skills = skills.Discover([]skills.Root{{Dir: rootGo, Origin: skills.OriginUser}})
	b := openWithOptions(t, a, GUIOptions{TabLabel: "beta", Loop: skillLoop(t, rootWails)})

	if got := findMenuItem(installedSkillsSubmenu(t, a.sh), "go"); got == nil {
		t.Fatalf("alpha's submenu is missing go: %v", submenuLabels(installedSkillsSubmenu(t, a.sh)))
	}
	a.sh.selectTab(b)
	drainPosts()
	items := installedSettingsSubmenuGuard(t, installedSkillsSubmenu(t, a.sh))
	if findMenuItem(items, "wails") == nil {
		t.Errorf("after switching, the submenu still lists alpha: %v", submenuLabels(items))
	}
	if findMenuItem(items, "go") != nil {
		t.Errorf("after switching, beta's submenu carries alpha's skill: %v", submenuLabels(items))
	}
}

// installedSettingsSubmenuGuard fails loudly if a submenu came back empty, which is
// what a stale snapshot looks like from the outside.
func installedSettingsSubmenuGuard(t *testing.T, items []*fyne.MenuItem) []*fyne.MenuItem {
	t.Helper()
	if len(items) == 0 {
		t.Fatal("the installed Skills submenu is empty")
	}
	return items
}

// TestSkillsSubmenuSaysShowingWhenAPaneIsInFront tells the two facts apart: nothing is
// open, versus something is open and is not what you are looking at. The menu used to
// claim the first one either way.
func TestSkillsSubmenuSaysShowingWhenAPaneIsInFront(t *testing.T) {
	a := newTestWindow(t, "yolo", "alpha")
	a.sh.openGuide("gui")
	drainPosts()

	items := installedSkillsSubmenu(t, a.sh)
	if findMenuItem(items, "No session is open") != nil {
		t.Errorf("a session is open behind the guide; the menu says otherwise: %v",
			submenuLabels(items))
	}
	if findMenuItem(items, "No session is showing") == nil {
		t.Errorf("the menu should say the front tab is not a conversation: %v",
			submenuLabels(items))
	}

	// And back to the session, the catalog is there again.
	a.sh.selectTab(a)
	drainPosts()
	if findMenuItem(installedSkillsSubmenu(t, a.sh), "No session is showing") != nil {
		t.Error("the menu stayed on the pane's answer after the session came back")
	}
}
