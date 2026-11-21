package model

// The prefill cue: what a front end is told while a streamed reply has sent no
// chunk yet. The stub below holds its first byte for a measured moment, so the
// wait is real and short; the poll and grace intervals are the package's own vars
// and are shrunk here for the same reason Sushi.backoff is a field.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// prefillStub answers /metrics.json with a prefilling server's gauges (or with a
// 404, for an endpoint that carries no feed) and holds the chat reply's first byte
// for `hold`.
func prefillStub(t *testing.T, metrics bool, hold time.Duration, live func() uint64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/metrics.json":
			if !metrics {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"gauges":{"prefill_tokens_live":%d,"prefill_tokens_expected":4000}}`, live())
		case "/v1/chat/completions":
			select {
			case <-time.After(hold):
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
			fmt.Fprint(w, "data: "+`{"choices":[],"usage":{"prompt_tokens":4000,"completion_tokens":1,"total_tokens":4001}}`+"\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// recordPrefill installs the sink and hands back what it was told, in order. The
// callback arrives on the watcher's goroutine, hence the lock.
func recordPrefill(s *Sushi) func() []*Prefill {
	var mu sync.Mutex
	var seen []*Prefill
	s.OnPrefill = func(p *Prefill) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, p)
	}
	return func() []*Prefill {
		mu.Lock()
		defer mu.Unlock()
		return append([]*Prefill(nil), seen...)
	}
}

// shrinkPrefillTimings puts a client on a short clock. It configures the Sushi
// rather than the package, because these intervals are read by the watcher's
// goroutine on every tick: rewriting a shared var from a test cleanup while a
// goroutine spawned by the previous test is still reading it is a data race, which
// -race duly reported. Per-client settings also mean two tests can want different
// clocks.
func shrinkPrefillTimings(s *Sushi) *Sushi {
	s.prefillGrace = 30 * time.Millisecond
	s.prefillTick = 10 * time.Millisecond
	return s
}

func TestPrefillWatchReportsElapsedAndReadsNothing(t *testing.T) {
	var metricsReads atomic.Int64
	srv := prefillStub(t, true, 120*time.Millisecond, func() uint64 {
		return uint64(metricsReads.Add(1))
	})

	s := shrinkPrefillTimings(newSushi(t, srv.URL))
	seen := recordPrefill(s)
	if _, err := s.Query(context.Background(), []Message{{"role": "user", "content": "hi"}}, &Handler{}); err != nil {
		t.Fatalf("Query: %v", err)
	}

	got := seen()
	if len(got) == 0 || got[len(got)-1] != nil {
		t.Fatalf("the wait did not end with a clear: %#v", got)
	}
	var first *Prefill
	for _, p := range got {
		if p != nil {
			first = p
			break
		}
	}
	if first == nil {
		t.Fatal("nothing was ever reported; a window this long is exactly what the cue is for")
	}
	if first.Elapsed <= 0 {
		t.Errorf("elapsed = %v, want the time waited for the first chunk", first.Elapsed)
	}
	if first.Live != 0 || first.Expected != 0 {
		t.Errorf("counts = %d/%d, want none: they cannot be tied to this request", first.Live, first.Expected)
	}
	if n := metricsReads.Load(); n != 0 {
		t.Errorf("/metrics.json was read %d times by a client that should not be reading it", n)
	}
}

// The grace window is what stops the cue from flickering once per turn: a step whose
// prompt is cached answers inside it, and a line that appears and vanishes every
// second teaches the reader to ignore the one time it matters. Shrunk to 30ms here,
// and the stub holds its first byte for less than that.
func TestPrefillWatchStaysQuietForACachedReply(t *testing.T) {
	srv := prefillStub(t, false, 5*time.Millisecond, nil)

	s := shrinkPrefillTimings(newSushi(t, srv.URL))
	seen := recordPrefill(s)
	if _, err := s.Query(context.Background(), []Message{{"role": "user", "content": "hi"}}, &Handler{}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	for _, p := range seen() {
		if p != nil {
			t.Errorf("a reply inside the grace period still drew a cue: %+v", p)
			break
		}
	}
}

func TestPrefillWatchIsAbsentWithoutASink(t *testing.T) {
	var reads atomic.Int64
	srv := prefillStub(t, true, 0, func() uint64 { return uint64(reads.Add(1)) })
	s := shrinkPrefillTimings(newSushi(t, srv.URL))
	if _, err := s.Query(context.Background(), []Message{{"role": "user", "content": "hi"}}, &Handler{}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the gauges were read %d times by a client with no OnPrefill", n)
	}
}
