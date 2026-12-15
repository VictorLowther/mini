package model

import "testing"

// Usage crosses a JSON boundary as float64 and is also built by Go callers as
// int; one reader used to accept numeric strings and the other did not. The
// typed reader has to keep the wider contract or a replayed turn silently
// loses its numbers.
func TestUsageFromReadsBothNumberShapesAndNestedCache(t *testing.T) {
	u := UsageFrom(map[string]any{
		"prompt_tokens":         1200,
		"completion_tokens":     "34",
		"total_tokens":          1234.0,
		"prompt_tokens_details": map[string]any{"cached_tokens": 900.0},
	})
	if u.PromptTokens != 1200 || u.CompletionTokens != 34 || u.TotalTokens != 1234 || u.CachedTokens != 900 {
		t.Fatalf("UsageFrom = %+v", u)
	}
	if got := u.UncachedPrompt(); got != 300 {
		t.Errorf("UncachedPrompt = %d, want 300", got)
	}
}

func TestUsageOfPrefersLiveResponseAndFallsBackToStoredStats(t *testing.T) {
	live := Message{"extra": map[string]any{
		"response":    map[string]any{"usage": map[string]any{"prompt_tokens": 10}},
		"model_stats": map[string]any{"prompt_tokens": 99},
	}}
	if u, ok := UsageOf(live); !ok || u.PromptTokens != 10 {
		t.Errorf("live usage = %+v, %v; want the response's 10", u, ok)
	}
	stored := Message{"extra": map[string]any{"model_stats": map[string]any{"prompt_tokens": 7}}}
	if u, ok := UsageOf(stored); !ok || u.PromptTokens != 7 {
		t.Errorf("stored usage = %+v, %v; want model_stats' 7", u, ok)
	}
	if _, ok := UsageOf(Message{}); ok {
		t.Error("a turn with no extra reported usage")
	}
}
