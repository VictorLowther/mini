package ui

import (
	"fmt"
	"strings"

	"github.com/VictorLowther/mini/model"
)

// The wording of the prompts lives apart from the hooks that ask them. These
// lines outlived the command line: a window reaches every action through a menu
// or a chord, but it still asks the same questions in the same words.

// promptLine is the human-mode input marker.
func promptLine() string { return "> " }

// confirmationTitle is the question the gate asks. The reason is the part a
// human can act on: "whitelisted" and "asked" look identical from the outside,
// and someone nagged without being told what would stop the nagging turns the
// gate off instead of fixing the pattern - which is how a security control dies.
func confirmationTitle(n int, why string) string {
	base := fmt.Sprintf("Execute %d action(s)? Enter to confirm, type a comment to reject", n)
	if why == "" {
		return base
	}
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

// interruptionTitle is the line after a cancelled turn.
func interruptionTitle() string { return "Interrupted. Type what it should do instead." }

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

// userWords is interruptUser for the cases where the text came from the human.
// The message says who spoke: a front end must not have to see through a
// harness-written wrapper to work out who to show it as, and attribution that
// is derived is attribution that is wrong the first time somebody adds a kind.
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
