package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The tests here are for the model-layer plumbing a first-run setup wizard
// needs: a credential that goes to both endpoints, the model list and a name
// check a picklist can be built from, and a one-shot probe that proves a model
// answers. They share one server helper because the interesting assertions are
// about what leaves the process - headers, bodies, and what never does.

// hit is one request as the setup server saw it.
type hit struct {
	line string // "POST /v1/chat/completions"
	// auth is the Authorization header's value; noAuth says the header was not
	// there at all. The two are kept apart because "Bearer-less empty header" and
	// "no header" are different requests to a proxy, and the empty-key rule is
	// about being the same request as before the field existed.
	auth   string
	noAuth bool
	// body is the decoded chat-completions body; zero for the model listing.
	body Request
}

type hits struct {
	mu  sync.Mutex
	all []hit
}

func (h *hits) add(v hit) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.all = append(h.all, v)
}

func (h *hits) snapshot() []hit {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hit(nil), h.all...)
}

// count is how many times one endpoint was asked, which is how these tests see
// that a probe did not quietly become a retry loop.
func (h *hits) count(line string) int {
	n := 0
	for _, g := range h.snapshot() {
		if g.line == line {
			n++
		}
	}
	return n
}

func (h *hits) only(t *testing.T, line string) hit {
	t.Helper()
	got := []hit{}
	for _, g := range h.snapshot() {
		if g.line == line {
			got = append(got, g)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%s was requested %d times, want exactly 1", line, len(got))
	}
	return got[0]
}

// wizardServer answers both endpoints a model client talks to, in one place,
// because the point of api_key is that the two cannot disagree about who is
// calling. GET /v1/models answers models (a string goes out raw, nil is a 404);
// POST /v1/chat/completions answers status with chatBody.
func wizardServer(t *testing.T, models any, status int, chatBody string) (*Sushi, *hits) {
	t.Helper()
	h := &hits{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		line := r.Method + " " + r.URL.Path
		auth, present := r.Header["Authorization"]
		rec := hit{line: line, noAuth: !present, auth: strings.Join(auth, ",")}
		if line == "POST /v1/chat/completions" {
			_ = json.NewDecoder(r.Body).Decode(&rec.body)
		}
		h.add(rec)
		switch line {
		case "GET /v1/models":
			if models == nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if raw, ok := models.(string); ok {
				_, _ = io.WriteString(w, raw)
				return
			}
			_ = json.NewEncoder(w).Encode(models)
		case "POST /v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, chatBody)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return newSushi(t, srv.URL), h
}

// oneWordSSE is a healthy probe answer: one word, then stop.
const oneWordSSE = `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{"content":"OK"},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]
`

const (
	chatLine   = "POST /v1/chat/completions"
	modelsLine = "GET /v1/models"
)

// TestNewSushiReadsAPIKey is the config key and its environment fallback, on
// the same precedence as every other field: what the config says wins, and the
// variable is the default for a config that never mentioned it.
// TestNewSushiReadsOnlyItsMap is the contract that replaced the env fallbacks: a
// client is built from the map it is handed, and the process environment is not an
// input to it. That used to be tested the other way round -- MINI_API_KEY in the
// environment was expected to surface here -- which made every caller's answer depend
// on the operator's shell: a probe built to ignore the configured provider could not,
// a host test could name no model and still assemble, and a credential exported for one
// run leaked into a client constructed for a different server.
//
// The environment is still honoured -- one level up, by cmd/mini/envlayer.go, folded
// into the map at the rank the precedence order gives it. What is gone is the second,
// undocumented channel underneath that order.
func TestNewSushiReadsOnlyItsMap(t *testing.T) {
	t.Setenv("MINI_API_KEY", "sk-from-env")
	t.Setenv("MINI_MODEL_NAME", "from-env/model")
	t.Setenv("MINI_BASE_URL", "http://from-env:1")
	t.Setenv("MINI_THINKING", "high")

	s := NewSushi(map[string]any{"api_key": "sk-from-config"})
	if s.APIKey != "sk-from-config" {
		t.Errorf("APIKey = %q, want the map's value", s.APIKey)
	}
	if s.Model != "" || s.BaseURL != DefaultBaseURL || s.ReasoningEffort != "" {
		t.Errorf("the environment reached a client built from a partial map: %+v", s)
	}
	// Nothing at all: the loopback case, unchanged from before the field existed.
	if got := NewSushi(map[string]any{}).APIKey; got != "" {
		t.Errorf("unset key = %q, want empty", got)
	}
}

// TestAPIKeyGoesToBothEndpoints: a server started with --api-key refuses the
// listing as readily as the completion, and a wizard that authenticated only
// one of the two would show an empty model list for a server it can use.
func TestAPIKeyGoesToBothEndpoints(t *testing.T) {
	s, h := wizardServer(t, list(map[string]any{"id": "qwen3.6-35b"}), http.StatusOK, oneWordSSE)
	s.APIKey = "sk-test-key"
	if _, err := s.ListModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TestModel(context.Background(), "qwen3.6-35b"); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{modelsLine, chatLine} {
		if got := h.only(t, line); got.auth != "Bearer sk-test-key" || got.noAuth {
			t.Errorf("%s Authorization = %q (absent: %v), want the bearer token", line, got.auth, got.noAuth)
		}
	}
}

// TestNoKeySendsNoAuthorizationHeader is the backward-compatibility rule, stated
// as an absence rather than as an empty string: an unset or whitespace-only key
// must not add a header at all, because sushi exempts loopback from --api-key and
// a present-but-empty header is a different request to whatever is in the middle.
func TestNoKeySendsNoAuthorizationHeader(t *testing.T) {
	for _, key := range []string{"", "   ", "\n"} {
		s, h := wizardServer(t, list(map[string]any{"id": "qwen3.6-35b"}), http.StatusOK, oneWordSSE)
		s.APIKey = key
		if _, err := s.ListModels(context.Background()); err != nil {
			t.Fatalf("key %q: %v", key, err)
		}
		if _, err := s.TestModel(context.Background(), "qwen3.6-35b"); err != nil {
			t.Fatalf("key %q: %v", key, err)
		}
		for _, line := range []string{modelsLine, chatLine} {
			if got := h.only(t, line); !got.noAuth {
				t.Errorf("key %q: %s sent Authorization %q, want no header at all", key, line, got.auth)
			}
		}
	}
}

// TestAPIKeyKeptOutOfTrajectoryAndPrompt is the redaction rule. configDump is
// both the trajectory's model section (Serialize) and the prompt context
// (TemplateVars), so anything that lands in it is written to a file that leaves
// the machine and shown to the model; the dump carries a presence flag instead.
func TestAPIKeyKeptOutOfTrajectoryAndPrompt(t *testing.T) {
	const secret = "sk-never-write-me-down"
	s, _ := wizardServer(t, nil, http.StatusOK, oneWordSSE)
	s.APIKey = secret

	for name, dump := range map[string]map[string]any{
		"configDump":   s.configDump(),
		"Serialize":    s.Serialize(),
		"TemplateVars": s.TemplateVars(),
	} {
		b, err := json.Marshal(dump)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), secret) {
			t.Errorf("%s leaked the key: %s", name, b)
		}
	}
	if got := s.configDump()["api_key_set"]; got != true {
		t.Errorf("api_key_set = %v, want true so a recorded 401 can be read", got)
	}

	// Nothing at all when there is no credential: the trajectory must not claim
	// the session was authenticated, and must not invent a key section.
	s.APIKey = "  "
	if _, ok := s.configDump()["api_key_set"]; ok {
		t.Error("an empty key was reported as set")
	}
	for k := range s.configDump() {
		if strings.Contains(k, "api_key") && k != "api_key_set" {
			t.Errorf("unexpected key field %q", k)
		}
	}
}

// TestListModelsThreeOutcomes keeps the three answers a wizard has to word
// differently apart: the question failed, the server has nothing to say, and
// here is the list.
func TestListModelsThreeOutcomes(t *testing.T) {
	t.Run("entries", func(t *testing.T) {
		s, h := wizardServer(t, list(
			map[string]any{"id": "qwen3.6-35b", "context_length": 262144, "loaded": true},
			map[string]any{"id": "no-window"},
			map[string]any{"id": "   "}, // no id: not an entry, not a failure
		), http.StatusOK, oneWordSSE)
		got, err := s.ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("entries = %#v", got)
		}
		if got[0] != (ModelInfo{ID: "qwen3.6-35b", ContextWindow: 262144, Loaded: true}) {
			t.Errorf("entry 0 = %#v", got[0])
		}
		if got[1] != (ModelInfo{ID: "no-window"}) {
			t.Errorf("a silent entry must still be listed, got %#v", got[1])
		}
		if n := h.count(modelsLine); n != 1 {
			t.Errorf("asks = %d, want 1 (no retry loop on an optional question)", n)
		}
	})

	t.Run("answered but said nothing usable", func(t *testing.T) {
		for _, body := range []string{`{"object":"list","data":[]}`, `{"data":[]}`, `{"models":[]}`, `[]`} {
			s, _ := wizardServer(t, body, http.StatusOK, oneWordSSE)
			got, err := s.ListModels(context.Background())
			if err != nil {
				t.Errorf("%s: %v", body, err)
			}
			if len(got) != 0 {
				t.Errorf("%s: entries = %#v, want none", body, got)
			}
		}
	})

	t.Run("the question failed", func(t *testing.T) {
		// Nothing listening. The caller owns the deadline, so this is the shape
		// of a wizard that pointed at a port with nothing behind it.
		s, _ := wizardServer(t, nil, http.StatusOK, oneWordSSE)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if got, err := s.ListModels(ctx); err == nil {
			t.Errorf("a 404 model list returned %v with no error", got)
		}

		down := newSushi(t, "http://127.0.0.1:1")
		ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel2()
		if got, err := down.ListModels(ctx2); err == nil || len(got) != 0 {
			t.Errorf("down server = %v, %v; want an error and nothing", got, err)
		}

		// A proxy's HTML page is not a model list, and pretending it is an empty
		// one would tell the human the server has no models.
		html, _ := wizardServer(t, "<html><body>502 Bad Gateway</body></html>", http.StatusOK, oneWordSSE)
		if got, err := html.ListModels(context.Background()); err == nil || len(got) != 0 {
			t.Errorf("html body = %v, %v; want a failure", got, err)
		}

		// A refusal says so, with the status a wizard can name as a key problem,
		// and it is asked once: no backoff belongs on an optional question.
		unauthorized, _, seen := infoStatusServer(t, "qwen3.6-35b", http.StatusUnauthorized,
			`{"error":{"message":"bad key","type":"authentication_error"}}`)
		got, err := unauthorized.ListModels(context.Background())
		if err == nil || len(got) != 0 {
			t.Fatalf("401 = %v, %v; want an error and nothing", got, err)
		}
		var api *APIError
		if !errors.As(err, &api) {
			t.Fatalf("401 lost its status on the way out: %v", err)
		}
		if api.Status != http.StatusUnauthorized {
			t.Errorf("api = %+v, want status 401", api)
		}
		if n := seen.count(modelsLine); n != 1 {
			t.Errorf("asks = %d, want 1", n)
		}
	})
}

// TestListModelsIsNotCached is the difference from ServerContextWindow: the
// wizard's question is asked again, so a server that loads a model while the
// window is open can be re-asked, and neither call reads nor writes the
// process-wide window cache.
func TestListModelsIsNotCached(t *testing.T) {
	s, h := wizardServer(t, list(map[string]any{"id": "qwen3.6-35b"}), http.StatusOK, oneWordSSE)
	for i := 0; i < 2; i++ {
		if _, err := s.ListModels(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n := h.count(modelsLine); n != 2 {
		t.Errorf("asks = %d, want one per call", n)
	}
}

// TestMatchModel is the existence verdict the wizard checks a typed name against.
func TestMatchModel(t *testing.T) {
	const qwen = "qwen3.6-35b"
	cases := []struct {
		name    string
		models  []ModelInfo
		want    string
		matched string // "" means no match
	}{
		{
			name:    "exact id wins over an earlier prefix-compatible entry",
			models:  []ModelInfo{{ID: "qwen3.6-35b-awq"}, {ID: qwen, ContextWindow: 262144}},
			want:    qwen,
			matched: qwen,
		},
		{
			name:    "prefix of the served id",
			models:  []ModelInfo{{ID: "deepseek-v3"}, {ID: qwen}},
			want:    "qwen3.6",
			matched: qwen,
		},
		{
			name:    "served id is a prefix of what was typed",
			models:  []ModelInfo{{ID: "qwen3.6"}, {ID: "unrelated"}},
			want:    qwen,
			matched: "qwen3.6",
		},
		{
			name:    "segment form: a bare name against a namespaced id",
			models:  []ModelInfo{{ID: "sushi/" + qwen, ContextWindow: 131072}},
			want:    qwen,
			matched: "sushi/" + qwen,
		},
		{
			name:    "segment form: a namespaced name against a bare id",
			models:  []ModelInfo{{ID: qwen}},
			want:    "sushi/qwen3.6-35b",
			matched: qwen,
		},
		{
			name:    "case and padding are not part of the name",
			models:  []ModelInfo{{ID: qwen}},
			want:    "  QWEN3.6-35B ",
			matched: qwen,
		},
		{
			name:    "a prefix of two entries takes the shortest",
			models:  []ModelInfo{{ID: "qwen3.6-235b-instruct"}, {ID: "qwen3.6-35b"}, {ID: "qwen3.6"}},
			want:    "qwen3.6",
			matched: "qwen3.6",
		},
		{
			name:    "two shortest entries keep the server's order",
			models:  []ModelInfo{{ID: "qwen3.6-35b"}, {ID: "qwen3.6-70b"}},
			want:    "qwen3.6-",
			matched: "qwen3.6-35b",
		},
		{
			name:    "an unrelated name is no match",
			models:  []ModelInfo{{ID: qwen}},
			want:    "llama3.2",
			matched: "",
		},
		{
			name:    "a substring that is not a prefix is no match",
			models:  []ModelInfo{{ID: qwen}},
			want:    "35b",
			matched: "",
		},
		{
			name:    "empty list",
			models:  nil,
			want:    qwen,
			matched: "",
		},
		{
			name:    "blank name never matches, not even an empty-named entry",
			models:  []ModelInfo{{ID: qwen}, {ID: ""}},
			want:    "   ",
			matched: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := MatchModel(tc.models, tc.want)
			if tc.matched == "" {
				if ok {
					t.Fatalf("MatchModel(%q) matched %#v, want no match", tc.want, got)
				}
				if got != (ModelInfo{}) {
					t.Errorf("a non-match returned %#v, want the zero value", got)
				}
				return
			}
			if !ok || got.ID != tc.matched {
				t.Fatalf("MatchModel(%q) = %#v, %v; want %q", tc.want, got, ok, tc.matched)
			}
		})
	}
}

// TestModelProbeMakesOneRequest is the wizard's guarantee: a server that is down
// for the moment is reported now, not after the exponential schedule. The same
// two-reply server is shown retrying under Query first, so "1" below can only
// mean "it did not retry" rather than "it never got as far as a second reply".
func TestModelProbeMakesOneRequest(t *testing.T) {
	srv, _, counter := newServer(t, 500, "no_tool_calls.sse")
	s := newSushi(t, srv.URL)
	if _, err := s.Query(context.Background(), nil, nil); err != nil {
		t.Fatal(err) // the first reply was the failure, the second the answer
	}
	if got := atomic.LoadInt32(counter); got != 2 {
		t.Fatalf("Query attempts = %d, want 2: the fixture pair only means anything if Query retries", got)
	}

	srv2, _, counter2 := newServer(t, 500, "no_tool_calls.sse")
	s2 := newSushi(t, srv2.URL)
	// Deliberately a full budget: the probe ignores it. The point is that it
	// cannot retry, not that there was nothing left to retry with.
	s2.RetryMax = 8
	text, err := s2.TestModel(context.Background(), "qwen3.6-35b")
	if text != "" {
		t.Errorf("text = %q with a 500", text)
	}
	if got := atomic.LoadInt32(counter2); got != 1 {
		t.Errorf("probe attempts = %d, want exactly 1", got)
	}
	var api *APIError
	if !errors.As(err, &api) {
		t.Fatalf("err = %v, want the server's APIError in the chain", err)
	}
	if api.Status != 500 || !strings.Contains(api.Message, "boom") {
		t.Errorf("api = %+v, want status 500 and the server's message", api)
	}
	// The human-facing sentence names which model was being tested.
	if !strings.Contains(err.Error(), "testing qwen3.6-35b") {
		t.Errorf("err = %q", err)
	}
	// A transport failure is a different sentence, and still one request.
	srv3, _, counter3 := newServer(t, 200, "no_tool_calls.sse")
	srv3.Close()
	s3 := newSushi(t, srv3.URL)
	if _, err := s3.TestModel(context.Background(), "qwen3.6-35b"); err == nil ||
		!strings.Contains(err.Error(), "could not reach") {
		t.Errorf("down server err = %v, want a could-not-reach transport failure", err)
	}
	if got := atomic.LoadInt32(counter3); got != 0 {
		t.Errorf("attempts against a closed server = %d, want 0", got)
	}
}

// TestModelProbeReturnsAtOnceOnNonRetryableErrors: 401/403/404 and an
// invalid_request 400 are configuration mistakes, and a wizard must say so on the
// first trip rather than sit through a backoff that cannot fix them.
func TestModelProbeReturnsAtOnceOnNonRetryableErrors(t *testing.T) {
	for _, tc := range []struct {
		body errorBody
		want string // what the server said, which must survive into the error
	}{
		{errorBody{401, `{"error":{"message":"invalid api key","type":"authentication_error"}}`}, "invalid api key"},
		{errorBody{403, `{"error":{"message":"not yours","type":"permission_error"}}`}, "not yours"},
		{errorBody{404, `{"error":{"message":"unknown model","type":"not_found_error"}}`}, "unknown model"},
		{errorBody{400, `{"error":{"message":"n>1 is not supported","type":"invalid_request_error"}}`}, "n>1 is not supported"},
	} {
		srv, _, counter := newServer(t, tc.body)
		s := newSushi(t, srv.URL)
		_, err := s.TestModel(context.Background(), "qwen3.6-35b")
		if got := atomic.LoadInt32(counter); got != 1 {
			t.Errorf("status %d: attempts = %d, want 1", tc.body.status, got)
		}
		var api *APIError
		if !errors.As(err, &api) {
			t.Fatalf("status %d: err = %v", tc.body.status, err)
		}
		// Status and the server's own words both reach the caller, so the wizard
		// can print "404 unknown model" instead of a bare "it failed".
		if api.Status != tc.body.status || api.Retryable || !strings.Contains(api.Message, tc.want) {
			t.Errorf("api = %+v, want a non-retryable %d saying %q", api, tc.body.status, tc.want)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("err = %q, want the server's message in the sentence", err)
		}
	}
}

// TestModelProbePayloadAdvertisesNoTools is the whole point of building the body
// separately from requestBody: a probe must not pay for the tool schemas, must
// not invite the model to run a command instead of answering, and must succeed or
// fail on reachability rather than on tool plumbing. The companion Query is
// asserted *with* tools so a nil here cannot mean the harness is broken.
func TestModelProbePayloadAdvertisesNoTools(t *testing.T) {
	srv, requests, _ := newServer(t, "no_tool_calls.sse")
	s := newSushi(t, srv.URL)
	s.Temperature = ptr(0.2)
	s.ReasoningEffort = "high"
	if _, err := s.TestModel(context.Background(), "candidate-model"); err != nil {
		t.Fatal(err)
	}
	if len(*requests) != 1 {
		t.Fatalf("requests = %d", len(*requests))
	}
	got := (*requests)[0]
	if len(got.Tools) != 0 {
		t.Errorf("probe advertised %d tools, want none", len(got.Tools))
	}
	if got.Model != "candidate-model" {
		t.Errorf("model = %q, want the name under test", got.Model)
	}
	if s.Model != "qwen3.6-35b" {
		t.Errorf("probing a candidate rewrote s.Model to %q", s.Model)
	}
	if !got.Stream || got.MaxTokens != probeMaxTokens {
		t.Errorf("stream/max_tokens = %v/%d, want streaming with a small budget", got.Stream, got.MaxTokens)
	}
	if len(got.Messages) != 1 || got.Messages[0]["role"] != "user" ||
		got.Messages[0]["content"] != probePrompt {
		t.Errorf("messages = %#v, want the one-word prompt only", got.Messages)
	}
	// Sampling policy belongs to the session, and this is not one.
	if got.Temperature != nil || got.ReasoningEffort != "" || got.ParallelToolCalls != nil {
		t.Errorf("probe carried session sampling options: %#v", got)
	}

	// The same client's real request does advertise the set, so the assertion
	// above is about the probe and not about a server that drops fields.
	srv2, requests2, _ := newServer(t, "toolcall.sse")
	if _, err := newSushi(t, srv2.URL).Query(context.Background(), []Message{{"role": "user", "content": "hi"}}, nil); err != nil {
		t.Fatal(err)
	}
	if len(*requests2) != 1 || len((*requests2)[0].Tools) == 0 {
		t.Fatalf("the control Query advertised no tools either: %#v", requests2)
	}
}

// TestModelProbeReturnsTheReplyText is the success path the wizard echoes.
func TestModelProbeReturnsTheReplyText(t *testing.T) {
	s, h := wizardServer(t, nil, http.StatusOK, oneWordSSE)
	got, err := s.TestModel(context.Background(), "qwen3.6-35b")
	if err != nil {
		t.Fatal(err)
	}
	if got != "OK" {
		t.Errorf("reply = %q, want the trimmed word", got)
	}
	if n := h.count(chatLine); n != 1 {
		t.Errorf("asks = %d", n)
	}
}

// TestModelProbeBlankNameFallsBackToTheConfiguredModel is the "check what I am
// set up with" reading, and its opposite is an error rather than a request with
// an empty model field.
func TestModelProbeBlankNameFallsBackToTheConfiguredModel(t *testing.T) {
	s, h := wizardServer(t, nil, http.StatusOK, oneWordSSE)
	if _, err := s.TestModel(context.Background(), "  "); err != nil {
		t.Fatal(err)
	}
	if got := h.only(t, chatLine).body.Model; got != s.Model {
		t.Errorf("model = %q, want the client's own %q", got, s.Model)
	}

	s.Model = ""
	if _, err := s.TestModel(context.Background(), ""); err == nil {
		t.Error("a probe with no name anywhere returned no error")
	}
	if n := h.count(chatLine); n != 1 {
		t.Errorf("asks = %d, want the failed call not to have asked again", n)
	}
}

// TestModelProbeNoTextIsAnError keeps "it answered" from being reported as
// "it worked": the two shapes of an empty answer are named separately, because a
// tool call with none offered is a server-side tool_choice, and finish_reason=stop
// with no content is a model that will not write prose.
func TestModelProbeNoTextIsAnError(t *testing.T) {
	s, _ := wizardServer(t, nil, http.StatusOK, `data: {"choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}

data: [DONE]
`)
	_, err := s.TestModel(context.Background(), "qwen3.6-35b")
	if err == nil || !strings.Contains(err.Error(), "produced no text") ||
		!strings.Contains(err.Error(), "length") {
		t.Errorf("err = %v, want the no-text failure naming the finish reason", err)
	}

	// A model that reached for a tool is the same kind of non-answer, and the
	// reason is worth printing: nothing was offered to it.
	srv, _, _ := newServer(t, "null_content.sse")
	_, err = newSushi(t, srv.URL).TestModel(context.Background(), "qwen3.6-35b")
	if err == nil || !strings.Contains(err.Error(), "tool call") {
		t.Errorf("err = %v, want the tool-call note", err)
	}

	// Reasoning without content is this probe's own budget running out
	// mid-thought, and saying so is what stops a human blaming a good model.
	thinker, _ := wizardServer(t, nil, http.StatusOK, `data: {"choices":[{"index":0,"delta":{"reasoning_content":"The user wants one word. I will consider several."},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}

data: [DONE]
`)
	_, err = thinker.TestModel(context.Background(), "qwen3.6-35b")
	if err == nil || !strings.Contains(err.Error(), "reasoning text") {
		t.Errorf("err = %v, want the budget-ran-out-mid-thought note", err)
	}
}

// TestModelProbeTruncatedReplyStillWorks: the verify step asks for one word and a
// thinking model can spend its small allowance getting there. Words that arrived
// are a working model, so a finish_reason of "length" must not turn the wizard
// red over a model that answered - that false negative is the whole reason the
// probe's budget is 128 rather than 16.
func TestModelProbeTruncatedReplyStillWorks(t *testing.T) {
	s, _ := wizardServer(t, nil, http.StatusOK, `data: {"choices":[{"index":0,"delta":{"content":"Understood, and I can keep going but you stopped me"},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}

data: [DONE]
`)
	got, err := s.TestModel(context.Background(), "qwen3.6-35b")
	if err != nil {
		t.Fatalf("a truncated answer is still an answer: %v", err)
	}
	if !strings.HasPrefix(got, "Understood") {
		t.Errorf("reply = %q", got)
	}
}

// TestModelProbeBillsNothing: a verification is not a turn. GLOBAL_STATS is the
// process-wide tracker behind the footer and the cost limits, so a probe that
// reached it would move the money line and, worse, eat one of a call-limited
// session's calls for a request the session never made.
func TestModelProbeBillsNothing(t *testing.T) {
	GLOBAL_STATS.Reset()
	t.Cleanup(GLOBAL_STATS.Reset)
	s, _ := wizardServer(t, nil, http.StatusOK, oneWordSSE)
	s.Pricing = &Pricing{InputPerMtok: 100, OutputPerMtok: 100}
	if _, err := s.TestModel(context.Background(), "qwen3.6-35b"); err != nil {
		t.Fatal(err)
	}
	if GLOBAL_STATS.nCalls != 0 || GLOBAL_STATS.cost != 0 || GLOBAL_STATS.tokens != 0 {
		t.Errorf("GLOBAL_STATS = %+v, want untouched by a probe", GLOBAL_STATS)
	}
}

// TestModelProbeWaitsForTheGate records the one requirement that could not be
// met as posed. The probe goes through attempt, which holds a slot for the whole
// request and response, so with the box saturated it queues - it does not step
// around the limit, which is the property the limit exists to have. The wait is
// the caller's context, so it is cancellable, and the request was never sent.
func TestModelProbeWaitsForTheGate(t *testing.T) {
	s, h := wizardServer(t, nil, http.StatusOK, oneWordSSE)
	s.Gate = NewGate(1)
	release, err := s.Gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.TestModel(ctx, "qwen3.6-35b"); err == nil {
		t.Fatal("the probe went around a full gate")
	}
	if n := h.count(chatLine); n != 0 {
		t.Errorf("requests = %d, want 0 while it waits for a slot", n)
	}
}
