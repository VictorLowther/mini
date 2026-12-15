package model

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Usage is one call's token accounting. It is a struct rather than the
// map[string]any the provider sends because six readers in four packages ask
// the same four questions of that map, and each had its own spelling of the
// keys and its own number coercion. The wire and stored shapes are unchanged:
// UsageFrom is the only place that knows them.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	// CachedTokens is the prefix sushi served from KV cache, reported under
	// prompt_tokens_details.cached_tokens rather than at the top level.
	CachedTokens int
}

// UsageFrom reads a provider usage object, or the model_stats copy folded into
// a stored turn. Live replies carry float64 numbers, Go-built fixtures carry
// ints, and a replayed row can hold a numeric string. The readers this replaces
// differed on which of those they accepted; accepting all of them is the wider
// contract, so no stored turn loses its numbers.
func UsageFrom(v any) Usage {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return Usage{}
	}
	details, _ := m["prompt_tokens_details"].(map[string]any)
	return Usage{
		PromptTokens:     int(usageNumber(m["prompt_tokens"])),
		CompletionTokens: int(usageNumber(m["completion_tokens"])),
		TotalTokens:      int(usageNumber(m["total_tokens"])),
		CachedTokens:     int(usageNumber(details["cached_tokens"])),
	}
}

// UsageOf digs the usage object out of a live or replayed assistant turn. It
// tries the response's own usage first and the folded model_stats second,
// because a turn that just arrived and a turn read back out of the store do
// not carry it in the same place.
func UsageOf(m Message) (Usage, bool) {
	extra, _ := m["extra"].(map[string]any)
	if extra == nil {
		return Usage{}, false
	}
	if resp, _ := extra["response"].(map[string]any); resp != nil {
		if u, _ := resp["usage"].(map[string]any); u != nil {
			return UsageFrom(u), true
		}
	}
	if u, _ := extra["model_stats"].(map[string]any); u != nil {
		return UsageFrom(u), true
	}
	return Usage{}, false
}

// UncachedPrompt is the input one request actually required: the prompt it was
// sent, minus the prefix the server served from KV cache.
//
// prompt_tokens is a per-request figure - every call re-sends the whole projected
// conversation - so it is the size of the context, not the size of the step. The
// difference is what the call had to read that it had not read before, and it is
// what sushi's prefill rate divides by ("the tokens actually pushed through the
// model"): on a live 36k-token session it runs 249 to 300 per step while the
// prompt grows by the same amount each turn. Pricing the whole prompt would
// overstate the step a hundredfold.
//
// The clamp is sushi's rule, not defensive padding: a provider may report cached
// against a differently counted prompt, and a negative step would print as a
// subtraction nobody could explain. No prompt_tokens_details means the whole
// prompt was new - a cold call's input really is its entire context.
//
// This is the one definition: the price a turn costs and the number on its card
// both come from it, so the money and the count cannot drift apart.
func (u Usage) UncachedPrompt() int {
	if u.CachedTokens > u.PromptTokens {
		return 0
	}
	return u.PromptTokens - u.CachedTokens
}

// usageNumber reads a JSON number without treating the key as a config setting.
// The same leniency as config.Float is needed here because usage arrives both
// from decoded JSON and from Go-built maps; unlike config, these keys are
// provider fields and never have shipped defaults.
func usageNumber(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f
	}
	return 0
}
