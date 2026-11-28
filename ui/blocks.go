package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/model"
)

// This file is the transcript model every frontend shares: the Fyne GUI
// renders it as cards, the GUI's resume replay walks it message by message,
// and the string shapes (headers, notes) are defined here so no two surfaces
// can drift.

// streamState accumulates the text chunks of the generation in flight.
type streamState struct {
	reasoning strings.Builder
	content   strings.Builder
}

// metrics names the generation facts of one message that a frontend header
// may show: generated tokens, wall seconds of the model call, and its cost.
// Zero means "not recorded", and frontends omit those parts.
// metrics are the numbers a card prints about its own turn.
//
// There is no cost here, on purpose. Pricing is per million tokens, so a single
// turn's money is routinely a five-or-six-digit decimal that renders as "$0.00" -
// and a card that says "$0.00" for the turn that just read 40k tokens of context
// is worse than no number, because it is read as "that was free" rather than as
// "that rounds down". Several models in one session make it worse still: the
// cheap one used for summaries really does cost fractions of a cent per turn.
// Money is therefore a run-level figure and belongs to the footer alone
// (runStatsText), where the total has grown past the rounding.
type metrics struct {
	// In and Out are what the server reported for this one call: prompt tokens
	// read, completion tokens written. Tokens is the total, kept for rows that
	// report a sum and no halves - which is what a transcript written before the
	// split existed holds - so an old session still shows a number.
	In      int
	Out     int
	Tokens  int
	Elapsed float64
}

// block is one entry in the transcript. kind is a message role, or one of
// "note" / "error" for UI-generated lines. Blocks keep their source text so
// the view can be re-rendered when the thinking toggle flips.
type block struct {
	kind  string
	title string
	text  string
	// reasoning is the model's thinking text for this turn, shown only while
	// the thinking toggle is on.
	reasoning string
	// transcript holds the rendered shell lines of an executed command.
	transcript []string
	// stats are the message's generation metrics (assistant turns).
	stats metrics
	// subtype is the message's interrupt_type for user-role rows: it names
	// what the harness said *about* an exchange - a rejection, a format error,
	// a job update, a parent's message to a child - and frontends use it to keep
	// that feedback on the left, where it cannot be mistaken for what the human
	// typed. It is a fallback now, not the answer: see typed.
	subtype string
	// typed says the human spoke this text themselves. It is carried from the
	// site that wrote the message rather than read back out of the wrapper the
	// harness put around it, because authorship is a fact about a message and
	// guessing it is what rendered a post-interrupt comment as harness feedback:
	// every human-typed kind that was not enumerated in the subtype table
	// defaulted to the harness's side. Transcripts written before it existed
	// carry nothing, so the subtype table stays as their fallback.
	typed bool
	// tcid is the tool call this card tracks, and "" for everything that is not
	// a tool card. It is what lets the card drawn when a call is *issued* be the
	// same card its result lands in, instead of a second one appearing below it.
	tcid string
	// cmd is the command the card is about, kept because a provider that omits
	// tool-call ids (and every scripted model) still must not end up with two
	// cards for one call: the created card and its result are matched by command
	// when there is no id to match on.
	cmd string
	// tool is which advertised tool this card answers, carried from the
	// observation's extra. It is what lets a `read` card and a `bash` card say
	// different things about themselves; empty means the card is not answering a
	// tool call, or comes from a transcript written before the field, where bash is
	// the only thing that can have run.
	tool string
	// short is the card's collapsed body - what a human needs to see of the call
	// without asking for the whole thing - and nil when the full body already is the
	// short answer. The full body stays on the block: the view's Expand control has
	// to have something to show, and a refresh that rewrites a live card's text
	// must not quietly take the hidden half with it.
	short []string
	// state is where a tool card is in its life: "created" when the model asked
	// for it, "running" while it or its job is going, "finished" once its
	// observation arrived, and "ended" for a call the run stopped without
	// answering. Non-tool cards leave it "".
	state string
	// log is the file a running call is appending its output to, and "" once it
	// has stopped. The loop hands it over when it opens the call's slot, which is
	// the only moment a foreground command has a live path to show - after the
	// call there is only the result.
	log string
	// tail is what the card was last drawn from: the identity of the log's bytes,
	// kept on the card so a refresh can tell "nothing new" from "new lines" with a
	// stat instead of a read. It is written by the read - which happens off the
	// canvas - and stored back here when the answer is applied.
	tail logTail
	// job is the id this card is tracking for a call that handed off, and ""
	// for every other block. The view refreshes cards that carry one.
	job string
	// running and asked together are the registry's answer about the job behind a
	// card: what it said last, and whether it ever said anything. A materialized row
	// needs the answer to decide whether to carry an End button, and a row is rebuilt
	// every time the visible range moves - so asking the store there would put a
	// serialized query on the scroll path. The tick answers off the canvas once a
	// second, and before it has, a card tracking a job is treated as running because
	// that is the only reason the card exists: a call handed off to one.
	running bool
	asked   bool
	// queued says this card is a message the loop has been given but has not
	// taken yet - steering typed mid-turn, or a parent's message to a running
	// child. It is what puts the card in the transcript's waiting region, below
	// the work in flight, and it is stripped when the message reaches the history
	// and the card takes its place in the ordinary stream.
	queued bool
	// interrupted marks a card whose turn was cut off before it committed: what
	// it holds is the text that had streamed when the human pressed esc, and
	// there is no assistant row behind it to replace that text with a finished
	// answer. It is the card's own saying-so, so the header carries a mark - a
	// turn that stops mid-sentence otherwise reads as an answer that chose to be
	// short, and the human has to guess which of the two they are looking at.
	interrupted bool
}

// shortForm is the body a collapsed card paints in place of the whole render, and
// nil for a card that is painted in full. See block.short for what earns one.
func (b block) shortForm() []string {
	if b.tool == model.ToolAgent {
		// Derived on every paint rather than stored, because this is the one short
		// form that outlives its own construction: a launched agent is running now
		// and reported later, and a line written when the call returned would still
		// say "running" on a card whose job ended an hour ago. The live answer is
		// already on the block for the End button's sake, so the summary reads it
		// from there rather than keeping a second copy that can go stale. A card
		// with no job to name has nothing to summarize, and shows what it has.
		if b.job == "" {
			return nil
		}
		if b.isRunning() {
			return []string{"job " + b.job + " \u00b7 running"}
		}
		return []string{"job " + b.job}
	}
	return b.short
}

// collapsed is the block the view paints when the human has not asked for more:
// the same card with its body replaced by shortForm, in whichever of the two shapes
// the card already used - the fixed-width grid of a tool call, the prose of harness
// feedback. Nothing else moves, so the header, the outline and any control stay
// where they were: a summary that changed what kind of card it was would be a
// different card, and the transcript's whole vocabulary is kinds.
func (b block) collapsed() block {
	s := b.shortForm()
	if len(s) == 0 {
		return b
	}
	if len(b.transcript) > 0 {
		b.transcript = s
		return b
	}
	b.text = strings.Join(s, "\n")
	return b
}

// expandable is whether collapsing this card hides anything, which is what earns it
// an Expand control. A short form that says exactly what the body says - which is
// where a one-line `job_kill` lands once the frame lines are gone - hides nothing,
// and a control that reveals nothing is an affordance that lies about the card.
func (b block) expandable() bool {
	s := b.shortForm()
	if len(s) == 0 {
		return false
	}
	if len(b.transcript) > 0 {
		return !equalLines(s, b.transcript)
	}
	return b.text != strings.Join(s, "\n")
}

// harnessSummary is the collapsed body of a harness card: the event the harness
// caused, rather than the paragraph it wrote for the model about it.
//
// Only the kinds that report an event get one. The rest are read in full because
// their text is the thing the human is checking - a rejection carries the reason the
// human gave, a format error the sentence the model has to answer - and collapsing
// those would hide the point of the card to save a line.
func harnessSummary(subtype string, extra map[string]any) []string {
	switch subtype {
	case model.KindSkillsUpdate:
		// The names are the event: which skills moved. A removal is listed under the
		// same heading as an addition because the extra carries one flat list, and the
		// notice that separates them is one press away.
		// shortcut: one label for the whole delta; split added from gone if the card ever has to.
		if names := strList(extra[model.SkillsUpdateNamesKey]); len(names) > 0 {
			return []string{"Skills Updated: " + strings.Join(names, ", ")}
		}
	case model.KindInstructionUpdate:
		// Same rule as the skills notice: the event is that the pointer was
		// refreshed, and the paths it names are one press away. The list can be
		// several lines of absolute paths, which is exactly the body a collapsed
		// card exists to keep out of the transcript.
		return []string{"Instruction files re-pointed"}
	case model.KindLookBack:
		return []string{"Look-back asked"}
	case model.KindGoalUpdate:
		// The event is whose words now own the destination, and the card says
		// which of the two happened without quoting either: the text the model
		// was sent is one press away, and the destination itself lives on the
		// map card.
		if set, ok := extra[model.GoalUpdateSetKey].(bool); ok {
			if set {
				return []string{"Goal set \u2014 the model was sent to read the map"}
			}
			return []string{"Goal cleared \u2014 the model was sent to read the map"}
		}
	case model.KindJobUpdate:
		if ids := strList(extra[model.JobUpdateIDsKey]); len(ids) > 0 {
			return []string{"Jobs Finished: " + strings.Join(ids, ", ")}
		}
	}
	// A transcript from before either list was recorded cannot name its own event, and
	// a card that said "Jobs Finished:" with nothing after it is worse than the digest
	// it replaced: it gets the whole message, as it always did.
	return nil
}

// isRunning is whether a card's job was live the last time anyone asked, defaulting
// to yes for a card that has tracked a job since it was created. See block.running.
func (b block) isRunning() bool { return b.job != "" && (!b.asked || b.running) }

// messageBlock is the message→block mapping every frontend shares (GUI live,
// GUI resume, replay): the system prompt is the only row that never shows,
// assistant rows carry the per-turn header, and tool results render from the
// stored observation. The caller supplies the header (it is per-frontend state)
// and owns the stream reset that committing an assistant turn performs.
//
// "Never shows" used to be spelled `no extra key`, a proxy for "this row is prompt
// plumbing" that the opening task also satisfied - so a session's first message was
// discarded as plumbing, live and on replay, while every row the appends since has
// carried an extra.
// userTypedKey is model.UserTypedKey under the name this package uses: the
// producers are the UI's own echoes and the loop's resumed task, and they must
// not each spell the literal. Print mode reads the same messages and draws no
// distinction today; the key is there so it can start without a second source.
const userTypedKey = model.UserTypedKey

func messageBlock(m model.Message, header string, clearStream func(), jobs JobReader) (b block, show bool) {
	role, _ := m["role"].(string)
	content, _ := m["content"].(string)
	if role == "system" {
		return block{}, false
	}
	b = block{kind: role, text: content}
	if r, ok := m["reasoning_content"].(string); ok {
		b.reasoning = r
	}
	// The streamed buffers belong to one model call, and *any* row reaching the
	// transcript means that call is over: the loop appends between calls, never
	// during one. Retiring them only on the assistant row was the bug - a turn
	// that ends without one (esc pressed mid-thinking, a refused batch, a
	// cancelled generation, an API error) left its partial text in the buffer,
	// and the next call's chunks appended to it, so the following card streamed
	// "previous turnthis turn" and the thinking marker counted both.
	//
	// The callback's own ordering matters and is not visible from here: it posts
	// the retirement rather than performing it, so it lands behind the chunks of
	// the ending turn that are already queued and ahead of the next call's
	// (ui/fyneui.go blockFor). And the view no longer reads these buffers when it
	// retires a card - it keeps the text in the live area (liveStream.src) - which
	// is what makes retiring here safe: reading the buffers from the toolkit
	// goroutine was the second half of this bug, and it is what turned an
	// interrupted turn's card blank.
	clearStream()
	switch role {
	case "assistant":
		b.title = header
		if extra, ok := m["extra"].(map[string]any); ok {
			b.stats.Elapsed, _ = extra["elapsed_seconds"].(float64)
			// "in" is what this step made the model read, not how big the
			// conversation is. sushi re-sends the whole projected context every
			// call, so prompt_tokens grows monotonically until a compaction; the
			// prefix served from KV cache is reported beside it as
			// prompt_tokens_details.cached_tokens, and the difference is the new
			// suffix - the same arithmetic sushi uses for its own prefill rate
			// (prefillTokensPerSec: "the tokens actually pushed through the model
			// (prompt minus the prefix served from KV cache)"). Observed on a live
			// 36k-token session: 249-300 new tokens a step against a 36k prompt, so
			// printing prompt_tokens here would overstate a step's input about a
			// hundredfold. It also puts the card's two numbers on one basis: the
			// priced input half subtracts the same cached prefix, so "in: 249" and
			// the money that step cost finally describe the same quantity. A cold
			// call reports cached 0, and then every prompt token really was read -
			// the right answer, not a bug.
			if u, ok := extra["model_stats"].(map[string]any); ok {
				b.stats.In = model.UncachedPromptTokens(u)
				b.stats.Out = asIntDefault(u["completion_tokens"])
				b.stats.Tokens = asIntDefault(u["total_tokens"])
			}
		}
	case "tool", "user":
		if extra, ok := m["extra"].(map[string]any); ok {
			b.subtype, _ = extra["interrupt_type"].(string)
			b.typed, _ = extra[userTypedKey].(bool)
			// A card the harness authored about an event gets a short form; the
			// human's own words never do, whatever wrapper they arrived in.
			if !b.typed {
				b.short = harnessSummary(b.subtype, extra)
			}
		}
		if id, ok := m["tool_call_id"].(string); ok {
			b.tcid = id
		}
		if extra, ok := m["extra"].(map[string]any); ok {
			b.cmd, _ = extra["command"].(string)
		}
		if obs, ok := observationOf(m); ok {
			b.tool = obs.Tool
			b.short = obs.summary()
			if obs.Pending && obs.JobID != "" {
				// A call that handed off is not finished, so the card tracks
				// the job instead of printing an exit status it never got.
				b.job = obs.JobID
				b.running = true
				b.transcript = pendingCardLines(obs, jobs)
			} else {
				b.transcript = obs.lines()
			}
			b.state = "running"
			if !obs.Pending {
				b.state = "finished"
			}
		}
	case "exit":
		extra, _ := m["extra"].(map[string]any)
		status, _ := extra["exit_status"].(string)
		b.title = status
	case "compaction":
		// The visual transcript never restarts (omp's divider lesson): the
		// anchor shows as its own card carrying the summary, and the tokens it
		// traded away ride in the title.
		extra, _ := m["extra"].(map[string]any)
		b.title = compactionTitle(extra)
	}
	return b, true
}

// compactionTitle is the compaction card's header: what it traded, and which
// model wrote the summary.
func compactionTitle(extra map[string]any) string {
	before := asIntDefault(extra["tokens_before"])
	after := asIntDefault(extra["tokens_after"])
	title := "context compacted"
	if before > 0 && after > 0 {
		title = fmt.Sprintf("context compacted · %dk → %dk tok", before/1000, after/1000)
	}
	if via, _ := extra["compaction_model"].(string); via != "" {
		title += " · " + via
	}
	return title
}

// assistantHeader and runStatsText are the shared string shapes every
// frontend renders identically; retryNotice is the shared stalled-call note.
func assistantHeader(calls int, cost float64) string {
	return fmt.Sprintf("mini-swe-agent (step %d, $%.2f)", calls, cost)
}

func retryNotice(attempt, max int, err error, wait time.Duration) string {
	return fmt.Sprintf("model call failed (attempt %d/%d), retrying in %s: %v", attempt, max, wait.Round(time.Second), err)
}

// runStatsText is the footer, and the only place money is shown: the run's
// totals, in the same tense as the step count beside them.
func runStatsText(snap agent.Snapshot, mode string, thinking bool, contextWindow int) string {
	parts := []string{fmt.Sprintf("step %d", snap.Calls)}
	// Cost leads rather than trails: it is the figure the limits are set
	// against, and the one a reader scans the footer for.
	if c := costText(snap.Cost, snap.CostIn, snap.CostOut); c != "" {
		parts = append(parts, c)
	}
	parts = append(parts, mode,
		map[bool]string{true: "thinking: on", false: "thinking: off"}[thinking])
	// The run's token totals, in the same tense as the step count and the cost
	// beside them. Input is the summed uncached suffix of each request, which is
	// what makes it safe to call "in" at all: the raw prompt counts could not be
	// added, being each the whole conversation, and a footer that tried would show
	// twenty times its own ctx figure two fields later.
	if t := tokenText(snap.TokensIn, snap.TokensOut, 0); t != "" {
		parts = append(parts, t)
	}

	if snap.ModelTokPerSec > 0 {
		parts = append(parts, fmt.Sprintf("%.1f tok/s", snap.ModelTokPerSec))
	}
	// The compaction trigger's number, shown before the model's own stats:
	// this is the one that decides whether the next turn re-reads a warm
	// prefix or walks toward a compaction.
	// The compaction trigger's number, shown before the model's own stats:
	// this is the one that decides whether the next turn re-reads a warm
	// prefix or walks toward a compaction. The tilde says no server-reported
	// usage anchors this figure at all - it is chars/4 from the first token,
	// which is the state a reader weighing a trigger most needs to know about.
	// A tildless number is anchored, though whatever was appended since the
	// anchoring reply is still estimated on top of it (see Snapshot.CtxReported).
	if contextWindow > 0 && snap.CtxTokens > 0 {
		approx := map[bool]string{true: "", false: "~"}[snap.CtxReported]
		pct := 100 * snap.CtxTokens / contextWindow
		part := fmt.Sprintf("ctx %s%dk (%d%%)", approx, snap.CtxTokens/1000, pct)
		if pct >= 100 {
			part = fmt.Sprintf("ctx %s%dk OVER", approx, snap.CtxTokens/1000)
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "  ·  ")
}

// tokenText is the one wording of a token split, shared by a card's header and
// the footer so the same two numbers read the same way in both. A half the server
// did not report is left out rather than shown as zero - "in: 0" would claim the
// model read nothing. With no halves at all, which is what a transcript stored
// before the split carries, a reported total is better than nothing, and names
// itself tok so it cannot be mistaken for one.
func tokenText(in, out, total int) string {
	switch {
	case in > 0 && out > 0:
		return fmt.Sprintf("in: %d out: %d", in, out)
	case in > 0:
		return fmt.Sprintf("in: %d", in)
	case out > 0:
		return fmt.Sprintf("out: %d", out)
	case total > 0:
		return fmt.Sprintf("%d tok", total)
	}
	return ""
}

// costText renders the footer's money: the run total, with the priced halves
// after it where they are known. A half is omitted when it is zero, which is how
// a model with no pricing shows a cost but no split rather than claiming the turn
// was free at one end.
func costText(total, in, out float64) string {
	if total <= 0 && in <= 0 && out <= 0 {
		return ""
	}
	var halves []string
	if in > 0 {
		halves = append(halves, "in "+money(in))
	}
	if out > 0 {
		halves = append(halves, "out "+money(out))
	}
	if len(halves) == 0 {
		return money(total)
	}
	return money(total) + " (" + strings.Join(halves, "/") + ")"
}

// money is a cost with enough digits to stay honest. Pricing is per million
// tokens, so a cheap turn - or any turn on the small model used to summarize - can
// cost two hundredths of a cent, and printing that as "$0.00" tells a reader the
// turn was free when it was only small. The digits widen before a non-zero value
// can ever print as zero.
func money(v float64) string {
	if v >= 0.005 {
		return fmt.Sprintf("$%.2f", v)
	}
	// Widen until the digits say something. A fixed extra precision would still
	// round a tenth-of-a-microcent turn to zero, which is the exact lie this
	// function exists to avoid, so the last resort is %g - verbose, and never a
	// zero that was not there.
	if s := fmt.Sprintf("$%.4f", v); s != "$0.0000" {
		return s
	}
	return fmt.Sprintf("$%g", v)
}

// sessionHeaderLine is the transcript's first line, worded identically by
// every frontend. contextNote is the resolved context window and who reported
// it, so a screenshot of a session says which extent it was run against.
func sessionHeaderLine(modelName, baseURL, configName, sessionID, contextNote string) string {
	parts := []string{fmt.Sprintf("mini-go %s · %s @ %s · config %s",
		agent.Version, modelName, baseURL, configName)}
	if contextNote != "" {
		parts = append(parts, contextNote)
	}
	if sessionID != "" {
		parts = append(parts, "session "+sessionID)
	}
	return strings.Join(parts, " · ")
}

// The confirm prompt shows at most this many actions; the rest is elided with
// a count.
const panelMaxActions = 4

// panelConfirmHint is the confirm panel's key legend, shared by every frontend.
const panelConfirmHint = "enter to confirm · type a comment and enter to reject · /y to go yolo · /h for commands"

// panelActionLines is the confirm panel's content, free of styling and width
// handling: the first panelMaxActions actions (each truncated to 6 lines, which
// may make one entry span lines) plus an elision marker when actions are hidden.
func panelActionLines(actions []model.Action) []string {
	var lines []string
	shown := actions
	if len(shown) > panelMaxActions {
		lines = append(lines, fmt.Sprintf("+%d more commands", len(shown)-panelMaxActions))
		shown = shown[:panelMaxActions]
	}
	for _, a := range shown {
		lines = append(lines, truncateVisible(a.Display(), 6))
	}
	return lines
}

// truncateVisible keeps long command output from flooding a prompt panel.
func truncateVisible(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	return strings.Join(lines[:maxLines], "\n") +
		fmt.Sprintf("\n… %d more lines", len(lines)-maxLines)
}

// collapseSpaces makes running text safe to wrap: model output arrives with
// soft line breaks sprinkled through it, and re-wrapping hard newlines
// mid-sentence is what made the thinking block ragged.
func collapseSpaces(s string) string {
	lines := strings.Split(strings.Trim(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	return strings.Join(lines, "\n")
}
