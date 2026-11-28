package agent

// The instruction files are found by context and named by agent, and neither package's
// own tests cross that seam. What no one else proves is what a user actually asks: that
// putting an AGENTS.md in the checkout changes the prompt, and that doing so does not
// disturb the bytes in front of it - the second half matters because the system prompt is
// the cache prefix for every session, so anything that lands before the end of it
// invalidates the prefix for the whole conversation.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/instructions"
	"github.com/VictorLowther/mini/model"
)

// TestAnInstructionFileIsNamedAndNotPasted is the seam. The old contract was that a
// file's contents arrived; the new one is the opposite, and both halves are asserted
// because each fails silently: name nothing and the model never learns to look, paste the
// bodies and every session and subagent pays for prose it may never need.
//
// Red if: contents are injected again, or a found file goes unmentioned.
func TestAnInstructionFileIsNamedAndNotPasted(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".mini"), 0o755); err != nil {
		t.Fatal(err)
	}
	const line = "ALWAYS RUN THE LINT BEFORE SUBMITTING."
	if err := os.WriteFile(filepath.Join(home, ".mini", "AGENTS.md"), []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	l := promptLoop(t)
	l.Tools = model.TopLevelTools()
	without, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render with no instructions: %v", err)
	}
	// The steer is static and always present: a session must know to look even in a
	// tree that holds nothing yet, since a file may appear or sit in a directory this
	// session did not start in.
	if !strings.Contains(without, "## Instruction files") {
		t.Error("a session with no instruction files got no guidance about them")
	}

	l.Instructions = instructions.Discover(dir, dir, home)
	if len(l.Instructions.Files()) != 1 {
		t.Fatalf("discovered %d files, want the one user file", len(l.Instructions.Files()))
	}
	with, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render with instructions: %v", err)
	}
	if !strings.Contains(with, filepath.Join(".mini", "AGENTS.md")) {
		t.Error("the found file was not named, so the model has nothing to open")
	}
	if strings.Contains(with, line) {
		t.Error("the file's contents were injected; the model reads them with `read`")
	}
	// The prefix property, stated precisely: the section has an if/else inside it, so
	// text *after* its heading legitimately differs. Everything before the heading must
	// not, because that is the bytes every request is cached on.
	cut := strings.Index(without, "## Instruction files")
	if cut < 0 {
		t.Fatal("no Instruction files section in the shipped prompt")
	}
	if !strings.HasPrefix(with, without[:cut]) {
		t.Error("naming an instruction file changed bytes ahead of its own section, invalidating the cache prefix")
	}
}

// TestReadingASkillRecordsItsUse is the other half of the lifecycle's evidence chain: the
// usage table has to be written from somewhere, and that somewhere is the read site.
//
// Red if: noteSkillUse is dropped, if it keys on the SKILL.md path rather than the skill
// directory, or if the recorder interface stops matching what host hands the loop.
func TestReadingASkillRecordsItsUse(t *testing.T) {
	set, root := skillTree(t, "creditme", "Use when testing that a read is recorded.")
	l, sess, st := versionedLoop(t,
		turnActions("read the skill", readAction(filepath.Join(root, "creditme", "SKILL.md"), nil)),
		done("read it"),
	)
	l.Skills = set

	if _, err := run(t, l, "read the skill"); err != nil {
		t.Fatal(err)
	}
	uses, err := st.SkillUses("")
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 1 {
		t.Fatalf("%d use records, want one: %+v", len(uses), uses)
	}
	want := filepath.Join(root, "creditme")
	if filepath.Clean(uses[0].Dir) != filepath.Clean(want) {
		t.Errorf("recorded dir = %q, want the skill directory %q", uses[0].Dir, want)
	}
	if uses[0].Project != sess.Row.Project {
		t.Errorf("recorded project = %q, want the session's %q", uses[0].Project, sess.Row.Project)
	}
}

// TestReadingANonSkillFileRecordsNothing keeps the usage table honest: one row per skill,
// so a plain file never appears in it. A row per read or per file would make the table
// grow with use instead of with the number of skills, which is the property that lets it
// have no retention policy at all.
func TestReadingANonSkillFileRecordsNothing(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "main.go")
	if err := os.WriteFile(target, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l, _, st := versionedLoop(t, turnActions("read the source", readAction(target, nil)), done("read it"))

	if _, err := run(t, l, "read a file"); err != nil {
		t.Fatal(err)
	}
	uses, err := st.SkillUses("")
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 0 {
		t.Errorf("a plain file was recorded as skill use: %+v", uses)
	}
}
