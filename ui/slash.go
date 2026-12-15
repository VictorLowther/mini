package ui

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/memory"
	"github.com/VictorLowther/mini/model"
)

// modeCommands is InteractiveAgent._MODE_COMMANDS_MAPPING.
var modeCommands = map[string]string{"/u": "human", "/c": "confirm", "/y": "yolo"}

func isModeCommand(s string) bool { _, ok := modeCommands[s]; return ok }

// quitCommand ends the run at the exit prompt. Leaving is always deliberate:
// an empty enter there is a no-op, and ctrl-c opens the same exit dialog.
const quitCommand = "/quit"

// helpText is the /h block.
const helpText = `/y to switch to yolo mode (execute LM commands without confirmation)
/c to switch to confirmation mode (ask for confirmation before executing LM commands)
/u to switch to human mode (execute commands issued by the user)
/m to enter multiline comment
/t to show or hide the model's thinking text
/remember <text> to add one lesson to this project's learned.md
/remember global <text> to add one lesson to the common margin, true in every project
/memory to show the memory files and how to edit one
/memory global to show the common margin's files
/memory consolidate to rewrite summary.md from them, using a subagent
/memory global consolidate to rewrite the common margin's summary
/quit to leave when the agent is ready (empty enter re-asks, never quits)`

// promptLine is the "> " input marker.
func promptLine() string { return "> " }

// slash applies the /y /c /u /h /m /remember /memory commands to one input line, the way
// _prompt_and_handle_slash_commands does, and reports whether the caller must
// re-prompt ("Already in <mode> mode."). cfg.Mode.Get() is updated in place.
//
// readMore supplies the /m multiline body. l is the session whose memory the memory
// commands write; it is a parameter rather than a field because this function is the
// whole command line and a test can hand it a loop with no store behind it.
func slash(ctx context.Context, cfg *agent.Config, l *agent.Loop, input string, out io.Writer, readMore func() string) (text string, reprompt bool) {
	switch input {
	case "/m":
		return readMore(), false
	case "/h":
		fmt.Fprintf(out, "Current mode: %s\n%s\n", cfg.Mode.Get(), helpText)
		return "", true
	}
	// The memory commands take an argument, so they are matched on their first word and
	// everything after it. Bare `/memory` is the common form - it is what a human types when
	// they do not know what else to type - and the first version of this split on a space
	// that had to be there, so `/memory` alone fell through and was sent to the model as
	// ordinary text. A test caught it; a user would have seen the terminal accept the line
	// and then run whatever they were mid-way through talking about.
	word, arg := input, ""
	if i := strings.IndexByte(input, ' '); i >= 0 {
		word, arg = input[:i], strings.TrimSpace(input[i+1:])
	}
	switch word {
	case "/remember":
		fmt.Fprintln(out, rememberLine(l, arg))
		return "", true
	case "/memory":
		fmt.Fprintln(out, memoryLine(ctx, l, arg, out))
		return "", true
	}

	if target, ok := modeCommands[input]; ok {
		if cfg.Mode.Get() == target {
			fmt.Fprintf(out, "Already in %s mode.\n", cfg.Mode.Get())
			return "", true
		}
		cfg.Mode.Set(target)
		fmt.Fprintf(out, "Switched to %s mode.\n", target)
		return input, false
	}
	return input, false
}

// confirmationTitle is the question the gate asks. The hint is the front end's own:
// a terminal has /h and no menu, a window has a menu bar and no slash commands,
// and a prompt pointing at an affordance the reader does not have is worse than
// one pointing at nothing.
func confirmationTitle(n int, why, hint string) string {
	base := fmt.Sprintf("Execute %d action(s)? Enter to confirm, type a comment to reject%s", n, hint)
	if why == "" {
		return base
	}
	// The reason is the part a human can act on. "Whitelisted" and "asked" look
	// identical from the outside, and someone who is nagged without being told
	// what would stop the nagging turns the gate off instead of fixing the
	// pattern - which is how a security control dies.
	return base + "\nWhy it is asking: " + why
}

const newTaskTitle = "Agent is ready. Type a new task."

// waitingJobsTitle is the same prompt while jobs are still running: text typed
// there steers a live agent rather than starting a new task, so calling it a
// new task would misdescribe what the keystroke does.
const waitingJobsTitle = "Agent is waiting on background jobs."

// stuckTitle is the same AskNewTask prompt worded for the one case where the
// agent is not ready but stalled: its tool calls kept failing, and the harness
// stopped asking the model and started asking the human.
const stuckTitle = "Agent stopped after repeated tool call failures. Type what it should do instead."

// interruptionTitle is the same front-end-aware wording for the post-cancel line.
func interruptionTitle(hint string) string {
	if hint == "" {
		return "Interrupted. Type what it should do instead."
	}
	return "Interrupted. Type a comment or command (/h for available commands)"
}

// TaskPrompt is the opening question when no -t/--task was given.
const TaskPrompt = "What do you want to do?"

// interruptUser raises the message shape Python's _interrupt() builds: the
// harness speaking *about* an exchange, under the interrupt_type that says so.
func interruptUser(content, itype string) error {
	return &model.Interrupt{
		Kind:     model.KindUserInterruption,
		Messages: []model.Message{{"role": "user", "content": content, "extra": map[string]any{"interrupt_type": itype}}},
	}
}

// userWords is interruptUser for the cases where the text came off the keyboard.
// The harness still prefixes it with the sentence the model needs ("Interrupted
// by user: ..."), but a front end must not have to see through that wrapper to
// work out who to show it as, so the message says who spoke. Carried, exactly
// like Question.Origin (decision 13): attribution that is derived is
// attribution that is wrong the first time somebody adds a kind.
func userWords(content, itype string) error {
	return &model.Interrupt{
		Kind: model.KindUserInterruption,
		Messages: []model.Message{{"role": "user", "content": content, "extra": map[string]any{
			"interrupt_type": itype, userTypedKey: true,
		}}},
	}
}

// firstLine is the one-line summary of a multi-line message or task.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

// rememberLine is /remember's whole output: what memory reported, or why it did not.
//
// The Message is printed whole rather than paraphrased. It is the only place a cap
// eviction, a dedupe or a shortening reaches the human who typed the command, and §9.4's
// "count, don't drop" is a rule about reporting, not about files.
func rememberLine(l *agent.Loop, text string) string {
	global := false
	if text == "global" {
		return "usage: /remember global <one line> - what should the next session know in every project?"
	}
	if strings.HasPrefix(text, "global ") {
		global = true
		text = strings.TrimSpace(strings.TrimPrefix(text, "global "))
	}
	if strings.TrimSpace(text) == "" {
		if global {
			return "usage: /remember global <one line> - what should the next session know in every project?"
		}
		return "usage: /remember <one line> - what should the next session know about this project?"
	}
	msg, err := rememberLesson(l, text, global)
	if err != nil {
		return "could not remember that: " + err.Error()
	}
	return msg
}

// memoryLine is /memory and its one subcommand. It returns text to print rather than an
// error because the command line has exactly one way to say anything, and it is a line.
//
// The subcommand set is deliberately one word. §7.8's whole forgetting argument is that
// oh-my-pi offers `/memory clear`, which deletes the entire project memory root, and no
// way to remove a single entry - so the coarse operation is the one that gets a key
// binding and the careful one does not. mini inverts that, and a `/memory clear` added
// here later would put the mistake back with a friendlier name on it.
func memoryLine(ctx context.Context, l *agent.Loop, sub string, out io.Writer) string {
	global := false
	if sub == "global" || strings.HasPrefix(sub, "global ") {
		global = true
		sub = strings.TrimSpace(strings.TrimPrefix(sub, "global"))
	}
	m := (*memory.Memory)(nil)
	if l != nil {
		m = l.Memory
		if global {
			m = l.GlobalMemory
		}
	}
	root := ""
	if m != nil {
		root = m.Root()
	}
	if root == "" {
		if global {
			return errNoGlobalMemory.Error()
		}
		return errNoMemoryRoot.Error()
	}
	label := "memory"
	if global {
		label = "global memory"
	}
	switch sub {
	case "":
		text, err := memoryReport(root, label)
		if err != nil {
			return "could not read the memory files: " + err.Error()
		}
		return text
	case "consolidate":
		// The run is a model call, so it says it started before it starts: a terminal
		// that sits still for thirty seconds looks like a terminal that ignored the
		// command, and the tempting move is to press enter again.
		fmt.Fprintf(out, "consolidating: a subagent is reading both files and rewriting %s.\n", memory.SummaryFile)
		var msg string
		var err error
		if global {
			msg, err = l.ConsolidateGlobalMemory(ctx)
		} else {
			msg, err = l.ConsolidateMemory(ctx)
		}
		if err != nil {
			// §9.4's other rule: never report a consolidation that has not happened.
			// This line is the difference between "the summary is being rebuilt" and
			// "the summary is stale and here is why".
			return "consolidation wrote nothing: " + err.Error()
		}
		return msg
	default:
		return fmt.Sprintf("/memory %s is not a command. The subcommands are `consolidate` and `global [consolidate]`; to forget one lesson, delete its line in %s.", sub, memory.LearnedFile)
	}
}
