package ui

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// Interactive is the port of InteractiveAgent: it holds the mode state, the
// action whitelist and the confirmation/exit/limit prompts, and delegates all
// actual input and output to a UI.
type Interactive struct {
	UI        UI
	Cfg       *agent.Config
	Loop      *agent.Loop // read for the limits banner and the human-mode prompt
	whitelist []*regexp.Regexp
	// slash says this front end's input line is also a command line. It is true
	// unless the UI says otherwise: the terminal predates the window and has no
	// menu bar to move the commands into, so its typed text has to be read as
	// commands. The window opts out, where reading "/y" as consent would turn a
	// sentence into a keystroke.
	slash bool
}

// New compiles the whitelist once, as whole-command matches (see whitelist.go).
func New(ui UI, cfg *agent.Config, l *agent.Loop) (*Interactive, error) {
	patterns, err := compileWhitelist(cfg.WhitelistActions)
	if err != nil {
		return nil, err
	}
	h := &Interactive{UI: ui, Cfg: cfg, Loop: l, whitelist: patterns, slash: true}
	if su, ok := ui.(SlashUser); ok && !su.UsesSlashCommands() {
		h.slash = false
	}
	return h, nil
}

// commandHint is the trailing clause the prompts carry about where the commands
// live, empty for a front end that has no command line.
func (h *Interactive) commandHint() string {
	if h.slash {
		return ", or /h to show available commands"
	}
	return ""
}

// shouldAskConfirmation is the gate, and it reports why it asked.
//
// The mode test is inverted on purpose. It used to read `if Mode != "confirm" {
// return false }`, which made every value the port never defined - "Confirm",
// "confrim", "", a stray tab-swallowed YAML string - a *silent* yolo, because the
// only value that meant "ask" was spelled exactly right. Upstream could afford
// that: it declares mode as Literal["human","confirm","yolo"] and pydantic rejects
// anything else at config load. The Go port kept the comparison and dropped the
// type, so the typo became an authorization (A-2).
//
// So: only the two modes that genuinely have no one to ask skip the prompt -
// "yolo" because the human opted out, "human" because the command came *from* the
// human - and everything else asks.
func (h *Interactive) shouldAskConfirmation(command string) (bool, string) {
	switch h.Cfg.Mode.Get() {
	case "yolo", "human":
		return false, ""
	}
	v := whitelistChecks(command, h.whitelist)
	if v.Allowed {
		return false, ""
	}
	return true, v.Reason
}

// shouldAsk is the gate for one action, and it decides per tool because the
// question is different for each. A bash command is authorised by its text
// against whitelist_actions. A read is authorised by its path against the read
// policy, and only the Ask verdict belongs here: a Deny is enforced inside the
// tool, because a denial the human can talk their way past in a prompt is not a
// denial, and print mode has no prompt to talk to at all.
//
// A read with no policy configured asks nothing, which is the same answer an
// empty whitelist gives for commands - the gate is opt-in, and adding a tool must
// not quietly add a prompt.
func (h *Interactive) shouldAsk(a model.Action) (bool, string) {
	// Mode first, for every tool. It used to live only inside
	// shouldAskConfirmation, and a read that consulted the path policy ahead of
	// it would have prompted a human who had opted out of prompts - the exact
	// inversion this function is supposed to make impossible. yolo never asks;
	// human means the command came FROM the human, so there is no one to ask.
	switch h.Cfg.Mode.Get() {
	case "yolo", "human":
		return false, ""
	}
	if a.ToolName() == model.ToolRead {
		if h.Loop == nil || h.Loop.Paths == nil {
			return false, ""
		}
		path, err := h.Loop.ResolvePath(a.Command)
		if err != nil {
			// Unresolvable means the tool will fail anyway; asking a human about
			// a path the harness cannot place would be a prompt with no answer.
			return false, ""
		}
		if v, why := h.Loop.Paths.Check(path); v == model.PathAsk {
			return true, why
		}
		return false, ""
	}
	if !a.NeedsConfirmation() {
		return false, ""
	}
	return h.shouldAskConfirmation(a.Command)
}

// BeforeExecute implements the confirm mode.
func (h *Interactive) BeforeExecute(ctx context.Context, actions []model.Action, tvars map[string]any) error {
	// Announce the calls first, and before the prompt: "issued" is the moment a
	// card should exist, and a human deciding whether to approve something is
	// exactly when they want to see what is already running behind it.
	if is, ok := h.UI.(Issuer); ok {
		is.IssueCalls(actions)
	}
	// A standing grant answers the read's question, not the rest of the
	// batch. Resume the scan after the granted action and ask whatever is
	// still waiting; only an empty scan means the whole batch is covered.
	start := 0
	for {
		ask, why := false, ""
		grantIndex := -1
		for i := start; i < len(actions); i++ {
			a := actions[i]
			need, reason := h.shouldAsk(a)
			if !need {
				continue
			}
			ask, why = true, reason
			// A bubbled child question reaches a front end bound to the parent's
			// loop. A standing grant there would widen the PARENT's path policy,
			// which never asked to read this path.
			bubbled, _ := tvars["bubbled"].(bool)
			if !bubbled && a.ToolName() == model.ToolRead && h.slash && h.Loop != nil && h.Loop.Paths != nil {
				grantIndex = i
			}
			break
		}
		if !ask {
			return nil
		}
		grants := grantIndex >= 0
		title := confirmationTitle(len(actions), why, h.commandHint())
		if grants {
			// Say what the keys do AND what they do not: a grant that outlived the
			// session silently would be a setting the human believes they removed by
			// closing the window.
			title += "\n/a allows this directory and /f this file for the rest of this session; Enter runs once. To keep it, put the path in agent.read_allow."
		}
		ans, err := h.UI.Ask(ctx, Question{
			Kind:    AskConfirm,
			Title:   title,
			Actions: actions,
			Cfg:     h.Cfg,
			// Whose commands these are. The child's loop puts its own name in the
			// template variables it hands to BeforeExecute, so the label travels
			// with the request instead of being looked up from an id that cannot be
			// compared across layers (decision 13).
			Origin: askerOf(tvars),
		})
		if err != nil {
			return err
		}
		if !ans.Reject {
			return nil
		}
		if grants {
			// The answer arrives as a rejection carrying the typed line, which is how
			// `/u` already works: anything other than Enter is the human speaking, and
			// a grant is the human speaking in a direction that happens to let the
			// batch run.
			key := strings.TrimSpace(ans.Text)
			if key == "/a" || key == "/f" {
				target, err := h.Loop.ResolvePath(actions[grantIndex].Command)
				if err == nil {
					if key == "/a" {
						target = filepath.Dir(target)
					}
					h.Loop.Paths.Grant(target)
					start = grantIndex + 1
					continue
				}
			}
		}
		if h.slash && ans.Text == "/u" {
			// /u: skip the batch and hand control back to the user. Nothing was
			// typed, so there is no human message to show at all - the refusal lives
			// in the calls' results, and this one sentence is the harness directing
			// the model, which earns the harness's own card.
			return refused("the user took the batch back without comment; do not re-run these commands",
				len(actions),
				interruptUser("Commands not executed. Switching to human mode", "UserRejection"))
		}
		// The comment is the human's own message, verbatim, on their side. The
		// reason the calls did not run goes in each call's result, because that is
		// where the model looks to find out what happened to a call. Narrating the
		// refusal as a message the user sent is the ancestor's shape; no harness in
		// docs/harness-turn-framing.md does it.
		return refused("refused by the user; do not re-run these commands unchanged",
			len(actions), userWords(ans.Text, "UserRejection"))
	}
}

// refused attaches the reason a batch never ran to each of its calls, in the
// observation the model reads for that call: the observation template renders
// exception_info precisely for this. It also drops an empty human message rather
// than sending a turn with nothing in it - sushi discards content-free messages
// anyway, and an empty card on screen is worse than none.
func refused(why string, n int, err error) error {
	in, ok := err.(*model.Interrupt)
	if !ok {
		return err
	}
	res := make([]env.Result, 0, n)
	for range n {
		r := model.NotExecutedResult()
		r.ExceptionInfo = "action was not executed: " + why
		res = append(res, r)
	}
	in.Observations = res
	if len(in.Messages) == 1 {
		if txt, _ := in.Messages[0]["content"].(string); strings.TrimSpace(txt) == "" {
			in.Messages = nil
		}
	}
	return in
}

// askWaking is Ask with the harness's own debt as a second way to be answered.
//
// A prompt is a step boundary. The session is between turns, nothing is
// streaming, the transcript is settled - which is exactly the state compaction
// waits for and the state a job result waits to be delivered into. Both waits
// here (the ready prompt and human mode) run inside Run, on the agent
// goroutine, so every drain in Run sits *downstream* of them: a firing written
// while the human is away stayed in the durable queue until the next keystroke,
// and a requested compaction stayed armed until a turn that might never come.
//
// So the prompt returns early, with woke=true, when the signal says there is
// something to do. The signal is only a hint: PendingWork is checked before
// waking, so a stale or duplicate notify cannot cut a prompt short for nothing,
// and an answer that arrived in the same instant is always preferred to the
// wake - a keystroke must not lose to a job that finished a millisecond earlier.
//
// loop==nil (a front end with no run to hand a step back to) degrades to a plain
// Ask rather than to a prompt that cannot be woken and cannot act.
func (h *Interactive) askWaking(ctx context.Context, q Question) (Answer, bool, error) {
	if h.Loop == nil {
		a, err := h.UI.Ask(ctx, q)
		return a, false, err
	}
	loop := h.Loop

	// Already-armed work must not have to wait for a keystroke to be noticed.
	if loop.PendingWork() {
		return Answer{}, true, nil
	}

	// Ask runs inline, on the agent goroutine, exactly as it did before this
	// function existed. That is not a style preference: an earlier version of
	// this helper called Ask from a second goroutine behind a cancellable
	// context, and it passed every wake test while intermittently deadlocking
	// the window's own trajectory test. The window hands an answer to whichever
	// Ask currently owns g.pending, so relocating the call reorders
	// publish-vs-answer across a goroutine boundary and a keystroke can land in
	// the gap and be lost. The only thing allowed off-goroutine here is the
	// watcher below, and it never touches the UI - its sole effect is cancel().
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watched := make(chan struct{})
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		defer close(watched)
		select {
		case <-loop.WorkSignal():
			// A hint, not an instruction: if the debt is already gone (another
			// boundary discharged it), do not cut this prompt short for
			// nothing - keep waiting and let the human finish answering.
			if loop.PendingWork() {
				cancel()
				return
			}
			select {
			case <-stop:
			case <-loop.WorkSignal():
				if loop.PendingWork() {
					cancel()
				}
			}
		case <-stop:
		case <-ctx.Done():
		}
	}()

	ans, err := h.UI.Ask(wctx, q)
	if err == nil {
		return ans, false, nil
	}
	// The prompt was cut short. Distinguish "the harness owes a step" from a
	// genuine cancellation of the run itself: only the first is a wake, and
	// reporting the other as one would end a cancelled run politely instead of
	// unwinding it.
	if wctx.Err() != nil && ctx.Err() == nil && loop.PendingWork() {
		return Answer{}, true, nil
	}
	return Answer{}, false, err
}

// OnSubmit implements confirm_exit: the run only ends when the user says so.
func (h *Interactive) OnSubmit(ctx context.Context, exitMsg model.Message) error {
	if !h.Cfg.ConfirmExit {
		return nil
	}
	// The prompt normally means "the agent finished talking, what next?". When
	// the format-error breaker handed the session over it means something else,
	// and saying "ready" over a stalled agent is the kind of reassurance that
	// costs the human a turn: they have to work out from the transcript that
	// there is a failure to respond to at all.
	title := newTaskTitle
	if model.Extra(exitMsg)["exit_status"] == model.KindRepeatedFormatErr {
		title = stuckTitle
	} else if h.Loop != nil && h.Loop.Jobs != nil && h.Loop.Jobs.StillRunning() > 0 {
		title = waitingJobsTitle
	}
	for {
		ans, woke, err := h.askWaking(ctx, Question{Kind: AskNewTask, Title: title, Cfg: h.Cfg})
		if err != nil {
			return err
		}
		if woke {
			// A result the harness owes outranks the wait for a task: give the
			// step back to Run, whose next boundary drains the wake and asks the
			// model, so the report reaches the conversation without a human
			// having to type to unblock it. No messages: the wake text is
			// authored by the drain, not by this prompt.
			if h.Loop.OwedDeliveries() > 0 {
				return &model.Interrupt{Kind: model.KindUserInterruption}
			}
			// Compaction only: run it here, because here *is* the safe boundary
			// it was waiting for, and stay at the prompt. The user asked for a
			// summary, not for a turn.
			if h.Loop.CompactionPending() {
				h.Loop.CompactHere(ctx)
			}
			continue
		}
		switch {
		case ans.RePrompt:
			continue // /h, or /c on a config already in confirmation mode
		case ans.Finish || (h.slash && ans.Text == quitCommand):
			// The explicit way to agree the run is over. It is tested first
			// because a window's Finish carries no text: leaving it below the
			// empty-enter case would make "End this session" a keystroke
			// nobody pressed.
			return nil
		case ans.Text == "":
			// Enter is a no-op. Leaving is deliberate — the menu, the quit
			// chord, or closing the tab — so a stray keystroke at the end of a
			// turn re-asks instead of ending the run.
			continue
		case h.slash && ans.Text == "/u":
			// Continue in human mode, without recording a new task.
			return interruptUser("Switched to human mode.", model.KindUserInterruption)
		case h.slash && isModeCommand(ans.Text):
			continue // /y or /c: the mode changed, ask again (Python recurses)
		default:
			// The next thing typed at the ready line is the human continuing the
			// conversation, so it goes exactly as they typed it - the way the
			// first turn of a fresh run already arrives. Announcing it as a new
			// task asserted a boundary that is not there.
			return userWords(ans.Text, model.KindUserNewTask)
		}
	}
}

// NextHumanCommand implements human mode.
func (h *Interactive) NextHumanCommand(ctx context.Context) (string, bool) {
	if h.Cfg.Mode.Get() != "human" {
		return "", false
	}
	for {
		ans, woke, err := h.askWaking(ctx, Question{Kind: AskHuman, Title: promptLine(), Cfg: h.Cfg})
		if err != nil {
			return "", false
		}
		if woke {
			// Human mode never passes the drain at the top of Query - a user
			// command replaces the model's turn before it - so discharge the
			// debt here and then let Query run with it already in the history.
			if h.Loop.CompactionPending() {
				h.Loop.CompactHere(ctx)
			}
			if h.Loop.DeliverOwedNow() {
				return "", false // ask the model, now that it has something to read
			}
			continue // compaction alone: still the human's turn
		}
		if ans.RePrompt {
			continue
		}
		if h.Cfg.Mode.Get() != "human" {
			// /y or /c switched mode: query the model instead.
			return "", false
		}
		return ans.Text, true
	}
}

// OnMessageQueued implements agent.QueueNotifier: the loop has accepted a message
// it will deliver at the next step boundary, and a window that can show a card
// waiting should show it. Print mode draws nothing here - it prints the message
// when it arrives, and a printed line cannot sit waiting out of order.
//
// This may be called from another session's goroutine (a parent's job_send
// reaching its child), which is why the method below only posts.
func (h *Interactive) OnMessageQueued(m model.Message) {
	if q, ok := h.UI.(queueObserver); ok {
		q.MessageQueued(m)
	}
}

// OnCallOpened implements agent.CallOpener: the loop has just opened the result
// file for one of the calls this front end announced, so a window that streams live
// output into the card can start pointing at it. Print mode does not implement the
// other half and gets nothing forwarded, which is why this is an assertion and not
// a UI method - an empty method on every front end is the dead-code shape this
// package keeps deleting elsewhere.
func (h *Interactive) OnCallOpened(action model.Action, path string) {
	if c, ok := h.UI.(callObserver); ok {
		c.CallStarted(action, path)
	}
}

// OnInterrupt turns a cancelled turn into the interruption message, after
// letting the user comment on it (Python's step() except KeyboardInterrupt).
func (h *Interactive) OnInterrupt(ctx context.Context) error {
	if ctx.Err() != nil || !h.UI.Interactive() {
		return interruptUser("Temporary interruption caught.", model.KindUserInterruption)
	}
	ans, err := h.UI.Ask(ctx, Question{Kind: AskInterrup, Title: interruptionTitle(h.commandHint()), Cfg: h.Cfg})
	text := ans.Text
	// Python treats an empty comment or a bare mode command as a temporary
	// interruption; only real prose becomes the human's own message.
	if err != nil || ans.RePrompt || text == "" || (h.slash && isModeCommand(text)) {
		return interruptUser("Temporary interruption caught.", model.KindUserInterruption)
	}
	// The comment is the human's prose and travels as they wrote it: the role
	// already says who spoke, and "Interrupted by user:" was the harness putting
	// words in their mouth. The cancellation itself is not lost - it reaches the
	// model as the interrupted calls' results, the same as a refusal. The
	// branches above - "Temporary interruption caught." - are the harness
	// reporting a cancellation nobody commented on, and stay where they are.
	return userWords(text, model.KindUserInterruption)
}

// OnMessage forwards every history addition to the UI.
func (h *Interactive) OnMessage(m model.Message) {
	// Settle before forwarding: the forward is what rebuilds the transcript with
	// the real card, and the running placeholder has to be gone by then or the
	// step appears twice. It runs for every role rather than only tool results,
	// because the paths that end a step without a result - cancellation, an
	// interpreter panic, a refused action - are precisely the ones that would
	// otherwise strand a card reading "running" on a session that already
	// stopped.
	if is, ok := h.UI.(Issuer); ok {
		is.SettleCalls()
	}
	h.UI.Message(m)
}

// askerOf pulls the origin label out of a loop's template variables. The loop
// owns that map, so the seam that already carries the prompt context carries the
// attribution too, rather than Hooks growing a parameter every implementation
// would have to reason about.
func askerOf(tvars map[string]any) string {
	if tvars == nil {
		return ""
	}
	if s, ok := tvars["asker"].(string); ok {
		return s
	}
	return ""
}
