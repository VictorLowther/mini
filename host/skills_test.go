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
	"github.com/VictorLowther/mini/memory"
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
	// The tripwire. User scope is resolved against HOME, so a skill from outside
	// this fixture means the test is measuring the developer's machine: it would
	// still pass its own assertions, which is what makes the mistake worth
	// catching. It checks where a skill came from rather than how many there are,
	// because shipped builtins are extracted into the state directory too, and a
	// bare count would go red the day one ships.
	allowed := map[string]bool{
		filepath.Dir(skill):      true, // the fixture's own project root
		skills.BuiltinRoot(base): true, // whatever this binary happens to ship
	}
	for _, sk := range s.Loop.Skills.All() {
		if !allowed[sk.Root] {
			t.Errorf("skill %q came from %s, outside the fixture — HOME is not sandboxed (see main_test.go)", sk.Name, sk.Root)
		}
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
	if s.Loop.Skills == nil {
		t.Fatal("Open refused to start over an unusable skills path")
	}
	// The claim is that a bad root contributes nothing, not that the catalog is
	// empty: shipped builtins are in the state directory and belong there.
	for _, sk := range s.Loop.Skills.All() {
		if sk.Root == notADir || strings.HasPrefix(sk.Root, filepath.Join(base, "absent")) {
			t.Errorf("a skill was discovered under an unusable root: %s", sk.Root)
		}
	}
}

// Shipped skills are extracted at process start, not per session: the catalog reads real
// files, so they have to exist before the first Open, and the GUI creates sessions over
// and over in one process. This is the wiring test — the installer's own behaviour is
// covered in skills/embed_test.go, against a fake tree rather than against whatever
// happens to be committed.
func TestNewExtractsShippedSkills(t *testing.T) {
	p, base := newProcess(t)
	root := skills.BuiltinRoot(base)
	if _, err := os.Stat(filepath.Join(root, skills.MarkerName)); err != nil {
		t.Fatalf("host.New left %s uninstalled: %v", root, err)
	}

	// The directory the installer wrote must be the directory a session scans. If
	// those two ever disagree, a shipped skill is invisible and nothing says so.
	s := openSession(t, p, testConfig(t), filepath.Join(base, "repo"), 0, nil)
	if s.Loop.Skills == nil {
		t.Fatal("Open left the loop with no skill set")
	}
	var scanned bool
	for _, r := range s.Loop.Skills.Roots() {
		if r.Dir == root {
			scanned = true
			if r.Origin != skills.OriginBuiltin {
				t.Errorf("extracted root scanned as %q, want %q", r.Origin, skills.OriginBuiltin)
			}
		}
	}
	if !scanned {
		t.Errorf("session does not scan %v", s.Loop.Skills.Roots())
	}
}

// TestOpenCreatesTheAgentWritableRoots pins a hole in the prompt-driven write path:
// the system prompt tells the model to save skills and lessons with plain bash into
// these directories, but a shell redirect cannot create a missing parent. A fresh
// state dir therefore has to acquire the roots before the first turn, and Open is
// the one funnel every front end and subagent goes through.
func TestOpenCreatesTheAgentWritableRoots(t *testing.T) {
	for _, tc := range []struct {
		name    string
		project bool
	}{
		{name: "with a project", project: true},
		{name: "without a project", project: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, base := newProcess(t)
			dir := filepath.Join(base, "repo")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			project := ""
			if tc.project {
				project = dir
			}
			if _, err := p.Open(Spec{Config: testConfig(t), Workdir: dir, Project: project}); err != nil {
				t.Fatalf("open session: %v", err)
			}

			learned := skills.Learned{StateDir: base, Project: project}
			want := map[string]bool{learned.Root(): true, memory.GlobalRoot(base): true}
			if root := learned.ProjectRoot(); root != "" {
				want[root] = true
			}
			if root := memory.Root(base, project); root != "" {
				want[root] = true
			}
			for root := range want {
				fi, err := os.Stat(root)
				if err != nil {
					t.Errorf("Open left the agent root %s missing: %v", root, err)
					continue
				}
				if !fi.IsDir() {
					t.Errorf("agent root %s is not a directory", root)
				}
			}
		})
	}
}
