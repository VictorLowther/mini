package agent

// These cover the seam, not the scanner: that the catalog reaches the prompt, that a
// session with no skills renders exactly the prompt it always did, and that a change
// discovered mid-session is announced once by append rather than by editing the prefix
// the prompt cache is built on. The parsing and precedence rules are tested in the
// skills package.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/skills"
)

// skillTree drops one skill into a temp root and returns the set built over it.
func skillTree(t *testing.T, name, desc string) (*skills.Set, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: " + name + "\ndescription: " + desc + "\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, skills.FileName), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}}), root
}

func promptLoop(t *testing.T) *Loop {
	t.Helper()
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	l := newLoop(t, &model.Deterministic{}, &env.Local{})
	l.Cfg = ConfigFromMap(config.Sub(m, "agent"))
	return l
}

// TestNoSkillsStillGetsTheGuidance replaces the old byte-identical guarantee, which
// suppressed the whole Skills section when nothing was loaded. That guarantee bought
// trajectory comparability at the cost of the thing the section is for: a session that
// picked up a skill mid-run had been told nothing about how to use one, and its notice
// described a capability the prompt had never mentioned. The section is unconditional
// now and absence is a stated value, so the trade is made deliberately rather than by
// a template branch.
func TestNoSkillsStillGetsTheGuidance(t *testing.T) {
	l := promptLoop(t)

	l.Skills = skills.Discover([]skills.Root{{Dir: filepath.Join(t.TempDir(), "absent"), Origin: skills.OriginUser}})

	vars := l.TemplateVars()
	if vars["skill_list"] != skills.NoSkillsLine {
		t.Errorf("skill_list = %v, want %q", vars["skill_list"], skills.NoSkillsLine)
	}
	sys, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Skills", "No skills loaded.", "Read a skill with the `read` tool"} {
		if !strings.Contains(sys, want) {
			t.Errorf("a skill-less session is not told how to use a skill: missing %q", want)
		}
	}
	// What must NOT appear is a fabricated catalog: the sentence says nothing is
	// loaded, and a `<location>` in the body would invite the model to go look.
	for _, absent := range []string{"<available_skills>", "SKILL.md\n"} {
		if strings.Contains(sys, absent) {
			t.Errorf("skill-less prompt still contains %q", absent)
		}
	}

	// And a nil set — a loop built by hand, or a run with no roots to scan —
	// behaves the same rather than printing "<no value>".
	l.Skills = nil
	if vars := l.TemplateVars(); vars["skill_list"] != skills.NoSkillsLine {
		t.Errorf("nil Skills should read as no skills: %v", vars["skill_list"])
	}
}

func TestCatalogReachesSystemPrompt(t *testing.T) {
	l := promptLoop(t)
	set, root := skillTree(t, "pdf-tools", "Extract text and tables from PDF files. Use when working on PDFs.")
	l.Skills = set

	sys, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Skills",
		"<available_skills>",
		"<name>pdf-tools</name>",
		"Use when working on PDFs.",
		filepath.Join(root, "pdf-tools", skills.FileName), // the locator, so nothing has to be guessed
		"<origin>user</origin>",
		// The instructions that make a description a trigger rather than a summary: a
		// description that summarises the procedure gets obeyed instead of read.
		"Read the file before doing that work",
		"nothing about a skill exempts it from confirmation",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
	if strings.Count(sys, "<skill>") != 1 {
		t.Errorf("want exactly one skill entry:\n%s", sys)
	}
}

func TestSkillsPromptShipsTimingRulesAndRealRoots(t *testing.T) {
	l := promptLoop(t)
	state := t.TempDir()
	l.LearnedRoots = skills.Learned{StateDir: state, Project: filepath.Join(state, "checkout")}
	sys, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatal(err)
	}
	// The roots come from Config, not from catalog entries: until the first learned
	// skill exists there are no <location> lines to point at.
	for _, want := range []string{
		l.LearnedRoots.ProjectRoot(), l.LearnedRoots.Root(),
		"procedure repeats (more than once)", "merge duplicates aggressively",
		"one-off trivia", "too many unknowns", "Capturing what you learn below",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("shipped prompt missing %q", want)
		}
	}
	for _, gone := range []string{"two roots named in their `<location>` entries above"} {
		if strings.Contains(sys, gone) {
			t.Errorf("prompt still points at catalog locations that may not exist: %q", gone)
		}
	}
}

// TestNoticeAppendsOnceOnAdd pins the update path: a skill that appears after the
// prompt was rendered is announced once, at a step boundary, as harness-authored
// text — never by rewriting the system prompt.
func TestNoticeAppendsOnceOnAdd(t *testing.T) {
	root := t.TempDir()
	l := promptLoop(t)
	l.Skills = skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}})
	l.skillAdvertised = l.Skills.Snapshot()

	if got := l.skillsNotice(); got != nil {
		t.Fatalf("an empty unchanged catalog produced %d messages", len(got))
	}

	add := func(name, desc string) {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, skills.FileName),
			[]byte("---\nname: "+name+"\ndescription: "+desc+"\n---\nb\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	add("bugfix", "Reproduce a reported bug before changing anything.")

	msgs := l.skillsNotice()
	if len(msgs) != 1 {
		t.Fatalf("want one notice, got %d", len(msgs))
	}
	m := msgs[0]
	if m["role"] != "user" {
		t.Errorf("notice role = %v", m["role"])
	}
	extra, _ := m["extra"].(map[string]any)
	if extra["interrupt_type"] != "SkillsUpdate" {
		t.Errorf("a harness-authored notice must say so: %v", extra)
	}
	if _, typed := extra[model.UserTypedKey]; typed {
		t.Error("the human did not type this")
	}
	// The names are what a card prints, so the notice has to carry them rather than
	// leave a front end to parse them out of its own prose.
	if names, _ := extra[model.SkillsUpdateNamesKey].([]string); len(names) != 1 || names[0] != "bugfix" {
		t.Errorf("%s = %v, want the skill that appeared", model.SkillsUpdateNamesKey, names)
	}
	content, _ := m["content"].(string)
	for _, want := range []string{"<system-notice", "bugfix", "Reproduce a reported bug"} {
		if !strings.Contains(content, want) {
			t.Errorf("notice missing %q:\n%s", want, content)
		}
	}

	// The same disk state must not announce again: the diff base moved with the
	// notice, which is what stops the model being told the same fact every turn.
	if again := l.skillsNotice(); again != nil {
		t.Errorf("the change was announced twice")
	}

	// Removal is reported too, so the model stops reaching for a path that is gone.
	if err := os.RemoveAll(filepath.Join(root, "bugfix")); err != nil {
		t.Fatal(err)
	}
	gone := l.skillsNotice()
	if len(gone) != 1 || !strings.Contains(gone[0]["content"].(string), "No longer available") {
		t.Errorf("removal not announced: %v", gone)
	}
	goneExtra, _ := gone[0]["extra"].(map[string]any)
	if names, _ := goneExtra[model.SkillsUpdateNamesKey].([]string); len(names) != 1 || names[0] != "bugfix" {
		t.Errorf("a removed skill is still a named skill: %v", names)
	}
}

// TestResumeBaselineIsTheStoredPrompt: a resumed session is reading the catalog its
// first run was given, so that — not today's disk — is the diff base. Seeding from
// disk would leave every skill added while mini was closed permanently invisible.
func TestResumeBaselineIsTheStoredPrompt(t *testing.T) {
	l := promptLoop(t)
	set, _ := skillTree(t, "kept", "kept description")
	l.Skills = set

	// A stored prompt that lists a different catalog, with an escaped entity to
	// prove the reader undoes the catalog's escaping before comparing.
	stored := "<available_skills>\n<skill>\n<name>kept</name>\n" +
		"<description>the description from last session &amp; before</description>\n" +
		"<location>/old/kept/SKILL.md</location>\n<origin>user</origin>\n</skill>\n" +
		"</available_skills>"
	l.messages = []model.Message{{"role": "system", "content": stored}}

	base := l.advertisedBaseline()
	if len(base) != 1 {
		t.Fatalf("baseline = %v", base)
	}
	kept, ok := base["kept"]
	if !ok || kept.Description != "the description from last session & before" || kept.Path != "/old/kept/SKILL.md" || kept.Label != "user" {
		t.Errorf("baseline not unescaped/parsed with location and origin: %+v", kept)
	}
	// Diffing that against disk must surface the reworded description...
	d := skills.Diff(base, l.Skills)
	if len(d.Updated) != 1 || d.Updated[0].Name != "kept" {
		t.Errorf("reworded skill not reported: %+v", d)
	}

	// A prompt with no catalog at all means the model was shown nothing, so the
	// base is empty. This is the resumed-from-before-the-feature case, and the
	// wrong base here is what silences the catalog forever: seeding it from the
	// current scan declares every skill already known to a model that has never
	// seen its name.
	l.messages = []model.Message{{"role": "system", "content": "You are a helpful assistant."}}
	if got := l.advertisedBaseline(); len(got) != 0 {
		t.Errorf("a prompt with no catalog must start from nothing known, got %v", got)
	}
}

// TestResumedSessionWithoutCatalogAnnouncesItsSkills is the bug this path existed to
// catch, end to end: a session started before skills were implemented, resumed after
// they landed, holding a stored prompt that lists none of them.
func TestResumedSessionWithoutCatalogAnnouncesItsSkills(t *testing.T) {
	set, _ := skillTree(t, "reproduce", "Reproduce a reported bug before touching code.")
	l := promptLoop(t)
	l.messages = []model.Message{
		{"role": "system", "content": "You are a helpful assistant that can interact with a computer."},
		{"role": "user", "content": "old task"},
	}
	l.Skills = set
	l.skillAdvertised = l.advertisedBaseline()

	first := l.skillsNotice()
	if len(first) != 1 {
		t.Fatalf("a resumed session with an uncatalogued prompt must be told about its skills, got %d messages", len(first))
	}
	content := first[0]["content"].(string)
	if !strings.Contains(content, "reproduce") || !strings.Contains(content, "Now available") {
		t.Errorf("the notice did not list the skill:\n%s", content)
	}
	// Exactly once: the second boundary sees a base that now matches the disk.
	if again := l.skillsNotice(); again != nil {
		t.Error("the same skills were announced twice")
	}
}

// TestSkillsNoticeSilentWithoutSet: the loop must not fabricate a rescan path for a
// session that has no skills at all.
func TestSkillsNoticeSilentWithoutSet(t *testing.T) {
	l := promptLoop(t)
	l.Skills = nil
	l.skillAdvertised = nil
	if got := l.skillsNotice(); got != nil {
		t.Errorf("nil Skills produced %d messages", len(got))
	}
}

// The two tests below run a whole session against the shipped mini.yaml template, so
// they cover the wiring inside Run — the baseline seeded from the rendered prompt and
// the append at the step boundary — rather than the notice function alone. The
// mid-session case is driven by having the model create the skill with its own bash
// tool, which is exactly how a learned skill would arrive.

func TestRunAdvertisesInstalledSkills(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "reproduce")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, skills.FileName),
		[]byte("---\nname: reproduce\ndescription: Reproduce a reported bug before touching code.\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("looking", "echo hello"),
		done("nothing to do"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Skills = skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}})
	if _, err := run(t, l, "Echo hello and finish"); err != nil {
		t.Fatal(err)
	}

	msgs := l.Messages()
	sys, _ := msgs[0]["content"].(string)
	for _, want := range []string{"## Skills", "<name>reproduce</name>", "Reproduce a reported bug before touching code.", filepath.Join(dir, skills.FileName)} {
		if !strings.Contains(sys, want) {
			t.Errorf("the shipped prompt is missing %q", want)
		}
	}
	// Nothing moved on disk, so the whole session must contain no notice at all.
	for i, msg := range msgs {
		if extra, ok := msg["extra"].(map[string]any); ok && extra["interrupt_type"] == "SkillsUpdate" {
			t.Errorf("message %d is an unneeded skills notice", i)
		}
	}
}

func TestRunAnnouncesSkillsAddedMidSession(t *testing.T) {
	root := t.TempDir()
	skill := filepath.Join(root, "lookback", skills.FileName)

	// The command creates the skill, so the catalog changes between two steps of
	// one run. This is the shape a learned skill arrives in.
	// The escapes go in printf's format string: `%s` would emit them literally,
	// and a SKILL.md whose fence is `---\n` on one line is not a skill — which
	// is the parser refusing bad input, correctly, and cost this test a run.
	cmd := "mkdir -p " + filepath.Join(root, "lookback") +
		" && printf '---\\nname: lookback\\ndescription: Re-examine the result and the process before finishing.\\n---\\nbody\\n' > " + skill
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turn("writing a skill", cmd),
		done("created it"),
	}}
	l := newLoop(t, m, &env.Local{Timeout: 5 * time.Second})
	l.Skills = skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}})
	if _, err := run(t, l, "Create a skill then finish"); err != nil {
		t.Fatal(err)
	}

	msgs := l.Messages()
	// The Skills section is always in the prompt now - but it started with
	// nothing loaded, so it must say so rather than carry the skill this run
	// goes on to create.
	sys, _ := msgs[0]["content"].(string)
	if !strings.Contains(sys, "## Skills") || !strings.Contains(sys, skills.NoSkillsLine) {
		t.Error("a skill-less run should still get the Skills guidance, saying nothing is loaded")
	}
	if strings.Contains(sys, "lookback") {
		t.Error("the prompt carried a skill that did not exist when it was rendered")
	}

	var notices []string
	for _, msg := range msgs[1:] {
		extra, ok := msg["extra"].(map[string]any)
		if !ok || extra["interrupt_type"] != "SkillsUpdate" {
			continue
		}
		content, _ := msg["content"].(string)
		notices = append(notices, content)
	}
	if len(notices) != 1 {
		t.Fatalf("want exactly one skills notice, got %d", len(notices))
	}
	for _, want := range []string{"<system-notice id=\"skills\">", "lookback", "Re-examine the result", skill} {
		if !strings.Contains(notices[0], want) {
			t.Errorf("notice missing %q:\n%s", want, notices[0])
		}
	}
}

// TestLoadedSkillsDerivesFromTheTranscript is the readout behind Session ▸ Skills.
// It has to come from what the conversation did, not from a counter maintained
// beside it, or a resumed session would show nothing as read.
func TestLoadedSkillsDerivesFromTheTranscript(t *testing.T) {
	set, root := skillTree(t, "reproduce", "Reproduce a reported bug before touching code.")
	l := promptLoop(t)
	l.Skills = set

	if got := l.LoadedSkills(); len(got) != 0 {
		t.Errorf("a transcript with no commands should mark nothing read, got %v", got)
	}

	l.messages = []model.Message{
		{"role": "tool", "content": "ok", "extra": map[string]any{
			"command": "cat " + filepath.Join(root, "reproduce", "SKILL.md")}},
		{"role": "tool", "content": "ok", "extra": map[string]any{"command": "ls /tmp"}},
		{"role": "user", "content": "unrelated"},
	}
	if got := l.LoadedSkills(); !got["reproduce"] {
		t.Errorf("the read was not detected: %v", got)
	}

	// The menu and the prompt must be reading one set, not two that can differ.
	if l.SkillsSet().Catalog() != l.skillsCatalog() {
		t.Error("SkillsSet and the prompt catalog disagree")
	}
}

// A session whose stored system prompt carries no <available_skills> block has, as far as
// the prompt goes, never been shown a catalog — which is every conversation that predates
// skills, and now every conversation that predates the builtins. The first resume should
// announce them. It should not announce them again on the second, and the only thing that
// can know it already did is the notice sitting in the history: the prompt alone is the
// same prompt it always was.
func TestResumeAnnouncesNewSkillsOnce(t *testing.T) {
	dir := t.TempDir()
	sk := filepath.Join(dir, "probe")
	if err := os.MkdirAll(sk, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sk, "SKILL.md"),
		[]byte("---\nname: probe\ndescription: Use when probing.\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set := skills.Discover([]skills.Root{{Dir: dir, Origin: skills.OriginBuiltin}})

	history := []map[string]any{{"role": "system", "content": "sys, no catalog"}}
	for i := 1; i <= 3; i++ {
		l := &Loop{messages: history, Skills: set}
		l.skillAdvertised = l.advertisedBaseline()
		got := l.skillsNotice()
		if i == 1 {
			if len(got) != 1 {
				t.Fatalf("the first resume announced nothing; the model would resume with skills on disk and no catalog in its context")
			}
			history = append(history, got[0])
			continue
		}
		if len(got) != 0 {
			t.Fatalf("resume %d re-announced a catalog the history already carries: %s", i, got[0]["content"])
		}
	}
}

// TestSkilllessSessionStillPaysTheSkillsSection states the cost plainly instead of
// letting the old claim stand. The Loop.Skills comment asserted for a while that a fresh
// install "pays nothing" because the section was gated on a non-empty listing; the
// gating was deliberately removed (TestNoSkillsStillGetsTheGuidance), and the comment
// outlived it.
//
// Red if: someone re-gates the section - which would break the mid-session notice - or
// removes the guidance text, in which case this file's own claim about the cost is the
// thing that has gone stale.
func TestSkilllessSessionStillPaysTheSkillsSection(t *testing.T) {
	l := promptLoop(t)
	l.Skills = skills.Discover([]skills.Root{{Dir: filepath.Join(t.TempDir(), "absent"), Origin: skills.OriginUser}})

	sys, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Skills", skills.NoSkillsLine, "You may write skills of your own"} {
		if !strings.Contains(sys, want) {
			t.Errorf("a skill-less session is missing %q, which the Loop.Skills comment says is not rendered at all", want)
		}
	}
	if strings.Contains(sys, "<available_skills>") {
		t.Error("a skill-less session rendered a catalog it does not have")
	}
}
