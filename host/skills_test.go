package host

// The loop and the scanner are tested where they live. These cover the funnel: that
// Open resolves the roots from the session's own working directory and project, and
// that the setting which turns the feature off leaves the loop with no catalog at all.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/skills"
)

// putSkill writes one skill into a project directory, at the conventional
// `<project>/.agents/skills/<name>` path, and returns the skill's directory.
func putSkill(t *testing.T, dir, name, desc string) string {
	t.Helper()
	return putSkillIn(t, filepath.Join(dir, ".agents", "skills"), name, desc)
}

// putSkillIn writes one skill directly into a skills root — the shape a directory
// named by agent.skill_dirs has, since that setting points at the container rather
// than at a project.
func putSkillIn(t *testing.T, root, name, desc string) string {
	t.Helper()
	skill := filepath.Join(root, name)
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: " + name + "\ndescription: " + desc + "\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return skill
}

func TestOpenAttachesTheDiscoveredSkills(t *testing.T) {
	p, base := newProcess(t)
	dir := filepath.Join(base, "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	skill := putSkill(t, dir, "reproduce", "Reproduce a reported bug before touching code.")

	s := openSession(t, p, testConfig(t), dir, 0, nil)
	if s.Loop.Skills == nil {
		t.Fatal("Open left the loop with no skill set")
	}
	cat := s.Loop.Skills.Catalog()
	for _, want := range []string{"<name>reproduce</name>", "Reproduce a reported bug", skill, "<origin>project</origin>"} {
		if !strings.Contains(cat, want) {
			t.Errorf("catalog missing %q:\n%s", want, cat)
		}
	}
	// The session's cwd, not the process's, is what decides which project skills
	// exist — the tab strip opens sessions in other checkouts.
	if got := s.Loop.TemplateVars()["skill_list"]; got != cat {
		t.Error("the prompt variable and the catalog are not the same value")
	}
	if w := s.Loop.Skills.Warnings(); len(w) != 0 {
		t.Errorf("a clean tree reported warnings: %v", w)
	}
	// The tripwire. User scope is resolved against HOME, so a count above one
	// means this test just read the developer's real ~/.agents/skills: it would
	// still pass its own assertions, which is what makes the mistake worth
	// catching by number rather than by inspection.
	if n := len(s.Loop.Skills.All()); n != 1 {
		t.Errorf("found %d skills where the fixture installed 1 — HOME is not sandboxed, so these tests are measuring this machine (see main_test.go)", n)
	}
}

func TestOpenHonorsSkillDirs(t *testing.T) {
	p, base := newProcess(t)
	dir := filepath.Join(base, "repo")
	extra := filepath.Join(base, "collection")
	for _, d := range []string{dir, extra} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	putSkillIn(t, extra, "from-config", "Found only through agent.skill_dirs.")

	merged := config.Merge(testConfig(t), map[string]any{
		"agent": map[string]any{"skill_dirs": []any{extra}},
	})
	s := openSession(t, p, merged, dir, 0, nil)
	if cat := s.Loop.Skills.Catalog(); !strings.Contains(cat, "from-config") {
		t.Errorf("agent.skill_dirs was not scanned:\n%s", cat)
	}
	// A directory outside the project still reports as user-authored, not project.
	if !strings.Contains(s.Loop.Skills.Catalog(), "<origin>user</origin>") {
		t.Error("configured dirs should carry the user origin")
	}
}

func TestOpenWithSkillsDisabled(t *testing.T) {
	p, base := newProcess(t)
	dir := filepath.Join(base, "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	putSkill(t, dir, "present", "Installed but switched off.")

	merged := config.Merge(testConfig(t), map[string]any{
		"agent": map[string]any{"skills_enabled": false},
	})
	s := openSession(t, p, merged, dir, 0, nil)
	if s.Loop.Skills != nil {
		t.Errorf("skills_enabled: false still attached %d skills", len(s.Loop.Skills.All()))
	}
	if got := s.Loop.TemplateVars()["skill_list"]; got != skills.NoSkillsLine {
		t.Errorf("a disabled run should say nothing is loaded, got %v", got)
	}
}

// TestOpenSurvivesAnUnreadableRoot: a preference layer must never be able to refuse a
// start (§11.5). A skills path that is a file, or missing, or pointed at nothing is a
// warning at worst, not an error out of Open.
func TestOpenSurvivesAnUnreadableRoot(t *testing.T) {
	p, base := newProcess(t)
	dir := filepath.Join(base, "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	notADir := filepath.Join(base, "a-file")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	merged := config.Merge(testConfig(t), map[string]any{
		"agent": map[string]any{"skill_dirs": []any{notADir, filepath.Join(base, "absent"), ""}},
	})
	s := openSession(t, p, merged, dir, 0, nil)
	if s.Loop.Skills == nil || !s.Loop.Skills.Empty() {
		t.Errorf("expected an empty but usable set, got %v", s.Loop.Skills)
	}
}
