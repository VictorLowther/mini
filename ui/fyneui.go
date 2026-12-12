package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/model"
)

// GUIOptions wires the desktop UI to a configured loop. App is the injection
// point for the headless test app; nil means the real one.
type GUIOptions struct {
	Cfg        *agent.Config
	Loop       *agent.Loop
	Model      *model.Sushi
	ConfigName string
	// LogWriter is muted for the duration of Run: the window owns the screen,
	// and a stray log write to the launching terminal is noise nobody reads.
	LogWriter *LogTarget
	App       fyne.App
	// Settings carries the state that survives a quit - the thinking toggle
	// and the window's size - and is read once, at construction. nil is a
	// valid value (a GUI with no store opens collapsed at the default size).
	Settings Settings
	// TabLabel names this session's tab when the caller has a better name than the
	// model: a spawned subagent is known by the name its parent gave it.
	TabLabel string
	// ParentID is the session that opened this one, empty at the top. The Agents
	// tree needs it: a child belongs to its top-level session's tree whichever
	// transcript is in front.
	ParentID string
	// Kind is the host session kind. A "subagent" attaches without a tab and is
	// shown or hidden from the Agents tree.
	Kind string
	// Dir is the working directory this session runs in. It is what tells two
	// top-level tabs apart, and what the strip's "+" opens a new session beside.
	Dir string
	// StartDir is the directory mini was launched in, which a window with no
	// session uses to suggest where a first one should run. Dir is per-session and
	// answers "where is this conversation"; this answers "where did the human just
	// be", and only the second question is still open when the strip is empty.
	StartDir string
	// Closer ends this session - its turn, its jobs, its children - and blocks
	// through the unwind, so its caller runs it off the canvas thread. nil means
	// the window has no way to stop what it is showing, and closing the tab then
	// only takes the tab away.
	Closer func() error
	// JobEnd stops one run the registry still tracks - a handed-off command or a
	// subagent - and waits for the unwind, so its caller keeps it off the canvas
	// thread. nil means the window has no way to end a job, and running job cards
	// then carry no control at all rather than one that lies.
	JobEnd func(id string) error
	// Exporter writes one session's trajectory out of the store and returns the
	// path it wrote - the only way a trajectory file appears, since running a
	// session saves nothing but the store. nil means this window has nowhere to
	// export through, and export then says so instead of writing something nobody
	// asked for to a path nobody chose.
	Exporter func(id, path string) (string, error)
	// SessionID is the sessions row this run writes, shown in the transcript
	// header, used by /export, and the key the window records tab state against.
	// It arrives through GUIOptions rather than by a SetSessionID call after
	// construction because sessionGUI builds every session in the process - the
	// first one, a spawned child, a sibling from the "+", a reopened one - and an
	// identity only the CLI's first path remembers is an identity the other three
	// quietly lack: their headers said nothing, /export answered that there was no
	// id to export, and a restore could not have written their positions at all.
	SessionID string
	// Display records which sessions this window is showing, so the next one can
	// put them back. nil means nobody is remembering, which is correct for a
	// window with no store behind it and for every test that does not care.
	Display Displayed
	// Resume carries the turns this session continues from, and ResumeNote the
	// line naming where they came from. They belong to the options for the same
	// reason SessionID does: sessionGUI assembles every session in the process -
	// the first one, a spawned child, a sibling from the "+", a reopened one, a
	// restored one - and a transcript only the CLI's first path could supply is a
	// transcript every other tab quietly lacks. host loads the stored turns into
	// the loop for all of them, so a reopened tab had the whole conversation
	// behind it and a header over an empty window in front: that is the resume
	// that "lost" the conversation. GUI.Resume stays for a caller building the
	// front end by hand, which is what --print does.
	Resume     []model.Message
	ResumeNote string
	// Restorer assembles everything one chosen session is worth: itself, and the
	// subagent tabs that were open beside it when a window was showing it. It is
	// the picker's whole purpose, and it answers with a set rather than one
	// GUIOptions because restoring a conversation and leaving its helpers out is
	// half a restore. Like Opener it blocks - the session row's claim and a
	// context-window lookup per session - so the window calls it from a goroutine
	// and posts what comes back.
	Restorer func(id string) ([]GUIOptions, error)
	// Agents lists every subagent row spawned under one parent, newest first,
	// from the sessions table. It is the Agents pane's source of truth: a
	// finished helper is still part of its parent's history, whether or not a
	// GUI is attached to it now. nil means no store, so only live sessions can
	// be listed.
	Agents func(parentID string) []AgentSummary
	// Candidates lists the sessions that could be reopened - top-level
	// conversations, newest activity first - for the picker to filter and check.
	// It runs off the canvas thread for the same reason. It is also what the
	// collection pane lists: the same rows, the same columns, a different verb.
	Candidates func() []SessionSummary
	// Setup writes a provider the wizard validated - the endpoint, the optional
	// credential and the model that answered a test prompt - to wherever provider
	// configuration lives, and returns what the file had to say about it. The pane
	// never touches a config file itself: asking and having are different jobs, and
	// this one belongs to whoever owns the file. nil means there is nowhere to save,
	// and the pane says so rather than collecting answers it cannot keep.
	Setup func(SetupProvider) error
	// SetupCurrent is what mini would run with as things stand, which is what the
	// wizard pre-fills: the common first answer to "set your endpoint" is "the one
	// you already guessed".
	SetupCurrent SetupProvider
	// SettingsEdits is the settings pane's seam: read and write one scope, and list
	// the projects worth offering. It belongs to the window rather than to a session
	// because configuration is not per-conversation -- and it is an interface rather
	// than a store so the package keeps not importing session, which is what lets a
	// window (and this pane's tests) be built against a map.
	SettingsEdits SettingsStore
	// SettingsSections is the form: which keys are editable, with what labels, in
	// what order. The caller builds it from the shipped defaults so the pane and the
	// file cannot disagree about which settings exist.
	SettingsSections []SettingsSection
	// ResolveProject turns a directory the human typed into the project string
	// sessions record. Only the caller owns that rule, and guessing it here would
	// let the pane write settings under a name no session will ever ask for.
	ResolveProject func(path string) string
	// Deleter removes the sessions behind the ids it is given, each with its
	// subagents, their transcripts and their result files, and answers per id so a
	// batch of refusals reads as N decisions rather than one abort. It is the
	// collection pane's whole purpose, it is irreversible, and it blocks on the
	// database and the filesystem - so the window calls it from a goroutine and
	// never on the canvas. nil means this window cannot delete, and the pane says
	// so instead of offering a button that would fail.
	Deleter func(ids []string) map[string]error
	// Opener assembles a session for another working directory. It belongs to the
	// window rather than to the session that carried it first: opening a session
	// writes to the session store and asks the server for its context window, so
	// the caller must run it off the canvas thread and post what comes back.
	Opener func(dir string) (GUIOptions, error)
	// Jobs reads the registry for the cards of calls that handed off, so the
	// window can keep them live until the job ends. nil leaves the cards
	// truthful but static.
	Jobs JobReader
	// Post delivers a closure to the thread that owns the canvas. Production
	// leaves it nil and gets fyne.Do; a test replaces it because the software
	// driver runs fyne.Do on whichever goroutine called it (test/driver.go:53),
	// while this package defers work from time.AfterFunc callbacks. It is
	// installed here rather than assigned afterwards because building the window
	// already schedules a deferred recompute, and that callback reads the field -
	// which made the assignment itself a data race.
	Post func(fn func())
}

// GUI is ONE session's Fyne front end: the interactive face of mini for one
// agent.Loop, and the owner of that session's transcript, input, question and
// streaming state. The window it is drawn in belongs to a shell, which holds the
// canvas, the tab strip, the menu bar and the single event loop, and may host any
// number of these - one per top-level session and one per subagent (decision 15).
//
// It is both the UI the agent talks to and the state behind it: the agent runs in
// a goroutine and every callback reaches the screen through shell.post, so all
// widget access happens on the toolkit goroutine. State shared with the agent
// goroutine is guarded by one mutex - this session's.
//
// The transcript model is ui/blocks.go: same blocks, same questions, same answer
// semantics, same notes. Only the key names in the "how to leave" notes speak
// desktop (esc for ctrl-c).
type GUI struct {
	// sh is the window this session is drawn in.
	sh *shell
	// item is this session's tab in sh.tabs; the strip has no way to reorder, so
	// the shell keeps sessions and items in the same order (consequence 3).
	item *container.TabItem
	// tabLabel is the session's own name for its tab, when its caller has a better
	// one than the model: a subagent is known by the name its parent gave it.
	tabLabel string
	// parentID and kind are this session's place in the Agents tree.
	parentID string
	kind     string
	// shown is whether this session has a tab in the strip. A subagent starts
	// without one; the tree attaches or detaches only the tab, never the run.
	shown bool
	// needsAttention marks a tab holding a prompt nobody has answered, which the
	// label says with a leading marker because a tab is the only surface a
	// background session has.
	needsAttention bool
	// dir, closer and jobEnd come from GUIOptions: where this session runs, how to
	// stop it, and how to stop one of its runs without stopping the session.
	dir    string
	closer func() error
	jobEnd func(id string) error
	// closeArmed is when × last refused to close a working session; a second press
	// inside the window closes it (see shell.closeTab).
	closeArmed time.Time
	v          *guiView

	cfg        *agent.Config
	loop       *agent.Loop
	modelName  string
	baseURL    string
	configName string
	// contextNote is the resolved context window and its source, from the
	// model client (see model.Sushi.DiscoverContextWindow).
	contextNote string

	// jobs backs the live cards for calls that handed off. See GUIOptions.Jobs.
	jobs JobReader
	// asks serializes prompts so exactly one question is on screen at a time *in
	// this session*. Per-session is the point: one queue for the window would
	// make an unrelated repository's confirmation wait behind the session the
	// human is not even looking at (decision 15). See askQueue and §9.4.
	asks askQueue

	mu       sync.Mutex
	pending  chan Answer
	lastQ    Question
	stream   streamState
	runInfo  map[string]any
	runError error
	runDone  chan struct{}
	// cancelRun stops this session's run (quit, esc).
	cancelRun context.CancelFunc
	// liveCount is how many runs the registry said were burning when liveCountAt
	// says it was asked, and it is what the paint path reads. See liveJobs.
	liveCount   int
	liveCountAt time.Time
	// liveCards is the registry's whole set as the same off-canvas read left it,
	// for the rail. It is carried beside the count because the two must agree - a
	// footer saying "2 jobs" over a rail listing one is the two-renderers bug in
	// miniature. liveCardsRead says a read actually came back, which is how the
	// rail tells "nothing is running" from "I cannot ask".
	liveCards     []JobCard
	liveCardsRead bool
	// resume/replay into the transcript at startup (see GUI.Resume);
	// sessionID is the sessions row this run writes, shown in the header.
	resume     []model.Message
	resumeNote string
	// transcriptPrepared keeps the resume replay to one copy. A restored
	// historical tab paints it when it opens, and a later run on the same tab
	// must not paint the same history a second time.
	transcriptPrepared bool
	sessionID          string
}

// post delivers a closure to the thread that owns the canvas, and it is the only
// way anything here may reach the view: the deferred passes are scheduled from
// time.AfterFunc callbacks, which run on the Go timer goroutine, and from the run
// goroutine. Production is fyne.Do; tests inject a queue drained by the test
// goroutine, because the software driver runs Do inline on the calling goroutine
// and would otherwise let a timer mutate view state beside the canvas pass that is
// measuring it. A method rather than a field so that every existing call site
// stays valid while the function itself belongs to the window.
func (g *GUI) post(fn func()) { g.sh.post(fn) }

// NewGUI builds a session's front end and, when the options carry no window yet,
// the window around it. Cfg and Model fields may be zero on the startup-error
// path; the GUI must still be able to show a message.
func NewGUI(o GUIOptions) *GUI {
	sh := newShell(o)
	// The window's first session is attached on the spot: NewGUI runs on the main
	// goroutine before app.Run, where touching widgets is already legal.
	return sh.attach(newSession(sh, o))
}

// OpenSession adds one more session to this window: the whole of what a second
// repository or a spawned subagent needs is a GUIOptions. Safe from any
// goroutine, which is what lets `host` call it from a spawn - the state and the
// loop bindings are made here, synchronously, and only the widgets are posted to
// the canvas thread. So the child is attendable the moment its loop can run, and
// its tab appears as soon as the window gets a turn.
func (g *GUI) OpenSession(o GUIOptions) (*GUI, error) { return g.sh.openSession(o) }

// ----------------------------------------------------------------- window --

// Window is a mini desktop window seen from outside: the handle needed to open the
// first session in it, and the thing to block on. A *GUI is one session's front end;
// a Window owns the shell the front ends live in, and may hold none at all.
//
// It exists because a GUI-first start should not have to invent a conversation to
// have somewhere to put one. `NewGUI` is the older shape - build the window around
// the session the CLI already opened - and stays that way; `NewWindow` is the one
// that answers "the human will say what they want next".
type Window struct{ sh *shell }

// NewWindow builds the window with no session in it.
//
// Opening `mini` with no task and no session named used to create a session in
// whichever directory happened to be current before the human had asked for one: a
// row written to the store, that row claimed away from any other window, a context
// window fetched from the server, and a run waiting for a task. None of that is what
// "I typed mini" means. The window is complete without a session - the strip, the
// menu bar, the sticky size and the event loop all belong to the shell - so this
// builds exactly that, and the first tab arrives from the human: from the new-session
// pane, from the restore, or from a wizard step.
func NewWindow(o GUIOptions) *Window { return &Window{sh: newShell(o)} }

// OpenSession gives a session a tab in this window. Any goroutine; see
// GUI.OpenSession for what is made synchronously and what is posted.
func (w *Window) OpenSession(o GUIOptions) (*GUI, error) { return w.sh.openSession(o) }

// StartRestored and ReportRestoreFailure are the restore's two window-level
// messages, and they belong to the shell rather than to a tab: the first finds the
// tab by id instead of being called on it, and the second has to say who failed even
// when the thing missing is a tab to say it in.
func (w *Window) StartRestored(id string)                      { w.sh.startRestored(id) }
func (w *Window) ReportRestoreFailure(label string, err error) { w.sh.reportRestoreFailure(label, err) }

// SessionsOpen is how many conversations this window is holding, which is how a
// caller decides whether the window arrived on a pane or on a restored tab.
func (w *Window) SessionsOpen() int { return w.sh.liveSessions() }

// ShowNewSession puts the new-session pane in front of the human: the same form the
// strip's "+" opens, arrived at by the window rather than by a click. Posted, because
// the CLI calls it from the goroutine that is doing the restore, and a pane is
// widget work.
func (w *Window) ShowNewSession() { w.sh.post(w.sh.newSessionPane) }

// ShowSetup puts the first-run provider wizard in front of the human, posted for the
// same reason. It is what a bare `mini` opens when the config cannot yet say what
// model to run: the terminal wizard used to print its questions to the launching
// terminal and return, which on a desktop is a program asking questions in a window
// nobody is looking at.
func (w *Window) ShowSetup() { w.sh.post(w.sh.openSetup) }

// Run shows the window and blocks in the toolkit's event loop until the human leaves
// it. No task is driven and no session is required: with the window empty, the next
// move is the human's, and the panes are how they make it.
func (w *Window) Run(ctx context.Context) { w.sh.runEmpty(ctx) }

func (sh *shell) openSession(o GUIOptions) (*GUI, error) {
	g := newSession(sh, o)
	if err := g.InstallHooks(); err != nil {
		return nil, err
	}
	sh.post(func() { sh.attach(g) })
	return g, nil
}

// newSession is a session's front end without any widgets: the state, and the two
// bindings that must exist before its loop runs anywhere - the streaming handler
// and, for a caller that opens a session through OpenSession, nothing else is
// needed to be attendable. A subagent's tab is added later by the Agents tree.
func newSession(sh *shell, o GUIOptions) *GUI {
	cfg := o.Cfg
	if cfg == nil {
		cfg = &agent.Config{}
	}
	g := &GUI{
		sh:         sh,
		cfg:        cfg,
		loop:       o.Loop,
		configName: o.ConfigName,
		jobs:       o.Jobs,
		tabLabel:   o.TabLabel,
		parentID:   o.ParentID,
		kind:       o.Kind,
		sessionID:  o.SessionID,
		resume:     o.Resume,
		resumeNote: o.ResumeNote,
		dir:        o.Dir,
		closer:     o.Closer,
		jobEnd:     o.JobEnd,
		runDone:    make(chan struct{}),
	}
	if o.Model != nil {
		g.modelName = o.Model.Model
		g.baseURL = o.Model.BaseURL
		// The header states the window only once discovery has settled it:
		// "window unknown" in a transcript line nobody asked about is noise,
		// and by the time a run exists the CLI has already resolved one way or
		// the other (model.DiscoverContextWindow).
		if o.Model.ContextWindow > 0 {
			g.contextNote = o.Model.ContextWindowNote()
		}
	}
	if o.Loop != nil {
		o.Loop.Handler = &model.Handler{Content: g.Content, Reasoning: g.Reasoning}
	}
	// A stalled window with no explanation is indistinguishable from a crash, so the
	// retry schedule goes into the transcript - and it is installed here, beside the
	// streaming handler, for the reason SessionID is: the CLI used to wire it onto
	// the one model client it had built, which was the first session's. Every other
	// tab - a sibling, a reopened one, the first session of a window that started
	// empty - had a client whose retries nobody was told about.
	if o.Model != nil {
		o.Model.OnRetry = g.RetryNotice
		o.Model.OnPrefill = g.PrefillNotice
	}
	return g
}

// attach builds the session's view and its tab. Call on the toolkit goroutine.
func (sh *shell) attach(g *GUI) *GUI {
	g.v = newGUIView(g, sh.window)
	g.item = container.NewTabItem(g.label(), g.v.root())
	// One remembered input height applied to every session, because it is a
	// preference about how the human likes to type rather than a property of a
	// conversation: opening a second tab should not reset the input they sized.
	if ratio, chosen := loadRatio(sh.settings, settingInputOffset); chosen {
		g.v.applyInputOffset(ratio)
	}
	// The rail has to be right on the first frame, not after the first tick. Its
	// map and skills sections read the loop straight out of memory, so one refresh
	// fills them; its job section reads the published list, which a resumed session
	// has not filled yet, so it needs the read the tick would otherwise do. Without
	// this a reopened window opened showing an empty rail that corrected itself a
	// second later, which reads as the rail having failed to load.
	var agentRoot string
	if root := sh.rootOf(g); root != nil {
		agentRoot = root.sessionID
	}
	go func() {
		sh.refreshAgents(agentRoot)
		sh.post(func() {
			if sh.rail != nil {
				sh.rail.refresh()
				sh.rail.agentsTree.Refresh()
			}
		})
	}()
	g.refreshLiveJobsSoon()
	sh.sessions = append(sh.sessions, g)
	// A subagent is a session without a tab until the human asks for its
	// transcript in the Agents tree. It still has a view and a tab item, so
	// showing it later is only a membership change, never a new session.
	if g.kind == "subagent" {
		g.shown = false
	} else {
		sh.tabs.Append(g.item)
		g.shown = true
	}
	// The window may have gone from "no sessions at all" to having one without a
	// selection change - appending does not select - and Session ▸ Skills is built
	// from whoever is in front. Cheap when nothing moved: see shell.refreshMenus.
	sh.refreshMenus()
	// The strip changed, so the store's memory of the strip is stale. Attach is
	// also the first moment a restored or reopened session has a position that
	// means anything.
	sh.recordDisplayed()
	return g
}

// InstallHooks makes this session's front end the one its loop asks: the
// confirmation gate, the submit prompt, the message announcements. A method
// rather than a line of construction because its two callers fail differently -
// the CLI reports a bad whitelist and exits, a spawn refuses to run a child nobody
// can answer (decision 13) - and in both cases it must land before the loop runs.
func (g *GUI) InstallHooks() error {
	if g.loop == nil {
		return nil
	}
	h, err := New(g, g.cfg, g.loop)
	if err != nil {
		return err
	}
	g.loop.Hooks = h
	return nil
}

// maxTabLabel is how much of a session's name the strip is allowed to show.
//
// A tab is a fixed-width control in a row that has to hold every session in the
// window, and DocTabs pushes anything past the window's width into an overflow
// menu - so one wide tab hides its neighbours entirely. The names arriving here
// are far wider than that: a resumed session's name is its stored title, which
// is the first line of whatever the human typed at the start, capped at 200
// runes (session.cappedFirstLine). Twenty is enough to tell a checkout, a model
// or a task apart at a glance and narrow enough to keep a strip of several usable.
const maxTabLabel = 20

// clipLabel fits a name into maxTabLabel runes, marking the cut with an ellipsis
// so a shortened tab reads as shortened rather than as a mysteriously terse name.
//
// It counts runes and not bytes on purpose: these strings are user text - an
// initial prompt, a model-chosen subagent name - and slicing a multi-byte
// character in half puts mojibake in the one place the human looks to tell
// sessions apart. Whitespace is folded to single spaces first, because a tab
// button does not wrap and a newline in a name would render as a control glyph.
func clipLabel(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > maxTabLabel {
		// Trim before the mark so the ellipsis ends the last real word instead
		// of hanging off a space, which at this width is a visible gap.
		return strings.TrimRight(string(r[:maxTabLabel-1]), " ") + "…"
	}
	return text
}

// label is the tab's title: what actually tells two tabs apart. A top-level
// session names its model until the host hands over a working directory and a
// name (§5.15, and increment 3 is what makes a second top-level tab possible);
// a subagent is named by the spawner, and that name is the only thing the human
// has to go on.
//
// The name is clipped to maxTabLabel; the decorations that say *what kind of
// state* the tab is in - the attention marker, the hold, the work in flight - are
// added outside that budget, because they are two runes each and dropping a
// session's pending prompt to make room for a letter of its task would trade a
// cosmetic problem for a real one.
func (g *GUI) label() string {
	text := g.name()
	if g.needsAttention {
		// The strip's labels are text only - TabItem has no slot for a widget and
		// its jump menu cannot carry an icon - so attention has to be a character
		// (decision 15, consequence 2).
		text = "⚠ " + text
	}
	return text
}

// name is the session's name without the tab's transient decorations. The
// Agents tree uses it: a prompt arriving changes a tab's label but must not
// redraw the tree the human is reading.
func (g *GUI) name() string {
	// Clipped as each candidate is read rather than once at the end, so that a
	// name which is only whitespace falls through to the next candidate instead
	// of becoming a tab with no text at all: clipLabel folds it away, and an
	// unnamed tab says nothing about the session behind it.
	text := clipLabel(g.tabLabel)
	if text == "" {
		// The repository is what tells two top-level tabs apart; the model is
		// already in the transcript header and the footer, and a strip that
		// repeats it tells nobody which window is which checkout.
		if base := filepath.Base(g.dir); base != "" && base != "." && base != string(filepath.Separator) {
			text = clipLabel(base)
		} else {
			text = clipLabel(g.modelName)
		}
	}
	if text == "" {
		text = "session"
	}
	return text
}

// StartRestored gives the tab holding that session id the run its tab exists to
// show. See shell.startRestored for the ordering it is posted for.
func (g *GUI) StartRestored(id string) { g.sh.startRestored(id) }

// ReportRestoreFailure says out loud, in the transcript the human is looking at,
// that a session did not come back. See shell.reportRestoreFailure.
func (g *GUI) ReportRestoreFailure(label string, err error) { g.sh.reportRestoreFailure(label, err) }

// statusLabel is what the tab carries right now: the name, plus how much work this
// session has handed off and cannot finish without a while. Decision 15 kept the
// roster's one real virtue - seeing every session's state at once - by moving it
// into the labels, and a subagent running a twenty-minute job with nothing on
// screen to say so is indistinguishable from one that has gone quiet.
func (g *GUI) statusLabel(liveJobs int) string {
	text := g.label()
	if g.paused() {
		text = "⏸ " + text
	}
	if liveJobs > 0 {
		text += fmt.Sprintf(" \u00b7 %d %s", liveJobs, map[bool]string{true: "job", false: "jobs"}[liveJobs == 1])
	}
	return text
}

// setAttention raises or drops the tab's "somebody is waiting here" marker. It
// runs on the toolkit goroutine, like everything that touches the strip; before a
// session's tab exists (OpenSession posts the attach) it only records the state,
// which attach then renders with the tab itself.
func (g *GUI) setAttention(on bool) {
	if g.needsAttention == on {
		return
	}
	g.needsAttention = on
	if g.v == nil {
		return // no tab yet: attach renders the label with the marker already on it
	}
	g.refreshLabel(g.liveJobs())
}

// Interactive reports whether a human is on the other end. A GUI exists because a
// human opened a window, so the answer is always yes - and it is per session: the
// limits a session may cross are the ones its own tab can be asked about.
func (g *GUI) Interactive() bool { return true }

// Run shows the window, drives this session's loop and blocks in the toolkit event
// loop until the user quits. It must be called on the main goroutine: Fyne's driver
// owns it from app.Run on. The window's event loop is the shell's; this is the
// entry point for the session the CLI handed the task to.
func (g *GUI) Run(ctx context.Context, task string) (map[string]any, error) {
	return g.sh.run(g, ctx, task)
}

// cancelRunTurn stops this session's run in flight, leaving every other session in
// the window alone. Quit calls it for each of them.
func (g *GUI) cancelRunTurn() {
	g.mu.Lock()
	cancel := g.cancelRun
	g.mu.Unlock()
	if g.loopRunning() && cancel != nil {
		cancel()
	}
}

// abandonRun releases a session's run context because its tab is gone. It is not
// cancelRunTurn: that is the human's "stop this turn" and refuses when nothing is
// stepping, which is precisely when a closed tab is still parked - waiting for a
// task, or for an answer nobody will type now. Left parked it holds the session's
// ask-queue slot and its goroutine until the process ends.
func (g *GUI) abandonRun() {
	g.mu.Lock()
	cancel := g.cancelRun
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ShowError presents a setup failure inside the window - the only surface the
// user gets after startup - and runs until the window is closed. It returns
// the exit code.
func (g *GUI) ShowError(err error) int {
	g.v.noteLocal("mini-go " + agent.Version)
	g.v.appendBlock(block{kind: "error", text: "mini: " + err.Error()})
	// No session exists at this point, so the only way out is the window's own:
	// naming a menu item that cannot act would send the reader looking for it.
	g.v.appendBlock(block{kind: "note", text: "close the window or press " + quitKeyName() + " to leave"})
	g.v.start()
	g.sh.app.Run()
	return 1
}

// prepareTranscript fills the header, the resume replay and the resume note.
// Call on the toolkit goroutine: run does it before app.Run, where widget access
// is already safe and a post would only queue onto a loop nothing runs yet, and
// startSession posts it for a session opened while the loop does.
func (g *GUI) prepareTranscript() {
	if g.transcriptPrepared {
		return
	}
	g.transcriptPrepared = true
	g.v.noteLocal(sessionHeaderLine(g.modelName, g.baseURL, g.configName, g.sessionID, g.contextNote))
	for _, msg := range g.resume {
		// So is the previous run's ending. An exit row is a boundary between
		// runs, not a turn in the conversation, and a session resumed twice
		// carries one per ending - the last of them routinely being the
		// cancellation this window caused. The human is about to write a new
		// ending, and the store keeps the old one for `mini sessions` and for
		// export regardless of what this draws.
		if role, _ := msg["role"].(string); role == "exit" {
			continue
		}
		if b, ok := g.blockFor(msg); ok {
			g.v.appendBlock(b)
		}
	}
	// What the previous process was still holding has to appear here too. The
	// queue is durable, so these rows are owed by this window now, and a reopened
	// session that showed no waiting cards would claim nobody had said anything -
	// the one thing the transcript is not allowed to do about a human's words.
	// Peeked, never drained: delivery stays the loop's business at a boundary.
	if g.loop != nil {
		for _, msg := range g.loop.QueuedMessages() {
			if b, ok := messageBlock(msg, g.AssistantHeader(), func() {}, g.jobs); ok {
				g.v.appendPending(b)
			}
		}
	}
	if g.resumeNote != "" {
		// Transient: it names the session that was loaded and where it stopped,
		// which is worth one read, and then it is in the way.
		g.v.noteLocalTransient(g.resumeNote)
	}
	g.v.refreshStatus()
}

// drive asks for a task when needed, then runs the loop.
func (g *GUI) drive(ctx context.Context, task string) {
	defer close(g.runDone)
	if task == "" {
		ans, err := g.Ask(ctx, Question{Kind: AskTask, Title: TaskPrompt, Cfg: g.cfg})
		if err != nil {
			g.finish(nil, err)
			return
		}
		task = ans.Text
	}
	// The line just typed is the human moving, whether it opened the session or
	// answered a question the model left standing (ClearHumanFloor).
	g.loop.ClearHumanFloor()
	info, err := g.loop.Run(ctx, task)
	g.finish(info, err)
}

func (g *GUI) finish(info map[string]any, err error) {
	g.mu.Lock()
	g.runInfo, g.runError = info, err
	g.mu.Unlock()
	g.post(func() { g.v.showRunDone() })
}

var _ UI = (*GUI)(nil)

// ---------------------------------------------------------------- streaming --

func (g *GUI) Reasoning(text string) {
	g.mu.Lock()
	g.stream.reasoning.WriteString(text)
	g.mu.Unlock()
	g.post(func() { g.v.streamChunk() })
}

func (g *GUI) Content(text string) {
	g.mu.Lock()
	g.stream.content.WriteString(text)
	g.mu.Unlock()
	g.post(func() { g.v.streamChunk() })
}

// StreamText returns the text streamed so far for the turn in flight.
func (g *GUI) StreamText() (reasoning, content string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stream.reasoning.String(), g.stream.content.String()
}

// Message records a finished message in the transcript.
func (g *GUI) Message(m model.Message) {
	b, ok := g.blockFor(m)
	if !ok {
		return
	}
	// A command that opens a skill changes what Session ▸ Skills should say, and a
	// readout that only updates when you switch tabs is one that lies about the
	// present. The rebuild is skipped unless the loaded set actually moved, so an
	// ordinary tool call costs one comparison.
	if b.kind == "tool" {
		g.post(g.refreshSkillsMenu)
	}
	g.post(func() {
		// A message that has been waiting below the work in flight takes its
		// place in the stream here: the waiting card goes, the delivered one
		// arrives unmarked, at the position the history put it. Removing before
		// committing is what makes this one card rather than two, and it happens
		// even for a row that was never drawn waiting - a resumed session, or a
		// queue that predates the card - so no delivered message can go unshown.
		g.v.takePending(b)
		g.v.commitBlock(b)
	})
}

// blockFor maps one message through the shared messageBlock: live and resumed
// turns take one path.
func (g *GUI) blockFor(m model.Message) (block, bool) {
	return messageBlock(m, g.AssistantHeader(), func() {
		// A row reaching the transcript means the model call that was streaming
		// is over, and the next call must start from an empty buffer rather than
		// appending to this one (ui/blocks.go).
		//
		// The retirement is *posted* rather than done inline, because the chunks
		// of the turn just ending are already in this same queue and each one
		// paints from these buffers. Clearing here could drain them first and
		// leave the live area never created - which loses an interrupted turn's
		// text outright, the very thing the retirement is meant to prevent.
		// Posting puts the clear behind every chunk already promised.
		//
		// It is skipped entirely when nothing had streamed: the row that opens a
		// session is appended immediately before the first call, and a posted clear
		// would run after that call had already written its first chunks into these
		// buffers - so a session's opening turn lost its streaming text, which is
		// what the retirement was never meant to do. Nothing to retire, nothing
		// to post.
		g.mu.Lock()
		retire := g.stream.reasoning.Len() > 0 || g.stream.content.Len() > 0
		g.mu.Unlock()
		if !retire {
			return
		}
		g.post(func() {
			g.mu.Lock()
			g.stream = streamState{}
			g.mu.Unlock()
		})
	}, g.jobs)
}

// Resume queues a stored transcript for replay, with a note naming where it
// came from. Call before Run. A session assembled through GUIOptions already
// carries the same pair in o.Resume, which is how every tab in the window gets
// them rather than only the one the CLI started on.
func (g *GUI) Resume(msgs []model.Message, note string) { g.resume, g.resumeNote = msgs, note }

// SetSessionID labels the transcript header with the session this run writes
// to. Call before Run.
func (g *GUI) SetSessionID(id string) { g.sessionID = id }

// note appends UI-generated text - help, mode changes, retry notices - as one card
// per message, on the canvas thread. Splitting it per line would give a card, and
// its header and bubble, to every line of one message.
func (g *GUI) note(text string) {
	if text = strings.TrimRight(text, "\n"); text == "" {
		return
	}
	g.post(func() { g.v.appendBlock(block{kind: "note", text: text}) })
}

// queueSteering appends a user message to the loop's steering queue. The card is
// drawn by MessageQueued, which the loop calls for every queued message: steering
// and a parent's message to a child are the same kind of thing to the transcript -
// text the model has not been shown yet - and they must not grow two drawings of
// it with two rules to keep alike.
func (g *GUI) queueSteering(text string) {
	if g.loop == nil {
		return
	}
	g.loop.QueueMessage(model.Message{
		"role":    "user",
		"content": text,
		"extra":   map[string]any{"interrupt_type": "UserSteering"},
	})
}

// attachImages is the human-facing half of image input. The bytes go through
// Loop.AttachImages, which uses the same store and limits as `read`; the refs
// ride a user turn marked as the human's own, so a resumed transcript does not
// mistake an attachment for harness scaffolding.
func (g *GUI) attachImages(paths []string) {
	if g.loop == nil || len(paths) == 0 {
		return
	}
	refs, err := g.loop.AttachImages(paths)
	if err != nil {
		g.v.noteLocal(err.Error())
		return
	}
	if len(refs) == 0 {
		g.v.noteLocal("no images found in the dropped or pasted paths")
		return
	}
	g.loop.QueueMessage(model.Message{
		"role":    "user",
		"content": fmt.Sprintf("attached %d image(s)", len(refs)),
		"extra": map[string]any{
			model.UserTypedKey: true,
			"interrupt_type":   model.KindUserNewTask,
			model.MediaRefsKey: refs,
		},
	})
}

// MessageQueued implements the queueObserver half of UI: the loop has taken a
// message it will deliver at the next step boundary, so it joins the waiting
// region below the cards that are actually in flight.
//
// It may be called from any goroutine - this is how a parent's job_send reaches a
// running child - so everything it does is a read under the session's own lock and
// a post, exactly like the streaming methods.
func (g *GUI) MessageQueued(m model.Message) {
	// The stream must NOT be retired here: a message can be queued while a call
	// is mid-generation, and the text in those buffers belongs to the turn still
	// being written. Retirement happens when the row reaches the history.
	b, ok := messageBlock(m, g.AssistantHeader(), func() {}, g.jobs)
	if !ok {
		return
	}
	g.post(func() {
		g.v.appendPending(b)
		// The queue row may have just retired a human floor - a typed line is the
		// human moving - so the map section is stale the moment this lands. Cheap
		// when it is not: refresh compares before rebuilding, and a message queued
		// on a background tab changes what the rail would say not at all.
		if g.sh != nil && g.sh.rail != nil {
			g.sh.rail.refresh()
		}
	})
}

// RetryNotice tells the transcript that a model call is being retried.
func (g *GUI) RetryNotice(attempt, max int, err error, wait time.Duration) {
	// The attempt that failed may have streamed a partial answer already. It is
	// not this turn's text: clearing its buffers keeps the next attempt from
	// appending to it, and the note belongs to the harness rather than the model.
	// The clear is posted, like the retirement in blockFor, so it lands behind
	// the chunks that attempt already promised to paint.
	g.post(func() {
		g.mu.Lock()
		g.stream = streamState{}
		g.mu.Unlock()
	})
	g.note(retryNotice(attempt, max, err, wait))
}

// PrefillNotice is Sushi.OnPrefill: the wait for a reply's first chunk, once a
// second, and nil when that wait ends. It is the same argument the in-flight tool
// card makes, applied to the model call itself -- see guiView.setPrefill.
//
// It arrives on the watcher's goroutine, so it records nothing and touches nothing
// but the post: the line belongs to whichever session's client reported it, which
// is why the sink is installed per session (newSession) and not on the one client
// the CLI happened to build first.
func (g *GUI) PrefillNotice(p *model.Prefill) {
	g.post(func() {
		if g.v != nil {
			g.v.setPrefill(p)
		}
	})
}

// ---------------------------------------------------------------- in-flight calls ---

// IssueCalls implements Issuer, and it is where a tool card is born: as soon as
// the model's tool calls are known, before any job that would back them exists.
// Each call gets a card in the transcript in the `created` state, because the
// alternative - a bottom panel that appears and vanishes - turned an ordinary
// long-running command into a second UI that could fill the window and cover the
// tab strip.
//
// Why the card exists at all is unchanged: the transcript is derived from
// messages, so a call that runs for two minutes would otherwise show nothing for
// two minutes, and "thinking" and "hung" would look identical to the one human
// watching.
func (g *GUI) IssueCalls(actions []model.Action) {
	cards := make([]block, 0, len(actions))
	for _, a := range actions {
		if a.Display() == "" {
			continue
		}
		cards = append(cards, block{kind: "tool", title: a.Display(), tcid: a.ToolCallID, cmd: a.Command,
			state: "created", transcript: []string{"$ " + a.Command, "issued"}})
	}
	if len(cards) == 0 {
		return
	}
	g.post(func() {
		for _, c := range cards {
			g.v.issueCard(c)
		}
	})
}

// CallStarted implements the agent.CallOpener half: the loop has opened the result
// file for one of the calls this session announced, so that call's card becomes a
// live one and starts following the command.
func (g *GUI) CallStarted(action model.Action, path string) {
	g.post(func() { g.v.markCardRunning(action, path) })
}

// SettleCalls implements Issuer. A call whose result never arrived - a cancelled
// step, a refused batch, a run that ended - is marked as ended rather than left
// claiming that work is happening. A card backed by a live job is left alone: it
// *is* running, and the registry says so.
func (g *GUI) SettleCalls() {
	g.post(func() { g.v.settleCards() })
}

// ---------------------------------------------------------------- the ask loop ---

// Ask shows a question and blocks until the keyboard answers it.
func (g *GUI) Ask(ctx context.Context, q Question) (Answer, error) {
	// Take the turn first. Publishing without it is the bug §9.4 records: this
	// function used to overwrite g.pending unconditionally, so a second caller
	// silently orphaned the first one's channel and that goroutine waited for an
	// answer that could never arrive. Queued callers see nothing until their turn
	// comes, which is the "one at a time" the ruling settled on.
	release, err := g.asks.acquire(ctx)
	if err != nil {
		return Answer{}, err
	}
	defer release()

	reply := make(chan Answer, 1)
	g.mu.Lock()
	g.pending = reply
	g.lastQ = q
	g.mu.Unlock()
	g.post(func() {
		// A hidden subagent has no tab to mark, so its prompt would be a
		// question nobody can see. Show it before asking; the Agents tree's
		// toggle is for a human hiding a transcript, not for silencing a
		// question the child has to have answered before it can run.
		if !g.shown && g.sh != nil {
			g.sh.showAgentTab(g)
		}
		g.v.showQuestion(q)
		g.setAttention(true)
	})
	select {
	case ans := <-reply:
		return ans, nil
	case <-ctx.Done():
		// A job can wake the loop on the same keystroke that answers this
		// question. Select picks a ready case at random; if it picked Done,
		// take the answer already waiting rather than throw the keystroke away.
		select {
		case ans := <-reply:
			return ans, nil
		default:
		}
		g.mu.Lock()
		g.pending = nil
		g.mu.Unlock()
		g.post(func() {
			g.v.hideQuestion()
			g.setAttention(false)
		})
		return Answer{}, ctx.Err()
	}
}

// resolve answers the pending question. It runs on the toolkit goroutine (the
// only place keyboard input is handled), so the panel comes down right here.
func (g *GUI) resolve(a Answer) {
	g.mu.Lock()
	ch := g.pending
	g.pending = nil
	g.mu.Unlock()
	g.v.questionResolved()
	g.setAttention(false)
	if ch != nil {
		ch <- a
	}
}

// HasQuestion reports whether a prompt is waiting for an answer.
func (g *GUI) HasQuestion() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pending != nil
}

// PendingQuestion returns the question being answered.
func (g *GUI) PendingQuestion() Question {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lastQ
}

// ToggleReasoning and showReasoning reach the window's thinking state: one
// preference applied to every session's transcript, because the toggle rebuilds
// all of them in a single pass anyway (ui/prefs.go keeps it across launches).
func (g *GUI) ToggleReasoning() bool { return g.sh.toggleThinking() }

// showReasoning is the window's thinking state, read while this session's cards
// are being built.
func (g *GUI) showReasoning() bool { return g.sh.showReasoning() }

// setPause holds this session at its next step boundary, or releases it. The turn
// in flight is left to finish - abandoning a command half-written is what esc and
// `Run ▸ Cancel turn` are for, and pause means the opposite: keep everything, take
// no next step. §5.7's remedy beside kill.
func (g *GUI) setPause(on bool) {
	if g.loop == nil {
		return
	}
	if on {
		g.loop.Pause()
		g.v.noteLocal("paused: this session stops at its next step boundary. /resume, or Session ▸ Pause/resume this session, carries on.")
	} else {
		g.loop.Unpause()
		g.v.noteLocal("resumed: this session continues at the step it stopped at.")
	}
	g.refreshLabel(g.liveJobs())
}

// togglePause is the menu's one control for both directions; it reports the state
// the tab now shows.
func (g *GUI) togglePause() bool {
	g.setPause(!g.paused())
	return g.paused()
}

// paused reports a session being held, including the window between asking and
// actually stopping at the boundary - the ⏸ says "will stop", which is what the
// human needs to know either way.
func (g *GUI) paused() bool { return g.loop != nil && g.loop.Paused() }

// export writes this session's trajectory where the human asked, and says so in the
// tab. Export is an act the human takes: nothing writes a transcript file because a
// session ran, which is why the document is rebuilt from the store rather than from
// a per-step file, and why a subagent's transcript can export itself as easily as its
// parent's.
func (g *GUI) export(path string) {
	path = strings.TrimSpace(path)
	if g.sh.exporter == nil {
		g.v.noteLocal("this window cannot export a trajectory")
		return
	}
	if g.sessionID == "" {
		g.v.noteLocal("this session has no stored id to export yet")
		return
	}
	exporter, id := g.sh.exporter, g.sessionID
	go func() {
		written, err := exporter(id, path)
		if err != nil {
			g.note("could not export this session: " + err.Error())
			return
		}
		g.note("exported this session's trajectory to " + written)
	}()
}

// working reports whether this session has something in flight that leaving would
// cut short: a turn actually running, or work handed off that has not reported back.
//
// It is deliberately not loopRunning(). A loop parked on a prompt - the ready line,
// a confirmation, the interruption comment - is running in the sense that Run has not
// returned, but it is waiting on the human, which is a clean termination point and the
// ordinary state of a session that has finished what it was asked. Requiring a second
// press to leave one made the guard protest on every idle window, and a guard that is
// always protesting is a guard nobody reads; this is why quitting a session that was
// only ever waiting for a task now just quits.
//
// Pause is read through the same lens rather than treated as a state of its own:
// /pause means *finish the running turn, then hold*, so a paused session with a
// command still burning has work in flight and is not idle, while one parked at its
// step boundary is waiting on /resume - a human, in the same sense as the ready line.
// InTurn says which of the two it is; the pause flag alone cannot, and taking it for
// the answer would let one keystroke end a twenty-minute run that merely held the
// pause switch. Work handed off to the registry is never idle, on either reading.
func (g *GUI) working() bool {
	// Work handed off and not yet reported - a training job, a subagent - is
	// never idle, whatever the loop itself is doing. This one asks the registry
	// rather than reading the painted count: working() is the answer that decides
	// whether a keystroke ends a run, and a count that is a second stale is fine in
	// a footer and not fine in a guard. Every caller of it is a deliberate act -
	// quit, a tab's × - and none of them is a paint.
	if g.refreshLiveJobs() > 0 {
		return true
	}
	if !g.loopRunning() {
		return false // the run has ended: a clean termination point
	}
	// Parked on the human is idle, whether that is the ready line, a confirmation
	// awaiting a yes, or the interruption comment. Asking twice to leave a session
	// whose only activity is waiting for a keystroke is what made the guard noise.
	if g.HasQuestion() {
		return false
	}
	if g.loop == nil {
		return false
	}
	// A job that has finished without its result reaching the conversation is
	// unfinished work, even while the loop sits at a boundary - leaving now would
	// strand the report the harness owes the model.
	return g.loop.OwedDeliveries() > 0 || g.loop.InTurn()
}

// loopRunning reports whether the agent is inside Loop.Run.
func (g *GUI) loopRunning() bool { return g.loop != nil && g.loop.Running() }

// CancelCurrentTurn interrupts the command in flight (esc).
func (g *GUI) CancelCurrentTurn() { g.loop.CancelTurn() }

// result returns how the run ended.
func (g *GUI) result() (map[string]any, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runInfo, g.runError
}

// AssistantHeader is the title an assistant block carries. The streaming
// preview uses it too.
func (g *GUI) AssistantHeader() string {
	snap := g.snapshot()
	return assistantHeader(snap.Calls, snap.Cost)
}

// RunStats renders the footer, with the live job count appended. The count is
// the cheapest possible answer to "is anything still running", and it is the one
// piece of this feature that stays true even when the transcript is scrolled up
// through history and the cards themselves are not being repainted.
func (g *GUI) RunStats() string {
	text := runStatsText(g.snapshot(), g.cfg.Mode.Get(), g.showReasoning(), g.cfg.ContextWindow)
	if g.paused() {
		// The pause belongs next to the mode: both describe what this session will
		// do on its own, and neither is visible in the token counts around them.
		text += " \u00b7 paused"
	}
	if n := g.liveJobs(); n > 0 {
		text += fmt.Sprintf(" \u00b7 %d %s", n, map[bool]string{true: "job", false: "jobs"}[n == 1])
	}
	// The map's footer: progress, whether the model says it is waiting on the
	// human, and how big the map has grown. It is read off the loop's own copy
	// rather than the store for the reason liveJobs is: this runs on the paint
	// path, once per streaming flush, where a statement with a disk behind it is
	// not allowed. The size is here because the map's cap is deliberately soft
	// and a soft cap only works if the person driving the session can see it
	// moving (docs/polya-rewrite.md \u00a713).
	if s := g.ledgerStatus(); s != "" {
		text += " " + s
	}
	return text
}

// ledgerStatus is the map's footer fragment, or "" when this session has no map
// or no loop yet.
func (g *GUI) ledgerStatus() string {
	if g.loop == nil {
		return ""
	}
	return g.loop.LedgerStatus()
}

// liveJobs is the count the window paints: the registry's answer as the last read
// left it. It never blocks, and that is the whole point - it is read on the paint
// path, once per streaming flush and once per label refresh, and a query is a
// statement with a disk behind it. It used to wait outright, too - not on SQLite's
// write lock, since a WAL read never waits for a writer (measured at 0ms against a
// foreign writer), but on the one connection the pool then had, which an in-flight
// write occupied. Either way a footer asking the store on every flush was a window
// that stopped answering the mouse while a turn was talking, which is what this used
// to be.
//
// shell.tick keeps it current once a second, on a goroutine, and a card gaining a
// job asks immediately (refreshLiveJobsSoon) - which is the only transition that can
// turn "no jobs" into "a job" without this window having caused it. So a count can be
// a second late; it cannot be silently absent, which is the failure the footer's own
// wording warns about. An unreadable or unattached registry reports 0.
func (g *GUI) liveJobs() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.liveCount
}

// refreshLiveJobs reads the registry and publishes the answer. It blocks on the
// store, so the canvas does not call it: the tick and a card that just gained a job
// do, off-thread. A test that has just changed what the registry would say calls it
// directly, which is the same thing the tick does one second later.
func (g *GUI) refreshLiveJobs() int {
	n := 0
	if lister, ok := g.jobs.(jobCounter); ok {
		n, _ = lister.LiveJobs()
	}
	var cards []JobCard
	read := false
	// One interface assertion, one answer set: a registry that can be counted can
	// usually be listed, and a front end that was built without a lister simply
	// keeps the region in its "cannot ask" state rather than showing an empty one.
	if lister, ok := g.jobs.(JobLister); ok {
		cards, read = lister.JobCards(), true
	}
	g.mu.Lock()
	g.liveCount = n
	g.liveCards, g.liveCardsRead = cards, read
	g.mu.Unlock()
	return n
}

// liveJobCards is the rail's read of the last refresh. The second result is false
// when no lister is attached or the read failed, which the rail renders as a
// reason and not as an empty list.
func (g *GUI) liveJobCards() ([]JobCard, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.liveCards, g.liveCardsRead
}

// refreshLiveJobsSoon asks off-thread and repaints what comes back. It is called when
// this window itself changes the answer - a call that handed off to the registry puts
// a job on the count that no paint would otherwise learn about for a second.
func (g *GUI) refreshLiveJobsSoon() {
	if _, ok := g.jobs.(jobCounter); !ok {
		return
	}
	go func() {
		// First the state the loop has not loaded because no turn has run yet, then
		// the job list, then one repaint covering both - see Loop.PrimeForView.
		if g.loop != nil {
			g.loop.PrimeForView()
		}
		n := g.refreshLiveJobs()
		g.post(func() {
			g.v.refreshStatus()
			g.refreshLabel(n)
			// The rail paints from the published list and never reads the store
			// itself, so whoever moves the list has to say so afterwards - the
			// footer count and the rail would otherwise disagree for a second.
			if g.sh != nil && g.sh.rail != nil {
				g.sh.rail.refresh()
			}
		})
	}()
}

// jobCounter is the second half of what the footer needs. JobReader answers one
// card; a count needs the whole set, and asking for it separately keeps the card
// interface small.
type jobCounter interface {
	LiveJobs() (int, error)
}

func (g *GUI) snapshot() agent.Snapshot {
	if g.loop == nil {
		return agent.Snapshot{}
	}
	return g.loop.Snapshot()
}

// finishRun answers a standing ready-prompt with "the run is over", which is what
// Session ▸ End session does and what /quit used to be in both front ends.
//
// It reports whether anything was waiting to be answered, because the window must
// not imply it ended a run that had already stopped: with no prompt pending the
// honest answer is that the session is idle, and closing it is a different action
// with a different name.
func (g *GUI) finishRun() bool {
	if g == nil || !g.HasQuestion() {
		return false
	}
	if q := g.PendingQuestion(); q.Kind != AskNewTask {
		return false
	}
	g.resolve(Answer{Finish: true})
	return true
}

// UsesSlashCommands reports false: this front end has no command line.
//
// Every command the slash words used to reach is on the menu bar or behind a
// chord now — Run ▸ Mode (⌥1/⌥2/⌥3) for /y /c /u, Run ▸ Compact now (⌥4) for compactions,
// Session ▸ Pause/resume for /pause and /resume, Session ▸ Export for /export,
// View ▸ Show thinking for /t, Help ▸ Keyboard shortcuts for /h, and the window's
// own quit for /quit — so there is nothing left for a leading "/" to mean except
// itself. Typing "/tmp/x" to tell the model where a file lives is an ordinary
// thing to type into a conversation, and it used to be a keystroke with side
// effects.
func (g *GUI) UsesSlashCommands() bool { return false }
