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
