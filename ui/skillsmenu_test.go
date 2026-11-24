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
	if p.skillsSig != "reproduce" {
		t.Errorf("the live refresh did not record the load: %q", p.skillsSig)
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
