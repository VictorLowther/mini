package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/VictorLowther/mini/model"
)

// Compaction in mini is a rare, singular event (docs/compaction-research.md
// §4): while a session lives its context is append-only — nothing here ever
// rewrites turns that are already in the server's prompt cache. When the
// projected context reaches the trigger, one side-query asks the model to
// checkpoint its own conversation, riding the byte-identical live prefix
// (model.Summarizer), and a single compaction row anchors the new smaller
// projection. The full transcript, with every raw output in the result
// files, remains untouched in the store and on disk.

// maxCompactFailures is the circuit breaker: that many consecutive failed
// summarize calls turn automatic compaction off for the rest of the run
// (manual /compact still works) rather than paying for a failing side-query
// on every step.
const maxCompactFailures = 3

// maxOverflowCompactions bounds the reactive path: if the server keeps
// rejecting the prompt after that many forced compactions, the error is not
// compaction's to fix.
const maxOverflowCompactions = 3

// compactionDirective is the side-query's user turn: it must be the ONLY
// appended turn, so the request's prefix stays byte-identical to the live
// one, and it must fully specify the output. The section skeleton is pi's
// structured checkpoint, with the file/command ledger duties merged in -
// mini keeps no plan tool, so the summary itself is the state document.
// The skeleton used to carry `### Done / ### In Progress / ### Blocked` under
// Progress, which was the whole route, invented from scratch at the worst
// possible moment and in the least reliable narrator available. The map holds
// those facts now (docs/polya-rewrite.md §4), so the sub-headings are gone and
// compactionPrompt says which of the two documents is doing the work.
const compactionDirective = `Your context window is about to be compacted. Write the checkpoint summary that you — a fresh instance who will keep only this summary plus the most recent turns verbatim — continue the work from.

Output the summary directly, in exactly this structure:

## Goal
## Constraints & Preferences
## Progress
## Key Decisions
## Files & Commands
## Current State
## Next Steps
## Critical Context

Rules:
- Do not call any tool. Output only the summary text.
- The most recent turns will be kept verbatim; spend your detail on everything before them.
- If an earlier part of this conversation was already summarized, treat that summary as established fact and carry every still-relevant detail forward.
- Preserve exact file paths, function names, commands, ids, and error messages. Never guess what you cannot recall.
- "Files & Commands" lists every file created or modified (with the key change) and the commands whose outcomes still matter.
- "Current State" says precisely what was in flight at the end.
- "Critical Context" holds the facts that are expensive to rediscover: environment quirks, exact error strings, values under test.
- Be dense. Omit conversational filler.`

// compactionPrompt is the side query's instruction, with one paragraph that
// depends on whether this session has a map: the summary is the resumption
// document when there is none, and the redundant one when there is.
//
// The two cases cannot share one instruction. Telling a session with no map not
// to restate the route loses the route; telling one that has a map to write the
// route again spends the summary's budget duplicating a document that is about to
// be appended verbatim, and invites the two to disagree.
func (l *Loop) compactionPrompt() string {
	l.ledgerMu.Lock()
	hasMap := !l.ledger.Empty()
	l.ledgerMu.Unlock()
	if hasMap {
		return compactionDirective + `
- A working map is carried verbatim below this summary and is re-injected after the rebuild: the destination, the route, the statuses and the dead trails are already recorded there. Do not restate them and do not revise them here - spend this summary on what a map cannot hold, which is why each decision was made, what was tried and ruled out beyond the one-line reason, and what is in flight right now.`
	}
	return compactionDirective + `
- "Progress" is the route: what is finished, what is in flight, what remains, and what was tried and abandoned. This session has no working map, so this summary is the only copy of it that will exist afterwards.`
}

// ledgerBlock is the map carried across the boundary, verbatim and unrevised.
//
// It is appended rather than handed to the summariser to paraphrase for the same
// reason zero keeps its preserved-state block out of the summary's prose
// (compaction_preserve.go:46-53): every fact the map drops has to be recovered by
// re-reading territory that is no longer in the window, and a paraphrase is how a
// dead trail quietly becomes "not attempted". The label is frozen for the same
// reason - a summary made by an older build stays findable.
func (l *Loop) ledgerBlock() string {
	l.ledgerMu.Lock()
	doc := l.ledger
	l.ledgerMu.Unlock()
	if doc.Empty() {
		return ""
	}
	return "## Working map (carried verbatim; the ledger tool holds the live copy)\n" + doc.Render()
}

// compactThreshold is the projected-context size at which automatic
// compaction fires; 0 means automatic compaction is off (no window
// configured, or disabled), matching crush's protection for models whose
// window is unknown.
func (c *Config) compactThreshold() int {
	if !c.CompactEnabled || c.ContextWindow <= 0 {
		return 0
	}
	ratio := c.CompactThresholdRatio
	if ratio <= 0 || ratio > 1 {
		ratio = 0.9
	}
	return int(float64(c.ContextWindow) * ratio)
}

// checkWindowParams says once, at the start of a run, what the parameters
// already say about each other: the tail budget plus the summary budget have to
// fit under the trigger, or no compaction can ever land back under it (pi's
// defaults were broken exactly this way on 32k models, per
// docs/compaction-research.md). The loop's own guards catch this at the moment
// of the attempt; the check exists because the window now usually arrives from
// the server, so the config file a human set compact_keep_tokens in no longer
// shows the number it has to fit - a warning at startup beats a compaction that
// silently never happens.
func (l *Loop) checkWindowParams() {
	threshold := l.Cfg.compactThreshold()
	if threshold <= 0 {
		return
	}
	if need := l.Cfg.CompactKeepTokens + l.Cfg.CompactSummaryMaxTokens; threshold <= need {
		l.logger().Warn("the context window leaves compaction no headroom; lower compact_keep_tokens, lower compact_summary_max_tokens, or raise compact_threshold_ratio",
			"context_window", l.Cfg.ContextWindow, "trigger_tokens", threshold,
			"keep_tokens", l.Cfg.CompactKeepTokens, "summary_max_tokens", l.Cfg.CompactSummaryMaxTokens)
	}
}

// RequestCompaction asks the loop to compact before the next model call no
// matter what the estimate says. Safe from any goroutine; the GUI wires it
// to /compact. A second request while one is pending is a no-op.
//
// It also raises the work signal, because "before the next model call" is
// worthless to a session that is parked inside a hook waiting for a human:
// the next call only happens if somebody types. A front end blocked on a
// prompt selects on WorkSignal and, seeing this armed, calls CompactHere - so
// an idle session compacts at the boundary it is already standing in, and a
// running one takes the request at its next Query exactly as before.
func (l *Loop) RequestCompaction() {
	l.mu.Lock()
	l.manualCompact = true
	l.mu.Unlock()
	l.NotifyWork()
}

// prepareContext returns the projected context for the next model call, its
// estimated size, and whether that size is anchored on a server-reported usage
// figure or carried by the chars/4 stopgap - the distinction the footer marks
// with "ctx ~9k", since this is the number the compaction trigger is judged on.
// Compaction runs first when the estimate has crossed the trigger
// (or the user asked for one). It runs inside Query, before the
// call counter and the model request, so compaction lands at the same
// tool-loop boundary every step - the little-coder lesson is that an
// autonomous run must never wait for a user-prompt boundary to notice it has
// outgrown its window.
func (l *Loop) prepareContext(ctx context.Context) ([]model.Message, int, bool) {
	proj := model.ProjectContext(l.messages)
	est, reported := model.ContextTokens(proj)
	// Reported usage wins outright (sushi answers every completion with
	// token counts); the chars/4 estimate is only the stopgap for turns
	// appended since the last report.
	l.logger().Debug("context estimate", "tokens", est, "reported", reported)

	l.mu.Lock()
	manual := l.manualCompact
	l.manualCompact = false
	l.mu.Unlock()

	threshold := l.Cfg.compactThreshold()
	if manual || (threshold > 0 && est >= threshold && !l.autoCompactOff) {
		if l.compact(ctx, proj, est, manual) {
			proj = model.ProjectContext(l.messages)
			// Re-read the flag with the size: a summary row is not a reply with
			// usage behind it, so compacting can legitimately turn a reported
			// figure back into an estimate. Reporting the old flag against the
			// new number would claim an authority the number no longer has.
			est, reported = model.ContextTokens(proj)
		}
	}
	l.lastCtxTokens = est
	return proj, est, reported
}

// compact runs the one compaction event. It returns true only when a
// compaction row was appended to the transcript; every failure path leaves
// the history exactly as it was - mini never drops messages on a failed
// compaction (crush's rule, and the right one for an append-only store).
// manual marks the event as user-requested, which re-arms the request if the
// turn is cancelled before it completes.
func (l *Loop) compact(ctx context.Context, proj []model.Message, estBefore int, manual bool) bool {
	sm, ok := l.Model.(model.Summarizer)
	if !ok {
		l.logger().Warn("compaction skipped: this model cannot summarize")
		return false
	}
	keep := l.Cfg.CompactKeepTokens
	if keep <= 0 {
		keep = 40000
	}
	cut, ok := pickCut(proj, keep)
	head := model.ProjectContextHead(proj)
	if !ok {
		// No boundary means no compaction, and the history must be left
		// exactly as it is. Returning false here rather than pressing on is
		// what separates "this session cannot compact" from "this session is
		// gone": the panic reached proj[cut] with cut == len(proj).
		l.logger().Warn("compaction: the projected context has no assistant turn to cut at; nothing to compact",
			"turns", len(proj), "head", head)
		return false
	}
	if cut <= head {
		// The whole conversation after the prompt plumbing fits in the tail
		// budget: there is nothing to summarize. pi calls this "session too
		// small"; the manual path reports it, the auto path cannot reach it
		// (est would be under the trigger).
		l.logger().Warn("compaction: nothing to compact", "turns", len(proj), "cut", cut, "head", head)
		return false
	}

	summary, err := sm.Summarize(ctx, proj, l.compactionPrompt(), l.Cfg.CompactSummaryMaxTokens)
	if err != nil {
		if ctx.Err() != nil {
			// The user cancelled the compaction itself (esc): the history is
			// untouched and nobody is to blame - no breaker strike, and an
			// explicit /compact request stays armed for the next turn.
			if manual {
				l.RequestCompaction()
			}
			l.logger().Info("compaction cancelled", "err", err)
			return false
		}
		l.compactFails++
		if l.compactFails >= maxCompactFailures {
			l.autoCompactOff = true
			l.logger().Error("compaction disabled for this run after repeated summarizing failures",
				"failures", l.compactFails, "last_err", err)
		} else {
			l.logger().Warn("compaction: summarizing failed; history unchanged", "err", err)
		}
		return false
	}
	l.compactFails = 0

	content := summary
	if block := l.ledgerBlock(); block != "" {
		content += "\n\n" + block
	}
	if ledger := outputLedger(proj[head:cut]); ledger != "" {
		content += "\n\n" + ledger
	}
	kept := len(proj) - cut
	estAfter := estimateRebuild(proj, cut, content)

	// Everything below compares like with like. estBefore is the trigger's own
	// quantity and prefers the server's REPORTED usage, while estAfter can only
	// be estimated; on tool-output-heavy sessions a reported count runs well
	// above chars/4 (1.4x measured against sushi), so the two must never be
	// subtracted or thresholded against each other directly. estProj is the same
	// projection measured with the same estimator as estAfter, and scale carries
	// an estimate into the reported basis when a reported anchor exists.
	estProj := estimateProjection(proj)
	scale := 1.0
	if _, reported := model.ContextTokens(proj); reported && estProj > 0 && estBefore > estProj {
		scale = float64(estBefore) / float64(estProj)
	}
	estAfterTrue := int(float64(estAfter)*scale + 0.5)

	// Inflation guard (qwen-code's "if the new history isn't smaller, NOOP"):
	// a short session summarized near the end of its own tail trades a few
	// turns for a summary of the same size, which costs a side-query and buys
	// nothing. The threshold guard below cannot catch this - both numbers sit
	// far under the trigger - so it needs its own same-units comparison.
	if estAfter >= estProj {
		l.rejectCompaction(manual, estProj, estAfter, kept)
		return false
	}
	// Progress guard (omp's recovery band, kept minimal): a compaction that
	// cannot land the context back under its trigger would only re-fire next
	// step and repeat the work. That means the window/keep/summary budget is
	// misconfigured, which a human has to hear about once, loudly.
	if threshold := l.Cfg.compactThreshold(); threshold > 0 && estAfterTrue >= threshold {
		l.autoCompactOff = true
		l.logger().Error("compaction would not fit the context under its trigger; automatic compaction stopped - check context_window, compact_threshold_ratio, compact_keep_tokens",
			"estimated_after", estAfterTrue, "threshold", threshold,
			// Named because context_window is now usually the server's answer
			// rather than the number in the config file being read: on a
			// small-window server the shipped tail budget is simply too fat.
			"context_window", l.Cfg.ContextWindow)
		return false
	}

	firstKept := turnOf(proj[cut])
	l.addMessages(model.Message{
		"role":    model.RoleCompaction,
		"content": content,
		"extra": map[string]any{
			model.ExtraKeptN:           kept,
			model.ExtraFirstKeptTurn:   firstKept,
			model.ExtraTokensBefore:    estBefore,
			model.ExtraTokensAfter:     estAfterTrue,
			model.ExtraCompactionModel: l.modelName(),
			"timestamp":                float64(time.Now().UnixMilli()) / 1000,
		},
	})
	l.logger().Info("session compacted",
		"tokens_before", estBefore, "tokens_after", estAfterTrue, "kept_turns", kept,
		"estimated_before", estProj, "estimated_after", estAfter, "token_scale", scale)
	return true
}

// rejectCompaction refuses a compaction that would not make the context
// smaller. Automatic requests also switch compaction off, because the estimate
// is unchanged and the trigger would fire again next step, paying for the same
// side-query forever; a manual one is a single user action that says nothing
// about what a full context would do, so it leaves automatic compaction armed.
func (l *Loop) rejectCompaction(manual bool, estBefore, estAfter, kept int) {
	if manual {
		l.logger().Warn("compaction would not shrink the context; history unchanged - the kept tail already covers most of the conversation",
			"estimated_before", estBefore, "estimated_after", estAfter, "kept_turns", kept)
		return
	}
	l.autoCompactOff = true
	l.logger().Error("compaction would not shrink the context; automatic compaction stopped - check compact_keep_tokens against context_window",
		"estimated_before", estBefore, "estimated_after", estAfter, "kept_turns", kept,
		"context_window", l.Cfg.ContextWindow)
}

// pickCut chooses the first kept turn: walk backwards accumulating estimated
// message tokens until the tail budget is spent, then walk BACK to the
// nearest assistant turn - the tail may only grow, and it must grow past
// whole tool groups, never into one. Landing on an assistant is always
// legal: observations follow their issuing turn (the store's placeholder
// slots are adjacent to it), so keeping everything from an assistant row
// never splits a call from its result, and the turn ahead is the summary or
// the plumbing, keeping roles alternating for the server's chat template.
// pickCut chooses the first turn that survives a compaction verbatim, and
// reports whether such a boundary exists at all.
//
// It used to return len(proj) as a "no assistant turn anywhere" sentinel, and
// `compact` only guarded `cut <= head` - so the sentinel sailed straight through
// to proj[cut] and panicked the process (A-3). A sentinel that every caller must
// remember to re-check is not a protocol; the bool is.
func pickCut(proj []model.Message, keepTokens int) (int, bool) {
	acc, start := 0, 0
	for j := len(proj) - 1; j >= 0; j-- {
		acc += model.EstimateMessageTokens(proj[j])
		if acc >= keepTokens {
			start = j
			break
		}
	}
	// The budget never tipped: everything already fits the tail.
	for j := start; j >= 0; j-- {
		if role, _ := proj[j]["role"].(string); role == "assistant" {
			return j, true
		}
	}
	// Nothing assistant at or before the budget point (a newest group made
	// only of human-mode rows): advance to the next assistant boundary.
	for j := start; j < len(proj); j++ {
		if role, _ := proj[j]["role"].(string); role == "assistant" {
			return j, true
		}
	}
	// No assistant turn in the whole projected context, so no boundary exists
	// and nothing can survive verbatim. This is reachable, not theoretical:
	// human mode answers with a user row and its observation and returns before
	// the model is queried (agent.go:NextHumanCommand), so a session can run a
	// long stretch with no assistant row at all and then be asked to compact -
	// by /y, by the automatic trigger, or by a server that reported a context
	// window small enough to trip it on the first query (host.go assigns
	// DiscoverContextWindow's answer straight into the config).
	return 0, false
}

// estimateProjection measures a context the way estimateRebuild measures the
// one a compaction produces - the same estimator over the same rows - so the
// pair answers "does this actually shrink anything?" in one unit.
func estimateProjection(proj []model.Message) int {
	t := 0
	for _, m := range proj {
		t += model.EstimateMessageTokens(m)
	}
	return t
}

// estimateRebuild sizes the context the compaction is about to produce:
// everything the anchor elides stays out, the summary turn comes in, the
// kept tail rides along.
func estimateRebuild(proj []model.Message, cut int, content string) int {
	t := model.EstimateTextTokens(model.SummaryTurnText(content))
	// Only the prefix (before the elided middle) and the tail survive; the
	// prefix is small and the tail is proj[cut:], so estimate those plus the
	// new summary turn.
	head := model.ProjectContextHead(proj)
	if head > cut {
		head = cut
	}
	for i := 0; i < head; i++ {
		t += model.EstimateMessageTokens(proj[i])
	}
	for i := cut; i < len(proj); i++ {
		t += model.EstimateMessageTokens(proj[i])
	}
	return t
}

// outputLedger turns the elided span's tool results into the list of disk
// addresses the summary closes with. mini's raw outputs were never lost -
// they are the result files - so the ledger hands the post-compaction model
// its memory back without spending a prompt token on it: this is the same
// output_path promise the system prompt already makes, kept alive across the
// compaction boundary.
func outputLedger(middle []model.Message) string {
	type entry struct{ command, path string }
	var kept []entry
	for _, m := range middle {
		if !model.IsToolResult(m) {
			continue
		}
		extra, _ := m["extra"].(map[string]any)
		path, _ := extra["tcr_path"].(string)
		if path == "" {
			continue
		}
		command, _ := extra["command"].(string)
		kept = append(kept, entry{briefCommand(command), path})
	}
	if len(kept) == 0 {
		return ""
	}
	const maxLedger = 60
	var b strings.Builder
	b.WriteString("## Earlier command outputs (complete files on disk)\n")
	if skip := len(kept) - maxLedger; skip > 0 {
		fmt.Fprintf(&b, "(%d older outputs elided)\n", skip)
		kept = kept[skip:]
	}
	for _, e := range kept {
		if e.command == "" {
			fmt.Fprintf(&b, "- %s\n", e.path)
			continue
		}
		fmt.Fprintf(&b, "- `%s` -> %s\n", e.command, e.path)
	}
	return strings.TrimRight(b.String(), "\n")
}

// briefCommand folds a command to one compact line for the ledger.
func briefCommand(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] + " …"
	}
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 100 {
		return string(r[:100]) + "…"
	}
	return s
}

// turnOf reads a projected message's stamped store seq (extra["turn"]),
// written the way RecordMessage and Transcript leave it (int64 or float64).
func turnOf(m model.Message) int64 {
	extra, _ := m["extra"].(map[string]any)
	switch n := extra["turn"].(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	}
	return 0
}

// modelName labels the compaction row with the model that wrote the summary.
func (l *Loop) modelName() string {
	if l.Model == nil {
		return ""
	}
	if s, _ := l.Model.TemplateVars()["model_name"].(string); s != "" {
		return s
	}
	return ""
}
