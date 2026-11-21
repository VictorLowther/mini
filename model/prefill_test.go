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

func shrinkPrefillTimings(t *testing.T) {
	t.Helper()
	poll, grace := prefillPoll, prefillGrace
	prefillPoll, prefillGrace = 10*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { prefillPoll, prefillGrace = poll, grace })
}

func TestPrefillWatchReportsTheServersCounts(t *testing.T) {
	shrinkPrefillTimings(t)
	srv := prefillStub(t, true, 200*time.Millisecond, func() uint64 { return 1000 })

	s := newSushi(t, srv.URL)
	seen := recordPrefill(s)
	if _, err := s.Query(context.Background(), []Message{{"role": "user", "content": "hi"}}, &Handler{}); err != nil {
		t.Fatalf("Query: %v", err)
	}

	got := seen()
	if len(got) < 2 {
		t.Fatalf("the wait reported %#v; want progress and then a clear", got)
	}
	if last := got[len(got)-1]; last != nil {
		t.Errorf("the last callback is %+v, want nil to retire the line", last)
	}
	var first *Prefill
	for _, p := range got {
		if p != nil {
			first = p
			break
		}
	}
	if first == nil {
		t.Fatalf("no progress was ever reported: %#v", got)
	}
	if first.Expected != 4000 || first.Live != 1000 {
		t.Errorf("counts = %d/%d, want the server's 1000/4000", first.Live, first.Expected)
	}
	if first.Elapsed <= 0 {
		t.Errorf("elapsed = %v, want the time waited for the first chunk", first.Elapsed)
	}
}

func TestPrefillWatchFallsBackToElapsedWhenThereAreNoCounts(t *testing.T) {
	shrinkPrefillTimings(t)
	srv := prefillStub(t, false, 200*time.Millisecond, nil)

	s := newSushi(t, srv.URL)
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
		t.Fatal("a server with no metrics silenced the cue; elapsed alone still answers the question")
	}
	if first.Expected != 0 {
		t.Errorf("an endpoint that 404s reported %d expected tokens", first.Expected)
	}
	if !s.metricsOff.Load() {
		t.Error("a /metrics.json that does not exist will be asked again every turn")
	}
}

// A client with no sink installed is the print front end, the probes and every
// test that never asked to be told: it must not poll the endpoint at all, because
// nobody is listening and the read is one more request competing with the reply.
func TestPrefillWatchIsAbsentWithoutASink(t *testing.T) {
	shrinkPrefillTimings(t)
	var reads atomic.Int64
	srv := prefillStub(t, true, 0, func() uint64 { return uint64(reads.Add(1)) })
	s := newSushi(t, srv.URL)
	if _, err := s.Query(context.Background(), []Message{{"role": "user", "content": "hi"}}, &Handler{}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the gauges were read %d times by a client with no OnPrefill", n)
	}
}
