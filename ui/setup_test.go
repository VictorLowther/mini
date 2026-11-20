package ui

// The first-run wizard: three questions, each validated before the next can be
// answered, and nothing written until the model has actually replied. The fake
// endpoint below is the whole world these tests run against - a server that lists
// models and answers one completion - because the behaviour under test is what the
// pane does with what a server says, including when it says nothing useful.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
)

// endpoint is a stand-in model server with the three answers a wizard can be given:
// the model list, a reply to the test prompt, and a status to fail with.
type endpoint struct {
	t      *testing.T
	srv    *httptest.Server
	models []string
	// chatStatus and chatBody are what /v1/chat/completions answers with.
	chatStatus int
	chatBody   string
	// delay holds both answers open, which is how a test makes a probe stale.
	delay    time.Duration
	chatHits int32
	listHits int32
	lastAuth string
}

func newEndpoint(t *testing.T, models ...string) *endpoint {
	t.Helper()
	e := &endpoint{t: t, models: models, chatStatus: 200}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.lastAuth = r.Header.Get("Authorization")
		if e.delay > 0 {
			time.Sleep(e.delay)
		}
		switch r.URL.Path {
		case "/v1/models":
			atomic.AddInt32(&e.listHits, 1)
			var b strings.Builder
			b.WriteString(`{"data":[`)
			for i, m := range e.models {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"id":%q,"context_length":131072,"loaded":true}`, m)
			}
			b.WriteString("]}")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, b.String())
		case "/v1/chat/completions":
			atomic.AddInt32(&e.chatHits, 1)
			if e.chatStatus != 200 {
				w.WriteHeader(e.chatStatus)
				fmt.Fprint(w, `{"error":{"message":"the server said no","type":"invalid_request_error"}}`)
				return
			}
			body := e.chatBody
			if body == "" {
				body = sseReply("sure thing")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(e.srv.Close)
	return e
}

// sseReply is the smallest completion stream this package's reader accepts: one
// content chunk, a finish, and the terminal sentinel.
func sseReply(text string) string {
	return fmt.Sprintf(
		"data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n"+
			"data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
			"data: [DONE]\n\n", text)
}

// recorder guards what a test reads while the pane's seam is still running. The
// wizard's Save and the deleter are called on a goroutine - they write a file and
// walk a filesystem, which is the one thing a canvas thread must not do - so a test
// that polls for their answer from its own goroutine is reading across that boundary.
// The existing post-queue helpers do not cover it: the call happens before the result
// is posted back.
type recorder struct {
	mu     sync.Mutex
	ids    []string
	writes []SetupProvider
	calls  int
}

func (r *recorder) noteID(ids ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, ids...)
	r.calls++
}

func (r *recorder) noteWrite(p SetupProvider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes = append(r.writes, p)
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.writes)
}

func (r *recorder) deleted() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *recorder) idList() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ids...)
}

func (r *recorder) last() (SetupProvider, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.writes) == 0 {
		return SetupProvider{}, false
	}
	return r.writes[len(r.writes)-1], true
}

// wizard builds the pane against a window with nowhere else to go.
func wizard(t *testing.T, e *endpoint, saved func(SetupProvider) error) (*GUI, *setupPane, *recorder) {
	t.Helper()
	a := newTestWindow(t, "yolo", "alpha")
	// A window that can be configured can also be used, and the wizard's last act
	// hands the human to the pane that starts a conversation - so the fixture needs
	// the opener the real one always has.
	a.sh.opener = func(dir string) (GUIOptions, error) {
		return GUIOptions{Cfg: newConfig("yolo"), Model: modelSushi("beta"),
			Loop: newTestLoop(), Dir: dir, TabLabel: "first work", SessionID: "s1"}, nil
	}
	a.sh.startDir = "/src/here"
	rec := &recorder{}
	a.sh.setup = func(p SetupProvider) error {
		rec.noteWrite(p)
		return saved(p)
	}
	a.sh.openSetup()
	settle()
	p := a.sh.picker.setup
	if p == nil {
		t.Fatal("the setup pane did not take the slot")
	}
	if e != nil {
		p.endpoint.SetText(e.srv.URL)
	}
	return a, p, rec
}

func okSave(SetupProvider) error { return nil }

func TestWizardAsksForTheEndpointFirst(t *testing.T) {
	e := newEndpoint(t, "qwen3:32b", "llama:8b")
	_, p, _ := wizard(t, e, okSave)

	// The model list and the test button do not exist yet, in the sense that matters:
	// the list is not shown and the button cannot be pressed. Asking "which model?"
	// before "is the server there?" is the order that produces a confident wrong
	// answer.
	if p.modelList.Visible() {
		t.Error("the model list was open before the endpoint had been checked")
	}
	if !p.testPass.Disabled() || !p.save.Disabled() {
		t.Error("the wizard let a later step be taken before an earlier one passed")
	}
	if p.endpoint.Text != e.srv.URL {
		t.Fatalf("setup: the entry holds %q", p.endpoint.Text)
	}

	test.Tap(p.check)
	waitFor(t, "the endpoint's answer", func() bool { return len(p.probed) == 2 })
	if !p.modelList.Visible() {
		t.Error("a reachable endpoint did not open the model list")
	}
	if got := strings.Join(p.models.Options, "|"); got != "qwen3:32b|llama:8b" {
		t.Errorf("the list shows %q, want the names the server gave", got)
	}
	if !p.save.Disabled() {
		t.Error("listing models made Save available; only a reply may do that")
	}
}

func TestWizardSavesOnlyAfterTheModelAnswers(t *testing.T) {
	e := newEndpoint(t, "qwen3:32b")
	a, p, writes := wizard(t, e, okSave)
	test.Tap(p.check)
	waitFor(t, "the model list", func() bool { return len(p.probed) > 0 })

	// Picking a model from the list is step two: it enables the test and still does
	// not enable saving. RadioGroup.SetSelected moves the selection without firing
	// the handler - only a tap does - so the test delivers the choice the way the
	// widget would.
	p.models.SetSelected("qwen3:32b")
	p.models.OnChanged("qwen3:32b")
	if !p.save.Disabled() {
		t.Error("availability alone unlocked Save")
	}
	if p.testPass.Disabled() {
		t.Error("picking a listed model did not make the test available")
	}

	test.Tap(p.testPass)
	waitFor(t, "the reply", func() bool { return !p.save.Disabled() })
	if got := e.chatHitsLoad(); got != 1 {
		t.Errorf("the verification took %d requests, want the one it is allowed", got)
	}
	if !strings.Contains(p.reply.Text, "sure thing") {
		t.Errorf("the model's own words were not echoed back: %q", p.reply.Text)
	}

	test.Tap(p.save)
	waitFor(t, "the save", func() bool { return writes.count() == 1 })
	got, _ := writes.last()
	if got.BaseURL != e.srv.URL || got.Model != "qwen3:32b" {
		t.Errorf("saved %+v, want the endpoint and model that were proved", got)
	}
	if got.ContextWindow != 131072 {
		t.Errorf("the context window the server stated was not carried: %d", got.ContextWindow)
	}
	// A wizard that has nothing left to ask has to leave. It is released - its
	// probes retired and its rows gone - and what takes its place in the slot is the
	// pane that starts a conversation, because the provider now exists and the
	// human's next decision is what to do with it.
	settle()
	if !p.released {
		t.Error("the finished wizard stayed alive in the strip")
	}
	if a.sh.picker == nil || a.sh.picker.setup != nil {
		t.Fatal("the wizard closed on itself and left nothing to do next")
	}
	if got := a.sh.picker.item.Text; got != "new session" {
		t.Errorf("the slot holds %q, want the pane that starts a session", got)
	}
}

// TestWizardRefusesToSaveAModelThatDoesNotAnswer is the requirement's whole point:
// a green tick on the endpoint means nothing if the model cannot produce a token, and
// saving that combination hands the failure to a session an hour from now.
func TestWizardRefusesToSaveAModelThatDoesNotAnswer(t *testing.T) {
	e := newEndpoint(t, "qwen3:32b")
	e.chatStatus = http.StatusBadRequest
	_, p, writes := wizard(t, e, okSave)
	test.Tap(p.check)
	waitFor(t, "the model list", func() bool { return len(p.probed) > 0 })
	p.typed.SetText("qwen3:32b")
	p.typed.OnSubmitted("qwen3:32b")
	test.Tap(p.testPass)
	settle()

	if !p.save.Disabled() {
		t.Error("Save came available after a model that refused")
	}
	if writes.count() != 0 {
		t.Errorf("the wizard saved a provider whose model never answered")
	}
	got := p.status.Text
	// The two failures the human can tell apart: the server is there, this name did
	// not answer. Saying only "error" would send them to the wrong file.
	if !strings.Contains(got, "endpoint is there") || !strings.Contains(got, "did not answer") {
		t.Errorf("the refusal does not say which half failed: %q", got)
	}
	if !strings.Contains(got, "said no") {
		t.Errorf("the server's own words were dropped: %q", got)
	}
}

func TestWizardUnreachableEndpointOpensNothing(t *testing.T) {
	// A port nothing listens on: the connection is refused in microseconds, which is
	// the fast path; the message is the part under test.
	e := &endpoint{t: t, chatStatus: 200}
	e.srv = httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := e.srv.URL
	e.srv.Close()

	_, p, _ := wizard(t, nil, okSave)
	p.endpoint.SetText(url)
	test.Tap(p.check)
	settle()

	if p.modelList.Visible() || !p.testPass.Disabled() {
		t.Errorf("an endpoint that refused still advanced the wizard (list shown=%v)",
			p.modelList.Visible())
	}
	if len(p.probed) != 0 {
		t.Error("a refused connection produced a model list")
	}
	if got := p.status.Text; !strings.Contains(got, "no luck") {
		t.Errorf("the failure was not reported where the human is looking: %q", got)
	}
	// And the pane is still usable: the next thing that happens is a corrected URL,
	// not a dead form.
	p.endpoint.SetText("http://127.0.0.1:1")
	if p.check.Disabled() {
		t.Error("a failed check disabled the button that retries it")
	}
}

// TestTypedModelNotInTheListIsStillTested is why the list is not a gate. A server that
// lists nothing is a working server, and a name that is not in a catalogue the server
// chose to publish is still a name worth asking about - so the pane says the list
// disagrees and lets the reply be the authority.
func TestTypedModelNotInTheListIsStillTested(t *testing.T) {
	e := newEndpoint(t, "qwen3:32b")
	_, p, writes := wizard(t, e, okSave)
	test.Tap(p.check)
	waitFor(t, "the list", func() bool { return len(p.probed) > 0 })

	p.typed.SetText("qwen3:14b")
	p.typed.OnSubmitted("qwen3:14b")
	settle()
	if got := p.status.Text; !strings.Contains(got, "not among") {
		t.Errorf("an unlisted name was accepted in silence: %q", got)
	}
	// The list disagreeing does not stop the question being asked - and Save is still
	// locked, because the only thing that unlocks it is a reply.
	if p.testPass.Disabled() {
		t.Error("the list vetoed the test before it could be tried")
	}
	if !p.save.Disabled() {
		t.Error("Save opened without a reply")
	}
	test.Tap(p.testPass)
	waitFor(t, "the reply", func() bool { return !p.save.Disabled() })
	test.Tap(p.save)
	waitFor(t, "the save", func() bool { return writes.count() == 1 })
	if m, _ := writes.last(); m.Model != "qwen3:14b" {
		t.Errorf("saved %q, want the typed name the server answered", m.Model)
	}

	// A server that lists nothing says so rather than showing an empty box.
	quiet := newEndpoint(t)
	_, q, _ := wizard(t, quiet, okSave)
	test.Tap(q.check)
	settle()
	if q.modelList.Visible() {
		t.Error("an empty list was opened as a choice of nothing")
	}
	if q.testPass.Disabled() {
		t.Error("a server that lists nothing left the wizard with no way forward")
	}
	if got := q.status.Text; !strings.Contains(got, "listed no models") {
		t.Errorf("the silence was not explained: %q", got)
	}
}

// TestStaleProbeCannotAdvanceTheWizard is the race a pane with a network behind it
// has to lose safely: the human presses Check against a wrong URL, gets impatient,
// corrects it and presses again. The first answer arriving late must not unlock the
// second endpoint's steps, and must not overwrite the status that has since said
// something truer.
func TestStaleProbeCannotAdvanceTheWizard(t *testing.T) {
	slow := newEndpoint(t, "slow-model")
	slow.delay = 250 * time.Millisecond
	fast := newEndpoint(t, "fast-model")

	_, p, _ := wizard(t, slow, okSave)
	test.Tap(p.check)
	// While the first is in flight, the human changes the answer and asks again.
	p.endpoint.SetText(fast.srv.URL)
	test.Tap(p.check)
	waitFor(t, "the second endpoint's answer", func() bool { return len(p.probed) == 1 })

	if p.probed[0].ID != "fast-model" {
		t.Fatalf("the wizard settled on %+v, want the endpoint last asked about", p.probed[0])
	}
	// Let the stale reply land, then look for any damage it did.
	time.Sleep(400 * time.Millisecond)
	settle()
	if len(p.probed) != 1 || p.probed[0].ID != "fast-model" {
		t.Errorf("the stale answer rewrote the list: %+v", p.probed)
	}
	if got := strings.Join(p.models.Options, "|"); got != "fast-model" {
		t.Errorf("the stale answer rewrote the choices: %q", got)
	}
	// Closing the pane while a probe is in flight is the same hazard with a
	// different trigger: nothing may be posted into a pane that has ended.
	closing := newEndpoint(t, "one")
	closing.delay = 80 * time.Millisecond
	a, cp, writes := wizard(t, closing, okSave)
	test.Tap(cp.check)
	a.sh.closePicker()
	settle()
	time.Sleep(200 * time.Millisecond)
	settle()
	if writes.count() != 0 {
		t.Error("a closed wizard saved a provider")
	}
}

func TestWizardSendsTheKeyItWasGiven(t *testing.T) {
	e := newEndpoint(t, "qwen3:32b")
	_, p, writes := wizard(t, e, okSave)
	p.key.SetText("sekret")
	test.Tap(p.check)
	waitFor(t, "the list", func() bool { return len(p.probed) > 0 })
	if e.lastAuth != "Bearer sekret" {
		t.Errorf("the endpoint saw %q, want the key the human typed", e.lastAuth)
	}
	p.typed.SetText("qwen3:32b")
	test.Tap(p.testPass)
	waitFor(t, "the reply", func() bool { return !p.save.Disabled() })
	test.Tap(p.save)
	waitFor(t, "the save", func() bool { return writes.count() == 1 })
	if k, _ := writes.last(); k.APIKey != "sekret" {
		t.Errorf("the key did not reach the save: %+v", k)
	}
	// And with no key typed, nothing is sent: an empty bearer header is a wrong
	// request, not an absent one.
	bare := newEndpoint(t, "qwen3:32b")
	_, bp, _ := wizard(t, bare, okSave)
	test.Tap(bp.check)
	waitFor(t, "the list", func() bool { return len(bp.probed) == 1 })
	if bare.lastAuth != "" {
		t.Errorf("an unauthenticated server saw Authorization: %q", bare.lastAuth)
	}
}

func TestWizardSaveFailureKeepsTheAnswers(t *testing.T) {
	e := newEndpoint(t, "qwen3:32b")
	_, p, writes := wizard(t, e, func(SetupProvider) error { return fmt.Errorf("read-only file system") })
	test.Tap(p.check)
	waitFor(t, "the list", func() bool { return len(p.probed) > 0 })
	p.typed.SetText("qwen3:32b")
	test.Tap(p.testPass)
	waitFor(t, "the reply", func() bool { return !p.save.Disabled() })
	test.Tap(p.save)
	settle()

	if writes.count() != 1 {
		t.Fatalf("the saver ran %d times", writes.count())
	}
	if !strings.Contains(p.status.Text, "read-only file system") {
		t.Errorf("the file's own complaint was not passed on: %q", p.status.Text)
	}
	// The earned tick survives: the human fixes the file and presses again rather
	// than re-running three network round trips.
	if p.save.Disabled() || p.endpoint.Text != e.srv.URL {
		t.Errorf("a failed save threw the answers away (save disabled=%v endpoint=%q)",
			p.save.Disabled(), p.endpoint.Text)
	}
}

// chatHitsLoad lets the assertion read as a count rather than a data race.
func (e *endpoint) chatHitsLoad() int { return int(atomic.LoadInt32(&e.chatHits)) }

// TestEditingAfterTheProofBlocksTheSave is the difference between a wizard that
// validated a provider and one that merely displayed three ticks at some point. The
// pane reads its own fields when Save is pressed, so without this a human could check
// one endpoint, test one model, retype the URL, and write down a combination nothing
// was ever asked about - which is the same unverified config the wizard exists to stop
// being saved.
func TestEditingAfterTheProofBlocksTheSave(t *testing.T) {
	e := newEndpoint(t, "qwen3:32b")
	_, p, writes := wizard(t, e, okSave)
	test.Tap(p.check)
	waitFor(t, "the list", func() bool { return len(p.probed) > 0 })
	p.typed.SetText("qwen3:32b")
	p.typed.OnSubmitted("qwen3:32b")
	test.Tap(p.testPass)
	waitFor(t, "the reply", func() bool { return !p.save.Disabled() })

	// The proof is real, and so is the edit that follows it.
	for _, tc := range []struct{ field, want string }{
		{"endpoint", "http://somewhere-else:1234"},
		{"key", "a-different-key"},
		{"model", "qwen3:14b"},
	} {
		switch tc.field {
		case "endpoint":
			p.endpoint.SetText(tc.want)
		case "key":
			p.key.SetText(tc.want)
		case "model":
			p.typed.SetText(tc.want)
		}
		test.Tap(p.save)
		settle()
		if writes.count() != 0 {
			t.Fatalf("changing the %s after the proof still saved %d providers", tc.field, writes.count())
		}
		got := p.status.Text
		if !strings.Contains(got, tc.field) || !strings.Contains(got, "Check it again") {
			t.Errorf("editing the %s left the pane saying %q, want it to name the field", tc.field, got)
		}
		if !p.save.Disabled() {
			t.Errorf("Save stayed available after the %s was edited", tc.field)
		}
		// Undoing the edit does not resurrect the tick: the pane cannot tell a
		// reverted field from a differently-wrong one it happens to match, so the
		// honest answer is to re-run the step rather than trust the coincidence.
		switch tc.field {
		case "endpoint":
			p.endpoint.SetText(e.srv.URL)
		case "key":
			p.key.SetText("")
		case "model":
			p.typed.SetText("qwen3:32b")
		}
		test.Tap(p.save)
		settle()
		if writes.count() != 0 {
			t.Errorf("reverting the %s re-armed a save the pane had withdrawn", tc.field)
		}
		// And the way forward is the step itself, not a workaround.
		test.Tap(p.check)
		waitFor(t, "the list again", func() bool { return len(p.probed) > 0 })
		p.typed.SetText("qwen3:32b")
		p.typed.OnSubmitted("qwen3:32b")
		test.Tap(p.testPass)
		waitFor(t, "the reply again", func() bool { return !p.save.Disabled() })
	}
	test.Tap(p.save)
	waitFor(t, "the save", func() bool { return writes.count() == 1 })
	got, _ := writes.last()
	if got.Model != "qwen3:32b" || got.BaseURL != e.srv.URL {
		t.Errorf("the eventual save is %+v, want the tested endpoint and model", got)
	}
}
