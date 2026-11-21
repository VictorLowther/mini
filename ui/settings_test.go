package ui

import (
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// The settings pane's logic, tested where the risk is: what a Save would write, and
// what a loaded scope paints. The store here is a map, which is the whole reason
// SettingsStore is three methods instead of a database handle.

type fakeSettings struct {
	mu       sync.Mutex
	global   map[string]string
	project  map[string]map[string]string
	projects []string
	// loaded is the last scope asked for, so a test can see which read won.
	loaded []string
	// saves records every write: scope, then the set and unset it carried.
	saves []saveCall
	// delay holds a load open long enough to switch scope underneath it.
	delay time.Duration
}

type saveCall struct {
	project string
	set     map[string]string
	unset   []string
}

func newFakeSettings() *fakeSettings {
	return &fakeSettings{
		global:  map[string]string{},
		project: map[string]map[string]string{},
	}
}

func (f *fakeSettings) LoadSettings(project string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loaded = append(f.loaded, project)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	var src map[string]string
	if project == "" {
		src = f.global
	} else {
		src = f.project[project]
	}
	out := map[string]string{}
	for k, v := range src {
		out[k] = v
	}
	return out, nil
}

func (f *fakeSettings) SaveSettings(project string, set map[string]string, unset []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves = append(f.saves, saveCall{project: project, set: set, unset: unset})
	dest := f.global
	if project != "" {
		if f.project[project] == nil {
			f.project[project] = map[string]string{}
		}
		dest = f.project[project]
	}
	for k, v := range set {
		dest[k] = v
	}
	for _, k := range unset {
		delete(dest, k)
	}
	return nil
}

func (f *fakeSettings) ListProjects() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.projects...), nil
}

// settingsTestForm is a stand-in for what cmd/mini derives from mini.yaml: one of each
// kind, plus a secret, which is the field whose handling has to be exact.
func settingsTestForm() []SettingsSection {
	return []SettingsSection{{Title: "Provider", Fields: []SettingsField{
		{Key: "model.model_name", Label: "Model", Kind: SettingText, Default: "none"},
		{Key: "model.base_url", Label: "Endpoint", Kind: SettingText, Default: "http://127.0.0.1:1234"},
		{Key: "model.max_tokens", Label: "Max tokens", Kind: SettingNumber, Default: "0"},
		{Key: "agent.compact_enabled", Label: "Compact automatically", Kind: SettingBool, Default: "true"},
		{Key: "agent.mode", Label: "Confirmation", Kind: SettingChoice, Choices: []string{"confirm", "yolo"}, Default: "confirm"},
		{Key: "model.api_key", Label: "Credential", Kind: SettingSecret},
	}}}
}

func newSettingsPaneForTest(t *testing.T, store SettingsStore) *settingsPane {
	t.Helper()
	test.NewApp()
	sh := &shell{
		settingsEdits:  store,
		settingsForm:   settingsTestForm(),
		resolveProject: func(path string) string { return path },
		// Inline post: the pane's reads land synchronously, so a test asserts on the
		// result rather than on a sleep.
		post: func(fn func()) { fn() },
	}
	return sh.newSettingsPane()
}

func TestSettingsPanePaintsTheStoredScope(t *testing.T) {
	p := newSettingsPaneForTest(t, newFakeSettings())
	paintInto(t, p, "", map[string]string{
		"model.model_name":      "beamster/qwen",
		"model.max_tokens":      "2048",
		"agent.compact_enabled": "false",
		"agent.mode":            "yolo",
	})
	if got := p.rows["model.model_name"].text.Text; got != "beamster/qwen" {
		t.Errorf("model_name = %q", got)
	}
	if got := p.rows["model.max_tokens"].text.Text; got != "2048" {
		t.Errorf("max_tokens = %q", got)
	}
	if p.rows["agent.compact_enabled"].check.Checked {
		t.Error("a stored false painted as checked")
	}
	if got := p.rows["agent.mode"].pick.Selected; got != "yolo" {
		t.Errorf("mode = %q", got)
	}
	if p.rows["model.base_url"].canRevert {
		t.Error("Revert is offered for a key nothing remembers")
	}
	if !p.rows["model.model_name"].canRevert {
		t.Error("Revert is disabled for a key that IS remembered -- that is its only route back")
	}
}

// TestSettingsPaneSavesOnlyWhatChanged is the difference between a Save and a rewrite:
// untouched rows must not be sent, because storing a copy of every default at every
// scope is how a preference becomes frozen -- the exact failure mode the shipped
// defaults are kept absent to avoid (docs/config-inventory.md section 1).
func TestSettingsPaneSavesOnlyWhatChanged(t *testing.T) {
	store := newFakeSettings()
	p := newSettingsPaneForTest(t, store)
	paintInto(t, p, "", map[string]string{"model.model_name": "keep/me"})

	p.rows["model.base_url"].text.SetText("http://new:1")
	// The toggle starts at its shipped default (true), so a change is to false.
	// Setting it back to true would be no change at all, and TestSavingAnUntouched-
	// FormWritesNothing asserts exactly that.
	p.rows["agent.compact_enabled"].check.SetChecked(false)
	set, unset, problem := p.changes()
	if problem != "" {
		t.Fatalf("unexpected problem: %s", problem)
	}
	if len(set) != 2 || set["model.base_url"] != "http://new:1" || set["agent.compact_enabled"] != "false" {
		t.Errorf("set = %v, want only the two touched rows", set)
	}
	if len(unset) != 0 {
		t.Errorf("unset = %v, want none", unset)
	}

	// A field cleared by hand is an unset, not an empty value stored.
	p.rows["model.model_name"].text.SetText("")
	_, unset, _ = p.changes()
	if len(unset) != 1 || unset[0] != "model.model_name" {
		t.Errorf("unset = %v, want the cleared key", unset)
	}

	// And a Revert press is the same outcome without the human having to select text.
	paintInto(t, p, "", map[string]string{"model.model_name": "keep/me"})
	p.onRevert("model.model_name")
	set, unset, _ = p.changes()
	if len(set) != 0 || len(unset) != 1 || unset[0] != "model.model_name" {
		t.Errorf("after revert set=%v unset=%v", set, unset)
	}
}

// TestSavingAnUntouchedFormWritesNothing is the pane's most important property, and
// the one a widget toolkit makes easiest to get wrong: a checkbox and a dropdown have
// no blank state, so an unset one displays its default, and if the pane compares that
// display against "nothing stored" then every Save rewrites every default. The result
// is a settings table full of values nobody chose, each one outranking the shipped
// file forever -- the failure docs/config-inventory.md section 1 exists to prevent.
func TestSavingAnUntouchedFormWritesNothing(t *testing.T) {
	p := newSettingsPaneForTest(t, newFakeSettings())
	paintInto(t, p, "", nil)
	set, unset, problem := p.changes()
	if problem != "" {
		t.Fatalf("unexpected problem: %s", problem)
	}
	if len(set) != 0 || len(unset) != 0 {
		t.Errorf("an untouched form would write set=%v unset=%v", set, unset)
	}
	p.onSave()
	if got := p.status.Text; got != "nothing changed" {
		t.Errorf("status = %q, want the pane to say so plainly", got)
	}

	// A stored value that matches the default is still "nothing to do", and a change
	// away from it is a change.
	paintInto(t, p, "", map[string]string{"agent.mode": "confirm"})
	if set, _, _ := p.changes(); len(set) != 0 {
		t.Errorf("the stored default was re-sent: %v", set)
	}
	p.rows["agent.mode"].pick.SetSelected("yolo")
	if set, _, _ := p.changes(); set["agent.mode"] != "yolo" {
		t.Errorf("a real change was not picked up: %v", set)
	}
}

func TestSettingsPaneRejectsANumberThatIsNotOne(t *testing.T) {
	p := newSettingsPaneForTest(t, newFakeSettings())
	paintInto(t, p, "", nil)
	p.rows["model.max_tokens"].text.SetText("12k tokens")
	if _, _, problem := p.changes(); problem == "" {
		t.Fatal("a non-numeric value was accepted for a number field")
	}
	// A rejected Save hands the button back: a greyed-out Save after a typo is a pane
	// that will not let you fix the typo.
	p.onSave()
	p.mu.Lock()
	busy := p.busy
	p.mu.Unlock()
	if busy {
		t.Error("a rejected value left Save spinning forever")
	}
}

// TestSecretIsNeverShownAndNeverWiped covers both directions of the one field that
// can do damage: it must not be painted into a widget a screenshot can capture, an
// untouched field must not clear it, and a typed one must replace it.
func TestSecretIsNeverShownAndNeverWiped(t *testing.T) {
	p := newSettingsPaneForTest(t, newFakeSettings())
	// The adapter's contract: a secret arrives as a length, not a value.
	paintInto(t, p, "", map[string]string{"model.api_key": "17"})
	r := p.rows["model.api_key"]
	if r.text.Text != "" {
		t.Errorf("the credential was prefilled: %q", r.text.Text)
	}
	if !strings.Contains(r.text.PlaceHolder, "already set") || !strings.Contains(r.text.PlaceHolder, "17 characters") {
		t.Errorf("placeholder = %q, want it to say a key is set and how long", r.text.PlaceHolder)
	}
	if !r.canRevert {
		t.Error("no way to forget a credential that is set")
	}
	if set, unset, _ := p.changes(); len(set) != 0 || len(unset) != 0 {
		t.Errorf("an untouched secret field would write %v / forget %v", set, unset)
	}

	r.text.SetText("sk-replacement")
	set, unset, _ := p.changes()
	if set["model.api_key"] != "sk-replacement" || len(unset) != 0 {
		t.Errorf("typed replacement: set=%v unset=%v", set, unset)
	}

	// Revert is how it goes away -- clearing the box must not, because the box was
	// already empty and a blank field means "keep what is stored" for a secret.
	p.onRevert("model.api_key")
	if _, unset, _ := p.changes(); len(unset) != 1 || unset[0] != "model.api_key" {
		t.Errorf("revert did not queue the credential for forgetting: %v", unset)
	}
}

// TestScopeSwitchIsNotOverwrittenByAnEarlierRead is the pane's race: a slow read for
// Global must not land on a form the human has since pointed at a project. Getting
// this wrong puts one scope's values into a form labelled another, and the next Save
// is then exact, intentional and wrong.
func TestScopeSwitchIsNotOverwrittenByAnEarlierRead(t *testing.T) {
	store := newFakeSettings()
	store.global = map[string]string{"model.model_name": "global/model"}
	store.project["/a"] = map[string]string{"model.model_name": "project/model"}
	p := newSettingsPaneForTest(t, store)

	paintInto(t, p, "", store.global)
	// A later scope's paint wins regardless of the order the reads were issued.
	paintInto(t, p, "/a", store.project["/a"])
	if got := p.rows["model.model_name"].text.Text; got != "project/model" {
		t.Errorf("form shows %q, want the newest scope's value", got)
	}
	// A stale token -- the reply to the read we abandoned -- paints nothing.
	stale := p.currentToken() - 1
	p.paint(stale, map[string]string{"model.model_name": "ghost/from/global"})
	if got := p.rows["model.model_name"].text.Text; got != "project/model" {
		t.Errorf("a superseded read repainted the form: %q", got)
	}
}

func TestSettingsPaneWritesToTheScopeItShows(t *testing.T) {
	store := newFakeSettings()
	p := newSettingsPaneForTest(t, store)
	paintInto(t, p, "/checkout/a", nil)
	p.rows["agent.mode"].pick.SetSelected("yolo")
	p.onSave()
	waitForSaves(t, store, 1)
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.saves) != 1 || store.saves[0].project != "/checkout/a" {
		t.Fatalf("saves = %+v, want one write scoped to the project", store.saves)
	}
	if store.saves[0].set["agent.mode"] != "yolo" {
		t.Errorf("saved %v", store.saves[0].set)
	}
}

// paintInto loads a scope and lets the resulting read land, synchronously.
func paintInto(t *testing.T, p *settingsPane, project string, values map[string]string) {
	t.Helper()
	p.mu.Lock()
	p.project = project
	p.token++
	want := p.token
	p.mu.Unlock()
	p.paint(want, values)
}

func (p *settingsPane) currentToken() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.token
}

func waitForSaves(t *testing.T, f *fakeSettings, want int) {
	t.Helper()
	for i := 0; i < 100; i++ {
		f.mu.Lock()
		n := len(f.saves)
		f.mu.Unlock()
		if n >= want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("the store saw %d saves, want %d", 0, want)
}

// TestResumedSessionShowsItsFooterAtOpen is the user-visible claim, checked at the
// surface it was reported on: a tab opened on a stored conversation draws its totals
// immediately, not after the first message. prepareTranscript ends by refreshing the
// status line, which is how a seeded snapshot reaches the screen without any GUI
// change -- the gap was data, not painting.
func TestResumedSessionShowsItsFooterAtOpen(t *testing.T) {
	c := newConfig("confirm")
	// The context window comes from the session's own resolved config in production
	// (discovered from the server, else the shipped value), and the footer only
	// prints ctx against a window -- so the fixture supplies one rather than
	// asserting a field away.
	c.ContextWindow = 1048576
	l := &agent.Loop{Cfg: c, Env: &env.Local{Timeout: 10 * time.Second}, Model: &model.Deterministic{}}
	l.Cost, l.NCalls = 2.5, 9
	l.Resume([]model.Message{
		{"role": "user", "content": "the task"},
		{"role": "assistant", "content": "an answer", "extra": map[string]any{
			"cost_in":     0.4,
			"cost_out":    0.05,
			"model_stats": map[string]any{"prompt_tokens": 50000.0, "completion_tokens": 250.0},
		}},
	})

	p := newGUIForTest(t, c, l)
	p.setTask("T")
	p.do(func() { p.prepareTranscript() })

	got := p.v.status.Text
	for _, want := range []string{"step 9", "$2.50", "in: 50000 out: 250", "ctx 50k"} {
		if !strings.Contains(got, want) {
			t.Errorf("footer at open = %q, missing %q", got, want)
		}
	}
	if strings.Contains(got, "step 0") {
		t.Errorf("the footer still reads an unseeded run: %q", got)
	}
}

// measuredControl reports the geometry of the widget a row put on screen. It reads
// the control itself rather than its wrapper, because a wrapper container is not
// something the layout moves -- and the complaint was about where the control sits and
// how wide it is, which is the widget's own geometry.
func measuredControl(r *settingsRow) (fyne.Position, fyne.Size, bool) {
	// Everything Fyne puts on a canvas answers for its own geometry, so the test
	// asks for that rather than enumerating widget types -- a new kind in the form
	// would otherwise silently measure as a zero size and pass.
	g, ok := r.control().(interface {
		Position() fyne.Position
		Size() fyne.Size
	})
	if !ok {
		return fyne.Position{}, fyne.Size{}, false
	}
	return g.Position(), g.Size(), true
}

// The layout, measured rather than admired. The first cut placed every row with a
// left block and a right block and an empty centre, which on a wide tab reads as two
// columns of text with a canyon down the middle -- labels squeezed to their minimum
// width and wrapping to three lines, controls pushed against the trailing edge. None
// of that is visible to a test that only asserts values, and none of it is fixable by
// eyeballing a headless suite, so the geometry is asserted directly: controls get the
// space, labels get one line, and the columns line up.
func TestSettingsPaneLayoutGivesTheControlsTheSpace(t *testing.T) {
	const paneWidth = 900
	p := newSettingsPaneForTest(t, newFakeSettings())
	paintInto(t, p, "", map[string]string{
		"model.model_name": "beamster/qwen",
		"agent.mode":       "yolo",
	})

	w := test.NewWindow(p.root)
	t.Cleanup(w.Close)
	w.Resize(fyne.NewSize(paneWidth, 700))
	p.root.Resize(fyne.NewSize(paneWidth, 700))

	// The control column: every row's widget starts at the same x, and the entry
	// stretches across most of the pane rather than sitting at one edge.
	var controlX []float32
	entries := 0
	for _, r := range p.ordered {
		pos, size, ok := measuredControl(r)
		if !ok {
			t.Errorf("%s: its control reports no geometry", r.field.Key)
			continue
		}
		if size.Width <= 0 {
			t.Errorf("%s: control has no width -- it was never laid out", r.field.Key)
			continue
		}
		if pos.X <= 0 {
			// The control is at x=0 of something, which for a row with a label
			// column means it is not in that row's coordinate space at all: it is
			// nested inside a wrapper the layout left at its own minimum, sitting
			// wherever that wrapper ended up. That is the reported bug in one
			// number -- controls huddled at one edge with the pane's width unused
			// beside them.
			t.Errorf("%s: control sits at x=0 rather than after the label column; it is wrapped in a container the row does not size (w=%.0f)",
				r.field.Key, size.Width)
			continue
		}
		controlX = append(controlX, pos.X)
		if r.field.Kind == SettingText || r.field.Kind == SettingSecret || r.field.Kind == SettingNumber {
			entries++
			// Half the pane, minimum. Below that the layout is leaving the room
			// somewhere else -- which is the complaint, in numeric form.
			if size.Width < paneWidth*0.4 {
				t.Errorf("%s: entry is only %.0fpx of a %dpx pane", r.field.Key, size.Width, paneWidth)
			}
			if pos.X > paneWidth*0.4 {
				t.Errorf("%s: entry starts %.0fpx in, so the label column is eating the form", r.field.Key, pos.X)
			}
		}
		// A label that wraps is a label whose column is too narrow -- and a label
		// with no height is a label that renders nothing, which an upper-bound-only
		// check would happily accept. Both ends are asserted, because the pane can
		// fail either way and only one of them shows up as a test failure.
		want := r.name.MinSize().Height
		if h := r.name.Size().Height; h > want+1 {
			t.Errorf("%s: label wrapped (%.0fpx tall, one line is %.0f)", r.field.Key, h, want)
		} else if h < want-1 {
			t.Errorf("%s: label is %.0fpx tall against the %.0fpx it asked for -- it will draw clipped or not at all",
				r.field.Key, h, want)
		}
		// The hint, when there is one, also has to reach the canvas: it moved out of
		// the label column onto a full-width line of its own, and a zero-height
		// sibling is a hint nobody reads.
		if r.hint != nil {
			if h := r.hint.Size().Height; h <= 0 {
				t.Errorf("%s: hint was not laid out at all", r.field.Key)
			} else if w := r.hint.Size().Width; w < paneWidth*0.4 {
				t.Errorf("%s: hint is %.0fpx wide, so it is not on a full-width line", r.field.Key, w)
			}
		}
	}
	if entries < 3 {
		t.Fatalf("expected several text-like rows to measure, found %d", entries)
	}
	for _, x := range controlX[1:] {
		if x < controlX[0]-1 || x > controlX[0]+1 {
			t.Errorf("control column does not line up: %.0f vs %.0f", x, controlX[0])
			break
		}
	}

	// The label column is a real column: exactly as wide as the widest label plus
	// slack, so the controls start one tab stop in rather than at the far edge.
	widest := float32(0)
	for _, r := range p.ordered {
		if w := r.name.MinSize().Width; w > widest {
			widest = w
		}
	}
	if p.labelWidth < widest {
		t.Errorf("label column %.0fpx is narrower than the widest label %.0fpx", p.labelWidth, widest)
	}
	if p.labelWidth > paneWidth*0.5 {
		t.Errorf("label column %.0fpx is more than half the pane", p.labelWidth)
	}

	// And the scope and path controls are laid out too, not stranded at opposite
	// edges of an empty row.
	if scopeX := p.scope.Position().X; scopeX <= 0 {
		t.Errorf("scope picker was not placed (x=%v)", scopeX)
	}
	if p.path.Size().Width < paneWidth*0.4 {
		t.Errorf("the project path box is %.0fpx wide on a %dpx pane -- a path is the one thing that needs room",
			p.path.Size().Width, paneWidth)
	}
}
