package host

import (
	"testing"

	"github.com/VictorLowther/mini/model"
)

// TestReopenOpensWithTheFooterAlreadyFilled is the wiring, not the arithmetic: the
// loop can seed itself from stored turns all on its own and the tab would still open
// blank if nothing in the assembly path asked it to. The reported symptom was exactly
// that -- a resumed 40-step conversation showing "step 0" with no cost and no tokens
// until the human sent a message, which is the window knowing less than the database
// it just read.
func TestReopenOpensWithTheFooterAlreadyFilled(t *testing.T) {
	p, base := newProcess(t)
	top, err := p.Open(Spec{
		Config: yolo(t, testConfig(t)), Workdir: base, Project: base, Model: scripted(0),
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range []model.Message{
		{"role": "user", "content": "the task"},
		{"role": "assistant", "content": "an answer", "extra": map[string]any{
			"cost_in":  0.4,
			"cost_out": 0.05,
			"model_stats": map[string]any{
				"prompt_tokens":     50000.0,
				"completion_tokens": 250.0,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 48000.0,
				},
			},
		}},
	} {
		if _, err := top.Sess.RecordMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := top.Sess.RecordProgress(2.5, 9); err != nil {
		t.Fatal(err)
	}
	if err := top.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := top.Reopen(top.ID.String())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	snap := again.Loop.Snapshot()
	if snap.Calls != 9 || snap.Cost != 2.5 {
		t.Errorf("Calls/Cost = %d/%v, want the stored 9/2.5 before any new turn", snap.Calls, snap.Cost)
	}
	if snap.TokensIn != 2000 {
		t.Errorf("TokensIn = %d, want the stored turn's uncached 2000", snap.TokensIn)
	}
	if snap.TokensOut != 250 {
		t.Errorf("TokensOut = %d, want 250", snap.TokensOut)
	}
	if snap.CtxTokens != 50000 || !snap.CtxReported {
		t.Errorf("ctx = %d (reported %v), want 50000 anchored on the stored reply", snap.CtxTokens, snap.CtxReported)
	}
	if snap.CostIn != 0.4 || snap.CostOut != 0.05 {
		t.Errorf("cost halves = %v/%v, want 0.4/0.05 -- without them the footer prints a total and no split", snap.CostIn, snap.CostOut)
	}
}
