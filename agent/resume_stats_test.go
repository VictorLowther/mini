package agent

import (
	"testing"

	"github.com/VictorLowther/mini/model"
)

// The footer a reopened tab shows before the human types anything. Resume folds the
// stored turns with the same readers a live run uses, so a restored total and a live
// one are the same quantity -- and it invents nothing it cannot read.

func storedTurn(content string, extra map[string]any) model.Message {
	m := model.Message{"role": "assistant", "content": content}
	if extra != nil {
		m["extra"] = extra
	}
	return m
}

func usageStats(prompt, cached, completion float64) map[string]any {
	return map[string]any{"model_stats": map[string]any{
		"prompt_tokens":     prompt,
		"completion_tokens": completion,
		"prompt_tokens_details": map[string]any{
			"cached_tokens": cached,
		},
	}}
}

func TestResumeSeedsTheFooterFromStoredTurns(t *testing.T) {
	l := &Loop{}
	// The caller seeds these from the session row, exactly as host.Open does.
	l.Cost, l.NCalls = 1.25, 3

	msgs := []model.Message{
		{"role": "user", "content": "the task"},
		storedTurn("first", mergeExtra(usageStats(1000, 800, 20), map[string]any{
			"cost_in": 0.002, "cost_out": 0.0001,
		})),
		{"role": "user", "content": "observation", "tool_call_id": "1"},
		storedTurn("second", mergeExtra(usageStats(2000, 500, 30), map[string]any{
			"cost_in": 0.003, "cost_out": 0.0002,
			"response": map[string]any{
				"timings": map[string]any{"predicted_per_second": 41.5},
			},
		})),
	}
	l.Resume(msgs)

	snap := l.Snapshot()
	if snap.Calls != 3 || snap.Cost != 1.25 {
		t.Errorf("Calls/Cost = %d/%v, want the row-seeded 3/1.25", snap.Calls, snap.Cost)
	}
	// Input is the UNCACHED suffix of each request: 200 + 1500. Summing raw
	// prompts would report 3000 and read as a broken counter (section 8.19).
	if snap.TokensIn != 1700 {
		t.Errorf("TokensIn = %d, want 1700", snap.TokensIn)
	}
	if snap.TokensOut != 50 {
		t.Errorf("TokensOut = %d, want 50", snap.TokensOut)
	}
	// Epsilon, not equality: these are sums of float64 money, and the third
	// decimal of a fraction of a cent is exactly where exact comparison starts
	// failing for reasons that have nothing to do with the code.
	if !closeTo(snap.CostIn, 0.005) || !closeTo(snap.CostOut, 0.0003) {
		t.Errorf("cost halves = %v/%v, want 0.005/0.0003", snap.CostIn, snap.CostOut)
	}
	// The context anchors on the NEWEST reply that reported usage.
	if snap.CtxTokens != 2000 || !snap.CtxReported {
		t.Errorf("ctx = %d (reported %v), want 2000 anchored", snap.CtxTokens, snap.CtxReported)
	}
	if snap.ModelTokPerSec != 41.5 {
		t.Errorf("tok/s = %v, want the last call's 41.5", snap.ModelTokPerSec)
	}
}

// TestResumeSeedsFromEitherUsageShape is why the seed calls model.UsageOf rather than
// reading one key: a turn that just arrived carries usage under response, a turn read
// back out of the store carries the folded model_stats, and a seeder that checked only
// one of them reports zero for transcripts that do have the numbers.
func TestResumeSeedsFromEitherUsageShape(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"model_stats": usageStats(4000, 1000, 12),
		"response": {"response": map[string]any{
			"usage": map[string]any{
				"prompt_tokens":     4000.0,
				"completion_tokens": 12.0,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 1000.0,
				},
			},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			l := &Loop{}
			l.Resume([]model.Message{storedTurn("a", extra)})
			snap := l.Snapshot()
			if snap.TokensIn != 3000 || snap.TokensOut != 12 {
				t.Errorf("tokens = %d/%d, want 3000/12 from the %s shape", snap.TokensIn, snap.TokensOut, name)
			}
			if snap.CtxTokens != 4000 {
				t.Errorf("ctx = %d, want 4000", snap.CtxTokens)
			}
		})
	}
}

func TestResumeInventsNothingItCannotRead(t *testing.T) {
	l := &Loop{}
	l.Cost, l.NCalls = 0.5, 2
	l.Resume([]model.Message{
		{"role": "user", "content": "task"},
		storedTurn("no usage at all", map[string]any{"cost": 0.25}),
	})
	snap := l.Snapshot()
	if snap.Calls != 2 || snap.Cost != 0.5 {
		t.Errorf("the row's own figures were not carried: %+v", snap)
	}
	// Zero, and the formatters omit zero -- so the footer shows no cost split, no
	// token group and no ctx, rather than claiming the run read nothing.
	if snap.TokensIn != 0 || snap.TokensOut != 0 || snap.CostIn != 0 || snap.CtxTokens != 0 || snap.CtxReported {
		t.Errorf("a transcript without usage produced figures: %+v", snap)
	}
}

// TestSeededTotalsAccumulateWithoutDoubleCounting is the risk in seeding at all: if
// the live path ever re-folded the history, every number in the footer would arrive
// twice on the next step, and the run would look like it had spent double what it had.
func TestSeededTotalsAccumulateWithoutDoubleCounting(t *testing.T) {
	l := &Loop{}
	l.Cost, l.NCalls = 1, 1
	l.Resume([]model.Message{
		storedTurn("stored", mergeExtra(usageStats(1000, 400, 10), map[string]any{"cost_in": 0.1, "cost_out": 0.01})),
	})
	before := l.Snapshot()

	// One new reply through the live accumulation path.
	l.recordCostSplit(map[string]any{
		"cost_in": 0.2, "cost_out": 0.02,
		"model_stats": map[string]any{
			"prompt_tokens":     1200.0,
			"completion_tokens": 5.0,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": 1000.0,
			},
		},
	})
	l.NCalls++
	l.pending = progressOf(l, model.Message{"role": "assistant"})
	l.snap = l.pending

	after := l.Snapshot()
	if got := after.TokensIn - before.TokensIn; got != 200 {
		t.Errorf("TokensIn moved by %d, want only the new call's 200 uncached", got)
	}
	if got := after.TokensOut - before.TokensOut; got != 5 {
		t.Errorf("TokensOut moved by %d, want 5", got)
	}
	if after.CostIn <= before.CostIn || !closeTo(after.CostIn-before.CostIn, 0.2) {
		t.Errorf("CostIn = %v after %v, want +0.2", after.CostIn, before.CostIn)
	}
}

// closeTo compares money the way the rest of this suite has to: these are float64
// sums of fractions of a cent, and exact equality would fail on representation alone.
func closeTo(got, want float64) bool {
	const eps = 1e-9
	diff := got - want
	if diff < 0 {
		diff = -diff
	}
	return diff < eps
}

func mergeExtra(base, add map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range add {
		out[k] = v
	}
	return out
}
