package agent

// The instruction files are read by host and rendered by agent, and neither
// package's own tests cross that seam: context/ tests a Set it builds by hand, and
// host/ tests that it hands something over. What no one else proves is the claim a
// user actually cares about - that an AGENTS.md on disk changes the prompt the model
// is sent, and that adding one does not disturb the bytes in front of it.
//
// The second half is not decoration. The system prompt is the cache prefix for every
// session, so a section that landed anywhere but the end would invalidate the prefix
// for the whole conversation the moment a repository grew an instruction file. This
// is the property that decided the section's position, and it is asserted here
// rather than trusted to the ordering of a template.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	minictx "github.com/VictorLowther/mini/context"
	"github.com/VictorLowther/mini/model"
)

func TestAnInstructionFileReachesThePromptAndNothingBeforeIt(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".mini"), 0o755); err != nil {
		t.Fatal(err)
	}
	const line = "ALWAYS RUN THE LINT BEFORE SUBMITTING."
	if err := os.WriteFile(filepath.Join(home, ".mini", "AGENTS.md"),
		[]byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	l := promptLoop(t)
	l.Tools = model.TopLevelTools()

	// A session with no instruction files renders the prompt this feature shipped
	// without, which is the whole reason the section is guarded and the key is not.
	without, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render with no instructions: %v", err)
	}
	if strings.Contains(without, "## Instruction files") {
		t.Error("the section rendered for a session with no instruction files")
	}

	// The user file is the one at ~/.mini, read through the same Discover host calls.
	l.Instructions = minictx.Discover(dir, dir, home)
	if len(l.Instructions.Files()) != 1 {
		t.Fatalf("discovered %d files, want the one user file", len(l.Instructions.Files()))
	}
	with, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render with instructions: %v", err)
	}
	for _, want := range []string{"## Instruction files", line, filepath.Join(".mini", "AGENTS.md")} {
		if !strings.Contains(with, want) {
			t.Errorf("the rendered prompt is missing %q", want)
		}
	}
	if !strings.HasPrefix(with, without) {
		t.Error("an instruction file changed bytes ahead of its own section, invalidating the prompt cache prefix")
	}
	if len(with) <= len(without) {
		t.Errorf("prompt with an instruction file is %d chars, not larger than the %d without", len(with), len(without))
	}
}

// TestReadingASkillRecordsItsUse is the other half of the lifecycle's evidence chain.
// skills consumes a map and session stores it; the only place either is true is the read
// site, and an unused accessor is the failure this change set has now been reviewed for
// once.
//
// It asserts the directory, not the file: SkillForPath resolves references/notes.md to
// the skill that owns it, so a nested read credits the skill and never becomes a key of
// its own. That resolution happens here and nowhere else, so it is tested here.
//
// Red if: noteSkillUse is dropped, if it keys on the SKILL.md path, or if the assertion
// on the recorder interface stops matching what host hands the loop.
func TestReadingASkillRecordsItsUse(t *testing.T) {
	set, root := skillTree(t, "creditme", "Use when testing that a read is recorded.")
	l, sess, st := versionedLoop(t,
		turnActions("read the skill", readAction(filepath.Join(root, "creditme", "SKILL.md"), nil)),
		done("read it"),
	)
	l.Skills = set
	l.Instructions = nil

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
	if uses[0].Skill != "creditme" || uses[0].Origin != "user" {
		t.Errorf("recorded name/origin = %q/%q, want creditme/user", uses[0].Skill, uses[0].Origin)
	}
	if uses[0].Project != sess.Row.Project {
		t.Errorf("recorded project = %q, want the session's %q", uses[0].Project, sess.Row.Project)
	}
}

// TestReadingANonSkillFileRecordsNothing keeps the table honest: it holds one row per
// skill, so a read of ordinary source must not appear in it. A row per read, or a row
// per file, would make the table grow with use instead of with the number of skills -
// which is the property that lets it have no retention policy at all.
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
