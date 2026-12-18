package ui

import (
	"context"
	"errors"

	"github.com/VictorLowther/mini/model"
)

// The hook tests need a UI that says what the human did, not one that parses a
// line of text. scriptedUI is that surface: it records every question and every
// rendered chunk, and answers from a queue. An empty queue is the fake's EOF -
// a question nobody arranged to have answered must end a run, not spin on it.

// errNoScriptedAnswer stops a test whose script ran out instead of inventing a
// reply that would let the loop continue into a turn the test never described.
var errNoScriptedAnswer = errors.New("no scripted answer for prompt")

type scriptedReply struct {
	answer Answer
	err    error
}

func answered(a Answer) scriptedReply { return scriptedReply{answer: a} }

func failing(err error) scriptedReply { return scriptedReply{err: err} }

type harness struct {
	ui *scriptedUI
}

func newHarness(replies ...scriptedReply) *harness {
	return &harness{ui: &scriptedUI{replies: replies, interactive: true}}
}

// scriptedUI implements UI. Nothing here streams to a terminal: the recorded
// chunks are the assertions, so a chunk written twice is a bug the test sees.
type scriptedUI struct {
	replies   []scriptedReply
	kinds     []string
	titles    []string
	content   []string
	reasoning []string
	messages  []model.Message

	interactive bool
}

func (u *scriptedUI) Reasoning(text string) { u.reasoning = append(u.reasoning, text) }

func (u *scriptedUI) Content(text string) { u.content = append(u.content, text) }

func (u *scriptedUI) Message(m model.Message) { u.messages = append(u.messages, m) }

func (u *scriptedUI) Interactive() bool { return u.interactive }

func (u *scriptedUI) Ask(ctx context.Context, q Question) (Answer, error) {
	u.kinds = append(u.kinds, q.Kind)
	u.titles = append(u.titles, q.Title)
	if err := ctx.Err(); err != nil {
		return Answer{}, err
	}
	if len(u.replies) == 0 {
		return Answer{}, errNoScriptedAnswer
	}
	reply := u.replies[0]
	u.replies = u.replies[1:]
	return reply.answer, reply.err
}
