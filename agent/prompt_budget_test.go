package agent

// TestShippedPromptFitsItsCeiling is §12.4's ratchet: a ceiling on the fixed
// prefix every session pays, so that spending it is a decision visible in a diff.
//
// mini's whole argument for methodology prose is that it costs tokens in every
// session, including a subagent's and every resumed one, before the task has
// arrived. §11.4's evidence is that peers *delete* such prose when it stops
// paying, which is only possible if anyone can say what it cost in the first
// place. A ceiling is the cheapest instrument that answers that: ~300 tokens of
// Pólya loop replacing 217 tokens of workflow is fine, but it has to be *said* to
// be fine by the commit that raises the number.
//
// Two ceilings, because the survey named one and the measurement found the hole.
// The rendered system prompt is the obvious cost, and it is not the whole fixed
// prefix: the tool set rides alongside it every request, and the marshalled
// schemas measured 13,876 bytes against the prompt's 14,709 - nearly as much, and
// concentrated in one place (`ledger` alone is 3,054 bytes, a fifth of the prompt's
// size). A ceiling on the prompt alone would be satisfied by moving prose into a
// tool description, which is the same spend wearing a different hat. So both are
// bounded, and neither is bounded by the catalog: internal/testenv redirects the
// state directories, so the prompt rendered here carries `No skills loaded.` and
// the figure is the loop rather than the loop plus whatever this machine happens to
// have installed. That separation is the point of §12.4 - the catalog is bounded
// per-skill by skills/builtin_test.go, and this is the rest of it.
//
// Headroom is deliberately thin - 62 characters and 31 tokens, about 0.4% - and a
// failing run here is not a bug
// report: it is the harness asking whoever changed the prompt to say the number out
// loud. Raise the ceiling in the same commit as the prose, and say what was bought.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// Each ceiling is the measured spend rounded up to the next round figure - a rule
// anyone can recompute rather than a number pasted from a run. Measured: the
// top-level system prompt 15,577 characters / 3,216 tokens, a subagent's 13,936 /
// 2,842, the marshalled top-level tool set 13,876 bytes. Rounding up rather than
// padding by a percentage is what makes a ~100-token addition trip it, which is the
// increment §12.4 is watching for.
//
// Raised again (15,400 / 3,200 -> 15,650 / 3,250) for the naming rule below, +239 characters
// and 47 tokens: the cost of replacing a sentence that sent the model to a command the
// harness does not implement with one that tells it which names are already taken.
//
// These were raised from 15,000 / 3,100 for §7.10 Rule 4 - the nine prompt lines that
// tell a session where it may write a skill and that a human wins a shared name, at
// 628 characters and 134 tokens. It is the first spend this ratchet has had to
// approve, and both ceilings moved because both bind. The character one is the
// tighter: the estimator counts non-space bytes over four, so indented prose runs
// about 4.6 characters to a token, so 291 characters of headroom was never the 65 tokens
// it looked like, and the ceiling that binds first is the character one. Four of Rule 4's quotes are authoring judgment rather than always-on
// fact, so they went into skills/builtin/authoring-skills, whose description already
// triggers at exactly that moment, instead of being paid by every session, subagent
// and resume: §11.3's argument against prompt-side methodology applied to our own
// plan.
//
// These are upper bounds, not targets: deleting prompt prose cannot fail this test,
// and should not. What is under test is the relation between what is spent now and
// what the next commit spends, so that the difference has to be typed by hand into
// the constant that just refused to hold.
const (
	maxSystemPromptChars  = 15_650
	maxSystemPromptTokens = 3_250
	maxToolSchemaBytes    = 14_000
)

func renderShippedPrompt(t *testing.T, tools model.ToolSet) string {
	t.Helper()
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	c := agentConfig(t)
	c.SystemTemplate = config.String(m, "agent.system_template", "")
	if c.SystemTemplate == "" {
		t.Fatal("the shipped config has no prompt to measure")
	}
	l, _ := newRecorderLoop(t, model.NewDeterministic("echo hi"), &env.Local{Timeout: 5 * time.Second})
	l.Cfg = c
	l.Tools = tools
	// The task arrives per run, so measure the prompt a real run actually builds.
	l.extraVars = map[string]any{"task": "the user's task"}
	sys, err := l.render("system_template", c.SystemTemplate)
	if err != nil {
		t.Fatalf("render system_template: %v", err)
	}
	return sys
}

func TestShippedPromptFitsItsCeiling(t *testing.T) {
	top := renderShippedPrompt(t, model.TopLevelTools())
	// The isolation above is a precondition, not an accident: if a catalog ever
	// leaked into the test environment, this ceiling would be measuring installed
	// skills and the loop's cost would go unbounded while the test stayed green.
	if strings.Contains(top, "<available_skills>") {
		t.Fatal("a skill catalog leaked into the measured prompt; this ceiling bounds the loop alone")
	}
	// Same reason as above, and the same failure if it is not checked: an
	// instruction block is conditional payload rather than loop prose, and on a
	// machine where the checkout carries an AGENTS.md the ceiling would silently
	// start measuring this repository's own instruction files.
	if strings.Contains(top, "# Memory") {
		t.Fatal("a memory block leaked into the measured prompt; this ceiling bounds the loop alone")
	}
	if strings.Contains(top, "## Instruction files") {
		t.Fatal("an instruction block leaked into the measured prompt; this ceiling bounds the loop alone")
	}

	for _, shape := range []struct{ label, text string }{
		{"a top-level session", top},
		{"a subagent", renderShippedPrompt(t, model.SubagentTools())},
	} {
		chars, tokens := len(shape.text), model.EstimateTextTokens(shape.text)
		if chars > maxSystemPromptChars {
			t.Errorf("%s's system prompt is %d characters, over the ceiling of %d (§12.4). "+
				"Raise maxSystemPromptChars in the same commit as the prose and say what was bought.",
				shape.label, chars, maxSystemPromptChars)
		}
		if tokens > maxSystemPromptTokens {
			t.Errorf("%s's system prompt is %d estimated tokens, over the ceiling of %d (§12.4). "+
				"That is every session, every subagent and every resume paying it before the task arrives. "+
				"Raise maxSystemPromptTokens in the same commit as the prose and say what was bought.",
				shape.label, tokens, maxSystemPromptTokens)
		}
	}

	// A child must not cost more to start than the parent that delegated to it, or
	// fan-out becomes the expensive direction and the advice to delegate stops
	// being cheap advice. Checked as a relation rather than a second constant so it
	// cannot drift from the parent's figure while both stay under the ceiling.
	if sub := len(renderShippedPrompt(t, model.SubagentTools())); sub > len(top) {
		t.Errorf("a subagent's prompt is %d characters against the parent's %d: delegating costs more than doing the work", sub, len(top))
	}
}

func TestShippedToolSetFitsItsCeiling(t *testing.T) {
	for _, shape := range []struct {
		label   string
		maximum int
		tools   model.ToolSet
	}{
		{"top-level", maxToolSchemaBytes, model.TopLevelTools()},
		// The subagent set is the parent's minus `agent`, so it has no ceiling of
		// its own; the relation below is what keeps it honest.
		{"subagent", maxToolSchemaBytes, model.SubagentTools()},
	} {
		total := 0
		largest, largestName := 0, ""
		for _, tool := range shape.tools {
			b, err := json.Marshal(tool)
			if err != nil {
				t.Fatalf("marshalling tool %q: %v", tool.Name, err)
			}
			total += len(b)
			if len(b) > largest {
				largest, largestName = len(b), tool.Name
			}
		}
		if total > shape.maximum {
			t.Errorf("the %s tool set marshals to %d bytes, over the ceiling of %d (§12.4); %q is the largest at %d. "+
				"Tool descriptions are fixed prefix on every request, so this is the same spend as prompt prose. "+
				"Raise maxToolSchemaBytes in the same commit and say what was bought.",
				shape.label, total, shape.maximum, largestName, largest)
		}
	}

	if len(model.SubagentTools()) >= len(model.TopLevelTools()) {
		t.Errorf("a subagent is offered %d tools against a parent's %d: a child must not be able to spawn children",
			len(model.SubagentTools()), len(model.TopLevelTools()))
	}
}
