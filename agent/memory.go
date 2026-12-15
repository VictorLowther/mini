package agent

// The human-side write path for memory (§7.7 step 8; §7.8's consolidation paragraph).
//
// §7.8 asks for one sentence of machinery and this file is that sentence. oh-my-pi needs
// a 578-line SQLite job table with leases, watermarks, ownership tokens and retry budgets
// because it runs a server with concurrent processes behind a 12-hook backend interface.
// mini already has `agent`: a child session registered as a job, which reports at a step
// boundary and can be listed, sent to and killed by id (§7.8). So there is no queue here,
// no schema, no migration and no background scheduler - one Spawn, one Wait, one
// WriteSummary. Nothing in this file adds a token to any session's system prompt: it is a
// command a human invokes, not loop prose, and the subagent's task text is a fresh
// conversation's first user message rather than a template variable.
//
// What is load-bearing and therefore commented: which goroutine may call this, why the
// previous summary is embedded rather than named, why the child is told not to write the
// files, and why adoption goes through memory.WriteSummary instead of the child's own
// `bash`.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/VictorLowther/mini/memory"
	"github.com/VictorLowther/mini/session"
)

// consolidateName is the subagent's name, and so the tab or bubbled prompt it is
// introduced by. It is fixed rather than generated: nameAvailable (host/spawn.go) refuses
// a second child of the same name while the first is still working, which is the property
// we want - two consolidations of one project's summary.md running at once would each read
// the same corpus and the later adoption would silently overwrite the earlier one.
const consolidateName = "memory consolidation"

// consolidateTask is the whole instruction the child receives.
//
// Both documents are embedded rather than named. That is the fix for §9.2 item 6, which is
// the defect the survey calls "the single most important" one in the ported design: oh-my-
// pi's Phase 2 reads only the recent corpus and `MEMORY.md` is not consolidation input,
// "which contradicts the prompt's own instruction to preserve prior themes" - so each
// generation forgets what the last one kept, and the prompt cannot do anything about it.
// Naming the paths and hoping the child reads both is that same bug wearing a sentence, so
// the previous summary travels in the task text whether the child asks for it or not.
//
// The embedded text is what memory.Load produced - scrubbed, bounded - and not the raw
// bytes on disk. learned.md is written by a model with `bash` and §7.8 puts protection at
// the render boundary; a task prompt is a render boundary, so inlining an unscrubbed file
// here would build the one thing the package exists to prevent: a remembered line that can
// spell a delimiter the harness then interprets as its own.
func consolidateTask(m *memory.Memory) string {
	var b strings.Builder
	scope := "one project's remembered context"
	if m.Label() == "Global memory" {
		scope = "the common margin, lessons true in every project"
	}
	fmt.Fprintf(&b, "You are consolidating %s. Below are both memory documents as they stand right now.\n\n", scope)
	fmt.Fprintf(&b, "Your task: write the new `%s`. It is the compressed restatement of everything still worth knowing, under %d tokens. Drop what the repository contradicts.\n\n",
		memory.SummaryFile, memory.DefaultLimitTokens)

	b.WriteString("How to work:\n")
	b.WriteString("- `" + memory.LearnedFile + "` below is the durable corpus and the previous `" + memory.SummaryFile + "` is its last compression. Both are inputs. Carry the previous summary's themes forward unless something below contradicts them; a summary that quietly loses last month's lessons has failed even if it reads well.\n")
	b.WriteString("- Check the claims against this working tree before keeping them, with `bash` or `read` as you would for any file. Memory disagreement with repo state means the memory is stale: drop it, or restate it as what the repo actually does.\n")
	b.WriteString("- Prefer durable process knowledge (how this project builds, what bites you, where the bodies are) over facts re-derivable in one command.\n\n")

	b.WriteString("Two rules about the files themselves:\n")
	// The child is deliberately not trusted with the write. §9.4 records oh-my-pi wiping
	// MEMORY.md, memory_summary.md and the skill directories on a zero-input pass, and
	// deleting a session's stored extraction because one stage answered with empty
	// strings. Having a model edit summary.md directly would put that failure back on the
	// table; routing adoption through memory.WriteSummary means the only way the file
	// changes is if the result is non-empty, scrubbed to something, and inside budget.
	b.WriteString("- Do NOT edit, overwrite or delete either file. mini adopts your answer through its own fail-closed writer, and a file you changed behind that writer is a memory the harness cannot account for.\n")
	b.WriteString("- Your final answer must be ONLY the new summary document: no preamble, no code fence around the whole thing, no commentary. What you submit is stored verbatim.\n\n")

	fmt.Fprintf(&b, "--- current %s ---\n%s\n\n", memory.SummaryFile, strings.TrimRight(m.Summary(), "\n"))
	fmt.Fprintf(&b, "--- current %s (%d lessons, newest first) ---\n%s\n",
		memory.LearnedFile, len(m.Lessons()), lessonsText(m.Lessons()))
	return b.String()
}

// lessonsText renders the parsed lessons back in the file's own bullet format, so the
// child sees the corpus in the shape it is stored in rather than in a shape only this
// prompt understands.
func lessonsText(lessons []memory.Lesson) string {
	if len(lessons) == 0 {
		return "(none)"
	}
	var b strings.Builder
	for _, l := range lessons {
		b.WriteString("- " + l.Content)
		if l.Context != "" {
			b.WriteString(" _(context: " + l.Context + ")_")
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// ConsolidateMemory runs §7.8's consolidation and reports what happened, for a human.
//
// It blocks until the child has finished, so it must NOT be called from a UI thread: the
// window runs it in a goroutine the way it runs applyGoal, and print mode runs it on the
// main line because a terminal at a ready prompt has nothing else to do.
//
// The write lands for the *next* session. The loop's Memory was loaded when the session
// opened and the rendered prompt is the cache prefix, so nothing here re-loads or re-renders
// it - the same staleness §7.8 accepts for /remember, and for the same reason (see
// memory's package comment). A consolidation that reported "updated" while the current
// conversation kept showing the old summary would be §9.4's `/memory sync` lie again.
func (l *Loop) ConsolidateMemory(ctx context.Context) (string, error) {
	return l.consolidate(ctx, l.Memory, consolidateName, "project memory")
}

// ConsolidateGlobalMemory is the same operation on the common margin. It gets its own
// child name because nameAvailable refuses a second live child with the same name:
// consolidating both margins is two model runs and two writes, not one lock.
func (l *Loop) ConsolidateGlobalMemory(ctx context.Context) (string, error) {
	return l.consolidate(ctx, l.GlobalMemory, "global memory consolidation", "global memory")
}

func (l *Loop) consolidate(ctx context.Context, m *memory.Memory, name, what string) (string, error) {
	if l == nil || m == nil || m.Root() == "" {
		return "", fmt.Errorf("this session has no %s to consolidate", what)
	}
	if l.Spawner == nil {
		return "", errors.New("this session cannot start a subagent, so it cannot consolidate memory")
	}
	if l.Jobs == nil {
		return "", errors.New("this session has no job registry to wait on the consolidator through")
	}

	// Read again rather than reusing l.Memory: the corpus is jointly owned and the model
	// has been editing it with `bash` all session, so the loaded value is the session-start
	// snapshot. Consolidating that would quietly drop everything learned since the prompt was
	// built, which is a forgetting mechanism nobody asked for.
	fresh := memory.Load(m.Root())
	if len(fresh.Lessons()) == 0 && strings.TrimSpace(fresh.Summary()) == "" {
		// Refusing here is not the fail-closed rule doing work - WriteSummary would also
		// refuse the result - it is not spending a model call to discover that there is
		// nothing to compress.
		return "", fmt.Errorf("nothing to consolidate: %s and %s are both empty under %s",
			memory.LearnedFile, memory.SummaryFile, fresh.Root())
	}

	reply, err := l.Spawner.Spawn(ctx, SpawnRequest{Name: name, Prompt: consolidateTask(fresh)})
	if err != nil {
		return "", err
	}
	state, err := l.awaitConsolidator(ctx, reply.JobID)
	if err != nil {
		return "", err
	}
	// Only a report from a run that *completed* is a candidate. A child that ended on an
	// error or a cost limit writes its own diagnosis into the output file (host.childRunner),
	// and "subagent memory consolidation ended: cost limit" is a perfectly non-empty string
	// that WriteSummary would accept and the block would then serve as the project's
	// summary. That is §9.4's stage-1-empty-deletes-the-thread shape again, one layer up.
	if state != session.JobCompleted {
		return "", fmt.Errorf("the consolidator ended %s, so %s was left unchanged; its output is at %s",
			state, memory.SummaryFile, reply.OutputPath)
	}

	out, err := os.ReadFile(reply.OutputPath)
	if err != nil {
		return "", fmt.Errorf("reading the consolidator's report: %w", err)
	}
	w, err := m.WriteSummary(string(out))
	if err != nil {
		// ErrNothingToConsolidate is the designed outcome of a bad pass, not an accident:
		// generation fails closed, so summary.md still holds what it held before (§9.4).
		return "", fmt.Errorf("%w (the consolidator's report is at %s)", err, reply.OutputPath)
	}
	// The old length is worth naming because it is the only number that says what the
	// pass bought, and "replacing 0" would read like a bug rather than like a first run.
	before := "there was no summary before"
	if old := strings.TrimSpace(w.Was); old != "" {
		before = fmt.Sprintf("replacing %d", len([]rune(old)))
	}
	return fmt.Sprintf("%s %s: %d characters, %s. %s was not touched.\n"+
		"The current conversation still shows the old summary - this reaches the model from the next session.",
		memory.SummaryFile, adoptedVerb(w.Was), w.Runes, before, memory.LearnedFile), nil
}

// adoptedVerb distinguishes a first summary from a replacement, because "rewritten,
// replacing 0" reads like something was lost rather than like there was nothing there.
func adoptedVerb(previous string) string {
	if strings.TrimSpace(previous) == "" {
		return "written"
	}
	return "rewritten"
}

// awaitConsolidator blocks until the child has ended and reports the state it ended in.
//
// The unknown-id branch is not error handling for a broken registry; it is the race. The
// manager drops a live handle as soon as the run ends (the forget goroutine hung off
// `done` in job.register), so a consolidation that finished in microseconds is *gone*
// from the live set by the time Spawn hands the id back, and treating that as "cannot be
// waited on" would fail the one run that was already successfully done. The row is the
// authoritative record of state either way - Run.State reads the same row - so an ended
// job is answered from it rather than from a handle that no longer needs to exist.
func (l *Loop) awaitConsolidator(ctx context.Context, jobID string) (string, error) {
	run, err := l.Jobs.Get(jobID)
	if err != nil {
		row, rerr := l.Jobs.Session.GetJob(jobID)
		if rerr != nil {
			return "", fmt.Errorf("the consolidator started but its ending cannot be read: %w", rerr)
		}
		return row.State, nil
	}
	if err := run.Wait(ctx); err != nil {
		// The wait ended, not the work. Ending the child is the honest completion of a
		// cancellation: it is spending the model's budget on a result nobody is going to
		// adopt, and `jobs`/`job_kill` exist for exactly this.
		_ = run.Kill()
		return "", fmt.Errorf("%w (the consolidator was stopped; nothing was written)", err)
	}
	return run.State(), nil
}
