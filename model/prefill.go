package model

import (
	"context"
	// encoding/json, io and net/http belong to the metrics polling commented out
	// at the foot of this file, and go unused until it returns.
	"sync"
	"time"
)

// Prefill answers the one question a stalled window cannot: is the request I sent
// still being worked on?
//
// A resumed conversation re-sends its entire stored context, and after the system
// prompt changes none of it is in the server's prefix cache, so a single step can
// spend minutes forwarding prompt tokens before the first one comes back. The
// window shows nothing at all during that, which is indistinguishable from a
// crash -- the same confusion OnRetry and OnGateWait exist to remove, one layer
// further down.
//
// sushi publishes the counts live (prefill_tokens_live / prefill_tokens_expected
// in GET /metrics.json), so mini reads them instead of inventing a rate.
type Prefill struct {
	// Live and Expected are NOT POPULATED. The cue is elapsed-only (see the TODO on
	// prefillProgress), and these fields plus the reader and the renderer that used
	// them are kept together so the restore is an uncomment rather than a rewrite.
	//
	// The server's own counts for the prompt it is forwarding right now: tokens
	// forwarded, tokens the prefill will forward.
	// Expected is the post-cache tail on the same scale as Live, so Live/Expected
	// is the whole bar. Both are zero when nothing is being forwarded yet -- the
	// request is queued behind another one, or the endpoint reports no metrics --
	// which leaves Elapsed as the only honest thing to show.
	//
	// shortcut: the gauges name the server's one in-flight prefill, not this
	// request's, so two tabs that are both prefilling show the same numbers. The
	// upgrade is /metrics.json's sessions[] entries, which carry context_tokens
	// per request and could be matched against the size this client is sending.
	Live     uint64
	Expected uint64
	// Elapsed is how long this attempt has been waiting for its first chunk. It
	// is measured here rather than by the front end because the attempt, not the
	// window, knows when the request went out.
	Elapsed time.Duration
}

// prefillGrace is how long a call goes unremarked. A step whose prompt is cached
// answers inside it, and a status line that flickers for one second every turn
// teaches the reader to ignore it. prefillTick is the refresh interval, and so the
// update rate of the cue -- it is no longer a *read* interval, since nothing is read.
//
// These are the defaults, not the settings: a Sushi carries its own pair, for the
// same reason backoff is a field rather than a package var. Shrinking them for a test
// used to mean rewriting shared state while a watcher goroutine spawned by the
// previous test was still reading it, and -race duly reported it. Intervals on the
// client cannot interfere with a client another test owns, and two tests can now
// want different clocks.
const (
	defaultPrefillGrace = 3 * time.Second
	defaultPrefillTick  = time.Second
)

// prefillTimings resolves this client's intervals, treating zero as "unset" so a
// hand-built &Sushi{} keeps the defaults rather than reporting every tick or never.
func (s *Sushi) prefillTimings() (grace, tick time.Duration) {
	grace, tick = s.prefillGrace, s.prefillTick
	if grace <= 0 {
		grace = defaultPrefillGrace
	}
	if tick <= 0 {
		tick = defaultPrefillTick
	}
	return grace, tick
}

// prefillTimeout bounds one metrics read. The stream client deliberately has no
// timeout -- a model may hold a stream silent for minutes -- but a gauge read is a
// question with a fast answer, and a server that cannot answer it must not be able
// to stall the watcher.
const prefillTimeout = 800 * time.Millisecond

// prefillWatch starts reporting this attempt's wait for a first chunk through
// Sushi.OnPrefill, once per tick, and returns the stop. Stop is idempotent,
// every path out of an attempt defers it, and it is the last thing that can call
// the sink: the final callback is always a nil, which is how a front end learns the
// wait is over.
//
// With no sink installed it does nothing at all, which is what keeps the print
// front end and the probes free of a poller, and keeps a caller that never asked
// from spending a request per second on nobody's behalf.
//
// Progress callbacks arrive on the watcher's goroutine; the clearing nil arrives on
// whoever called stop. A front end may record and post, and must neither touch a
// canvas nor block, because the reporter holds the emission lock the whole time.
func (s *Sushi) prefillWatch(ctx context.Context) func() {
	if s.OnPrefill == nil {
		return func() {}
	}
	// mu is what makes the order of the callbacks the order of the events. Without
	// it a tick already inside OnPrefill could land its post after the clear, and
	// the line would sit there claiming work is in flight -- the exact failure this
	// exists to prevent, wearing the other face.
	var mu sync.Mutex
	done := make(chan struct{})
	started, reported, stopped := time.Now(), false, false
	stop := func() {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		stopped = true
		close(done)
		if reported {
			// Only a wait that got a line gets the line taken back; a front end
			// told nothing has nothing to unlearn.
			s.OnPrefill(nil)
		}
	}
	grace, interval := s.prefillTimings()
	go func() {
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				// Elapsed only. The server's prefill gauges are not read: they
				// name the server's one in-flight prefill rather than this
				// request's, and there is no join key on the row that would, so a
				// count shown here would be a number that happens to belong to
				// somebody else's prompt. TODO and the conditions for restoring it
				// are on prefillProgress below, where the code still sits.
				p := Prefill{Elapsed: time.Since(started)}
				if p.Elapsed < grace {
					continue
				}
				mu.Lock()
				if stopped {
					mu.Unlock()
					return
				}
				reported = true
				s.OnPrefill(&p)
				mu.Unlock()
			}
		}
	}()
	return stop
}

// ─────────────────────────────────────────────────────────────────────────────────
// TODO(prefill-provenance) — THE CODE BELOW IS COMMENTED OUT, DELIBERATELY, AND
// KEPT HERE SO RESTORING IT IS AN UNCOMMENT RATHER THAN A REWRITE.
//
// It polls sushi's prefill_tokens_live / prefill_tokens_expected and reads
// /metrics.json once a second. It was turned off because the numbers cannot be
// attributed to the request that is asking, which makes a progress bar that is
// precise-looking and wrong exactly when the user's own request is the slow one:
//
//   - The gauges are server-wide, naming the one in-flight prefill. Any other tab,
//     any subagent, or any unrelated client of the same server owns them, and a
//     typical sushi runs --max-concurrent 2, so a second prefill is the configured
//     normal rather than a rare race.
//   - /metrics.json's sessions[] rows DO carry per-request sizes, but the key that
//     identifies a row, request_id, is minted by the scheduler and never reaches
//     the wire; sushi's own comment says the response's chatcmpl id "is minted
//     later, at response time, and does not map to this". No API shape changes
//     that: the Responses API rejects background:true outright, and the Anthropic
//     API's message_start arrives early but carries only our input_tokens, not a
//     row handle or any per-row progress counter.
//
// What would make it worth re-enabling, in order of cost:
//
//   1. Gate the counts on provable attribution: requests_prefilling == 1 and the
//      single prefilling row in sessions[] is for our model. Correct, unglamorous,
//      and it goes quiet often -- which is the right behaviour for a cue.
//   2. Ask sushi to emit the cache key it ALREADY stores per slot (.cache_key,
//      hashed from the client-supplied prompt_cache_key or metadata.user_id) in
//      the sessions[] row. mini then sends its session id as prompt_cache_key and
//      matches exactly, with no heuristics and no extra round trip. One line in
//      metrics.zig; this is the real fix.
//   3. A per-request status endpoint keyed by a client-supplied id, which is what
//      background mode would have been and does not exist.
//
// Until one of those lands, the cue answers the question the user actually has --
// is this window alive and is my request in it -- and declines to answer the one
// it cannot.
// ─────────────────────────────────────────────────────────────────────────────────

/*
// prefillProgress reads the server's live prefill gauges once. known is false when
// the endpoint is not there, not enabled, or did not answer, which is the caller's
// signal to fall back to elapsed time alone.
func (s *Sushi) prefillProgress(ctx context.Context) (live, expected uint64, known bool) {
	if s.metricsOff.Load() {
		return 0, 0, false
	}
	code, body := s.metricsGet(ctx)
	if code == http.StatusServiceUnavailable && s.enableMetrics(ctx) {
		code, body = s.metricsGet(ctx)
	}
	switch code {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusBadRequest:
		// Not sushi, or not a server that carries the feed. Asking a second time
		// is a wasted request every turn for the rest of this client's life.
		s.metricsOff.Store(true)
		return 0, 0, false
	default:
		// A transport failure or a transient 5xx says nothing about whether the
		// feed exists, so it is not remembered; the request waiting on the same
		// server will report the real problem.
		return 0, 0, false
	}
	var doc struct {
		Gauges struct {
			PrefillTokensLive     uint64 `json:"prefill_tokens_live"`
			PrefillTokensExpected uint64 `json:"prefill_tokens_expected"`
		} `json:"gauges"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		// A body that will not parse is not evidence about the server: it may be
		// truncated, it may be a proxy's error page. The wait still gets its
		// elapsed time, and the next tick asks again.
		return 0, 0, false
	}
	return doc.Gauges.PrefillTokensLive, doc.Gauges.PrefillTokensExpected, true
}

// enableMetrics turns the server's instrumentation on, once per client: sushi
// answers /metrics.json with a 503 until something asks for it, and the ordinary
// way to reach a local server is to have never opened its index panel. A server
// that refuses (an endpoint that is not sushi, a read-only proxy) is not asked
// again.
func (s *Sushi) enableMetrics(ctx context.Context) bool {
	s.metricsTry.Do(func() {
		ctx, cancel := context.WithTimeout(ctx, prefillTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.BaseURL+"/metrics/enable", http.NoBody)
		if err != nil {
			return
		}
		s.authorize(req)
		res, err := s.client().Do(req)
		if err != nil {
			return
		}
		defer res.Body.Close()
		s.metricsOff.Store(res.StatusCode >= 400)
	})
	return !s.metricsOff.Load()
}

// metricsGet is one bounded GET of /metrics.json.
func (s *Sushi) metricsGet(ctx context.Context) (int, []byte) {
	// The read carries its own deadline because the stream client deliberately has
	// none -- a model may hold a stream silent for minutes, legitimately -- and a
	// gauge read is a question with a fast answer.
	ctx, cancel := context.WithTimeout(ctx, prefillTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.BaseURL+"/metrics.json", http.NoBody)
	if err != nil {
		return 0, nil
	}
	s.authorize(req)
	res, err := s.client().Do(req)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	// The gauges sit at the top of the document, but the whole of it has to parse,
	// and the histogram buckets under them are only ever big on a server with a
	// long history. A read that hits the ceiling is a failure, not an answer, and
	// prefillProgress reports it as one.
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	return res.StatusCode, body
}
*/
