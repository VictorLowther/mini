package ui

// The promote menu is the only place a human learns the operation exists, and it is the
// only place they learn what the sweep already moved. Both are claims about a menu item,
// which nothing in skills/ can test: the package proves Promote refuses and moves, and a
// menu that never calls it would leave that capability unreachable. So these drive the
// real menu, invoke the real Action, and read the real disk.

import (
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/skills"
)

// promoteFixture lays out a state tree with one agent-authored skill in the project
// learned root and, when human is true, a skill in the checkout that the model must not
// be offered for promotion.
func promoteFixture(t *testing.T, human bool) (*agent.Loop, skills.Learned, string) {
	t.Helper()
	base := t.TempDir()
	state := filepath.Join(base, "state")
	repo := filepath.Join(base, "repo")
	learned := skills.Learned{StateDir: state, Project: repo}

	write := func(dir, name, marker string) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		text := "---\nname: " + name + "\ndescription: Use when testing " + name + ".\n" +
			marker + "---\nbody\n"
		if err := os.WriteFile(filepath.Join(dir, skills.FileName), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const authored = "metadata:\n  origin: mini-learned\n"
	write(filepath.Join(learned.ProjectRoot(), "keepers"), "keepers", authored)
	if human {
		write(filepath.Join(repo, ".agents", "skills", "theirs"), "theirs", "")
	}

	l := &agent.Loop{Cfg: newConfig("confirm"), Model: &model.Deterministic{}, Env: &env.Local{}}
	l.LearnedRoots = learned
	l.Skills = skills.Discover(skills.Roots(repo, repo, state, filepath.Join(base, "home"), nil))
	return l, learned, repo
}

func sessionMenu(t *testing.T, p *guiPane) *fyne.Menu {
	t.Helper()
	for _, top := range p.sh.menus().Items {
		if top.Label == "Session" {
			return top
		}
	}
	t.Fatal("no Session menu")
	return nil
}

// TestPromoteIsOnTheSessionMenu fails if the item is dropped or rebuilt as a dead leaf:
// an item with no submenu is exactly what a human sees as "there is nothing here", and
// the difference between that and "this session wrote nothing" is the whole feature.
func TestPromoteIsOnTheSessionMenu(t *testing.T) {
	l, _, _ := promoteFixture(t, false)
	p := newGUIForTest(t, l.Cfg, l)

	item := findMenuItem(sessionMenu(t, p).Items, "Promote")
	if item == nil {
		var got []string
		for _, it := range sessionMenu(t, p).Items {
			got = append(got, it.Label)
		}
		t.Fatalf("Session ▸ Promote is missing; the menu holds %v", got)
	}
	if item.ChildMenu == nil || len(item.ChildMenu.Items) == 0 {
		t.Fatal("Session ▸ Promote has no submenu, so it is a dead item")
	}
	if findMenuItem(item.ChildMenu.Items, "keepers") == nil {
		t.Error("the agent-authored project skill is not offered")
	}
}

// A human's skill is promotable by definition not this command's business: it does not
// live in a learned root. Offering it would move a file the session does not own.
func TestPromoteOffersOnlyAgentAuthoredSkills(t *testing.T) {
	l, _, _ := promoteFixture(t, true)
	p := newGUIForTest(t, l.Cfg, l)

	child := findMenuItem(sessionMenu(t, p).Items, "Promote").ChildMenu
	if findMenuItem(child.Items, "keepers") == nil {
		t.Error("the agent-authored skill is missing from the menu")
	}
	if findMenuItem(child.Items, "theirs") != nil {
		t.Error("a human's skill is offered for promotion")
	}
}

func TestPromoteMenuSaysSoWhenThereIsNothingToPromote(t *testing.T) {
	l, _, _ := promoteFixture(t, false)
	p := newGUIForTest(t, l.Cfg, l)

	// Point the same window at a state tree where nothing was ever authored. This is
	// a rescan rather than a fixture with no skill, because the two look identical
	// in the menu and only one of them is the case a user hits by accident.
	l.Skills = skills.Discover(skills.Roots(t.TempDir(), "no-such-project",
		t.TempDir(), t.TempDir(), nil))
	l.LearnedRoots = skills.Learned{StateDir: t.TempDir(), Project: t.TempDir()}
	p.do(func() { p.sh.refreshMenus() })
	child := findMenuItem(sessionMenu(t, p).Items, "Promote").ChildMenu
	if findMenuItem(child.Items, "Nothing to promote") == nil {
		t.Error("an empty learned root renders as a blank submenu instead of saying why")
	}
}

// The desktop half of the promotion claim: invoking the menu item actually moves the
// directory and says where it went. A label wired to nothing, or an Action that reports
// success without the file having moved, both fail here.
func TestPromoteMenuItemMovesTheSkillAndReports(t *testing.T) {
	l, learned, _ := promoteFixture(t, false)
	p := newGUIForTest(t, l.Cfg, l)

	child := findMenuItem(sessionMenu(t, p).Items, "Promote").ChildMenu
	item := findMenuItem(child.Items, "keepers")
	if item == nil || item.Action == nil {
		t.Fatal("Session ▸ Promote ▸ keepers has no action")
	}
	from := filepath.Join(learned.ProjectRoot(), "keepers")
	to := filepath.Join(learned.Root(), "keepers")
	p.do(func() { item.Action() })

	if _, err := os.Stat(from); !os.IsNotExist(err) {
		t.Errorf("the source directory is still there after promotion: %v", err)
	}
	if _, err := os.Stat(filepath.Join(to, skills.FileName)); err != nil {
		t.Errorf("the skill did not arrive at the global learned root: %v", err)
	}
	waitForNote(t, p, "keepers")
}
