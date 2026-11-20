package ui

import (
	"strings"

	"testing"

	"fyne.io/fyne/v2/test"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// The transcript header is where a session says which extent it ran against,
// so the window mini resolved at startup - and who reported it - has to reach
// it. It stays out of the line until something resolved one way or the other:
// "window unknown" is not news a user asked for.
func TestSessionHeaderLineStatesTheWindow(t *testing.T) {
	got := sessionHeaderLine("qwen", "http://127.0.0.1:1234", "mini.yaml", "01a1",
		"1048576 tok (server)")
	for _, want := range []string{"qwen @ http://127.0.0.1:1234", "config mini.yaml",
		"1048576 tok (server)", "session 01a1"} {
		if !strings.Contains(got, want) {
			t.Errorf("header %q missing %q", got, want)
		}
	}
	if strings.Index(got, "1048576") > strings.Index(got, "session") {
		t.Errorf("the window outranked the session id: %q", got)
	}

	if got := sessionHeaderLine("qwen", "http://h", "mini.yaml", "", ""); got !=
		"mini-go "+agent.Version+" · qwen @ http://h · config mini.yaml" {
		t.Errorf("header without window or session = %q", got)
	}
}

// TestGUIHeaderCarriesTheResolvedWindow keeps the wiring honest: the number
// rides from the model client through NewGUI into the transcript.
func TestGUIHeaderCarriesTheResolvedWindow(t *testing.T) {
	c := newConfig("confirm")
	l := &agent.Loop{Cfg: c, Model: outputs(t, "echo hi"), Env: &env.Local{}}
	q := newTestQueue(t)
	g := NewGUI(GUIOptions{
		Cfg: c, Loop: l, ConfigName: "mini", App: test.NewApp(), Post: q.add,
		Model: &model.Sushi{
			Model: "test-model", BaseURL: "http://127.0.0.1:1",
			ContextWindow: 1048576, ContextWindowSource: model.ContextFromServer,
		},
	})
	p := attachPane(g, q)

	p.do(func() { p.prepareTranscript() })
	all := p.transcript()
	if !strings.Contains(all, "1048576 tok (server)") {
		t.Errorf("the transcript lost the resolved window:\n%s", all)
	}
}

// TestRunStatsTotals is the footer's own contract: money appears here and nowhere
// else, the token figures are the run's totals split into what was read and what
// was written, and a non-zero cost is never printed as zero.
// TestCardInputIsTheStepsNewTokens is the fix for a card that printed the size of
// the conversation as if it were the size of the turn. prompt_tokens is per request
// and every request re-sends the whole projected context, so the step's own input is
// what the cache could not serve - the same number the priced input half uses.
func TestCardInputIsTheStepsNewTokens(t *testing.T) {
	m := model.Message{"role": "assistant", "content": "answer",
		"extra": map[string]any{
			"cost": 0.0002,
			"model_stats": map[string]any{
				"prompt_tokens":     36000.0,
				"completion_tokens": 146.0,
				"total_tokens":      36146.0,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 35751.0,
				},
			},
		}}
	b, show, _ := messageBlock(m, "hdr", "T", func() {}, nil)
	if !show {
		t.Fatal("the turn was not shown")
	}
	if b.stats.In != 249 {
		t.Errorf("card in = %d, want 249 - the 36000-token prompt is the context, not the step", b.stats.In)
	}
	if b.stats.Out != 146 {
		t.Errorf("card out = %d, want 146", b.stats.Out)
	}
	// The card's two numbers are now on one basis: 249 tokens read is what the
	// input half was priced from, not 36000.
	if got := cardHeaderText("", "LLM output", "", b.stats); got != "LLM output \u00b7 in: 249 out: 146" {
		t.Errorf("header = %q", got)
	}
	// And a usage object with no cache reported is all-new input, not zero.
	b2, _, _ := messageBlock(model.Message{"role": "assistant", "content": "x",
		"extra": map[string]any{"model_stats": map[string]any{
			"prompt_tokens": 900.0, "completion_tokens": 20.0}}}, "hdr", "T", func() {}, nil)
	if b2.stats.In != 900 {
		t.Errorf("cold-call in = %d, want the whole prompt", b2.stats.In)
	}
}

func TestRunStatsTotals(t *testing.T) {
	full := runStatsText(agent.Snapshot{Calls: 4, Cost: 0.28, CostIn: 0.26, CostOut: 0.02,
		TokensIn: 41000, TokensOut: 1016, CtxTokens: 9000, CtxReported: true},
		"yolo", false, 32000)
	for _, want := range []string{"$0.28 (in $0.26/out $0.02)", "in: 41000 out: 1016", "ctx 9k (28%)"} {
		if !strings.Contains(full, want) {
			t.Errorf("footer %q missing %q", full, want)
		}
	}
	// The old footer printed the last call's total_tokens between two to-date
	// figures, which read as the sum of the cards above it. There is no such
	// number to print any more.
	if strings.Contains(full, "tok ") || strings.Contains(full, "tok ") {
		t.Errorf("an unlabelled token total is back: %q", full)
	}

	// No pricing configured: a cost of zero is simply absent, and the totals that
	// are known still show. Nothing is invented.
	bare := runStatsText(agent.Snapshot{Calls: 1, TokensIn: 10, TokensOut: 2}, "yolo", false, 0)
	if strings.Contains(bare, "$") {
		t.Errorf("a free run was priced anyway: %q", bare)
	}
	if !strings.Contains(bare, "in: 10 out: 2") {
		t.Errorf("token totals missing: %q", bare)
	}
	// A long run reads coherently: the input total is the summed uncached suffix
	// of each request, so it sits *below* the context size rather than twenty times
	// above it. Adding the raw prompt counts instead would print "in: 820000"
	// beside "ctx 40k" and read as a broken counter.
	tokens := runStatsText(agent.Snapshot{Calls: 40, TokensIn: 12000, TokensOut: 4000,
		CtxTokens: 40000, CtxReported: true}, "yolo", false, 262144)
	if !strings.Contains(tokens, "in: 12000 out: 4000") || !strings.Contains(tokens, "ctx 40k (15%)") {
		t.Errorf("a long run's totals read wrong: %q", tokens)
	}

	// A known total with unknown halves prints the total alone, not "$0 (in $0/
	// out $0)": a zero here means "this model reported no split".
	one := runStatsText(agent.Snapshot{Calls: 1, Cost: 0.4}, "yolo", false, 0)
	if !strings.Contains(one, "$0.40") || strings.Contains(one, "in $") {
		t.Errorf("unsplit cost rendered as %q", one)
	}

	// And the rounding this whole change is about: a summarizer model's turn can
	// cost fractions of a cent. That must not read as free.
	for v, want := range map[float64]string{
		0.28: "$0.28", 0.00018: "$0.0002",
		// A charge with no digits left at four decimals keeps its mantissa
		// rather than becoming "$0.0000" and reading as free.
		0.0000004: "$4e-07",
	} {
		if got := money(v); got != want {
			t.Errorf("money(%v) = %q, want %q", v, got, want)
		}
	}
	// The cost part disappears entirely rather than showing "$0".
	if got := costText(0, 0, 0); got != "" {
		t.Errorf("costText on nothing = %q, want empty", got)
	}
}

func TestRunStatsContextPercent(t *testing.T) {
	// CtxReported is set in the percent tests because they are about the
	// arithmetic; the estimated form is asserted separately below.
	snap := agent.Snapshot{Calls: 2, Cost: 0.1, CtxTokens: 131072, CtxReported: true}
	if got := runStatsText(snap, "confirm", false, 262144); !strings.Contains(got, "ctx 131k (50%)") {
		t.Errorf("runStatsText = %q", got)
	}
	// No anchor under it at all, and the footer says so. This is the number the
	// compaction trigger is judged on, and an unanchored one is chars/4 from the
	// first token - a different kind of figure than an anchored one, and worth a
	// character to tell apart.
	if got := runStatsText(agent.Snapshot{Calls: 2, CtxTokens: 131072}, "confirm", false, 262144); !strings.Contains(got, "ctx ~131k (50%)") {
		t.Errorf("an estimated context was reported as measured: %q", got)
	}
	if got := runStatsText(agent.Snapshot{Calls: 1, CtxTokens: 400000}, "yolo", true, 262144); !strings.Contains(got, "ctx ~400k OVER") {
		t.Errorf("an estimated overage lost its tilde: %q", got)
	}
	if got := runStatsText(agent.Snapshot{Calls: 1, CtxTokens: 400000, CtxReported: true}, "yolo", true, 262144); !strings.Contains(got, "ctx 400k OVER") {
		t.Errorf("a reported overage grew a tilde: %q", got)
	}
	if got := runStatsText(snap, "confirm", false, 0); strings.Contains(got, "ctx") {
		t.Errorf("an unresolved window invented a percentage: %q", got)
	}
}
