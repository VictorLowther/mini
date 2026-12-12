package model

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Context-window discovery. The window a session runs against decides when
// compaction fires (agent/compaction.go) and what the footer's ctx% is
// measured against, so getting it from the server rather than from a number
// baked into the shipped config is what keeps those two honest when the same
// config meets a different server (or the same server serving a different
// extent, YaRN-extended or not).
//
// The resolution chain, in order:
//
//  1. what the server reports for this model (GET /v1/models, the OpenAI
//     standard model list, which is the only place a chat-completions server
//     can describe itself without a non-standard verb);
//  2. the local config's agent.context_window, which stays the operator's
//     override for a server that will not say;
//  3. DefaultContextWindow.

// DefaultContextWindow is the last resort: the window assumed when neither the
// server nor the local config names one. It is a size, not a disable switch -
// automatic compaction is switched off with compact_enabled (the loop only
// treats a ContextWindow of 0 as "unknown" when a Config is built directly,
// bypassing discovery). The number has to leave room under its own trigger for
// the compaction to land: at the shipped ratio and keep/summary budgets a
// window under ~70k would produce a rebuilt context bigger than the threshold
// that triggered it, so this is deliberately a modern local model's native
// extent (see docs/compaction-research.md: the models mini targets have
// 262 144 native context).
const DefaultContextWindow = 262144

// Where the effective window came from, recorded so the banner, the transcript
// header and the trajectory can say which of the three it was.
const (
	ContextFromServer  = "server"
	ContextFromConfig  = "config"
	ContextFromDefault = "default"
)

// Where the image-input answer came from. The same two-tier shape as the
// window: a server that said nothing is not the same as one that said no,
// and a config override wins in both directions.
const (
	InputFromServer = "server"
	InputFromConfig = "config"
	InputFromNone   = ""
)

// A model list is a small document and an optional question, so both its
// patience and its response size are bounded hard: neither can hold a startup
// open or make a client read a server's whole database.
const (
	defaultInfoTimeout  = 3 * time.Second
	infoResponseMaxByte = 4 << 20
)

// contextLengthKeys are the field names an OpenAI-compatible server may carry
// its window in. /v1/models standardizes only id/object/created/owned_by, so
// every server that says more invents its own spelling; these are the ones in
// the wild (sushi and vLLM-style servers use context_length and max_model_len,
// llama.cpp's meta block uses n_ctx, OpenRouter context_window, and
// OpenAI's own model objects nest the limit under "limit"). Ordered most
// specific first, and the top level is read before the nested metadata: a
// server that runs an extended extent publishes that as the top-level number
// while its meta block keeps the model's native one.
var contextLengthKeys = []string{
	"context_length",
	"context_window",
	"max_context_length",
	"max_model_len",
	"default_context_window",
	"model_max_tokens",
	"n_ctx",
	"context_size",
}

// contextLengthContainers are the nested objects searched after the top level.
var contextLengthContainers = []string{"meta", "metadata", "model_card"}

// ModelInfo is one entry of the server's model list, reduced to what this
// lookup needs.
type ModelInfo struct {
	ID string
	// ContextWindow is what the server says the model's window is, 0 when it
	// says nothing usable.
	ContextWindow int
	// Loaded reports the entry the server marks as resident/ready, which is
	// how a local server telling several models apart names the one a request
	// would actually hit.
	Loaded bool
	// InputImages reports the entry's own claim that it accepts images. False
	// is silence or a no; resolution against the configured model happens in
	// matchImageInput, which is deliberately fail-closed.
	InputImages bool
}

// infoTimeout bounds the startup lookup: a server that is slow to answer the
// model list must not hold the window open before the first turn.
func (s *Sushi) lookupTimeout() time.Duration {
	if s.InfoTimeout > 0 {
		return s.InfoTimeout
	}
	return defaultInfoTimeout
}

// ServerContextWindow asks this client's server for the window of the model it
// queries. It returns 0 with a nil error when the server answered but said
// nothing usable (a plain OpenAI list, an ambiguous set of ids): only a
// failure to ask at all comes back as an error. Neither case is fatal to a
// run - see DiscoverContextWindow.
func (s *Sushi) ServerContextWindow(ctx context.Context) (int, error) {
	info, err := s.serverModelInfo(ctx)
	return info.ContextWindow, err
}

// serverModelInfo asks the one question that answers both startup facts, so
// the window and the image capability cannot disagree about which server and
// which model they describe.
func (s *Sushi) serverModelInfo(ctx context.Context) (ModelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, s.lookupTimeout())
	defer cancel()
	entries, err := s.listModels(ctx)
	if err != nil {
		return ModelInfo{}, err
	}
	return ModelInfo{ContextWindow: s.matchModel(entries), InputImages: s.matchImageInput(entries)}, nil
}

// windowEntry is one (base URL, model) answer in progress or already had.
type windowEntry struct {
	done   chan struct{}
	window int
	images bool
	// ok separates "the lookup succeeded and the server said nothing about
	// this model" from "the lookup failed". Both leave window at zero, but
	// only the first is an answer a later session may reuse; the second must
	// still read as a failure to anyone already waiting on the gate.
	ok bool
}

// windows is the process-wide cache of what servers have said about their
// models, and the place where concurrent callers join one lookup instead of
// each starting its own.
//
// A single-session mini asked one question per process and the redundancy was
// invisible. Assembly is now callable N times (docs/parallel-sessions.md §7 step
// 3), and each session asking GET /v1/models at startup is wasteful in the
// ordinary case and actively bad in one specific one: the lookup bypasses the
// request gate entirely (it is not a chat completion, so it never reaches
// Sushi.attempt), so a fan-out of subagents would each fire an unbudgeted
// request at a server that is already busy. The answer cannot change while the
// process runs, because the thing being asked is which model the server loaded.
//
// The entry is created before the fetch and shared, so N simultaneous sessions
// cost one request rather than N - crush's singleflight on the AWS SSO login
// (coordinator.go:169-170) for the same reason: expensive startup work that
// every session needs exactly once.
var windows = struct {
	mu sync.Mutex
	m  map[string]*windowEntry
}{m: map[string]*windowEntry{}}

func (s *Sushi) windowKey() string { return s.BaseURL + "\x00" + s.Model }

// cachedServerContextWindow is ServerContextWindow with the two properties
// above. A failed lookup is NOT cached: a server that is still starting should
// be asked again by the next session rather than have one early failure decide
// the whole process's window. A successful lookup that yields no window IS
// cached as silence, so the next session gets (0, nil) instead of a cancelled
// error for an answer the server already gave.
func (s *Sushi) cachedServerContextWindow(ctx context.Context) (int, error) {
	info, err := s.cachedModelInfo(ctx)
	return info.ContextWindow, err
}

// cachedModelInfo is the shared singleflight lookup behind both startup facts.
func (s *Sushi) cachedModelInfo(ctx context.Context) (ModelInfo, error) {
	key := s.windowKey()

	windows.mu.Lock()
	if e, ok := windows.m[key]; ok {
		windows.mu.Unlock()
		select {
		case <-e.done:
			if !e.ok {
				return ModelInfo{}, context.Canceled // fetcher failed; treated as "no opinion"
			}
			return ModelInfo{ContextWindow: e.window, InputImages: e.images}, nil // silence is still an answer
		case <-ctx.Done():
			return ModelInfo{}, ctx.Err()
		}
	}
	e := &windowEntry{done: make(chan struct{})}
	windows.m[key] = e
	windows.mu.Unlock()

	info, err := s.serverModelInfo(ctx)
	windows.mu.Lock()
	if err != nil {
		// Forget it so a later caller retries, but still close the gate: anyone
		// already waiting must not hang on a lookup that is finished.
		delete(windows.m, key)
	} else {
		e.window, e.images, e.ok = info.ContextWindow, info.InputImages, true
	}
	windows.mu.Unlock()
	close(e.done)
	return info, err
}

// DiscoverImageInput resolves whether this session may send images: an
// explicit config list wins in both directions, otherwise the server's answer
// is taken, and silence is no. It remembers the result on the client for the
// request builder and the read tool, which share the one predicate
// SupportsImages.
func (s *Sushi) DiscoverImageInput(ctx context.Context) (bool, string) {
	if len(s.InputModalities) > 0 {
		for _, m := range s.InputModalities {
			if strings.EqualFold(strings.TrimSpace(m), "image") {
				s.InputImages, s.InputFrom = true, InputFromConfig
				return true, InputFromConfig
			}
		}
		s.InputImages, s.InputFrom = false, InputFromConfig
		return false, InputFromConfig
	}
	info, err := s.cachedModelInfo(ctx)
	if err != nil || !info.InputImages {
		s.InputImages, s.InputFrom = false, InputFromNone
		return false, InputFromNone
	}
	s.InputImages, s.InputFrom = true, InputFromServer
	return true, InputFromServer
}

// SupportsImages is the one predicate the read tool and the request builder
// both ask. It is a method on the client rather than a field on the loop so a
// mid-session model switch cannot leave two copies disagreeing.
func (s *Sushi) SupportsImages() bool { return s.InputImages }

// resetWindowCache empties the startup cache. Test-only; a process wants the
// answers it already paid for.
func resetWindowCache() {
	windows.mu.Lock()
	windows.m = map[string]*windowEntry{}
	windows.mu.Unlock()
}

// DiscoverContextWindow resolves the window the session runs against (the
// chain documented at the top of this file), remembers it on the client for
// Serialize and for the front ends, and returns it with its source. Call it
// once, before the loop and the UI start reading either copy of the number.
func (s *Sushi) DiscoverContextWindow(ctx context.Context, configured int) (int, string) {
	server, err := s.cachedServerContextWindow(ctx)
	if err != nil {
		// A server that cannot be reached for its model list is still the
		// server the run talks to; the query path reports that, not here.
		// Saying nothing means "fall through the chain", not "fail the run".
		slog.Debug("model info lookup failed; falling back", "err", err)
		server = 0
	}
	// Every branch yields a positive window: the answer is never "no window",
	// which is what a ContextWindow of 0 means to the loop (no automatic
	// compaction at all) and which only a Config built by hand should carry.
	window, source := server, ContextFromServer
	switch {
	case window > 0:
	case configured > 0:
		window, source = configured, ContextFromConfig
	default:
		window, source = DefaultContextWindow, ContextFromDefault
	}
	s.ContextWindow, s.ContextWindowSource = window, source
	slog.Info("context window", "tokens", window, "source", source,
		"model", s.Model, "configured", configured)
	return window, source
}

// ContextWindowNote is the one-line statement of the resolved window every
// front end prints ("1048576 tok (server)"), so a user can see at a glance
// whether mini believes the server or their config. It reads "window unknown"
// before discovery has run.
func (s *Sushi) ContextWindowNote() string {
	if s.ContextWindow <= 0 {
		return "window unknown"
	}
	source := s.ContextWindowSource
	if source == "" {
		source = "unknown source"
	}
	return fmt.Sprintf("%d tok (%s)", s.ContextWindow, source)
}

// ListModels is the server's own model list, for a human to look at: the
// first-run setup wizard shows it as the picklist and checks a typed name
// against it (MatchModel) before offering to save it. It is listModels exported
// unchanged - the same three accepted body shapes, the same no-retry policy -
// and it adds no cache and no timeout of its own, so asking twice shows what the
// server says now rather than what it said at startup. That is the difference
// from ServerContextWindow, whose result the process pays for once and keeps;
// neither reads nor writes that cache here.
//
// A caller has to tell three outcomes apart, and they are three different
// sentences to show a person:
//
//   - err != nil - the question failed. Nothing was listening, the connection
//     was refused, the status was not 200 (a 401 here means a missing or wrong
//     api_key), or the body was not a model list at all, which is what an HTML
//     error page from a proxy in front of the server looks like. This says
//     nothing about what the server has: do not clear or mark down a name the
//     human already typed, and say that the server could not be asked.
//   - err == nil with an empty slice - the server answered and said nothing
//     usable: {"object":"list","data":[]}, or entries carrying no id. Not a
//     failure and not "unreachable"; the honest wording is that the server
//     reports no models, and the wizard should still let a known id through,
//     because plenty of servers answer this question with an empty list and
//     complete the request anyway.
//   - err == nil with entries - the list, in the server's own order. Each entry
//     may know its window and whether it is resident, or neither; both are
//     optional in the protocol, so a wizard must not read a zero as a no
//     (see ModelInfo).
//
// The caller owns the deadline. The shared HTTP client has no Timeout (streams
// go legitimately quiet for minutes, so cancellation is context-only), which
// means an unbounded context here can hang on a server that accepts the
// connection and never answers. Reuse the client's InfoTimeout - the 3s the
// startup lookup budgets for this exact request - or pass your own.
func (s *Sushi) ListModels(ctx context.Context) ([]ModelInfo, error) {
	return s.listModels(ctx)
}

// listModels performs GET {base}/v1/models and decodes the entries. No retry
// loop: this is an optional startup question, and the backoff schedule belongs
// to the calls a run cannot do without.
func (s *Sushi) listModels(ctx context.Context) ([]ModelInfo, error) {
	url := s.BaseURL + "/v1/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	// A server started with --api-key refuses this too, so the listing is
	// authenticated with the same credential as the chat requests: a wizard that
	// could not send it here would show an empty or failed model list for a server
	// it can talk to perfectly well. No key, no header - see Sushi.authorize.
	s.authorize(req)
	res, err := s.client().Do(req)
	if err != nil {
		return nil, &APIError{Message: fmt.Sprintf("could not read %s: %v", url, err), Retryable: ctx.Err() == nil}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, readError(res)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, infoResponseMaxByte))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", url, err)
	}
	// The standard envelope is {"object":"list","data":[...]}. A bare array is
	// off-spec but common enough in hand-rolled servers that it is worth
	// taking rather than losing the window over it.
	var doc struct {
		Data   []map[string]any `json:"data"`
		Models []map[string]any `json:"models"`
	}
	// A body that decodes to nothing usable is an empty answer, not a failure:
	// {"object":"list","data":[]} is a server saying it has no models to
	// describe, and the chain falls back exactly as if it had said nothing.
	// Only a body that is not a model list at all - an HTML error page from a
	// proxy in front of the server - is a failed question.
	if err := json.Unmarshal(body, &doc); err == nil {
		if len(doc.Data) > 0 {
			return modelInfos(doc.Data), nil
		}
		// Servers that predate the envelope sometimes answer {"models":[...]}.
		return modelInfos(doc.Models), nil
	}
	var bare []map[string]any
	if err := json.Unmarshal(body, &bare); err == nil {
		return modelInfos(bare), nil
	}
	return nil, fmt.Errorf("decoding %s: no model list in the response", url)
}

func modelInfos(entries []map[string]any) []ModelInfo {
	out := make([]ModelInfo, 0, len(entries))
	for _, e := range entries {
		id, _ := e["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		out = append(out, ModelInfo{
			ID:            id,
			ContextWindow: contextLengthOf(e),
			Loaded:        entryLoaded(e),
			InputImages:   imageInputOf(e),
		})
	}
	return out
}

// imageInputOf reads one model entry's own claim that it takes images. Three
// vocabularies are in the wild: sushi and mlx-serve publish input_modalities
// and capabilities, omlx publishes model_type:"vlm", and llama.cpp puts the
// names under meta.architecture. All absent is silence, which resolution
// treats as no - a server that cannot say is not a server that said yes.
func imageInputOf(entry map[string]any) bool {
	for _, m := range stringsOf(entry["input_modalities"]) {
		if strings.EqualFold(strings.TrimSpace(m), "image") {
			return true
		}
	}
	for _, c := range stringsOf(entry["capabilities"]) {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case "vision", "image", "multimodal":
			return true
		}
	}
	if strings.EqualFold(strings.TrimSpace(stringOf(entry["model_type"])), "vlm") {
		return true
	}
	for _, key := range contextLengthContainers {
		sub, ok := entry[key].(map[string]any)
		if !ok {
			continue
		}
		for _, m := range stringsOf(sub["input_modalities"]) {
			if strings.EqualFold(strings.TrimSpace(m), "image") {
				return true
			}
		}
		if arch, ok := sub["architecture"].(map[string]any); ok {
			for _, m := range stringsOf(arch["input_modalities"]) {
				if strings.EqualFold(strings.TrimSpace(m), "image") {
					return true
				}
			}
		}
	}
	return false
}

func stringsOf(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, one := range x {
			if s, ok := one.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		return strings.Fields(x)
	}
	return nil
}

// matchImageInput resolves the capability against the configured model. It is
// deliberately stricter than matchModel: an educated window guess costs a
// compaction trigger, while an educated media guess costs a 400 on every
// request. A named-but-silent entry is therefore a no, not a guess from a
// sibling id.
func (s *Sushi) matchImageInput(entries []ModelInfo) bool {
	if len(entries) == 0 {
		return false
	}
	want := strings.ToLower(strings.TrimSpace(s.Model))
	if want != "" {
		named := filterModelInfos(entries, func(m ModelInfo) bool {
			return m.ID == s.Model || namesEqual(m, want)
		})
		if len(named) > 0 {
			for _, m := range named {
				if m.InputImages {
					return true
				}
			}
			return false
		}
	}
	if len(entries) == 1 {
		return entries[0].InputImages
	}
	loaded := filterModelInfos(entries, func(m ModelInfo) bool { return m.Loaded })
	if len(loaded) == 1 {
		return loaded[0].InputImages
	}
	return false
}

// contextLengthOf reads the window out of one model entry, whatever spelling
// its server chose. Numbers that cannot be a context size (zero, negative, or
// past a billion tokens) are treated as absent: a garbage field must not make
// the compaction trigger unreachable.
func contextLengthOf(entry map[string]any) int {
	if n := firstContextLength(entry, contextLengthKeys); n > 0 {
		return n
	}
	for _, key := range contextLengthContainers {
		if sub, ok := entry[key].(map[string]any); ok {
			if n := firstContextLength(sub, contextLengthKeys); n > 0 {
				return n
			}
		}
	}
	// OpenAI's model objects carry {"limit":{"context":128000,...}}.
	if lim, ok := entry["limit"].(map[string]any); ok {
		if n := firstContextLength(lim, []string{"context", "context_window", "max_context_window"}); n > 0 {
			return n
		}
	}
	return 0
}

// firstContextLength reads the first key that carries a usable size. Numbers
// and digit strings both count - a server that stringifies the field still
// means it - and anything that cannot be a context size (zero, negative, past
// a billion tokens, "unknown") counts as absent, because a garbage field must
// not make the compaction trigger unreachable.
func firstContextLength(m map[string]any, keys []string) int {
	for _, k := range keys {
		n := num(m[k])
		if s, ok := m[k].(string); ok {
			n, _ = strconv.ParseFloat(strings.TrimSpace(s), 64)
		}
		if n > 0 && n < 1e9 {
			return int(n)
		}
	}
	return 0
}

// entryLoaded reports whether the server says this model is resident. Local
// servers tell it either as a boolean or as a state string; an entry saying
// neither is not-loaded rather than unknown-loaded, so the last tier of
// matchModel can only fire on a server that actually distinguishes its models.
func entryLoaded(entry map[string]any) bool {
	if v, ok := entry["loaded"].(bool); ok {
		return v
	}
	state, _ := entry["state"].(string)
	switch strings.ToLower(state) {
	case "ready", "loaded", "running", "active":
		return true
	}
	return false
}

// matchModel picks the window of the list entry describing the model this
// client queries. Servers answer with their own ids: a local server names the
// checkpoint ("beamster/Qwen3.8-Flash-Next-Sushi-4bpw") while the config holds
// the alias the user typed ("beamster/qwen"), so an exact-id match alone would
// miss the commonest case this lookup exists for. The name tiers run from most
// to least confident and narrow the field as they go; the first one naming
// exactly one entry wins.
//
// Anything that stays ambiguous returns 0, and so does a list in which no
// entry carries a window: no server opinion beats a wrong one, because the
// fallback is the local config the operator wrote on purpose.
func (s *Sushi) matchModel(entries []ModelInfo) int {
	// An entry may carry the configured name exactly and say nothing about its
	// window. Take that for what it is - silence about this model - instead of
	// going looking for a window under some other id: a server holding both
	// "gpt-4o" and "gpt-4o-mini" would otherwise talk the mini's extent into
	// the bigger model's compaction trigger.
	want := strings.ToLower(strings.TrimSpace(s.Model))
	if want == "" {
		// Nothing to match a name against: guessing from a model list would be
		// guessing at an unnamed model.
		return 0
	}
	named := filterModelInfos(entries, func(m ModelInfo) bool {
		return m.ID == s.Model || namesEqual(m, want)
	})
	if len(named) > 0 {
		withWindow := filterModelInfos(named, func(m ModelInfo) bool { return m.ContextWindow > 0 })
		if len(withWindow) == 1 {
			return withWindow[0].ContextWindow
		}
		return 0
	}

	candidates := filterModelInfos(entries, func(m ModelInfo) bool { return m.ContextWindow > 0 })
	if len(candidates) == 0 {
		return 0
	}
	aliased := false
	for _, tier := range []func(ModelInfo) bool{
		func(m ModelInfo) bool { return onePrefixesOther(m, want) },
		func(m ModelInfo) bool { return oneContainsOther(m, want) },
	} {
		matched := filterModelInfos(candidates, tier)
		switch {
		case len(matched) == 1:
			return matched[0].ContextWindow
		case len(matched) > 1:
			candidates, aliased = matched, true
		}
	}
	if aliased {
		// Several entries share the name; only the server itself can say which
		// one a request would hit.
		return soleLoadedContext(candidates)
	}
	// The list never named this model at all. A local server holding exactly
	// one model - or exactly one resident model, which is what a slot-bound
	// server reports - is still answerable; anything else is a guess.
	if len(candidates) == 1 {
		return candidates[0].ContextWindow
	}
	return soleLoadedContext(candidates)
}

// soleLoadedContext is the last tier: the window of the one resident model, or
// 0 when the server does not single one out.
func soleLoadedContext(candidates []ModelInfo) int {
	loaded := filterModelInfos(candidates, func(m ModelInfo) bool { return m.Loaded })
	if len(loaded) == 1 {
		return loaded[0].ContextWindow
	}
	return 0
}

// MatchModel answers a different question from matchModel, and needs its own
// function to answer it: "is the name the human typed a model this server
// actually has?" It returns the entry it matched, so a caller can show the id it
// is about to send and the window the server published for it, plus whether the
// match is there at all.
//
// matchModel cannot be reused for this. It is a context-window guesser whose
// tiers deliberately reach past the name - a substring hit, the sole loaded
// model when the list never named the requested one at all - because for a
// window an educated guess beats the built-in default, and its return value is a
// number, which cannot express "I did not find it" any differently from "it
// exists and is quiet about its extent". A name check that guesses is worse than
// useless: a false "yes" sends the wizard's verify step to a 404 the human was
// told could not happen. So the tiers here stop where the evidence does, and the
// answer is a verdict.
//
// Tiers, first one with any hit wins:
//
//  1. byte-exact id equality with the trimmed input - the only form the server
//     will accept verbatim in a request's model field, so it can never be wrong;
//  2. the name forms info.go already compares on (namesEqual): the folded whole
//     id, or the last "/"-segment of either side, which is what makes "qwen3.6"
//     describe "sushi/qwen3.6-35b";
//  3. a prefix in either direction on those same two forms (onePrefixesOther),
//     for the typed abbreviation of a longer served id.
//
// Substring matching (oneContainsOther) is not a tier on purpose: it is how "35b"
// reaches "qwen3.6-35b-awq" in a window guess, and here it would offer to save an
// id that merely appears inside a name the server may route somewhere else.
//
// When one tier hits several entries - the everyday case being a typed prefix of
// two served variants, "qwen3.6" against "qwen3.6-35b" and "qwen3.6-235b" - the
// shortest id wins, and a tie goes to the earlier entry in the server's order.
// Shortest is the deterministic reading of "closest to what was typed": it is the
// match that adds the fewest characters the human did not ask for, and both
// halves of that rule depend only on the list, never on map iteration or on time.
//
// A blank name never matches anything, including an empty list and an entry whose
// id is blank (modelInfos drops those), so a wizard can call this on the field as
// it stands.
func MatchModel(models []ModelInfo, name string) (ModelInfo, bool) {
	want := strings.TrimSpace(name)
	if want == "" {
		return ModelInfo{}, false
	}
	lower := strings.ToLower(want)
	for _, tier := range []func(ModelInfo) bool{
		func(m ModelInfo) bool { return m.ID == want },
		func(m ModelInfo) bool { return namesEqual(m, lower) },
		func(m ModelInfo) bool { return onePrefixesOther(m, lower) },
	} {
		if best, ok := pickModel(models, tier); ok {
			return best, true
		}
	}
	return ModelInfo{}, false
}

// pickModel is one tier's answer, already tie-broken: the shortest matching id,
// first occurrence winning an equal length, so MatchModel's choice is a function
// of the list and nothing else.
func pickModel(models []ModelInfo, tier func(ModelInfo) bool) (ModelInfo, bool) {
	var (
		best  ModelInfo
		found bool
	)
	for _, m := range models {
		if !tier(m) {
			continue
		}
		if !found || len(m.ID) < len(best.ID) {
			best, found = m, true
		}
	}
	return best, found
}

func filterModelInfos(in []ModelInfo, keep func(ModelInfo) bool) []ModelInfo {
	out := make([]ModelInfo, 0, len(in))
	for _, m := range in {
		if keep(m) {
			out = append(out, m)
		}
	}
	return out
}

// nameForms is the pair of strings a model id is compared on: the whole
// (folded) id and its last path segment, which is what makes "qwen" and
// "sushi/qwen" describe the same model.
func nameForms(m ModelInfo) (full, tail string) {
	full = strings.ToLower(strings.TrimSpace(m.ID))
	return full, segment(full)
}

func segment(lower string) string {
	return lower[strings.LastIndexByte(lower, '/')+1:]
}

func namesEqual(m ModelInfo, want string) bool {
	full, tail := nameForms(m)
	return full == want || tail == want || tail == segment(want)
}

func onePrefixesOther(m ModelInfo, want string) bool {
	full, tail := nameForms(m)
	wt := segment(want)
	return strings.HasPrefix(full, want) || strings.HasPrefix(want, full) ||
		strings.HasPrefix(tail, wt) || strings.HasPrefix(wt, tail)
}

func oneContainsOther(m ModelInfo, want string) bool {
	full, tail := nameForms(m)
	wt := segment(want)
	return strings.Contains(full, want) || strings.Contains(want, full) ||
		strings.Contains(tail, wt) || strings.Contains(wt, tail)
}
