package ui

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/help"
	"github.com/VictorLowther/mini/skills"
)

// shell is the window: one Fyne app, one canvas, one tab strip, and N sessions
// living in it. It exists because everything a session needs to be *alone* - the
// transcript accumulator, the pending question, the ask queue, the cancel
// function, the running-card inventory - was held once per process, and a second
// session in the same window would have written into the first one's transcript
// and answered the first one's confirmation prompt (docs/parallel-sessions.md §7
// step 7.2, decision 15).
//
// The split is by ownership, not by convenience: a GUI holds a session's state and
// its view; the shell holds the canvas, the strip, the menu bar, the sticky window
// size, and the single event loop. Only the shell may quit the app, and only the
// selected session may move the window's title or take the keyboard.
type shell struct {
	app      fyne.App
	window   fyne.Window
	logWrite *LogTarget
	settings Settings
	// post delivers a closure to the thread that owns the canvas; see
	// GUIOptions.Post for why tests replace it.
	post func(fn func())

	// sessions is the tab order, and tabs is its mirror in the strip. They are
	// kept in step by addTab alone - DocTabs has no way to reorder, so insertion
	// order is the tab order (decision 15, consequence 3) - and both belong to the
	// toolkit goroutine like the widget tree they mirror. sh.mu guards only the
	// two preferences below, which a background goroutine may read.
	sessions []*GUI
	tabs     *container.DocTabs
	// cancelItem and the menu closures resolve against the *selected* session at
	// fire time: a menu built for one session and fired during another is a
	// cancel that stops the wrong turn.
	cancelItem *fyne.MenuItem

	// opener assembles a session for another directory; it is the window's
	// capability, taken from whichever GUIOptions first carried one, so every tab's
	// "+" opens a session the same way and a spawned child needs none of it.
	opener func(dir string) (GUIOptions, error)
	// exporter writes a session's trajectory out, from whichever GUIOptions first
	// carried one: like the opener it belongs to the window, and every tab - a
	// spawned child included - can use it.
	exporter func(id, path string) (string, error)
	// display records which sessions this window is holding, so the next process
	// can put the same tabs back. It belongs to the window like the opener does,
	// taken from whichever GUIOptions first carried one.
	display Displayed
	// restorer and candidates are the Session > Reopen picker's two seams: the list
	// of conversations that could be taken back up, and the assembly of *the set*
	// one chosen by id opens - the session itself and the subagent tabs that were
	// open beside it. Both belong to the window, so every tab can reach any session
	// rather than only the one that happened to open it.
	restorer   func(id string) ([]GUIOptions, error)
	candidates func() []SessionSummary
	// startDir is the directory mini was started in. It is the only thing an
	// empty window can suggest for a first session's working directory, and it
	// belongs to the window rather than to a session because the window outlives
	// every suggestion made from it.
	startDir string
	// setup is the wizard's seam: write this provider out. The pane asks and
	// validates; only the caller knows which file and which keys mean "configured".
	setup func(SetupProvider) error
	// setupCurrent is what mini would run with today, which is what the wizard
	// pre-fills. Plain data rather than a getter because it is read once, at the
	// moment the window is assembled, from a config nobody can change under it.
	setupCurrent SetupProvider
	// settingsEdits is the settings pane's seam: read one scope, write one scope, and
	// list the projects worth offering. It belongs to the window like the others, so a
	// tab opened on a subagent can still edit the install's settings -- configuration
	// is not per-conversation. nil means this window has no store to edit, and the menu
	// entry then says so rather than opening an empty form.
	settingsEdits SettingsStore
	// settingsForm is what the pane shows: which keys, in what order, with which
	// labels. It is passed in rather than declared here because the answer comes from
	// the shipped defaults, and a second hard-coded list of settings in the UI is a
	// list that drifts from the file that owns them.
	settingsForm []SettingsSection
	// resolveProject turns a typed directory into the project string sessions use,
	// which is the caller's rule (git toplevel, else the canonical path) and not
	// something a pane should guess at.
	resolveProject func(path string) string
	// deleter is the collection pane's seam: remove these sessions, with their
	// subagents and their result files, and answer per id so a batch can carry on
	// past one refusal. It blocks on the database and the filesystem, so the window
	// calls it from a goroutine like every other seam here.
	deleter func(ids []string) map[string]error
	// deleteArmed is the set the first Delete press covered and when it happened.
	// It is a set and a time rather than a bool because "press again to confirm"
	// means *again on the same thing*: check one more row between the two presses
	// and the second press must arm afresh rather than delete the row the human
	// never confirmed. closeArmWindow is the same window the tab's × and the
	// window's quit answer to.
	deleteArmed   []string
	deleteArmedAt time.Time
	// quitArmed is when quit() last refused to tear down a window with work in
	// flight; a second press inside closeArmWindow is allowed to.
	quitArmed time.Time
	// picker is the strip's one non-session tab: the "+" form awaiting a
	// directory, or a session list awaiting a choice. It is not a session, so it
	// lives outside sh.sessions and is the only thing removeItem may take out of the
	// strip on its own - and it is a pane rather than a bare TabItem because
	// closing one has to let the *view* go as well as the tab. See pickerPane.
	picker *pickerPane
	// helpPane is the guide's tab, in a slot of its own rather than sharing
	// `picker`, because the two are different kinds of thing to have open. The
	// picker slot is one-at-a-time on purpose — three verbs competing for one
	// list — while a reference is something you keep open *beside* the settings
	// editor you are reading it to use. Reusing that slot would let Help ▸ "Using
	// mini…" silently re-select whatever pane was already there and show nothing.
	helpPane *pickerPane

	// lastTitle is the window title last applied. It lives on the shell because
	// it describes the window: a tab that is not visible may not mark its own
	// title as applied, or it would never publish it when the human selects it.
	lastTitle string

	// baseCtx is the context every session's run descends from, captured by run
	// before the event loop starts. It is written once there and read only by
	// callbacks the canvas thread starts afterwards, so the post queue orders the
	// two - like sessions and tabs, it needs no lock.
	baseCtx context.Context

	mu       sync.Mutex
	thinking bool
	quitting bool
}

// newShell builds the window and its strip. The first session's GUI is added by
// newSessionGUI, which is what makes `GUI == one tab` true from construction
// rather than by a later step; a shell with no sessions is a window nothing can
// type into, so ShowError's error path builds one anyway.
func newShell(o GUIOptions) *shell {
	a := o.App
	if a == nil {
		a = app.New()
	}
	post := o.Post
	if post == nil {
		post = fyne.Do
	}
	sh := &shell{
		app:      a,
		post:     post,
		settings: o.Settings,
		logWrite: o.LogWriter,
		// The thinking toggle comes back from the store; with nothing stored the
		// transcript opens collapsed, as it always did.
		thinking:       loadThinkingShown(o.Settings),
		opener:         o.Opener,
		exporter:       o.Exporter,
		display:        o.Display,
		restorer:       o.Restorer,
		startDir:       o.StartDir,
		candidates:     o.Candidates,
		deleter:        o.Deleter,
		setup:          o.Setup,
		setupCurrent:   o.SetupCurrent,
		settingsEdits:  o.SettingsEdits,
		settingsForm:   o.SettingsSections,
		resolveProject: o.ResolveProject,
	}
	sh.window = a.NewWindow("mini")
	sh.tabs = container.NewDocTabs()
	sh.tabs.SetTabLocation(container.TabLocationTop)
	// CloseIntercept is a refusal, not a teardown: DocTabs puts an × on every tab
	// whether or not anything handles it, and close() runs the intercept
	// *instead of* removing the item (decision 15, consequence 1). So the intercept
	// owns the whole of closing - the guard, the removal and the cascade - and
	// nothing else in this file may remove a tab.
	sh.tabs.CloseIntercept = sh.closeTab
	// The "+" is a trigger, not a factory: createTab returns nil, so DocTabs
	// appends nothing, and the tab appears when the session behind it does.
	sh.tabs.CreateTab = sh.createTab
	// Selecting a tab - by click, by ⌥→, by a spawn - is the moment the window's
	// two shared resources change hands: the keyboard and the title. Without this
	// the newly visible transcript has no focus owner (its predecessor was
	// removed from the canvas, which clears focus), and the human's next keystroke
	// goes to whichever input happens to hold it.
	sh.tabs.OnSelected = func(item *container.TabItem) {
		g := sh.sessionOf(item)
		if g == nil {
			// A pane tab — the guide, a picker, settings. Dropping the focus is
			// the point: leaving it where it was means the keystroke goes to the
			// session you are no longer looking at, which is the failure this
			// handler exists to prevent, wearing the opposite face. A pane that
			// wants the keyboard takes it afterwards, as its own business.
			sh.window.Canvas().Unfocus()
			return
		}
		// Looking at a tab is how a prompt gets answered, so the marker comes off
		// the moment the human arrives.
		g.setAttention(false)
		g.v.focusEditor()
		g.v.refreshStatus()
	}
	sh.window.SetContent(sh.tabs)
	sh.window.SetMainMenu(sh.menus())
	// The saved size is the user's, applied before Show so the window opens at the
	// size it closed at instead of cascading one resize in front of them.
	sh.window.Resize(loadWindowSize(o.Settings))
	// The window's own close is intercepted rather than merely observed: glfw runs
	// the intercept *instead of* closing (window.go processClosed), which is the
	// only way quit()'s guard can veto ending several sessions with one keystroke.
	sh.window.SetCloseIntercept(sh.quit)
	sh.window.SetOnClosed(sh.quit)
	return sh
}

// ------------------------------------------------------------------ sessions --

// selectTab shows a session and gives its input the keyboard, which is the only
// way the newly visible tab is typeable - focus does not follow the content.
func (sh *shell) selectTab(g *GUI) {
	if g == nil {
		return
	}
	// Selecting a tab is a window-level event with two per-session consequences:
	// the keyboard goes to the input now visible, and that session's status - which
	// its own ticks were not allowed to publish - finally reaches the title. The
	// strip's OnSelected callback does both on a change, and a DocTabs select is a
	// no-op when the item is already current, so this is done here as well rather
	// than relied on.
	sh.tabs.Select(g.item)
	g.v.focusEditor()
	g.v.refreshStatus()
}

// selected is the session the strip is showing, or nil while the window has no
// sessions at all. DocTabs reports the selected *item*, not an index, so the
// session is found by identity - which is also the only mapping that survives
// SetItems being called with a reordered slice.
func (sh *shell) selected() *GUI { return sh.sessionOf(sh.tabs.Selected()) }

// sessionOf maps a tab item back to the session it shows.
func (sh *shell) sessionOf(item *container.TabItem) *GUI {
	if item == nil {
		return nil
	}
	for _, g := range sh.sessions {
		if g.item == item {
			return g
		}
	}
	return nil
}

// liveSessions counts the tabs still standing, which is how a session that just
// finished knows whether it is allowed to take the window down with it.
func (sh *shell) liveSessions() int { return len(sh.sessions) }

// isCurrent reports whether g is the visible session. Window-level side effects -
// the title, the keyboard, the strip - belong to it and only to it, or a
// background session's status tick would rename the window and steal typing.
func (sh *shell) isCurrent(g *GUI) bool { return sh.selected() == g }

// ---------------------------------------------------------------- displayed --

// recordDisplayed writes the strip's contents to the store so the next window can
// restore them in this order. It runs on attach and on close - the only two things
// that can change the answer - and renumbers every tab rather than writing the one
// that moved: the write is a handful of UPDATEs against a handful of tabs, and it
// is what keeps the column a true record instead of a pile of positions no window
// ever held.
//
// A session with no id is skipped, not zeroed. Its row may not exist yet, and
// writing 0 would be a positive claim that no window holds it - the opposite of
// the truth, and the kind of wrong that silently deletes somebody's session from
// next launch.
func (sh *shell) recordDisplayed() {
	if sh.display == nil {
		return
	}
	for i, g := range sh.sessions {
		if g.sessionID == "" {
			continue
		}
		if err := sh.display.SetShownOrder(g.sessionID, i+1); err != nil {
			// Losing the memory is not worth interrupting a session for: the
			// transcript, the jobs and the run are all unaffected, and the next
			// write restates the whole strip.
			slog.Warn("session store: could not record the open tab",
				"session", g.sessionID, "err", err)
		}
	}
}

// forgetDisplayed says this session is no longer in the strip, so closing the last
// tab of a conversation genuinely ends its restore rather than leaving a row that
// resurrects a session the human deliberately shut.
func (sh *shell) forgetDisplayed(g *GUI) {
	if sh.display == nil || g == nil || g.sessionID == "" {
		return
	}
	if err := sh.display.SetShownOrder(g.sessionID, 0); err != nil {
		slog.Warn("session store: could not clear the closed tab",
			"session", g.sessionID, "err", err)
	}
}

// holding reports whether this window already shows that session, which is the
// only trustworthy answer to "is it displayed": the store's column can be nonzero
// from a process that died, and this one cannot.
// It reads sh.sessions, which is only ever written on the canvas thread - that rule
// is why neither the slice nor the tabs carry a lock - so this is a canvas-thread
// reader. A goroutine that needs the same answer takes shell.held's copy instead.
func (sh *shell) holding(id string) bool {
	for _, g := range sh.sessions {
		if g.sessionID == id {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------- running --

// startRestored is the window-level half of the restore: a restored tab needs a
// run driven into it, and the tab is named by id because the CLI is walking a list
// of them. Posted, so it lands behind the attach OpenSession queued for the same
// tab: startSession reaches for the view, and the view is what attach builds.
//
// A restored session needs this the way a sibling from the "+" does - see
// shell.startSession - and for the same reason: without a run the tab's own input
// treats it as finished, and the first thing the human types to pick the
// conversation back up is dropped and replaced by "the run has ended".
func (sh *shell) startRestored(id string) {
	sh.post(func() {
		for _, s := range sh.sessions {
			if s.sessionID == id {
				sh.startSession(s)
				return
			}
		}
	})
}

// reportRestoreFailure names the session that did not come back, in the transcript
// the human is looking at. The failed one has no tab - that IS the failure - so the
// note belongs to whichever one does, and it carries the label the caller can read
// rather than a session id it cannot.
//
// Not silent, and not fatal: a restore blocked by another process holding one of
// these sessions is a real answer about that session and must not take the window
// or the sessions that did open down with it.
func (sh *shell) reportRestoreFailure(label string, err error) {
	sh.post(func() {
		if sel := sh.selected(); sel != nil {
			sel.v.noteLocal("not restored: " + label + " - " + err.Error())
			return
		}
		slog.Warn("restore had no tab to report in", "label", label, "err", err)
	})
}

// run shows the window, starts the session's loop, and blocks in the toolkit
// event loop until the human quits. It must be called on the main goroutine:
// Fyne's driver owns it from app.Run on.
//
// The mute and the sticky-state write are the shell's, not the session's: the log
// target is process-global, and one session finishing must not unmute the logger
// under the others.
func (sh *shell) run(g *GUI, ctx context.Context, task string) (map[string]any, error) {
	undo := sh.logWrite.Mute()
	defer undo()
	sh.baseCtx = ctx

	g.prepareTranscript()
	sh.window.Show()
	sh.selectTab(g)
	// The transcript was built before the scroll had a height, so it is stacked
	// above the fold; land on the newest turn.
	g.v.pinned = true
	g.v.follow()
	g.v.refreshStatus()

	runCtx, cancelRun := context.WithCancel(ctx)
	g.mu.Lock()
	g.cancelRun = cancelRun
	g.mu.Unlock()

	stop := make(chan struct{})
	defer close(stop)
	go g.drive(runCtx, task)
	go sh.tickAll(stop)

	sh.app.Run()
	// Give every session a moment to finish saving its trajectory, then report the
	// one the CLI handed the task to.
	select {
	case <-g.runDone:
	case <-time.After(2 * time.Second):
	}
	return g.result()
}

// runEmpty shows a window that has no session driven in it and blocks until the
// human leaves.
//
// It is shell.run with the conversation taken out: no task asked, no loop driven, no
// transcript prepared, and nothing to report at the end because nothing ran. What it
// keeps is everything the window needs to be a window - the log mute, the Show, the
// footer tick that makes a session opened a minute later say what it is doing, and
// the one app.Run that owns the toolkit thread.
//
// The window may well be empty when this returns. That is not a stuck state: the
// strip is showing its "+", the menu can reach every pane, and the sessions the
// restore is still opening land as tabs while this blocks.
func (sh *shell) runEmpty(ctx context.Context) {
	if sh.logWrite != nil {
		defer sh.logWrite.Mute()()
	}
	sh.baseCtx = ctx
	sh.window.Show()

	stop := make(chan struct{})
	defer close(stop)
	go sh.tickAll(stop)
	sh.app.Run()
}

// tickAll refreshes every session's footer once a second while the window is up.
//
// One timer for N sessions, not N timers, because the work is per-window anyway
// (the title) and a session's card has to keep following its handed-off jobs
// through the idle gap between turns - which is where a training run spends
// nearly all of its life. A session whose run ended and whose jobs are all done
// stops being worth ticking, so it is skipped rather than kept alive.
func (sh *shell) tickAll(stop <-chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		sh.post(func() {
			for _, g := range sh.sessions {
				live := g.liveJobs()
				if !g.loopRunning() && live == 0 {
					continue // nothing can have changed: no turn, no work
				}
				g.v.refreshStatus()
				if g.jobs != nil {
					g.v.refreshJobCards()
				}
				g.refreshLabel(live)
			}
		})
	}
}

// busySessions is the batched cancel's input and the quit guard's whole world:
// sessions with something in flight. A session at a prompt is not in it, and neither
// is one whose run has ended - see GUI.working.
func (sh *shell) busySessions() []*GUI {
	var busy []*GUI
	for _, g := range sh.sessions {
		if g.working() {
			busy = append(busy, g)
		}
	}
	return busy
}

// refreshLabel puts the session's current state on its tab, and repaints the strip
// only when a label actually changed - the tick runs once a second for every
// session, and a DocTabs refresh walks the whole strip.
func (g *GUI) refreshLabel(liveJobs int) {
	if g.item == nil {
		return
	}
	if text := g.statusLabel(liveJobs); text != g.item.Text {
		g.item.Text = text
		g.sh.tabs.Refresh()
	}
}

// quit ends the app: the window closes and run returns. Every running loop is
// cancelled first, so leaving never orphans a command mid-execution in any
// session, and the sticky state is written while the window still has a size to
// read.
func (sh *shell) quit() {
	// Leaving is deliberate - /quit, ⌘Q, the window's close button - but with a tab
	// per session one keystroke can now end several conversations, and the batched
	// cancel must not be silent about it: the first press reports how much work is
	// in flight in every session that has some, and the second within the window
	// goes through (§5.13, armed exactly like a tab's ×).
	if busy := sh.busySessions(); len(busy) > 0 && time.Since(sh.quitArmed) > closeArmWindow {
		sh.quitArmed = time.Now()
		for _, g := range busy {
			g.v.noteLocal(fmt.Sprintf(
				"this session is still working: quit again within %d seconds to stop it and leave (%d of %d sessions working)",
				int(closeArmWindow/time.Second), len(busy), len(sh.sessions)))
		}
		return
	}
	sh.mu.Lock()
	if sh.quitting {
		sh.mu.Unlock()
		return
	}
	sh.quitting = true
	sessions := append([]*GUI(nil), sh.sessions...)
	sh.mu.Unlock()

	for _, g := range sessions {
		g.cancelRunTurn()
	}
	sh.saveStickyState()
	sh.app.Quit()
}

// ------------------------------------------------------------------- sticky ---

// saveStickyState writes what the next launch restores: the thinking toggle and
// the window's content size (the same unit Resize takes, which is why reading the
// canvas rather than the content tree is the honest measurement). Safe on the
// toolkit goroutine, the only place it is called.
func (sh *shell) saveStickyState() {
	if sh.settings == nil {
		return
	}
	saveThinkingShown(sh.settings, sh.showReasoning())
	if sh.window != nil {
		if size := sh.window.Canvas().Size(); size.Width > 0 && size.Height > 0 {
			saveWindowSize(sh.settings, size)
		}
	}
}

// showReasoning is the window's thinking state; every session's transcript renders
// with it, because the toggle rebuilds all of them at once anyway.
func (sh *shell) showReasoning() bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.thinking
}

// toggleThinking flips the collapsed state of thinking blocks in every session and
// remembers the flip: quitting and coming back leaves it where the user left it.
// Called on the toolkit goroutine, from the menu and from /t.
func (sh *shell) toggleThinking() bool {
	sh.mu.Lock()
	sh.thinking = !sh.thinking
	on := sh.thinking
	sessions := append([]*GUI(nil), sh.sessions...)
	sh.mu.Unlock()
	// Written outside the lock, because the write is a database call: one upsert
	// on a local WAL file is microseconds, and the settings layer caps itself at
	// two seconds, so the worst a locked database can cost is a slow keystroke
	// rather than a hung window.
	sh.saveStickyState()
	for _, g := range sessions {
		g.v.rebuildAll()
		g.v.noteLocal(map[bool]string{true: "thinking shown", false: "thinking hidden"}[on])
	}
	return on
}

// ------------------------------------------------------- opening and closing --

// closeArmWindow is how long the first × stays remembered: long enough to press
// again after reading the note, short enough that an old press cannot close a run
// that started later.
const closeArmWindow = 10 * time.Second

// createTab is the strip's "+", and it returns a *picker* tab rather than a
// session: opening one writes to the session store and asks the server for its
// context window, none of which belongs on the canvas thread inside a widget
// callback (decision 15, consequence 4). So the tab carries the form, and the
// session opens from here once the human commits - which also means a failed open
// leaves somewhere to say so, instead of a dialog that has already vanished.
//
// (A `dialog.NewForm` would be two fewer widgets and no picker state, but Fyne's
// dialog package drags in a whole virtual-filesystem dependency for a one-field
// form; the tab is the cheaper neighbour.)
func (sh *shell) createTab() *container.TabItem {
	if sh.opener == nil {
		if g := sh.selected(); g != nil {
			g.v.noteLocal("this window cannot open another session")
		}
		return nil
	}
	if sh.picker != nil {
		sh.tabs.Select(sh.picker.item) // one picker at a time; show the one already open
		return nil
	}
	// The item goes back to DocTabs and it appends: that is the CreateTab contract.
	return sh.takePicker(newPane("new session", sh.newSessionForm())).item
}

// newSessionPane opens the same form as a tab the shell itself appended - the way a
// menu command reaches a pane, and the way an empty window meets the human.
func (sh *shell) newSessionPane() {
	if sh.opener == nil {
		if g := sh.selected(); g != nil {
			g.v.noteLocal("this window cannot open another session")
		}
		return
	}
	sh.showPicker(newPane("new session", sh.newSessionForm()))
}

// newSessionForm builds the pane that starts a conversation: one entry for the
// directory, and the two buttons - the second of which is the reason a pane is not a
// prompt, because "I did not mean to open this" has to have somewhere to go.
func (sh *shell) newSessionForm() fyne.CanvasObject {
	dir := widget.NewEntry()
	dir.PlaceHolder = "/path/to/another/checkout"
	// Suggested from whatever the window is showing, since a second session beside
	// the one in front of you is the common case; with no session at all - a
	// window that started empty - the directory mini was launched in is the only
	// honest guess, and the human is one edit away from any other.
	if g := sh.selected(); g != nil {
		dir.Text = g.dir
	} else {
		dir.Text = sh.startDir
	}
	open := func() {
		text := strings.TrimSpace(dir.Text)
		if text == "" {
			dir.SetText("")
			dir.PlaceHolder = "a directory is needed to open a session"
			return
		}
		sh.closePicker()
		go sh.openSessionAt(text)
	}
	dir.OnSubmitted = func(string) { open() }
	buttons := container.NewHBox(
		widget.NewButtonWithIcon("Open", theme.ConfirmIcon(), open),
		widget.NewButtonWithIcon("Cancel", theme.CancelIcon(), sh.closePicker),
	)
	return container.NewBorder(nil, buttons, nil, nil,
		container.NewVBox(widget.NewLabel("Open a session in this working directory:"), dir))
}

// openSessionAt opens one session in dir and puts it in a tab. Any goroutine: the
// opening blocks, so it is never called from the canvas, and only the widget work
// is posted back - the same shape a spawned child arrives by, except that the
// human asked for this tab and so it is selected.
func (sh *shell) openSessionAt(dir string) {
	o, err := sh.opener(dir)
	if err == nil {
		var g *GUI
		g, err = sh.openSession(o)
		if err == nil {
			sh.post(func() { sh.selectTab(g) })
			sh.startSession(g)
			return
		}
	}
	msg := "could not open a session in " + dir + ": " + err.Error()
	sh.post(func() {
		sh.restoreFocus()
		if g := sh.selected(); g != nil {
			g.v.noteLocal(msg)
		}
	})
}

// startSession gives a session the run its tab exists to show: the transcript
// header, and its loop driven with no task, so the tab asks "What do you want to
// do?" exactly as the first session does when the CLI was given no -t.
//
// Only the "+" needs it. A spawned child arrives with a loop its parent is already
// running, and driving that a second time would run the conversation twice, so
// openSession - the entry point both share - correctly starts nothing.
//
// Without this the tab has no run at all, and handleInput's idle branch, which is
// right for a session that has finished, reads a session that never started as one
// that ended: the task the human just typed is dropped and replaced with "the run
// has ended". A tab the human asked for is never that.
func (sh *shell) startSession(g *GUI) {
	if g.loop == nil {
		return
	}
	base := sh.baseCtx
	if base == nil {
		// ShowError's window, and any test that opens a tab without running one.
		base = context.Background()
	}
	runCtx, cancel := context.WithCancel(base)
	// cancelRun is what quit and Session > Cancel turn reach for; run stores it for
	// the first session, and nothing else stored it for the rest.
	g.mu.Lock()
	g.cancelRun = cancel
	g.mu.Unlock()
	sh.post(func() {
		g.prepareTranscript()
		g.v.pinned = true
		g.v.follow()
		g.v.refreshStatus()
	})
	go g.drive(runCtx, "")
}

// closeTab is a tab's ×, and it owns the teardown: the guard, the removal, and the
// session's own ending. × on a session that is still working needs a second press,
// because closing cascades - the session's turn, its background jobs and its
// children all go with it (decision 11) - and a stray click must not end a run
// twenty minutes into a training job. The transcript survives either way: it is in
// the store, and the tab is only a view of it.
func (sh *shell) closeTab(item *container.TabItem) {
	g := sh.sessionOf(item)
	if g == nil {
		if sh.picker != nil && item == sh.picker.item { // an abandoned picker closes like the form it is
			sh.closePicker()
		}
		if sh.helpPane != nil && item == sh.helpPane.item {
			sh.closeGuide()
		}
		return
	}
	if g.working() && time.Since(g.closeArmed) > closeArmWindow {
		g.closeArmed = time.Now()
		g.v.noteLocal("this session is still working: press × again to stop it and close its tab")
		return
	}
	sh.removeTab(g)
	if g.closer != nil {
		// Quit blocks through the unwind; the window stays responsive and the
		// session's ending is recorded by host, not by this view.
		go func() { _ = g.closer() }()
	}
}

// removeItem takes one item out of the strip. Every removal goes through here,
// including the ones DocTabs would otherwise do itself, so the strip and
// sh.sessions cannot drift apart (decision 15, consequence 1).
func (sh *shell) removeItem(item *container.TabItem) {
	if item == nil {
		return
	}
	i := slices.Index(sh.tabs.Items, item)
	if i < 0 {
		// Already gone - a button pressed twice, or a close racing the ×. The
		// strip has nothing left to take away, and RemoveIndex(-1) would be a
		// panic on a double-press of a dismiss button.
		return
	}
	sh.tabs.RemoveIndex(i)
}

// removeTab takes the tab out and lands the strip on a neighbour, or ends the
// window when nothing is left to show. Selecting before DocTabs has finished
// reshuffling is deliberate: consequence 3 of decision 15 is that a removal leaves
// the highlighted item and the content to be re-resolved by the caller.
func (sh *shell) removeTab(g *GUI) {
	i := slices.Index(sh.sessions, g)
	if i < 0 {
		return
	}
	sh.sessions = slices.Delete(sh.sessions, i, i+1)
	sh.removeItem(g.item)
	g.item = nil
	// Closed means closed: it must not come back on the next launch. Cleared
	// before the renumber, and before quit()'s last-tab path, so a window shut by
	// its final tab leaves no tab to resurrect.
	sh.forgetDisplayed(g)
	sh.recordDisplayed()
	// The run belongs to the tab. Parked at a prompt or between turns, it has no
	// surface left to be answered on once the tab is gone.
	g.abandonRun()
	if len(sh.sessions) == 0 {
		sh.quit()
		return
	}
	sh.selectTab(sh.sessions[min(i, len(sh.sessions)-1)])
}

// restoreFocus puts the caret back in the visible session's input, which is what a
// dismissed dialog needs: Fyne leaves focus nowhere when the modal goes away, and
// the tab's own deferred reclaim cannot see a loss it did not cause.
func (sh *shell) restoreFocus() {
	if g := sh.selected(); g != nil {
		g.v.focusEditor()
	}
}

// sessionRows turns fetched sessions into list rows, and owns the naming rules the
// list is made of: a session with no title is shown as "(untitled)" rather than as an
// empty cell, and two rows that would otherwise be indistinguishable - same name,
// same checkout, same minute - get the head of their id appended on *both* sides of
// the collision, so neither is addressable by a rule the other does not follow.
//
// Kept apart from the view so the rules are testable without a canvas, which is the
// same reason the old pickerRows existed.
func sessionRows(summaries []SessionSummary) []SessionRow {
	rows := make([]SessionRow, 0, len(summaries))
	shared := map[string]int{}
	for _, s := range summaries {
		name := strings.TrimSpace(s.Title)
		if name == "" {
			name = "(untitled)"
		}
		dir := strings.TrimSpace(s.Project)
		if dir == "" {
			dir = "no project"
		} else {
			dir = shortenPath(dir)
		}
		// A session with no tree activity recorded falls back to its own row time;
		// 0 is then still 0, and the column says "unknown" rather than inventing a
		// date the store never held.
		at := s.LastActive
		if at == 0 {
			at = s.UpdatedAt
		}
		r := SessionRow{ID: s.ID, Name: name, Dir: dir, LastActive: at}
		rows = append(rows, r)
		shared[r.Name+"\x00"+r.Dir+"\x00"+r.stamp()]++
	}
	for i, r := range rows {
		if shared[r.Name+"\x00"+r.Dir+"\x00"+r.stamp()] > 1 {
			short := r.ID
			if len(short) > 8 {
				short = short[:8]
			}
			rows[i].Name = r.Name + " [" + short + "]"
		}
	}
	return rows
}

// pickerDirBudget is how many runes of a checkout path the project column spends
// before it starts dropping the front.
const pickerDirBudget = 32

// shortenPath keeps the END of a path, which is the opposite of what a clipped
// sentence wants and for the opposite reason: a checkout is identified by its last
// segment - /Users/v/src/llm_stuff/mini is "mini" - so head-clipping every long path
// shows a column of "/Users/victor/src/l…", which tells a human nothing about which
// repository a session belongs to. Whole trailing segments are kept while they fit,
// so the shortened form still reads as a path rather than as a bare word with a
// slash glued on. The column truncates with an ellipsis on the right if the pane gets
// narrower still, and by then the identifying part is the part that survives.
func shortenPath(p string) string {
	r := []rune(p)
	if len(r) <= pickerDirBudget {
		return p
	}
	tail := string(r[len(r)-pickerDirBudget:])
	if i := strings.Index(tail, "/"); i >= 0 && i < len(tail)-1 {
		tail = tail[i+1:] // drop the partial segment the cut landed in
	}
	return "\u2026" + tail
}

// listPane is what the window needs to put a session list in the strip: the words
// above the list, the seam that fills it, and the buttons under it.
//
// Both panes the window can open - take sessions back up, and collect them for good -
// are one of these, which is what keeps the second from being a copy of the first
// with the nouns changed. Everything that was learned about session lists is in
// openList once: one picker slot, a fetch off the canvas, rows filled by the same
// naming rules, and a Cancel that works when nothing is checked.
type listPane struct {
	// title names the tab.
	title string
	// heading is the line above the filter. note is the smaller line under it, for
	// the thing a row cannot say about itself - that a check here covers more than
	// the one session it is drawn on.
	heading, note, placeholder string
	// fetch reads the rows. It is a database read, so it blocks, so openList runs it
	// off the canvas. It is a field rather than a fixed seam because the two panes
	// ask different questions of the store.
	fetch func() []SessionSummary
	// actions builds the buttons once the view exists, because a pane that can
	// redraw its own list - or re-label its own confirm - needs the handle to it.
	actions func(*sessionPicker) []pickerAction
}

// openList puts a session list in the strip's one picker slot and fills it.
func (sh *shell) openList(p listPane) {
	if sh.picker != nil {
		sh.tabs.Select(sh.picker.item) // one picker at a time; show the one already open
		return
	}
	view := newSessionPicker(pickerSpec{
		heading:     p.heading,
		note:        p.note,
		placeholder: p.placeholder,
		skip:        sh.holding,
	})
	view.setActions(p.actions(view)...)
	// The view travels on the pane so closing it can be released, which is the whole
	// reason the slot holds a pane rather than a tab.
	pane := newPane(p.title, view.content())
	pane.view = view
	sh.showPicker(pane)

	// The candidate list is a database read, so it is fetched off the canvas and
	// posted back - the same shape as the opener and the exporter.
	go func() {
		found := p.fetch()
		sh.post(func() {
			if sh.picker != pane {
				// Cancelled, or replaced by another picker, while the read was in
				// flight. Filling it would repaint a pane the human has left and,
				// for a list of two hundred, cost the work of building it.
				return
			}
			view.setRows(sessionRows(found))
		})
	}()
}

// openSetup puts the first-run wizard in the strip's pane slot.
//
// One at a time, like every other pane: a wizard, a restore list and a collection list
// are three uses of one slot, and the human can only be expected to answer one of them
// at a time. Re-opening it while it is already showing just shows it, so pressing the
// menu entry twice does not stack two sets of half-answered questions.
func (sh *shell) openSetup() {
	if sh.setup == nil {
		if g := sh.selected(); g != nil {
			g.v.noteLocal("this window cannot save a provider config")
		}
		return
	}
	if sh.picker != nil {
		sh.tabs.Select(sh.picker.item)
		return
	}
	view := sh.newSetupPane(sh.setupCurrent)
	pane := newPane("set up mini", view.root)
	pane.setup = view
	sh.showPicker(pane)
}

// openSettings is Session > Settings: the editor, in the window's one picker slot.
//
// It is a tab rather than a dialog for the reason it was asked for: a setting worth
// changing is usually worth changing while something is running, and a modal would
// either stop the conversation the human is watching or hide the pane behind it. The
// strip already carries non-conversation tabs -- the wizard, the reopen list, the
// collection list -- and the editor belongs beside them: reachable from any session,
// editable while none of them is idle, and closable like any other tab.
//
// One at a time, like every other pane in the slot: re-opening shows the one already
// open, so a second set of reads is not started and the human is not asked to choose
// between two forms editing the same scope.
func (sh *shell) openSettings() {
	if sh.settingsEdits == nil || len(sh.settingsForm) == 0 {
		if g := sh.selected(); g != nil {
			g.v.noteLocal("this window has no settings to edit")
		}
		return
	}
	if sh.picker != nil && sh.picker.settings != nil {
		sh.tabs.Select(sh.picker.item)
		return
	}
	view := sh.newSettingsPane()
	go func() {
		projects, err := sh.settingsEdits.ListProjects()
		if err != nil {
			// The picker still offers Global, which is a complete answer on a
			// machine where no session has ever been recorded.
			return
		}
		sh.post(func() {
			if !view.releasedNow() {
				view.addProjects(sortedProjects(projects))
			}
		})
	}()
	pane := newPane("settings", view.root)
	pane.settings = view
	sh.showPicker(pane)
	view.reload()
}

// cancelAction is the dismiss every session pane carries, and the reason the view's
// selection gate is per-action: it is pressed exactly when nothing is checked.
func (sh *shell) cancelAction() pickerAction {
	return pickerAction{Label: "Cancel", Icon: theme.CancelIcon(), Do: func([]SessionRow) string {
		sh.closePicker()
		return ""
	}}
}

// reopenPicker is Session > Reopen: the strip's one picker slot, filled with the
// sessions this window could take back up, filtered as you type, each with a box to
// check and a Restore button pinned to the bottom of the pane.
//
// It reuses sh.picker rather than opening a dialog because that is what the "+"
// established - one picker at a time, in the tab list, dismissible like any tab -
// and because the list can be long: a dialog that covers the transcript is the
// wrong shape for choosing among the things in the transcript.
//
// What it lists is decided by the caller (cmd/mini's reopenCandidates), and the rule
// there is top-level sessions only. A subagent is not something you go looking for
// on its own - you are looking for the conversation that made it - but it is
// something you expect back when you take that conversation up, so it arrives with
// its parent rather than as a row of its own.
func (sh *shell) reopenPicker() {
	if sh.restorer == nil || sh.candidates == nil {
		if g := sh.selected(); g != nil {
			g.v.noteLocal("this window cannot reopen sessions")
		}
		return
	}
	sh.openList(listPane{
		title:   "restore sessions",
		heading: "Restore the sessions this window is not showing:",
		// The one thing the list cannot show, because a helper is not a row: a
		// check here is a strip, not a tab.
		note:        "Each one comes back with the helper tabs that were open beside it.",
		placeholder: "filter by name, project or date",
		fetch:       sh.candidates,
		actions: func(*sessionPicker) []pickerAction {
			return []pickerAction{
				{Label: "Restore", Icon: theme.ConfirmIcon(), NeedsSelection: true, Do: sh.restorePicked},
				sh.cancelAction(),
			}
		},
	})
}

// pickerPane is one slot in the strip that is not a session: the tab DocTabs holds,
// the view inside it when there is one, and the moment it closes.
//
// The three travel together on purpose. A bare TabItem cannot be released, because
// nothing can tell what was built inside it; a bare view has no tab to remove. And
// an in-flight fetch needs to know whether the pane it was reading for is *still*
// the pane in the slot - a candidate list that arrives after the human cancelled and
// opened another must not populate the dead one, which is exactly what comparing the
// pane's identity gives you for free.
type pickerPane struct {
	item *container.TabItem
	view *sessionPicker // nil for a form that has no list, like the "+"
	// settings is the settings editor, when this pane is one. It shares the slot for
	// the same reason the wizard does: it is a pane the human can walk away from with
	// a read in flight, and the read has to notice.
	settings *settingsPane
	// setup is the wizard, when this pane is one. It is a third kind of thing in
	// the same slot because a wizard is a pane the human can walk away from mid-
	// flight, and the network requests it started have to notice.
	setup *setupPane
	// help is the guide, when this pane is one. It belongs in the same slot for
	// the same reason: it is something the human opens, leaves open while reading
	// a card, and closes with the tab.
	help *helpPane
}

// helpPane is the guide reader, held so an open tab can be moved to another topic
// instead of a second copy being stacked beside it.
type helpPane struct {
	radio *widget.RadioGroup
}

// keysTopic is the guide's generated shortcut sheet. It exists only in the window,
// which is the one place with menus and chords to describe; the terminal has
// `mini -h` and `mini help flags` for the same purpose.
const keysTopic = "shortcuts"

// deletePicker is the collection pane: the same list, the same columns, the same
// filter and the same pinned bar, with a verb that cannot be taken back.
//
// It is a separate menu entry rather than a mode of the restore pane because the two
// are not doing the same thing to the same set: the restore lists what this window is
// not showing, and a delete must list exactly the same thing for the same reason -
// what is open here is not on offer, because removing the rows under a live tab leaves
// a conversation that cannot save itself. The generality that matters is in the view
// (ui/picker.go), which is built from a spec and a set of actions and knows nothing
// about either verb.
func (sh *shell) deletePicker() {
	if sh.deleter == nil || sh.candidates == nil {
		if g := sh.selected(); g != nil {
			g.v.noteLocal("this window cannot delete sessions")
		}
		return
	}
	// A new pane is a new decision: an arm left over from a pane that was closed -
	// or from a batch that was never confirmed - must not survive into a list the
	// human has not looked at yet.
	sh.deleteArmed, sh.deleteArmedAt = nil, time.Time{}
	sh.openList(listPane{
		title:   "delete sessions",
		heading: "Delete these sessions and everything under them:",
		note:    "A session goes with its subagents, their transcripts and their result files. This cannot be undone.",
		fetch:   sh.candidates,
		actions: sh.deleteActions,
	})
}

// deleteActions is the collection pane's button row, in whichever of the two states
// the arm is in. The confirm says what it will do in the button itself rather than
// leaving it to the status line, because at this particular press the human is
// looking at the button and not at anything else.
func (sh *shell) deleteActions(p *sessionPicker) []pickerAction {
	label, icon := "Delete", theme.DeleteIcon()
	if len(sh.deleteArmed) > 0 {
		label = fmt.Sprintf("Delete %d for good", len(sh.deleteArmed))
	}
	return []pickerAction{
		{Label: label, Icon: icon, NeedsSelection: true, Do: func(rows []SessionRow) string {
			return sh.deletePicked(p, rows)
		}},
		sh.cancelAction(),
	}
}

// deletePicked is a press of the collection pane's Delete.
//
// The first press arms and explains; the second, on the same set and inside
// closeArmWindow, goes through. This is the tab's × and the window's quit said as one
// rule: a destructive action does not need a dialog in front of it, it needs the
// press that means it to be deliberate. Anything else re-arms - a changed selection,
// an expired window, a different filter - because a confirmation is about the set it
// named, and the moment the set is not that one the answer no longer applies to it.
func (sh *shell) deletePicked(p *sessionPicker, rows []SessionRow) string {
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	if !sameIDs(sh.deleteArmed, ids) || time.Since(sh.deleteArmedAt) > closeArmWindow {
		sh.deleteArmed, sh.deleteArmedAt = ids, time.Now()
		p.setActions(sh.deleteActions(p)...)
		return fmt.Sprintf("%d session%s will go with their subagents and result files - press %s again to confirm",
			len(ids), plural(len(ids)), deleteVerb)
	}
	sh.deleteArmed, sh.deleteArmedAt = nil, time.Time{}
	p.setActions(sh.deleteActions(p)...)
	go sh.deleteSessions(p, rows)
	return fmt.Sprintf("%s %d session%s\u2026", deleteVerb, len(ids), plural(len(ids)))
}

// deleteVerb is the button's word, spelled once so the confirm line, the button and
// the result of the batch cannot disagree about what was pressed.
const deleteVerb = "Delete"

// deleteSessions runs the batch off the canvas and redraws the pane from the store
// afterwards, so what the human sees is what is left rather than what was there when
// they chose it. Any goroutine.
func (sh *shell) deleteSessions(p *sessionPicker, rows []SessionRow) {
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	errs := sh.deleter(ids)
	var failed []string
	removed := 0
	for _, r := range rows {
		// Named by the row the human read, not by the uuid that addressed it: a
		// refusal that quotes an id back is a failure nobody can act on, which is
		// the same reason restore failures are reported by title.
		if err := errs[r.ID]; err == nil {
			removed++
			continue
		} else {
			failed = append(failed, r.Name+": "+err.Error())
		}
	}
	sh.post(func() {
		if p.released {
			return // the pane was closed while the files were going
		}
		// The rows that are gone leave the list first, and the result is said after.
		// Re-reading is the honest version of the refill: a delete that succeeded
		// for three of four checked rows should not leave all four sitting there
		// looking untouched. It also rewrites the status line with the row count, so
		// saying the outcome first would mean the human never reads it - which is
		// the one message on this pane that must be read.
		found := sh.candidates()
		p.setRows(sessionRows(found))
		if len(failed) > 0 {
			p.say(fmt.Sprintf("%d deleted \u00b7 %s", removed, strings.Join(failed, "; ")))
			return
		}
		p.say(fmt.Sprintf("%d session%s deleted", removed, plural(removed)))
	})
}

// sameIDs compares two selections for equality as sets in the order given. Order is
// part of the comparison on purpose: the strip is built in the order the list showed,
// so "the same thing twice" means the same list twice.
func sameIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// plural is the English the status lines and confirmations all need.
func plural(n int) string { return map[bool]string{true: "", false: "s"}[n == 1] }

// closePicker takes the picker out of the strip. Everything that ends one - the
// Cancel button, a restore that started from it, the tab's own × - goes through
// here, so the slot is cleared the same way whoever left it did.
func (sh *shell) closePicker() {
	pane := sh.picker
	if pane == nil {
		return
	}
	sh.picker = nil
	// Whatever was built inside the tab gets told it ended - not in removeItem,
	// which knows only about tabs. A list releases its rows; a wizard retires its
	// in-flight probes.
	if pane.view != nil {
		pane.view.release()
	}
	if pane.settings != nil {
		pane.settings.release()
	}
	if pane.setup != nil {
		pane.setup.release()
	}
	sh.removeItem(pane.item)
	sh.restoreFocus()
}

// takePicker puts a pane in the strip's one picker slot WITHOUT appending it. It
// exists because the two ways a picker appears differ in exactly that: the "+" hands
// its tab back to DocTabs, which appends whatever CreateTab returns (appending here
// as well leaves two copies, and one removal cannot clear them), while a menu command
// has to append the tab itself.
func (sh *shell) takePicker(pane *pickerPane) *pickerPane {
	sh.picker = pane
	return pane
}

// newPane is the ordinary case: a title, a widget, and whoever built it holding the
// view for release and re-filling.
func newPane(title string, content fyne.CanvasObject) *pickerPane {
	return &pickerPane{item: container.NewTabItem(title, content)}
}

// showPicker takes the slot and puts the tab in front of the human, or shows the one
// already there. Every picker - "+", restore, collection - comes through one of these
// two, so "one at a time" is a property of the shell rather than something each caller
// remembers.
func (sh *shell) showPicker(pane *pickerPane) *pickerPane {
	if sh.picker != nil {
		sh.tabs.Select(sh.picker.item) // one picker at a time; show the one already open
		return sh.picker
	}
	sh.takePicker(pane)
	sh.tabs.Append(pane.item)
	sh.tabs.Select(pane.item)
	return pane
}

// restorePicked is the Restore button. The rows leave the picker and the picker
// leaves the strip, because what they were chosen from is no longer true of them;
// the opening itself is a store claim and a context-window lookup per session, which
// is a goroutine's work, so the button says nothing and returns.
func (sh *shell) restorePicked(rows []SessionRow) string {
	// The strip's contents are snapshotted HERE, on the canvas thread, and handed
	// down to the goroutine. `sh.sessions` is a slice only the canvas ever writes -
	// that single rule is why neither it nor the tabs carry a lock - so a restore
	// goroutine asking "is this already a tab?" directly would be reading it beside
	// an attach. A tab that opens in the meantime is not missed: host refuses a
	// second handle on the id and the row is reported as the refusal it is.
	held := sh.held()
	sh.closePicker()
	go sh.restoreSessions(rows, held)
	return ""
}

// held is the snapshot of the strip taken for a goroutine, in the only form that is
// safe to read off the canvas: a copy.
func (sh *shell) held() map[string]bool {
	out := make(map[string]bool, len(sh.sessions))
	for _, g := range sh.sessions {
		if g.sessionID != "" {
			out[g.sessionID] = true
		}
	}
	return out
}

// restoreSessions takes up every session the human chose, and with each one the
// subagent tabs that were open beside it - the set is the restorer's answer, not a
// guess made here (cmd/mini/main.go reopenSet).
//
// Sequentially, in the order they were chosen, so the strip comes back in the order
// the list showed; and carrying on past anything that will not open, which is the
// rule the startup restore learned the hard way: one session locked by another
// process says nothing about the ones either side of it, and abandoning the batch
// would hold the whole choice hostage to whichever row came first.
//
// Any goroutine: only the widget work is posted back.
func (sh *shell) restoreSessions(rows []SessionRow, held map[string]bool) {
	var first *GUI
	for _, r := range rows {
		set, err := sh.restorer(r.ID)
		if err != nil {
			sh.reportRestore(r.Name, err)
			continue
		}
		for _, o := range set {
			label := o.TabLabel
			if label == "" {
				label = r.Name
			}
			if held[o.SessionID] {
				// Already a tab. A parent closed before its child was, most
				// often: the child stayed open here, and host refusing a second
				// handle on it is the correct answer, not a failure to report.
				continue
			}
			g, err := sh.openSession(o)
			if err != nil {
				sh.reportRestore(label, err)
				continue
			}
			if first == nil {
				opened := g
				first = g
				sh.post(func() { sh.selectTab(opened) })
			}
			// The tab is the point of the exercise: a restored session with no
			// run reads to handleInput as one that ended, and the task the human
			// types to pick it up would be dropped and replaced by "the run has
			// ended". startSession is what the "+" already does for exactly this
			// reason.
			sh.startSession(g)
		}
	}
}

// reportRestore says, in the transcript the human is looking at, that a session did
// not come back - naming it the way the list named it, because a failure that quotes
// a uuid back is a failure nobody can act on. Not fatal, and not silent: the rest of
// the batch is unaffected by this one.
func (sh *shell) reportRestore(name string, err error) {
	msg := "could not restore " + name + ": " + err.Error()
	sh.post(func() {
		if g := sh.selected(); g != nil {
			g.v.noteLocal(msg)
			return
		}
		slog.Warn("restore had no tab to report in", "session", name, "err", err)
	})
}

// selectOffset moves the strip by d tabs and wraps, so ⌥→ and ⌥← cycle instead of
// dead-ending at the last tab.
func (sh *shell) selectOffset(d int) {
	n := len(sh.sessions)
	if n < 2 {
		return
	}
	i := slices.Index(sh.sessions, sh.selected())
	if i < 0 {
		i = 0
	}
	sh.selectTab(sh.sessions[(i+d+n)%n])
}

// modeMenu is the menu face of agent's three modes, in the order they appear and
// in the order ⌥1/⌥2/⌥3 bind. The labels say what each one does to a keystroke
// rather than naming the mode, because the mode names are this program's
// vocabulary and the consequence is the thing being decided.
var modeMenu = []struct {
	mode  string
	label string
	gloss string
}{
	{"confirm", "Ask before running", "commands are shown and need your enter"},
	{"yolo", "Run without asking", "every command runs as soon as the model issues it"},
	{"human", "Type the commands yourself", "the model is not asked; your input is the turn"},
}

// modeKeys binds the digits to modeMenu's order, so the chord and the menu read
// top to bottom the same way.
var modeKeys = [3]fyne.KeyName{fyne.Key1, fyne.Key2, fyne.Key3}

// modeGloss explains a mode switch in one line, naming the consequence rather
// than the setting.
func modeGloss(mode string) string {
	for _, m := range modeMenu {
		if m.mode == mode {
			return m.gloss
		}
	}
	return ""
}

// setMode changes the selected session's confirmation mode.
//
// The Config it writes is the same struct the loop and the gate read, so this
// takes effect on the next action rather than at the next run — the property the
// old /y /c /u commands relied on, kept. Switching while a confirm panel is open
// does not answer that panel: the pending question is the human's to settle, and
// silently approving a batch because a mode changed is exactly what the panel is
// there to make deliberate.
func (sh *shell) setMode(mode string) {
	g := sh.selected()
	if g == nil || g.cfg == nil || g.cfg.Mode == mode {
		return
	}
	g.cfg.Mode = mode
	g.v.noteLocal("Mode: " + mode + " — " + modeGloss(mode))
	// The title already carries the mode; the menu carries the checkmark. Both
	// are per-selection, and menus() reads the selected session as it builds.
	g.v.refreshStatus()
	sh.window.SetMainMenu(sh.menus())
}

// ------------------------------------------------------------------- menus --

func (sh *shell) menus() *fyne.MainMenu {
	run := fyne.NewMenu("Run")
	cancel := fyne.NewMenuItem("Cancel turn", func() {
		g := sh.selected()
		if g == nil || !g.loopRunning() {
			return
		}
		g.CancelCurrentTurn()
		g.v.noteLocal("cancelling this turn…")
	})
	sh.cancelItem = cancel
	run.Items = append(run.Items, cancel)
	run.Items = append(run.Items, fyne.NewMenuItem("Compact now", func() {
		g := sh.selected()
		if g == nil || !g.loopRunning() {
			return
		}
		g.loop.RequestCompaction()
		g.v.noteLocal("compaction armed: runs before the model's next turn")
	}))
	// Mode is the slash commands' replacement. It is a menu rather than a chord
	// alone because the mode decides whether a keystroke runs a command, and a
	// human who cannot see which mode they are in cannot predict either; the
	// checkmark is the answer to "what is it doing right now", which no amount of
	// help text gives as fast. The chords are ⌥-scoped because mode belongs to a
	// session, and this window's convention is ⌘ for the window and ⌥ for the
	// session in it (Next/Previous session, Pause).
	modes := fyne.NewMenu("Mode")
	for i, md := range modeMenu {
		item := md
		mi := fyne.NewMenuItem(item.label, func() { sh.setMode(item.mode) })
		if g := sh.selected(); g != nil {
			mi.Checked = g.cfg.Mode == item.mode
		} else {
			// No session, nothing to set. Disabled rather than silently
			// no-op: the start form has no mode to speak of.
			mi.Disabled = true
		}
		mi.Shortcut = &desktop.CustomShortcut{
			KeyName: modeKeys[i], Modifier: fyne.KeyModifierAlt,
		}
		modes.Items = append(modes.Items, mi)
	}
	modeItem := fyne.NewMenuItem("Mode", nil)
	modeItem.ChildMenu = modes
	run.Items = append(run.Items, fyne.NewMenuItemSeparator(), modeItem,
		fyne.NewMenuItemSeparator(), fyne.NewMenuItem("Quit", sh.quit))
	quit := run.Items[len(run.Items)-1]
	// Platform conventions: ⌘ on macOS, Ctrl elsewhere (KeyModifierShortcut
	// Default is the platform's primary modifier).
	quit.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyQ, Modifier: fyne.KeyModifierShortcutDefault}
	thinking := fyne.NewMenuItem("Show thinking", func() { sh.toggleThinking() })
	thinking.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyT, Modifier: thinkingMods()}

	// Edit exists for one reason: glfw hands a shortcut to the focused widget and
	// stops there, so a canvas-level ⌘C never runs while a card's text selection
	// holds the focus. Main-menu shortcuts fire *before* the focused widget
	// (internal/driver/glfw/window.go triggerMainMenuShortcut), which is what makes
	// Copy mean the same thing in the input and in any card body - of any tab.
	copyItem := fyne.NewMenuItem("Copy", sh.copySelection)
	copyItem.Shortcut = &fyne.ShortcutCopy{}

	// The shortcut sheet is generated from the menus rather than written beside
	// them. A hand-kept list of chords is a document that goes wrong in silence:
	// the key changes, the sheet keeps promising the old one, and the only person
	// who notices is the one who trusts it.
	commands := fyne.NewMenuItem("Menus and keyboard shortcuts\u2026", func() {
		sh.openGuide(keysTopic)
	})
	commands.Shortcut = &desktop.CustomShortcut{
		KeyName: fyne.KeySlash, Modifier: fyne.KeyModifierShortcutDefault,
	}
	// The guide is the same text "mini help" prints, from the same values — the
	// help package exists because package main cannot be imported from here. Two
	// documents about one program disagree by the second edit, and the one that is
	// wrong is the one the reader trusts.
	guide := fyne.NewMenuItem("Using mini\u2026", func() { sh.openGuide("") })
	// Session is the strip's own commands. The chords exist because the labels
	// scroll out of sight on a narrow window, and closing needs a keyboard path
	// now that × answers to it (decision 13's "this session only, never a
	// sibling").
	next := fyne.NewMenuItem("Next session", func() { sh.selectOffset(1) })
	next.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyRight, Modifier: fyne.KeyModifierAlt}
	prev := fyne.NewMenuItem("Previous session", func() { sh.selectOffset(-1) })
	prev.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyLeft, Modifier: fyne.KeyModifierAlt}
	export := fyne.NewMenuItem("Export this session's trajectory", func() {
		if g := sh.selected(); g != nil {
			g.export("")
		}
	})
	pause := fyne.NewMenuItem("Pause/resume this session", func() {
		if g := sh.selected(); g != nil {
			g.togglePause()
		}
	})
	pause.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyPeriod, Modifier: fyne.KeyModifierShortcutDefault}
	// End session is the ready prompt's own way out. It is separate from Close
	// because the two are different claims: this one says "this conversation is
	// finished" and lets the run return its result, that one says "stop showing
	// me this tab".
	endSession := fyne.NewMenuItem("End this session", func() {
		g := sh.selected()
		if g == nil {
			return
		}
		if !g.finishRun() {
			g.v.noteLocal("nothing is waiting for an answer: the session is idle, and Session ▸ Close session takes the tab away")
		}
	})
	skillsItem := fyne.NewMenuItem("Skills", nil)
	skillsItem.ChildMenu = fyne.NewMenu("Skills", sh.skillItems()...)
	closeItem := fyne.NewMenuItem("Close session", func() {
		if g := sh.selected(); g != nil {
			sh.closeTab(g.item)
		}
	})
	closeItem.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyW, Modifier: fyne.KeyModifierShortcutDefault}
	// Reopen is the recovery path for everything this window is not currently
	// showing: sessions whose tabs were closed, ones left over from a process that
	// died, and - with each one - the subagent tabs that were open beside it. It
	// sits in the Session menu rather than behind the "+", because the "+" asks for
	// a directory and this asks for conversations, plural: the list checks as many
	// as it is told to take back up.
	reopen := fyne.NewMenuItem("Reopen sessions\u2026", func() { sh.reopenPicker() })
	// Collection sits beside it rather than behind a slash command: the rows it
	// offers are the rows this window is not showing, which is the one set a
	// human can see safely from here, and `mini sessions rm` cannot show them.
	remove := fyne.NewMenuItem("Delete sessions\u2026", func() { sh.deletePicker() })
	// Setup is the wizard, reachable after the first run too: a server that moves to
	// another port is a routine event, and the alternative is finding the env file.
	setup := fyne.NewMenuItem("Set up the model server\u2026", func() { sh.openSetup() })
	settings := fyne.NewMenuItem("Settings\u2026", func() { sh.openSettings() })

	return fyne.NewMainMenu(run, fyne.NewMenu("Edit", copyItem),
		fyne.NewMenu("Session", next, prev, pause, export, skillsItem,
			fyne.NewMenuItemSeparator(), reopen, remove, setup, settings,
			fyne.NewMenuItemSeparator(), endSession, closeItem),
		fyne.NewMenu("View", thinking), fyne.NewMenu("Help", guide, commands))
}

// guideTopics is what the reader offers: the overview first, then every written
// section in reading order.
func (sh *shell) guideTopics() ([]string, map[string]string) {
	sections := help.Sections()
	names := make([]string, 0, len(sections)+1)
	bodies := make(map[string]string, len(sections)+1)
	names = append(names, help.OverviewName)
	// Two topics are generated from tables that live in the command line — the
	// flags and the environment tier — so they are not offered here. Saying so is
	// cheaper than leaving a reader to wonder whether the window is hiding
	// something from them. The settings reference is not one of them: it is
	// generated from the shipped config, which this package can read.
	bodies[help.OverviewName] = help.Overview() +
		"\n\nThe command-line flags and the MINI_ variables are documented in the\n" +
		"terminal: `mini help flags` and `mini help environment`."
	// Keys second, because someone who just lost a slash command is asking where it
	// went, and this sheet is that answer.
	names = append(names, keysTopic)
	bodies[keysTopic] = shortcutsSheet(sh.menus())
	for _, t := range sections {
		names = append(names, t.Name)
		bodies[t.Name] = t.Body
	}
	names = append(names, "settings")
	bodies["settings"] = config.SettingsGuide()
	return names, bodies
}

// shortcutsSheet renders the menu tree as documentation, read off the menus rather
// than written beside them: a hand-kept chord list goes stale in silence and the
// reader is the one who pays.
func shortcutsSheet(m *fyne.MainMenu) string {
	return "Menus and keyboard shortcuts\n\n" +
		strings.TrimSpace(chordHelp(m)) + "\n\n" + strings.TrimSpace(menuMap(m))
}

// skillItems is the Session ▸ Skills submenu: every skill the selected session is
// advertising, ticked if that conversation has engaged it.
//
// yagni: the tick state is recomputed by scanning the transcript on every menu
// build, which is fine for the thousands of rows a long conversation holds and the
// handful of roots per row. If a session ever grows enough that opening a menu
// measurably hesitates, the fix is to cache the signature refreshSkillsMenu already
// computes and reuse it here, not to start counting reads as they happen.
//
// It exists because there is no skill tool and no /skills command. The model reads a
// SKILL.md with bash, so the only record of engagement is the transcript, and the one
// question this design raises for a human — "did it actually use the thing, or did it
// answer from itself?" — has no other answer. The tick says which commands named the
// skill's files, and the header count says how much of the catalog went unread, which
// is the number that tells you whether a skill set is earning its tokens.
func (sh *shell) skillItems() []*fyne.MenuItem {
	g := sh.selected()
	if g == nil || g.loop == nil {
		return []*fyne.MenuItem{disabledItem("No session is open")}
	}
	set := g.loop.SkillsSet()
	if set.Empty() {
		return []*fyne.MenuItem{
			disabledItem("No skills installed"),
			disabledItem("Add one at ~/.agents/skills/<name>/SKILL.md, or name a"),
			disabledItem("directory with agent.skill_dirs."),
		}
	}
	loaded := g.loop.LoadedSkills()
	ready := 0
	for _, sk := range set.All() {
		if loaded[sk.Name] {
			ready++
		}
	}
	items := []*fyne.MenuItem{
		disabledItem(fmt.Sprintf("%d of %d read in this session", ready, len(set.All()))),
		disabledItem("A skill shows as read once a command named its files."),
	}
	for _, sk := range set.All() {
		skill := sk
		it := fyne.NewMenuItem(skill.Name, func() { sh.noteSkill(skill, loaded[skill.Name]) })
		it.Checked = loaded[skill.Name]
		items = append(items, it)
	}
	return items
}

// refreshSkillsMenu rebuilds the menu bar when this session has engaged a skill it
// had not engaged before. It runs on the toolkit thread, posted from the message
// announcement rather than from the agent goroutine.
func (g *GUI) refreshSkillsMenu() {
	if g.loop == nil {
		return
	}
	set := g.loop.SkillsSet()
	if set.Empty() {
		return
	}
	loaded := g.loop.LoadedSkills()
	var names []string
	for _, sk := range set.All() {
		if loaded[sk.Name] {
			names = append(names, sk.Name)
		}
	}
	sig := strings.Join(names, ",")
	if sig == g.skillsSig {
		return
	}
	g.skillsSig = sig
	g.sh.window.SetMainMenu(g.sh.menus())
}

// disabledItem is a line in a submenu that carries information rather than an action.
func disabledItem(label string) *fyne.MenuItem {
	it := fyne.NewMenuItem(label, nil)
	it.Disabled = true
	return it
}

// noteSkill reports one skill in the transcript: where it came from, where its file
// is, whether this conversation opened it, and the description the model was shown.
func (sh *shell) noteSkill(sk *skills.Skill, loaded bool) {
	g := sh.selected()
	if g == nil {
		return
	}
	status := "not read in this session — the model was offered it and worked without it"
	if loaded {
		status = "read in this session — a command named its files"
	}
	g.v.noteLocal(fmt.Sprintf("Skill %s (%s)\n  %s\n  %s\n  %s",
		sk.Name, sk.Origin, status, sk.Path, sk.Description))
}

// menuMap lists what is on each menu, chords or not. It belongs beside the shortcut
// sheet because this window's commands moved out of the text field: someone looking
// for the old /compact needs to find it under Run, and a sheet of keystrokes alone
// would tell them where three of them went and say nothing about the rest.
func menuMap(m *fyne.MainMenu) string {
	var b strings.Builder
	b.WriteString("Menus\n")
	for _, top := range m.Items {
		var names []string
		for _, it := range top.Items {
			if it.IsSeparator {
				continue
			}
			if it.ChildMenu != nil {
				var subs []string
				for _, sub := range it.ChildMenu.Items {
					if !sub.IsSeparator {
						subs = append(subs, sub.Label)
					}
				}
				names = append(names, it.Label+" ("+strings.Join(subs, ", ")+")")
				continue
			}
			names = append(names, it.Label)
		}
		fmt.Fprintf(&b, "  %s: %s\n", top.Label, strings.Join(names, " \u00b7 "))
	}
	return b.String()
}

// chordHelp walks the menu tree and renders every item that has a chord, grouped by
// the menu it lives under — the menu is the answer to "where is it", and a shortcut
// sheet that hides that has taught the keystroke and not the feature.
func chordHelp(m *fyne.MainMenu) string {
	var b strings.Builder
	b.WriteString("Keyboard shortcuts\n")
	for _, top := range m.Items {
		wrote := false
		var body strings.Builder
		for _, it := range top.Items {
			if it.IsSeparator {
				continue
			}
			if ch := chordText(it.Shortcut); ch != "" {
				fmt.Fprintf(&body, "  %-7s  %s\n", ch, it.Label)
				wrote = true
			}
			if it.ChildMenu != nil {
				// Submenu items print under their parent. The checked one is
				// marked, because "which mode am I in" is the question a sheet
				// like this gets asked between the chords.
				for _, sub := range it.ChildMenu.Items {
					if sub.IsSeparator {
						continue
					}
					sc := chordText(sub.Shortcut)
					if sub.Checked {
						sc += " \u2713"
					}
					fmt.Fprintf(&body, "  %-7s  %s \u25b8 %s\n", sc, it.Label, sub.Label)
					wrote = true
				}
			}
		}
		if wrote {
			fmt.Fprintf(&b, "\n%s\n%s", top.Label, body.String())
		}
	}
	b.WriteString("\n\u2318 commands act on the window; \u2325 commands act on the session selected in it.\n" +
		"Anything not listed is on the menu bar, and the input box holds only what the model is meant to read.")
	return b.String()
}

// chordText renders a menu shortcut the way the menu itself would show it.
func chordText(sc fyne.Shortcut) string {
	if sc == nil {
		return ""
	}
	if cs, ok := sc.(*desktop.CustomShortcut); ok {
		return modifierGlyphs(cs.Modifier) + strings.ToUpper(string(cs.KeyName))
	}
	if _, ok := sc.(*fyne.ShortcutCopy); ok {
		return primaryGlyph() + "C"
	}
	return ""
}

func primaryGlyph() string {
	if isMacOS {
		return "\u2318"
	}
	return "Ctrl+"
}

func modifierGlyphs(m fyne.KeyModifier) string {
	// Apple's canonical modifier order is control, option, shift, command, and the
	// primary modifier comes last here so the sheet reads ⌃⌘T the way every other
	// macOS application writes it. Control is no longer dropped on macOS: doing so
	// printed ⌘T for a binding that is ⌃⌘T, which is exactly the wrong-chord bug a
	// generated sheet is supposed to make impossible.
	var b strings.Builder
	if m&fyne.KeyModifierControl != 0 {
		if isMacOS {
			b.WriteString("\u2303")
		} else {
			b.WriteString("Ctrl+")
		}
	}
	if m&fyne.KeyModifierAlt != 0 {
		if isMacOS {
			b.WriteString("\u2325")
		} else {
			b.WriteString("Alt+")
		}
	}
	if m&fyne.KeyModifierShift != 0 {
		b.WriteString("\u21e7")
	}
	// KeyModifierShortcutDefault is the platform's primary key — ⌘ on macOS, and
	// already Ctrl elsewhere, where a Control modifier above has printed it once.
	if m&fyne.KeyModifierShortcutDefault != 0 && (isMacOS || m&fyne.KeyModifierControl == 0) {
		b.WriteString(primaryGlyph())
	}
	return b.String()
}

// openGuide shows the user documentation with a topic on the left and its text on
// the right.
//
// It is a reader rather than a dump because the whole guide is longer than a screen,
// and a wall of text answers nobody's question. The topic list is generated from the
// sections, so a topic added in package help appears here the day it is written and
// cannot be forgotten the way a hand-maintained menu of help items always is.
//
// It opens as a tab in the strip's one pane slot — the same slot the settings editor
// and the collection picker use — rather than as a modal sheet, because documentation
// you have to read is the one thing that should not be sized to fit over the thing you
// were doing. The tab is closable with the rest, and Help ▸ anything reopens it.
func (sh *shell) openGuide(topic string) {
	if pane := sh.helpPane; pane != nil {
		// Already open: move it to the requested topic and bring it forward,
		// rather than stacking a second copy of the same document. The two Help
		// items are two doors to one tab.
		if topic != "" {
			pane.help.radio.SetSelected(topic)
		}
		sh.tabs.Select(pane.item)
		return
	}
	names, bodies := sh.guideTopics()
	radio, body := guideReader(names, bodies, topic)
	// The chooser gets its own scrolling column and the text gets whatever is
	// left, which is the whole reason for the tab: the guide is longer than a
	// screen and wider than a dialog. As a popup it had a few hundred pixels over
	// the transcript it was meant to replace.
	left := container.NewVScroll(radio)
	left.SetMinSize(fyne.NewSize(180, 0))
	pane := newPane("Help", container.NewBorder(nil, nil, left, nil,
		container.NewScroll(body)))
	pane.help = &helpPane{radio: radio}
	sh.helpPane = pane
	sh.tabs.Append(pane.item)
	sh.tabs.Select(pane.item)
}

// closeGuide takes the guide tab away and forgets it, so the next Help click builds
// a fresh reader instead of selecting a tab that is no longer in the strip.
func (sh *shell) closeGuide() {
	pane := sh.helpPane
	if pane == nil {
		return
	}
	sh.helpPane = nil
	sh.removeItem(pane.item)
	sh.restoreFocus()
}

// guideReader builds the chooser and its pane. It is a function rather than five lines
// inside openGuide so the pair can be tested as objects: asserting on what landed in a
// canvas overlay means walking the toolkit's internal tree, and the widget that holds
// the text is the thing worth checking anyway.
func guideReader(names []string, bodies map[string]string, topic string) (*widget.RadioGroup, *widget.Label) {
	if bodies[topic] == "" {
		topic = names[0]
	}
	body := widget.NewLabel("")
	body.Wrapping = fyne.TextWrapWord
	// Selectable, because the usual reason to read about a setting or a chord is to
	// go and type it somewhere.
	body.Selectable = true
	// show renders one topic, choosing the face from the content. The generated
	// sheets are column-aligned text — chords, keys, defaults — and a proportional
	// font turns that alignment into noise, which is exactly what made this hard to
	// read when it was a popup. Prose topics keep the ordinary face.
	show := func(name string) {
		txt, ok := bodies[name]
		if !ok {
			return
		}
		mono := name == keysTopic || name == "settings"
		if mono {
			body.TextStyle = fyne.TextStyle{Monospace: true}
		} else {
			body.TextStyle = fyne.TextStyle{}
		}
		body.SetText(strings.TrimSpace(txt))
	}
	radio := widget.NewRadioGroup(names, show)
	show(topic)
	radio.SetSelected(topic)
	return radio, body
}

// copySelection is Edit ▸ Copy, and the only copy path that works everywhere in
// this window: a selectable body copies itself while it holds focus, but taking
// that focus is exactly what a card selection does, so ⌘C has to be answered above
// the focus - see shell.menus.
//
// It routes by *focus*, not by the selected tab, and after copying out of a card it
// puts the caret in the visible session's input, because a card holding focus
// swallows every keystroke (widget.focusSelectable's TypedKey and TypedRune are
// no-ops) and the input being typeable is not optional. The highlight goes with the
// focus - Fyne draws a selection only on the focused widget - so ⌘C doubles as the
// "copied" feedback; both halves cannot be had.
func (sh *shell) copySelection() {
	focus := sh.window.Canvas().Focused()
	sel, ok := focus.(interface{ SelectedText() string })
	if !ok {
		return
	}
	text := sel.SelectedText()
	if text == "" {
		return
	}
	// The app clipboard, not the window's: widget.selectable writes here, and the
	// two are different objects (per-window on Unix, a single-use stub in the test
	// driver, where writing it is silently invisible).
	sh.app.Clipboard().SetContent(text)
	if g := sh.selected(); g != nil && focus != fyne.Focusable(g.v.editor) {
		// Not ClearSelection: the focused object is widget.focusSelectable, and
		// only the RichText above it carries that method, so it is unreachable from
		// outside package widget. Losing the focus hides the rectangles anyway.
		sh.window.Canvas().Focus(g.v.editor)
	}
}
