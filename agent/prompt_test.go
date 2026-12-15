package agent

// TestShippedPromptsStateTheWindow guards the prose against the mechanism.
//
// The system prompt and the observation template both tell the model how much
// of a command's output it can ever see, and that number lives in
// model.MaxViewLines / MaxViewChars. The shipped example used to advertise
// reading 200 lines through a 100-line window, which taught the model to spend
// a turn on a read that came back truncated again - so the prompts interpolate
// the constants (agent.TemplateVars) instead of repeating them, and this test
// fails if either side drifts or if the dead advice comes back.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/tpl"
)

func TestShippedPromptsStateTheWindow(t *testing.T) {
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	l := newLoop(t, &model.Deterministic{}, &env.Local{})
	l.Cfg = ConfigFromMap(config.Sub(m, "agent"))

	vars := l.TemplateVars()
	if vars["view_lines"] != model.MaxViewLines || vars["view_chars"] != model.MaxViewChars {
		t.Fatalf("view bounds not exposed to templates: %v / %v", vars["view_lines"], vars["view_chars"])
	}

	sys, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render system: %v", err)
	}
	// The bounds are stated once and both branches must carry them, because the
	// window is a fact about the harness and the paging idiom is a fact about
	// which tools this session was given.
	for _, want := range []string{"last 100 lines", "10000 characters"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
	// With `read`, a file is opened by the tool and its length comes back with
	// the answer - which is the whole reason the sentence below replaced the one
	// that used to teach `wc -l` first and `sed -n` second (docs/read-tool-survey.md
	// §2: two thirds of a session's tool calls were reads through bash).
	for _, want := range []string{"`read` is how you look at a file", "tail: true"} {
		if !strings.Contains(sys, want) {
			t.Errorf("a session given `read` is not told how to use it: missing %q", want)
		}
	}
	// The mechanics have one home: the tool description, which is what is in front
	// of the model while it fills the arguments in. The prompt restated the default
	// window, the header, `tail` and the refusals as well, which bought a second
	// copy with no way to notice it drifting from the first.
	rdr, err := json.Marshal(model.READ_TOOL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"first 100 lines", "{total} lines", "tail: true", "are refused with the reason"} {
		if !strings.Contains(string(rdr), want) {
			t.Errorf("the read description is missing %q, and the prompt no longer says it either", want)
		}
	}
	if strings.Contains(sys, "sed -n '1,100p'") {
		t.Error("the prompt still teaches paging a file through bash while it has a read tool")
	}
	for _, line := range strings.Split(sys, "\n") {
		if strings.Contains(line, "output_path") || strings.Contains(line, "capped") {
			t.Logf("SYS LINE: %.160s", strings.TrimSpace(line))
		}
	}
	// The turn-discipline line is the one sentence in the prompt that decides
	// whether a second tool gets used at all. It used to demand "at least one
	// bash tool call", which is a standing instruction to reach for the shell for
	// every next step - including a step whose whole content is one file. Pinned
	// in both directions because the bash form is what a session WITHOUT read
	// still needs to be told.
	if !strings.Contains(sys, "MUST include at least one tool call (a `bash` command or a `read`") {
		t.Error("the turn-discipline line does not offer read as a first-class next call")
	}
	if strings.Contains(sys, "at least one bash tool call") {
		t.Error("the prompt still mandates a bash call every turn while the session holds a read tool")
	}
	if !strings.Contains(sys, "[Or a read tool call with {\"path\": \"src/main.go\"} as arguments]") {
		t.Error("the worked example shows only a bash call")
	}

	// The directive that replaced the wait tool. It lives in the prompt because
	// it is about turn discipline, and it is asserted here because a model that
	// is not told results arrive on their own will poll logs in a loop - the
	// exact behaviour the delivery path exists to remove.
	for _, want := range []string{"Background jobs report themselves", "the run continues until it has been delivered",
		"never poll a log", "not a result owed", "end it with job_kill"} {
		if !strings.Contains(sys, want) {
			t.Errorf("the system prompt is missing %q", want)
		}
	}
	tool, err := json.Marshal(model.BASH_TOOL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"result reaches you automatically", "never poll a log",
		"outlives a turn", "job_kill when"} {
		if !strings.Contains(string(tool), want) {
			t.Errorf("the bash description is missing %q", want)
		}
	}

	for _, bad := range []string{"<no value>", "sed -n '1,200p'", "{{"} {
		if strings.Contains(sys, bad) {
			t.Errorf("system prompt contains %q", bad)
		}
	}

	// `-i` is not portable and the OS name does not say which sed is on PATH:
	// homebrew GNU sed shadows the BSD system one on macOS. The prompt must ask
	// for detection rather than pin one spelling to an operating system.
	for _, want := range []string{"Check which `sed` you have", "BSD sed", "GNU sed", "homebrew", "sed --version"} {
		if !strings.Contains(sys, want) {
			t.Errorf("the system prompt does not teach sed-variant detection: missing %q", want)
		}
	}
	for _, gone := range []string{"You are on MacOS", "For all the below examples"} {
		if strings.Contains(sys, gone) {
			t.Errorf("the system prompt still pins sed syntax to the OS: %q", gone)
		}
	}

	// A handed-off call must be reported as a job that is running, with no
	// returncode in the observation at all: 0 would read as success for work
	// that has not finished, and that number is what a tool card would then
	// print as "exit 0".
	l.extraVars = map[string]any{"output": map[string]any{
		"pending": true, "returncode": 0, "output": "started in the background as job j1",
		"job_id": "j1", "job_output_path": "/tmp/job-j1.log",
		"exception_info": "", "output_error": "",
		"extra": map[string]any{"job_id": "j1", "job_output_path": "/tmp/job-j1.log"},
	}}
	pendSrc := config.String(m, "model.observation_template", "")
	pending, perr := l.render("observation_template", pendSrc)
	if perr != nil {
		t.Fatalf("render pending observation: %v", perr)
	}
	for _, want := range []string{`"status": "running"`, `"job_id": "j1"`, "/tmp/job-j1.log", "started in the background"} {
		if !strings.Contains(pending, want) {
			t.Errorf("pending observation missing %q: %s", want, pending)
		}
	}
	if strings.Contains(pending, "returncode") {
		t.Errorf("a running job was given a return code: %s", pending)
	}

	obsSrc := config.String(m, "model.observation_template", "")
	if obsSrc == "" {
		t.Fatal("no observation_template in the shipped config")
	}
	l.extraVars = map[string]any{"output": map[string]any{
		"truncated": true, "returncode": 1, "output": "tail text",
		"elided_lines": 4211, "bytes": 400000, "path": "/tmp/s/7.log",
	}}
	// Rendered with tpl.Render, not l.render: the observation context is
	// per-result and legitimately sparse, which is why production keeps it
	// forgiving while the prompt templates are strict (A-7). Asking the strict
	// helper here would test a policy the shipped path does not have.
	obs, err := tpl.Render("observation_template", obsSrc, l.TemplateVars())
	if err != nil {
		t.Fatalf("render observation: %v", err)
	}
	// The warning is the highest-frequency prose in the harness - every oversized
	// command prints it - so the recipe it names has to be one this session can
	// actually run. With `read` it points at the tool, which writes no file and
	// names the total; without it, at the sed window.
	for _, want := range []string{"last 100 lines / 10000 characters", "`read` it with from=N"} {
		if !strings.Contains(obs, want) {
			t.Errorf("observation warning missing %q", want)
		}
	}
	if strings.Contains(obs, "sed -n '1,100p' <path>") {
		t.Error("the warning tells a session holding `read` to page a file with sed")
	}
	// There is no `read`-conditional text any more, and the point of that is a
	// promise: the tool is always advertised, so the prompt always guides to it.
	// Rendering with a set that lacks read still has to read the same way - if it
	// did not, the guidance would be depending on a set the harness never builds.
	l.Tools = model.SubagentTools()
	sysSub, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render system for a subagent: %v", err)
	}
	for _, want := range []string{
		"MUST include at least one tool call (a `bash` command or a `read`",
		"[Or a read tool call with {\"path\": \"src/main.go\"} as arguments]",
		"Use the `read` tool: {\"path\": \"filename.py\", \"from\": 10, \"count\": 11}",
	} {
		if !strings.Contains(sysSub, want) {
			t.Errorf("the subagent prompt dropped the read guidance %q", want)
		}
	}
	// The bash-only fallbacks are gone rather than hidden behind a branch. They
	// were the failure this whole change exists to remove, so a prompt that
	// teaches them again should be a loud one.
	for _, gone := range []string{"wc -l <path>", "sed -n '1,100p' <path>", "nl -ba filename.py | sed -n '10,20p'"} {
		if strings.Contains(sysSub, gone) {
			t.Errorf("the prompt teaches the bash reading idiom %q again", gone)
		}
	}
	l.Tools = model.TopLevelTools()

	errTemplate := config.String(m, "model.format_error_template", "")
	errText, err := tpl.Render("format_error_template", errTemplate,
		map[string]any{"finish_reason": "stop", "error": "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Tool: bash", "Tool: read"} {
		if !strings.Contains(errText, want) {
			t.Errorf("the format-error repair does not show the %q shape", want)
		}
	}

	l.Tools = model.SubagentTools()
	obsSub, err := tpl.Render("observation_template", obsSrc, l.TemplateVars())
	if err != nil {
		t.Fatalf("render observation: %v", err)
	}
	// The warning is one string for every session now. It used to carry a
	// `wc -l`/`sed -n` fallback branch for a session without `read`; there is no
	// such session, and a second recipe for the same job is a second thing to
	// get wrong.
	if !strings.Contains(obsSub, "`read` it with from=N") {
		t.Error("the truncated-output warning no longer points at read")
	}
	for _, gone := range []string{"wc -l <path>", "sed -n"} {
		if strings.Contains(obsSub, gone) {
			t.Errorf("the warning still teaches the bash paging idiom %q", gone)
		}
	}
	l.Tools = model.TopLevelTools()
	for _, bad := range []string{"<no value>", "sed -n '1,200p'"} {
		if strings.Contains(obs, bad) {
			t.Errorf("observation warning contains %q", bad)
		}
	}
}

// TestPromptListingFollowsTheToolSet is §5.6's mechanism, checked end to end:
// what the system prompt says about tools is generated from what the session was
// advertised, so a capability cannot be described in prose and withheld from the
// request, or handed over in the request while the instructions never mention it.
//
// The subagent case is the one that motivated it. Today a subagent's set differs
// from a top-level one only by the spawn tool that step 6 will add, so the two
// prompts are expected to match - and the assertion that matters is the one on a
// hand-built set, which proves the gate is live rather than decorative.
func TestPromptListingFollowsTheToolSet(t *testing.T) {
	render := func(set model.ToolSet) string {
		t.Helper()
		m, err := config.Embedded("mini")
		if err != nil {
			t.Fatal(err)
		}
		l := newLoop(t, &model.Deterministic{}, &env.Local{})
		l.Cfg = ConfigFromMap(config.Sub(m, "agent"))
		l.Tools = set
		sys, err := l.render("system_template", l.Cfg.SystemTemplate)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		return sys
	}

	top := render(model.TopLevelTools())
	sub := render(model.SubagentTools())

	for _, want := range []string{"## Your tools", "`bash`", "`jobs`", "`job_kill`"} {
		if !strings.Contains(top, want) {
			t.Errorf("top-level prompt missing %q", want)
		}
	}
	if !strings.Contains(top, "the only ones you may call") {
		t.Error("the generated listing does not say it is exhaustive")
	}
	if strings.Contains(top, "<no value>") || strings.Contains(top, "{{") {
		t.Error("template debris leaked into the rendered prompt")
	}
	for _, want := range []string{"`agent`", "`job_send`", "`read`", "`history`"} {
		if !strings.Contains(top, want) {
			t.Errorf("the top-level prompt does not list %s, which it was given", want)
		}
	}
	// `agent` is the one stated exception to a subagent's tool set: spawning
	// children. `history` used to be withheld too, so a child could not read a
	// parent's live transcript; it is offered now, scoped to the child's own
	// session, so a long child can recall what a compaction elided. `job_send`
	// used to be withheld as well, on the argument that a subagent can create no
	// agent-kind job; the general exception replaced that, and this pins it.
	for _, withheld := range []string{"`agent`"} {
		if strings.Contains(sub, withheld) {
			t.Errorf("the subagent prompt names %s, which it is not given", withheld)
		}
	}
	for _, want := range []string{"`job_send`", "`read`", "`bash`", "`history`"} {
		if !strings.Contains(sub, want) {
			t.Errorf("the subagent prompt omits %s, which it is given", want)
		}
	}
	if !strings.Contains(sub, "reaches only this session") {
		t.Error("the subagent prompt does not say its history is scoped to its own session")
	}
	// The report is not a one-shot channel any more: a parent can ask for more
	// with `job_send`, which resumes this session instead of re-running it.
	for _, want := range []string{"follow-up with `job_send`", "resumed with its full history", "without starting the task over"} {
		if !strings.Contains(sub, want) {
			t.Errorf("the subagent prompt still denies the parent a follow-up: missing %q", want)
		}
	}
	for _, gone := range []string{"cannot ask you to elaborate", "without starting you over"} {
		if strings.Contains(sub, gone) {
			t.Errorf("the subagent prompt still says the parent cannot elaborate: %q", gone)
		}
	}
	if sub == top {
		t.Error("a subagent's prompt is identical to a top-level one; the set is not reaching the template")
	}

	// The identity paragraph §9.7 rules: a child must know its reader is another
	// agent and that its report is what that reader sees first, and a top-level
	// session must not be told it is somebody's subagent.
	for _, want := range []string{"## Working as a subagent", "read by that agent", "without starting the task over"} {
		if !strings.Contains(sub, want) {
			t.Errorf("the subagent prompt is missing %q", want)
		}
		if strings.Contains(top, want) {
			t.Errorf("the top-level prompt says %q to a session that is not a subagent", want)
		}
	}
	// And it must not be told to avoid a tool it was never given: §5.6's rule is
	// that an invisible capability stays invisible, including in the negation.
	for _, sys := range []string{sub, top} {
		for _, bad := range []string{"Do not start another agent", "cannot spawn", "no subagent tools"} {
			if strings.Contains(sys, bad) {
				t.Errorf("the prompt mentions the spawn tool in prose: %q", bad)
			}
		}
	}
	// And the parts that must survive for both, survive for both: a subagent that
	// cannot background its own builds would be a research assistant with a
	// 30-second attention span.
	for _, want := range []string{"`bash`", "`jobs`", "`job_kill`", "Background jobs report themselves"} {
		if !strings.Contains(sub, want) {
			t.Errorf("the subagent prompt lost %q", want)
		}
	}

	// The job prose is unconditional, and a set trimmed to bash alone proves it:
	// `bash` promotes a long command into a job whether or not anyone asked for the
	// job tools, so the instructions cannot depend on the set. What IS derived from
	// the set is the listing below it - that must still track it exactly.
	bashOnly := model.ToolSet{}
	for _, tool := range model.TopLevelTools() {
		if tool.Name == model.ToolBash {
			bashOnly = append(bashOnly, tool)
		}
	}
	trimmed := render(bashOnly)
	for _, want := range []string{"Background jobs report themselves", "end it with job_kill"} {
		if !strings.Contains(trimmed, want) {
			t.Errorf("the prompt dropped %q for a bash-only set; the job tools are not gated", want)
		}
	}
	if !strings.Contains(trimmed, "`bash`") {
		t.Error("the trimmed listing lost bash, which it still has")
	}
	if strings.Contains(trimmed, "`jobs`") {
		t.Error("the trimmed listing still names jobs")
	}
}

// The CI guard A-7 was missing: render the shipped prompts the way a real run
// does - strict, against a real environment's variables and a real model's - and
// fail if any reference has no value behind it. Before this, a key renamed in Go
// but not in config/configs/mini.yaml would have shipped a system prompt with a
// hole in it, and every trajectory after it would have looked like a model
// problem.
func TestShippedPromptsRenderStrictly(t *testing.T) {
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	c := agentConfig(t)
	c.SystemTemplate = config.String(m, "agent.system_template", "")
	if c.SystemTemplate == "" {
		t.Fatal("the shipped config has no prompt to check")
	}
	l, _ := newRecorderLoop(t, model.NewDeterministic("echo hi"), &env.Local{Timeout: 5 * time.Second})
	l.Cfg = c
	// The task arrives per run (Run seeds extraVars before it renders), so a
	// bare loop has none of it and the prompt would be checked against a context
	// no real run ever builds.
	l.extraVars = map[string]any{"task": "the user's task"}

	for _, tmpl := range []struct{ name, src string }{
		{"system_template", c.SystemTemplate},
	} {
		out, err := l.render(tmpl.name, tmpl.src)
		if err != nil {
			t.Fatalf("%s does not render against the shipped config: %v", tmpl.name, err)
		}
		// Belt for the same fact from the other side: the tool listing is the
		// one interpolated block whose absence changes how the model behaves
		// rather than how the prompt looks.
		if tmpl.name == "system_template" && !strings.Contains(out, "bash") {
			t.Error("the rendered system prompt lost its tool listing")
		}
	}
	// A subagent gets the same treatment with its narrower tool set, since the
	// conditional block it renders is the one most likely to reference a key the
	// top-level path happens to supply.
	l.Tools = model.SubagentTools()
	if _, err := l.render("system_template", c.SystemTemplate); err != nil {
		t.Fatalf("system_template does not render for a subagent: %v", err)
	}
}

// TestPromptTellsAParentToWait pins the top-level half of the delegation
// contract, which the prompt owns and the harness cannot.
//
// The behaviour this exists to stop is a session that spawns subagents and then
// keeps working: the parent's turn stays legal while children run, so nothing in
// the job registry can decline it without becoming the polling §9.7 removed. The
// instruction is therefore the mitigation, and this test is the mitigation's
// regression protection - asserted against the *rendered* prompts, in both
// directions, because each half of the drift is a real failure. A waiting rule
// that renders into a subagent's prompt tells a session about children it is not
// allowed to have, which is the §5.6 violation the generated listing exists to
// catch; a waiting rule that goes missing from a parent's prompt is the original
// bug, quietly back.
func TestPromptTellsAParentToWait(t *testing.T) {
	render := func(set model.ToolSet) string {
		t.Helper()
		m, err := config.Embedded("mini")
		if err != nil {
			t.Fatal(err)
		}
		l := newLoop(t, &model.Deterministic{}, &env.Local{})
		l.Cfg = ConfigFromMap(config.Sub(m, "agent"))
		l.Tools = set
		sys, err := l.render("system_template", l.Cfg.SystemTemplate)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		// Folded, so a sentence that matches here keeps matching when somebody
		// re-wraps the prose across lines - the prompt's own line breaks are
		// presentation, and an assertion should not be held hostage to them.
		return strings.Join(strings.Fields(sys), " ")
	}

	top, sub := render(model.TopLevelTools()), render(model.SubagentTools())

	// The section, and the rules inside it that the observed behaviour breaks:
	// work beside the child, and check up on it.
	for _, want := range []string{
		"## Waiting on subagents",
		"that task stops being yours to work on",
		"End your turn once every delegation you mean to make is running",
		"Do not work on what you delegated",
		"Do not check up on them",
		"Wait for the whole set before acting on any of it",
		"send it back to the agent that wrote it with `job_send`",
		"Never launch a second agent onto a task one already holds",
	} {
		if !strings.Contains(top, want) {
			t.Errorf("the top-level prompt is missing %q", want)
		}
	}
	// The two unconditional licences to keep calling tools, now that they except
	// delegated work. Asserted separately from the section because they are the
	// sentences that contradict it if they ever revert: "while work that YOU can
	// still do remains" is what a model reads when it is deciding whether to take
	// another turn, and it has to say so in the same breath as the section does.
	for _, want := range []string{
		"work you have handed to a subagent does not count as remaining while that agent runs",
		"A subagent's task is delegated work",
		"A subagent you launched is exactly such a job",
	} {
		if !strings.Contains(top, want) {
			t.Errorf("the top-level prompt lost the exception %q", want)
		}
	}
	// None of it may reach a child: it has no agents to wait for, and §5.6 makes
	// the point that an absent capability stays absent even as a negation.
	for _, want := range []string{
		"## Waiting on subagents",
		"does not count as remaining",
		"A subagent's task is delegated work",
		"is exactly such a job",
	} {
		if strings.Contains(sub, want) {
			t.Errorf("the subagent prompt says %q to a session that cannot have children", want)
		}
	}

	// And the gate is live rather than decorative: a set with the spawn tool
	// removed must lose the parent's prose with it, the same way the jobs blocks
	// are checked above.
	bashOnly := model.ToolSet{}
	for _, tool := range model.TopLevelTools() {
		if tool.Name == model.ToolBash {
			bashOnly = append(bashOnly, tool)
		}
	}
	trimmed := render(bashOnly)
	if strings.Contains(trimmed, "Waiting on subagents") {
		t.Error("a session with no spawn tool was still told how to wait for subagents")
	}
	if !strings.Contains(trimmed, "`bash`") {
		t.Error("the trimmed listing lost bash, which it still has")
	}
}

// TestShippedPromptTeachesTheLogNotTheFilter is the other half of the shell
// defaults (env/local.go). The prompt used to end its truncation rule with "Prefer
// narrowing to paging: `grep`, `head`, `awk`, `sort | uniq -c`", which is a standing
// instruction to trim a command's output inside the call that produced it - and a
// filter that trims also replaces the exit status, which is how a failing test suite
// came back as success. The rule now sends the model to the file, in a later call.
func TestShippedPromptTeachesTheLogNotTheFilter(t *testing.T) {
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	l := newLoop(t, &model.Deterministic{}, &env.Local{})
	l.Cfg = ConfigFromMap(config.Sub(m, "agent"))
	sys, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render system: %v", err)
	}

	for _, gone := range []string{"Prefer narrowing to paging", "sort | uniq -c"} {
		if strings.Contains(sys, gone) {
			t.Errorf("the prompt teaches filtering the command again: %q", gone)
		}
	}
	// The shell contract belongs to the bash description and nowhere else. The
	// prompt used to restate it bullet for bullet - ~1 KB of every turn spent
	// saying the same thing twice, in wording that could drift. `errexit` still
	// appears in the prompt, but only inside the batching rule that needs it.
	for _, gone := range []string{
		"Run the command plain",
		"its own exit status is the one you get back",
		"`errexit` and `pipefail`",
		"a glob that matches nothing expands to nothing",
		"`nullglob`",
	} {
		if strings.Contains(sys, gone) {
			t.Errorf("the system prompt restates the shell contract: %q", gone)
		}
	}
	if !strings.Contains(sys, "`errexit` stops a sequence") {
		t.Error("the batching rule lost the reason chaining loses answers")
	}

	// The tool description carries the contract, since it is what is in front of
	// the model when it decides how to write the command.
	bash, err := json.Marshal(model.BASH_TOOL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"errexit", "first failure in the line", "filter the file in a later call",
		"nullglob", "globstar", "expands to nothing", "set +e", "no matches"} {
		if !strings.Contains(string(bash), want) {
			t.Errorf("the bash description is missing %q", want)
		}
	}
	// The background parameter used to say `sed -n` a few lines from the prompt
	// that says read is how you look at a file and not `sed -n`.
	if strings.Contains(string(bash), "sed -n") {
		t.Error("the bash tool still recommends paging a log with sed")
	}
}

// TestShippedPromptSaysOneConcernPerCall pins the batching rule the parallel runner
// exists to make cheap: independent questions are separate calls in one response,
// not one chained command. Chaining was the default habit because it looked
// economical; it serialises, merges two answers into one blob, and since the shell
// runs with errexit it now also drops everything after the first unrelated failure.
func TestShippedPromptSaysOneConcernPerCall(t *testing.T) {
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatal(err)
	}
	l := newLoop(t, &model.Deterministic{}, &env.Local{})
	l.Cfg = ConfigFromMap(config.Sub(m, "agent"))
	sys, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render system: %v", err)
	}
	for _, want := range []string{
		"One tool call, one concern",
		"run at the same time",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
	if strings.Contains(sys, "<no value>") {
		t.Error("the prompt renders a key nothing supplies")
	}
	// The batch bound is not in the prompt. Quoting it - however high it is -
	// turns a safety stop into a number the model plans around, which is the
	// harness-side restriction it was never there to be.
	if strings.Contains(sys, "max_parallel_calls") {
		t.Error("the prompt is advertising a batch limit")
	}
}

// TestShippedPromptWorksProblemsNotCodebases pins the rewrite.
//
// A census of the previous template counted `command` 19 times, `file` 17, `task`
// 17 and `bash` 9 - and `problem` zero, `goal` zero, `progress` zero, `outline`
// zero (docs/polya-rewrite.md opening). That was not a stylistic complaint. The
// prompt had no noun for the thing being solved, so it could only describe the
// one shape of session its ancestor was built to run: analyze the codebase,
// reproduce the issue, edit, verify, submit.
//
// So this test checks both directions. The four phases and the change-of-approach
// rule must be present, the bug-fix loop must not come back, and the word
// "problem" must appear at all - which is the cheapest possible guard on the
// claim that this is a general problem-solving prompt rather than a coding prompt
// with new sections bolted on.
//
// One assertion here is doing real work beyond the shape: the sentence refusing
// to "choose for the human and record it as an assumption". That rule was added
// because the strongest wording in the peer set (codex's plan template: "if
// unanswered, proceed with the recommended option and record it as an
// assumption") does the opposite, and a shorter prompt would cut the sentence
// first. It is the one line the harness cannot enforce anywhere else.
func TestShippedPromptWorksProblemsNotCodebases(t *testing.T) {
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	l := newLoop(t, &model.Deterministic{}, &env.Local{})
	l.Cfg = ConfigFromMap(config.Sub(m, "agent"))
	sys, err := l.render("system_template", l.Cfg.SystemTemplate)
	if err != nil {
		t.Fatalf("render system: %v", err)
	}
	// Collapsed: the template wraps at ~88 columns for the human reading the
	// YAML, and a check on a phrase must not depend on where the line broke.
	sys = strings.Join(strings.Fields(sys), " ")

	for _, want := range []string{
		"## How to work",
		"Understand the problem", "Devise a plan", "Carry it out", "Look back",
		"the condition (what the answer has to satisfy)",
		"change approach",
		"abandoned",
		"Choosing for the human and recording it as an assumption is how a session quietly decides the one thing it was not given to decide",
		"hands the floor",
	} {
		if !strings.Contains(sys, want) {
			t.Errorf("the system prompt lost %q", want)
		}
	}
	if n := strings.Count(strings.ToLower(sys), "problem"); n < 3 {
		t.Errorf("a problem-solving prompt that says \"problem\" %d times is a coding prompt wearing its clothes", n)
	}
	for _, gone := range []string{
		"## Recommended Workflow",
		"Create a script to reproduce the issue",
		"Edit the source code to resolve the issue",
		"that is your submission",
	} {
		if strings.Contains(sys, gone) {
			t.Errorf("the bug-fix episode framing is back: %q", gone)
		}
	}

	// The repair template used to teach bash-only calling, which stopped being
	// true when `read` landed and stopped being defensible once a third tool took
	// an object. Read the way the model package reads it (model/sushi.go:141), so
	// this checks the shipped text rather than a copy.
	fe := config.String(config.Sub(m, "model"), "format_error_template", "")
	if !strings.Contains(fe, "ledger") || !strings.Contains(fe, "listed under") {
		t.Errorf("the format-error guidance still describes one tool:\n%s", fe)
	}
}

// TestPromptTellsAChildToOpenAMap is what replaced the seed. A child's map starts
// empty like everyone else's now, so the thing that makes it name its destination
// has to be the prompt the child opens with, and not a copy of its task written by
// the harness into a field the child can then never use.
func TestPromptTellsAChildToOpenAMap(t *testing.T) {
	render := func(set model.ToolSet) string {
		t.Helper()
		m, err := config.Embedded("mini")
		if err != nil {
			t.Fatal(err)
		}
		l := newLoop(t, &model.Deterministic{}, &env.Local{})
		l.Cfg = ConfigFromMap(config.Sub(m, "agent"))
		l.Tools = set
		sys, err := l.render("system_template", l.Cfg.SystemTemplate)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		return strings.Join(strings.Fields(sys), " ")
	}
	top, sub := render(model.TopLevelTools()), render(model.SubagentTools())

	for _, want := range []string{
		"Your opening prompt is your destination",
		"name it in `objective` on your first `ledger` call",
		"accepted only on the call that creates the route",
		"not the narrower thing you settle on halfway through",
	} {
		if !strings.Contains(sub, want) {
			t.Errorf("a child is not told to open its map: missing %q", want)
		}
	}
	// A top-level session is not told any of this in prose. The one-shot rule is
	// the `objective` field's own description, and the same constraint written in
	// two places is the drift §8's one-home rule exists to prevent - which is also
	// why the seed's replacement is child-specific text rather than a new section.
	for _, gone := range []string{
		"Your opening prompt is your destination",
		"accepted only on the call that creates the route",
	} {
		if strings.Contains(top, gone) {
			t.Errorf("the child's guidance leaked into every session: %q", gone)
		}
	}
}
