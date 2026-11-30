// Package ui is the human end of the agent: what it prints and what it asks.
// Both the Fyne GUI and the plain --print mode satisfy the same UI interface,
// and ui.Interactive adapts a UI to agent.Hooks.
package ui

import (
	"context"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/model"
)

// Question kinds: the five prompts agents/interactive.py actually contains.
const (
	AskConfirm = "confirm"  // execute these actions?
	AskNewTask = "new-task" // agent is ready for the next task
	// "limits" is retired, not deleted: old transcripts carry it as the kind of
	// prompt that was outstanding when a run ended (§5.14).
	AskHuman    = "human"        // human mode: command for the agent to run
	AskTask     = "task"         // what do you want to do?
	AskInterrup = "interruption" // Ctrl+C: type a comment
)

// Question is one blocking prompt.
type Question struct {
	Kind    string
	Title   string
	Actions []model.Action
	// Cfg lets the UI read and change the interactive mode: slash commands
	// write config.mode, so the mode a run started in is the mode the footer
	// reports and the one the next turn obeys.
	Cfg *agent.Config
	// Origin names the session that is actually waiting, when it is not the one
	// the human is looking at - a subagent's confirmation reaching its parent's
	// front end (docs/parallel-sessions.md §5.5, decision 13). Empty means the
	// conversation itself. Render it wherever the prompt is shown: a queue that
	// can hold two askers makes an unattributed prompt the default rather than
	// the exception.
	Origin string
}

// Answer is a UI's reply to a Question. Which fields matter depends on Kind.
type Answer struct {
	// Text is the rejection reason, the new task, or the human command.
	Text string
	// Reject means "do not execute these actions" (AskConfirm).
	Reject bool
	// RePrompt means the UI consumed a control command (help, mode switch on
	// the wrong mode) and the same question should be asked again.
	RePrompt bool
	// Finish agrees, at the ready prompt, that the run is over. It exists because
	// the window has no command line: typing "/quit" used to be the only way to
	// answer that question with "nothing more", and a front end with a menu bar
	// should say so with an action rather than with a word the model might also
	// have to read. A terminal still accepts the word; both mean this.
	Finish bool
}

// displayTitle is the one line a prompt is introduced by, in both front ends.
// When the question belongs to another session it says whose: the queue of §9.4
// means a subagent's ask can be the only thing on screen while the human believes
// they are watching their own conversation, and approving `rm -rf build/` under
// that belief is confirm mode's safety property quietly voided (§5.5).
func displayTitle(q Question) string {
	if q.Origin == "" {
		return q.Title
	}
	return "subagent " + q.Origin + " \u00b7 " + q.Title
}

// UI renders progress and asks questions. Reasoning and Content are called
// from the model's streaming goroutine with text chunks; the other methods
// come from the agent goroutine.
type UI interface {
	Reasoning(text string)
	Content(text string)
	// Message announces a message entering the history, which is where the
	// per-role headers are printed. It is called after any streamed chunks for
	// that message, so an implementation can skip text it already wrote.
	Message(m model.Message)
	// Ask blocks until the user has answered, or ctx is done.
	Ask(ctx context.Context, q Question) (Answer, error)
	// Interactive reports whether a human is on the other end (a terminal to
	// prompt on). Limits are never lifted without one.
	Interactive() bool
}

// SlashUser is the optional half of UI for a front end whose input line doubles as
// a command line. A terminal has no menu, so commands like /y and /quit are the only
// way to reach those things and typed text has to be read as commands. A window
// has a menu bar and chords, and reading its input the same way would let a
// sentence that happens to start with "/" act as a control the human never meant
// to give — while the text the model was supposed to receive gets swallowed.
//
// Absence means true, so the terminal and every existing fake keep the behaviour
// they have always had and only the window has to say otherwise.
type SlashUser interface {
	UsesSlashCommands() bool
}

// Issuer is the optional half of UI that a step announces to when its actions
// actually start running, and again when the results come back. It exists
// because the transcript is derived from messages: a card can only be drawn once
// the tool result exists, so a command that runs for two minutes shows *nothing*
// for two minutes. A human watching an idle-looking window cannot tell "thinking"
// from "hung", and this one could not - they stopped and resumed a session that
// was working fine.
//
// Optional rather than a UI method because only a front end with a canvas has
// anything to say: Print streams text and needs no such notice, and forcing an
// empty method on it and on every test fake to satisfy an interface nobody calls
// it through is the dead-code shape this package has been deleting elsewhere.
// Displayed is the window's memory of its own tab strip, implemented by the
// session store (cmd/mini asserts the binding). It is written when a session is
// attached and when its tab closes, so what a crashed process left behind is
// exactly what the human was looking at - which is the whole reason the record
// lives in the database rather than in the window.
//
// Deliberately narrow: one setter, no reader. The window knows which sessions it
// holds without asking the store, and the store's copy is for the *next* process,
// so giving this side a read would invite it to treat its own stale write as
// news.
type Displayed interface {
	SetShownOrder(id string, order int) error
}

// SessionSummary is one row a session list can be built from. The fields are the
// things a human actually uses to recognise a session - what it was called, which
// checkout it belongs to, when it last moved - plus the id that addresses it, which
// is never shown: a UUID is precisely the identifier nobody can pick out of a list by
// remembering it, and a picker that asked for one would be a picker you can only use
// by first running `mini sessions` elsewhere.
//
// Only top-level sessions are listed anywhere this feeds. A subagent is not something
// a human goes looking for on its own - they look for the conversation that made it -
// so it is not a row; it is part of what restoring its parent brings back
// (shell.restoreSessions).
type SessionSummary struct {
	ID      string
	Title   string
	Project string
	// UpdatedAt is milliseconds since the epoch, as the store keeps it: the
	// session's own last write.
	UpdatedAt int64
	// LastActive is the newest activity anywhere in the session's tree, subagents
	// included - so a parent whose helper is still working is not listed as idle at
	// the moment its own row went quiet. It is the column a human sorts by, and it
	// comes from session.Store.TreeActivity, the same aggregate the collector groups
	// by, so the list and the sweep cannot disagree about when a tree last moved.
	// 0 means the caller had nothing to offer and UpdatedAt decides.
	LastActive int64
}

// AgentSummary is one subagent row from the sessions table. The Agents pane
// is driven by these rows, not by the GUIs currently attached to the window:
// a helper that finished is still part of the top-level session's history.
type AgentSummary struct {
	ID        string
	Title     string
	CreatedAt int64
}

// callObserver is the optional half of UI that watches a running tool call's
// output. It pairs with agent.CallOpener: the loop opens a call's result file
// before executing it, and this is where the path lands, so a card can follow the
// command instead of waiting for it.
type callObserver interface {
	CallStarted(action model.Action, path string)
}

// queueObserver is the optional half of UI that shows a message the loop has
// been given but not yet taken. It pairs with agent.QueueNotifier: the notice can
// come from another session's goroutine, so an implementation posts.
type queueObserver interface {
	MessageQueued(m model.Message)
}

type Issuer interface {
	// IssueCalls is called as the step's actions begin executing, after any
	// confirmation has been answered.
	IssueCalls(actions []model.Action)
	// SettleCalls is called when a message enters the history, which is the
	// earliest point the results can have arrived - and it also fires on the
	// cancel and error paths, so a card cannot be left running over a session
	// that already stopped.
	SettleCalls()
}
