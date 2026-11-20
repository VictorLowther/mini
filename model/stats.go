package model

import "sync"

// Stats accumulates cost and call counts across every model instance, like
// GlobalModelStats.
//
// It used to also enforce two process-wide limits read from MINI_GLOBAL_COST_LIMIT
// and MINI_GLOBAL_CALL_LIMIT, and it enforced nothing: the error came out of Add
// and model/sushi.go threw it away, so the only thing in the tree that honoured a
// limit was the test double. The knobs were deleted rather than wired up
// (docs/config-inventory.md §10.4) because a limit that silently does nothing is
// worse than no limit -- it teaches the operator that the number means something.
// If a budget is ever wanted it wants the session's own step and cost limits,
// which do stop runs, not a process-wide latch that cannot be changed while a run
// is live.
type Stats struct {
	mu     sync.Mutex
	cost   float64
	nCalls int
	tokens int
}

// GLOBAL_STATS is the process-wide tracker.
var GLOBAL_STATS = &Stats{}

// Add records one completed call. It cannot fail, which is the difference between
// this and the version that returned a limit error nobody read.
func (s *Stats) Add(cost float64, tokens int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cost += cost
	s.tokens += tokens
	s.nCalls++
}

// Reset clears the totals; used by tests, which share the process.
func (s *Stats) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cost, s.nCalls, s.tokens = 0, 0, 0
}
