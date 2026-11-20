package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// What a probe asks, and how much it lets the model answer.
//
// The question is "will this name produce tokens?", so the prompt is one line
// and the budget is a rounding error next to a real turn. But it is 128 and not
// 16 on purpose: mini's models think before they speak, and a reasoning model
// spends its whole allowance on reasoning_content before the first word of
// content at any small number. A probe that fails because of its own budget
// tells a human that the perfectly good model they just configured is broken,
// which is the one thing a verify step must never do; 128 tokens is enough to
// say one word after a short thought, and the caller's context still bounds a
// model that decides to monologue.
const (
	probePrompt    = "Reply with exactly one word."
	probeMaxTokens = 128
)

// TestModel asks one model one trivial question and returns what it said, for
// the first-run setup wizard's "verify the model actually works" step: a green
// tick there has to mean this server answered *this* name, and a red one has to
// carry a sentence the human can act on rather than "error". The returned text
// is the reply, trimmed, so the UI can echo what the model said back at the
// person who is deciding whether the endpoint they just typed is the right one.
//
// The caller owns the timeout. Nothing here bounds the request: the shared HTTP
// client has no Timeout because streams go legitimately quiet while a server
// queues and prefills, so a probe handed context.Background() can sit on a hung
// endpoint until the window is closed. Pass a context with a deadline (tens of
// seconds is right for a first run - the model may have to be paged in) and
// render its expiry as "still not answering" rather than as a broken model.
//
// model is the name to probe and need not be s.Model - that is the point during
// setup, where the human is choosing a name rather than reliving the one in the
// config. It is sent as the request's model field verbatim (trimmed); s.Model is
// never written to, so a probe of a candidate cannot decide the session's model
// by accident. A blank model falls back to s.Model, which is the "check what I
// am already configured with" reading; when both are empty the caller gets an
// error instead of a request whose model field is empty.
//
// ONE request, always. It calls Sushi.attempt directly instead of going through
// retryStream, so the budget is one by construction rather than by an override
// that a later refactor could drop, and no backoff wait is ever armed - the
// schedule is 4s to 60s per step and Query's budget is ten attempts, which is
// minutes of a frozen wizard. A failed verification is shown immediately,
// because the human is looking at a wrong base URL or a wrong key and the retry
// loop's opinion about whether that might fix itself is worth nothing to them.
// The same reasoning already makes a non-retryable *APIError* return at once in
// both paths (abortOn: 401, 403, 404, and a 400 typed invalid_request_error), so
// an auth failure is reported as an auth failure on the first trip.
//
// The payload is built here rather than by requestBody, and that is the
// substantive difference. requestBody always advertises the full tool set and
// always projects the conversation; using it for a probe would (a) pay the
// prefill of every tool schema - the largest part of a mini request - to ask for
// one word, (b) hand the model bash as the obvious way to "reply with one word",
// and (c) make the check depend on tool-call plumbing that is not the question
// being asked. So the body is a model name, one user turn, a bounded max_tokens
// (see probeMaxTokens for why it is 128 rather than one word's worth), and no
// tools key at all. Temperature, reasoning_effort and
// parallel_tool_calls are left to the server's defaults for the same reason: a
// probe measures reachability and response, not this session's sampling policy.
//
// stream stays true and the SSE body is read with a nil Handler - retryStream's
// "stream but show nobody" - instead of asking for a single JSON completion. Not
// caution about a flag: this package's only response reader is readStream, which
// parses "data:" frames and ends with "the model stream ended without any
// chunks" on anything else, so a stream:false probe would need a second decoder
// written and tested for exactly one call site; and a server that ignores the
// flag would answer with the streaming body anyway, so the second decoder would
// not even be a guarantee. Asking for the shape these servers already emit, and
// reading it with the reader that has the tests, is the smaller of the two risks.
//
// The request gate is NOT skipped, and that is the one requirement here that
// could not be met as posed. attempt takes its slot for the whole request and
// response, which is the property docs/parallel-sessions.md §5.7 rules the limit
// on - "answers in progress", opt-out-free so that no client can quietly step
// around the box's one real limit - and a probe is a chat completion that
// reaches the GPU like any other. Going unbudgeted around four in-flight
// generations would be exactly the hole the gate exists not to have; the GET
// /v1/models listing gets away with bypassing it only because it is not a
// completion at all (see the comment on the window cache). What makes holding a
// slot acceptable here is the bounded max_tokens: the hold is a hundred-odd
// decoded tokens at most, not a 40-minute trace. If a wizard ever needs to probe while the box is
// saturated, the honest change is a second, one-slot probe Gate rather than no
// gate. s.OnGateWait fires for the wait, so a front end can say "queued" instead
// of looking hung.
//
// Cost and stats: nothing is added to GLOBAL_STATS and nothing is priced. Query
// does both after the fact (s.cost then GLOBAL_STATS.Add); a probe calls neither,
// so a verification moves no run's cost line, prints no split in no footer, and
// above all does not consume one of a MINI_GLOBAL_CALL_LIMIT'd session's calls
// for a request the session never made. Nor does it reach a trajectory: the reply
// comes back as a plain string, not a Message, so there is nothing for a
// transcript to record and no context for the loop to carry. The tokens are
// nonetheless real and do cost the box something - that is the price of asking.
func (s *Sushi) TestModel(ctx context.Context, model string) (string, error) {
	name := strings.TrimSpace(model)
	if name == "" {
		name = strings.TrimSpace(s.Model)
	}
	if name == "" {
		return "", errors.New("model test: neither the probe nor this client names a model")
	}

	st, err := s.probeAttempt(ctx, name)
	if err != nil {
		// The three failures a person can act on come out of attempt with their
		// own words already - "could not reach URL: ..." for a transport
		// failure, "http 404: ..." (APIError.Status and the server's message)
		// for a refusal - so they are wrapped, not rewritten: the name says
		// which candidate this was and errors.As still finds the *APIError for a
		// caller that wants to branch on the status.
		return "", fmt.Errorf("testing %s: %w", name, err)
	}
	text := strings.TrimSpace(st.content.String())
	if text != "" {
		return text, nil
	}
	// A 200 that produced no words is its own answer, and it is worth naming
	// which of the three shapes it was, because only one of them means the model
	// is at fault. Reaching for a tool although none was offered is a server-side
	// tool_choice that will break ordinary turns too; reasoning without content is
	// this probe's own budget running out mid-thought, which says the server
	// answered and the wording of the question did not; and finish_reason says
	// whether it stopped with nothing to say or was cut off doing something.
	//
	// Note what is *not* an error here: text that arrived and was then truncated
	// (finish_reason "length") is a model that works, and the wizard wants the
	// words it did manage to say.
	reason := st.finishReason
	if reason == "" {
		reason = "none reported"
	}
	note := ""
	switch {
	case len(st.toolCalls) > 0:
		note = ", and answered with a tool call although none was offered - the server is forcing one"
	case st.reasoning.Len() > 0:
		note = ", although it did produce reasoning text - this probe's output budget ran out before it spoke"
	}
	return "", fmt.Errorf("testing %s: the model answered but produced no text (finish_reason %s%s)", name, reason, note)
}

// probeAttempt makes the single request TestModel is allowed to make. It exists
// as its own function so the one-call rule is visible in the code shape, not
// only asserted by a test: there is no loop here to get a second opinion about.
func (s *Sushi) probeAttempt(ctx context.Context, name string) (*stream, error) {
	payload, err := s.payloadFor(map[string]any{
		"model":      name,
		"messages":   []Message{{"role": "user", "content": probePrompt}},
		"stream":     true,
		"max_tokens": probeMaxTokens,
	})
	if err != nil {
		return nil, err
	}
	return s.attempt(ctx, payload, nil)
}
