package host

// The skills package proves the sweep's rules and the ui package proves the menu, but
// neither proves the thing host is responsible for: that an ordinary `mini` start
// actually runs it, before the catalog is advertised, and that a failure there is a
// warning rather than a session that refuses to open. That seam had no test at all -
// host_test.go has never referenced skills - which is how a call site can compile for
// weeks and still never fire.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/skills"
)

// workRepo is a directory with a git root in it, returned with the project the caller
// would hand host for it. host does not derive the project itself: Spec.Project arrives
// from cmd/mini's projectOf, so a fixture that leaves it empty silently has no
// project root, every learned path collapses to a relative one, and the assertions
// below still "hold" while testing nothing - which is exactly how the first version of
// these tests passed.
func workRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "root"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir, dir
}

// fatalIfNoProject makes an unresolved project an error rather than a skip: with no
// project root every path in these tests collapses to a relative one and the
// assertions still "hold".
func fatalIfNoProject(t *testing.T, learned skills.Learned) {
	t.Helper()
	if learned.ProjectRoot() == "" {
		t.Fatal("the fixture resolved no project, so the learned roots are relative and nothing here means anything")
	}
	if !filepath.IsAbs(learned.ProjectRoot()) {
		t.Fatalf("project root is not absolute: %q", learned.ProjectRoot())
	}
}

// plantSkill writes a skill directory and backdates both of the timestamps the sweep
// reads, so "old" means old by file and by directory rather than only by one of them.
// The pair matters: §7.10's formula was directory mtime alone, and updating a skill
// rewrites SKILL.md without touching the directory.
func plantSkill(t *testing.T, root, name, marker string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: " + name + "\ndescription: Use when testing " + name + ".\n" +
		marker + "---\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, skills.FileName), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-age)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, skills.FileName), old, old); err != nil {
		t.Fatal(err)
	}
	return dir
}

const authored = "metadata:\n  origin: mini-learned\n"

// TestOpeningASessionAgesOutAStaleLearnedSkill is the call-site test. It fails if the
// sweep is not wired, if it runs after the scan so the session advertises a directory
// that no longer exists, or if it never reaches the store-backed ledger.
func TestOpeningASessionAgesOutAStaleLearnedSkill(t *testing.T) {
	p, state := newProcess(t)
	cfg := testConfig(t)

	repo, project := workRepo(t)
	first, err := p.Open(Spec{Config: cfg, Workdir: repo, Project: project})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	learned := skills.Learned{StateDir: state, Project: first.Project}
	if first.Project != project {
		t.Fatalf("host recorded project %q, want the one handed over (%q)", first.Project, project)
	}
	fatalIfNoProject(t, learned)
	plantSkill(t, learned.ProjectRoot(), "stale", authored, 400*24*time.Hour)

	second, err := p.Open(Spec{Config: cfg, Workdir: repo, Project: project})
	if err != nil {
		t.Fatalf("second open: %v", err)
	}

	arch := filepath.Join(skills.ArchivedRoot(learned.ProjectRoot()), "stale")
	if _, err := os.Stat(arch); err != nil {
		t.Errorf("the sweep did not archive the stale skill to %s: %v", arch, err)
	}
	if _, err := os.Stat(filepath.Join(learned.ProjectRoot(), "stale")); !os.IsNotExist(err) {
		t.Error("the archived skill is still in its learned root")
	}
	// And the session that ran the sweep must not be advertising it.
	for _, sk := range second.Loop.SkillsSet().All() {
		if sk.Name == "stale" {
			t.Error("the catalog still advertises the skill the sweep just moved")
		}
	}
}

// The §7.11 lesson, applied to the learned root rather than the shipped one: a file
// someone put there by hand is not mini's to move, whatever its timestamp.
func TestTheSweepLeavesAHumanSkillInTheLearnedRoot(t *testing.T) {
	p, state := newProcess(t)
	cfg := testConfig(t)

	repo, project := workRepo(t)
	first, err := p.Open(Spec{Config: cfg, Workdir: repo, Project: project})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	learned := skills.Learned{StateDir: state, Project: first.Project}
	if first.Project != project {
		t.Fatalf("host recorded project %q, want the one handed over (%q)", first.Project, project)
	}
	fatalIfNoProject(t, learned)
	dir := plantSkill(t, learned.ProjectRoot(), "handwritten", "", 400*24*time.Hour)

	if _, err := p.Open(Spec{Config: cfg, Workdir: repo, Project: project}); err != nil {
		t.Fatalf("second open: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, skills.FileName)); err != nil {
		t.Errorf("an unmarked skill was moved out of the learned root: %v", err)
	}
}

// ttl 0 is the documented off switch, and it must be silent rather than a sweep with a
// zero window - which would archive every learned skill on the next start.
func TestSkillTTLZeroTurnsTheSweepOff(t *testing.T) {
	p, state := newProcess(t)
	cfg := config.Merge(testConfig(t), map[string]any{
		"agent": map[string]any{"skills_learn_ttl": 0},
	})

	repo, project := workRepo(t)
	first, err := p.Open(Spec{Config: cfg, Workdir: repo, Project: project})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	learned := skills.Learned{StateDir: state, Project: first.Project}
	if first.Project != project {
		t.Fatalf("host recorded project %q, want the one handed over (%q)", first.Project, project)
	}
	fatalIfNoProject(t, learned)
	dir := plantSkill(t, learned.ProjectRoot(), "kept", authored, 900*24*time.Hour)

	if _, err := p.Open(Spec{Config: cfg, Workdir: repo, Project: project}); err != nil {
		t.Fatalf("second open: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, skills.FileName)); err != nil {
		t.Errorf("skills_learn_ttl: 0 still aged a skill out: %v", err)
	}
}

// TestOpeningASessionForgetsTheUseOfADeletedSkill is the consumer half: the table has to
// track the skills on disk rather than the history of the machine, or a directory deleted
// and later recreated under the same path inherits a use record and never ages.
//
// Red if: the prune is not called at all (the accessor would then be dead code, which is
// the defect this change set has been reviewed for three times), or if it deletes the
// wrong rows.
func TestOpeningASessionForgetsTheUseOfADeletedSkill(t *testing.T) {
	p, state := newProcess(t)
	cfg := testConfig(t)
	repo, project := workRepo(t)

	sess, err := p.Open(Spec{Config: cfg, Workdir: repo, Project: project})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	learned := skills.Learned{StateDir: state, Project: sess.Project}
	fatalIfNoProject(t, learned)

	alive := plantSkill(t, learned.ProjectRoot(), "alive", authored, 10*24*time.Hour)
	doomed := filepath.Join(learned.ProjectRoot(), "doomed")
	if err := os.MkdirAll(doomed, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{alive, doomed} {
		if err := sess.Sess.RecordSkillUse(d, filepath.Base(d), skills.OriginLearned, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// The skill the human deleted. The row survives until a session opens and looks.
	if err := os.RemoveAll(doomed); err != nil {
		t.Fatal(err)
	}

	if _, err := p.Open(Spec{Config: cfg, Workdir: repo, Project: project}); err != nil {
		t.Fatalf("second open: %v", err)
	}
	uses, err := p.Store.SkillUses("")
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 1 || filepath.Clean(uses[0].Dir) != filepath.Clean(alive) {
		t.Fatalf("want only the live skill's use kept, got %+v", uses)
	}
}
