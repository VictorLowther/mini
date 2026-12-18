package ui

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	// toolkit goroutine like the widget tree they mirror. sh.mu guards the
	// preferences below and the tab order waiting for the store, both of which a
	// background goroutine may read or write.
	sessions []*GUI
	tabs     *container.DocTabs
	// rail is the live-state column and split is the divider the human drags to
	// size it. Both belong to the window rather than to a tab: the rail speaks for
	// whichever session is in front, exactly as the title does, so there is one
	// widget tree to keep current instead of one per conversation.
	rail  *rail
	split *container.Split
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
	// agents is the store-backed list of every subagent under a parent. The
	// Agents pane lists rows, not attached GUIs; a GUI is looked up by id only
	// to say whether that row is running and whether its tab is showing.
	agents func(parentID string) []AgentSummary
	// agentCache holds the last off-canvas read of those rows, keyed by parent
	// id. Fyne walks the tree during layout, so the paint path reads this and
	// never opens the store.
	agentMu    sync.Mutex
	agentCache map[string][]AgentSummary
	// startDir is the directory mini was started in. It is the only thing an
	// empty window can suggest for a first session's working directory, and it
	// belongs to the window rather than to a session because the window outlives
	// every suggestion made from it.
	startDir string
	// setup is the wizard's seam: write this provider out. The pane asks and
	// validates; only the caller knows which file and which keys mean "configured".
	// reveal hands one memory file to the desktop's default handler. It is a seam for the
	// same reason opener and exporter are: without it, the only way to test the Memory pane's
	// Open button is to actually launch the desktop application on the machine running the
	// tests. Production gets revealFile; a test gets a recorder.
	reveal func(path string) error
	setup  func(SetupProvider) error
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
	// picker is the pane a dismiss button most plausibly means: the most recently
	// opened one that is not the guide. Every pane lives in `panes`; this is a
	// convenience, recomputed by rememberPicker rather than tracked, and it is what
	// a pane's Cancel reaches for when the front tab is not a pane at all.
	picker *pickerPane
	// helpPane is the guide's tab, kept beside `picker` rather than in front of
	// it because a reference is something you keep open next to the settings
	// editor you are reading it to use. It is the same entry in `panes` under the
	// guide's kind; the field stays because "is the guide open" is asked on its
	// own, and because the guide is the one pane that is never displaced.
	helpPane *pickerPane
	// panes is every pane tab the strip is holding, oldest first, each found by its
	// kind (see pickerPane.kind). It replaced one slot that every pane shared.
	// One slot was enforced by *ignoring the second request*: `showPane` re-selected
	// whatever was already there and said nothing, so a strip whose
	// settings editor was open answered a press of the "+" by showing the
	// settings editor, and Session ▸ Settings answered a press when the reopen
	// list was open by showing the reopen list. A door in the tab bar that opens
	// a different room is exactly what "clicking it does not always work" means,
	// so the kinds are registered side by side and each one is still
	// one-at-a-time: pressing the same door twice raises its tab instead of
	// stacking a second copy of the same thing.
	panes []*pickerPane

	// bar is the menu bar currently installed, and menuSig is the answer its
	// Session ▸ Skills submenu gives. Fyne's MenuItem carries a ChildMenu snapshot
	// and no way to ask for one lazily, so the bar is the only place that answer can
	// live - which means it has to be rebuilt whenever the answer moves, and these
	// two fields are what let the rebuild happen on the change rather than on every
	// click. See refreshMenus.
	bar     *fyne.MainMenu
	menuSig string

	// lastTitle is the window title last applied. It lives on the shell because
	// it describes the window: a tab that is not visible may not mark its own
	// title as applied, or it would never publish it when the human selects it.
	lastTitle string

	// baseCtx is the context every session's run descends from, captured by run
	// before the event loop starts. It is written once there and read only by
	// callbacks the canvas thread starts afterwards, so the post queue orders the
	// two - like sessions and tabs, it needs no lock.
	baseCtx context.Context

	// ticking says a tick's reads are still in flight. Like sessions and tabs it
	// is canvas-thread state - set inside a posted closure, cleared inside the
	// posted closure that ends the pass - and the goroutine it gates never reads it.
	ticking bool
	// shown is the strip's order waiting to reach the store, and shownBusy says a
	// writer goroutine is already on its way. Both under mu: written on the canvas,
	// read on the writer.
	shown     *displayedQueue
	shownBusy bool
	// shownDone is closed by the writer when it finds nothing left to write, which
	// is what quit() waits for. Rewritten with each writer it starts.
	shownDone chan struct{}

	mu       sync.Mutex
	thinking bool
	// quitting is set before app.Quit, so the cleanups cancelled runs post are
	// dropped instead of running inline on their own goroutines once Fyne has
	// drained its dispatch queue (fyne's glfw runOnMainWithWait). Nothing painted
	// after that reaches the screen.
	quitting atomic.Bool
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
		// fyne.Do, and it has to stay the non-waiting one. An open native menu
		// parks glfw.PollEvents, so nothing drains the queue until it closes
		// (docs/ux-audit-2026-11.md §14). A post that waited there would stall the
		// caller behind a menu the human is still reading - including the goroutine
		// streaming the model's reply, which posts from inside the read loop.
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
		agents:         o.Agents,
		deleter:        o.Deleter,
		setup:          o.Setup,
		setupCurrent:   o.SetupCurrent,
		settingsEdits:  o.SettingsEdits,
		settingsForm:   o.SettingsSections,
		resolveProject: o.ResolveProject,
		reveal:         revealFile,
	}
	if o.Post == nil {
		base := post
		sh.post = func(fn func()) {
			if sh.quitting.Load() {
				return
			}
			base(fn)
		}
	}
	sh.window = a.NewWindow("mini")
	// Dropping an image file on the window is the GUI's user-driven input. The
	// callback stays on the shell because the window belongs to it, while the
	// receiving session is whoever is selected when the drop lands.
	sh.window.SetOnDropped(func(_ fyne.Position, items []fyne.URI) {
		g := sh.selected()
		if g == nil || len(items) == 0 {
			return
		}
		paths := make([]string, 0, len(items))
		for _, item := range items {
			if item != nil {
				paths = append(paths, item.Path())
			}
		}
		g.attachImages(paths)
	})
	sh.tabs = container.NewDocTabs()
	sh.tabs.SetTabLocation(container.TabLocationTop)
	// CloseIntercept is a refusal, not a teardown: DocTabs puts an × on every tab
	// whether or not anything handles it, and close() runs the intercept
	// *instead of* removing the item (decision 15, consequence 1). So the intercept
	// owns the whole of closing - the guard, the removal and the cascade - and
	// nothing else in this file may remove a tab.
	sh.tabs.CloseIntercept = sh.closeTabFromStrip
	// The "+" is a trigger, not a factory: createTab returns nil, so DocTabs
	// appends nothing, and the tab appears when the session behind it does.
	sh.tabs.CreateTab = sh.createTab
	// Selecting a tab - by click, by ⌥→, by a spawn - is the moment the window's
	// two shared resources change hands: the keyboard and the title. Without this
	// the newly visible transcript has no focus owner (its predecessor was
	// removed from the canvas, which clears focus), and the human's next keystroke
	// goes to whichever input happens to hold it.
	sh.tabs.OnSelected = func(item *container.TabItem) {
		// Session ▸ Skills describes whoever is in front, so arriving at a tab -
		// a session or a pane - is when the bar has to catch up with the
		// selection. Deferred because the pane branch returns early, and a pane
		// in front is its own answer.
		defer sh.refreshMenus()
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
		// The rail describes whoever is now in front, so selection alone changes
		// what it must say - no state has moved, and the skip test in refresh is
		// what makes this free.
		sh.rail.refresh()
	}
	// The rail and its divider. The offset is a fraction, which is what makes a
	// restored layout a proportion rather than a pixel count: drag the rail to a
	// third of the window and it is a third of whatever window opens next.
	sh.rail = newRail(sh)
	// The conversation would happily shrink to nothing here - DocTabs reports no
	// minimum width worth the name - so the transcript's eighty-column floor is
	// enforced on the rail's side, which is the only side whose size changes
	// during a drag and therefore the only place a cap can run (see railSide, and
	// why it is not a MinSize).
	sh.split = container.NewHSplit(sh.tabs, nil)
	sh.split.Trailing = container.New(&railSide{split: sh.split}, sh.rail.content())
	// The stored number is the leading fraction, which is what a Split keeps; the
	// rail is the trailing side, so an unset preference reads back as
	// defaultSplitOffset and leaves the rail at its own minimum.
	sh.split.SetOffset(defaultSplitOffset)
	if ratio, chosen := loadRatio(o.Settings, settingRailOffset); chosen {
		sh.split.SetOffset(ratio)
	}
	sh.window.SetContent(sh.split)
	sh.installMenus()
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
	// Selecting a tab is a window-level event with three per-session consequences:
	// the attention marker comes off, the keyboard goes to the input now visible,
	// and that session's status - which its own ticks were not allowed to publish -
	// finally reaches the title. The strip's OnSelected callback does all three on a
	// *change*, and a DocTabs select is a silent no-op when the item is already
	// current - which is the ordinary case after a removal, because DocTabs moves
	// `current` itself without firing anything. So the work is done here as well,
	// rather than relied on: a marker that outlives the look is a marker that lies,
	// and a tab whose × raised it must answer the click like any other click.
	sh.tabs.Select(g.item)
	g.setAttention(false)
	g.v.focusEditor()
	g.v.refreshStatus()
	sh.refreshMenus()
}

// sessionByID finds a session this window is holding. The Agents tree needs it
// to walk a child's parent chain without importing the session package: the
// identities are strings here, and the host supplies them.
func (sh *shell) sessionByID(id string) *GUI {
	if id == "" {
		return nil
	}
	for _, g := range sh.sessions {
		if g.sessionID == id {
			return g
		}
	}
	return nil
}

// rootOf walks a session's parents to the top-level conversation it belongs
// to. A subagent cannot spawn a subagent, so this is one hop in practice; the
// loop only guards against a caller handing us a deeper tree than the host
// permits.
func (sh *shell) rootOf(g *GUI) *GUI {
	root := g
	for root != nil && root.parentID != "" {
		parent := sh.sessionByID(root.parentID)
		if parent == nil || parent == root {
			break
		}
		root = parent
	}
	return root
}

// agentNode is one subagent row in the Agents pane. A row comes from the
// store; gui is non-nil only when this window also holds that session, which
// is what lets the tree say "running" or "hidden" and toggle its tab.
type agentNode struct {
	id      string
	label   string
	created int64
	gui     *GUI
}

func (n agentNode) name() string {
	if n.gui != nil {
		return n.gui.name()
	}
	return n.label
}

func (n agentNode) running() bool { return n.gui != nil && n.gui.loopRunning() }

func (n agentNode) shown() bool { return n.gui != nil && n.gui.shown }

// refreshAgents reads a parent's subagent rows off the canvas and publishes
// them for the tree. A failed or absent read leaves the last answer standing:
// an Agents pane that briefly shows an older history is better than one that
// claims the session never had helpers.
func (sh *shell) refreshAgents(parentID string) {
	if sh.agents == nil || parentID == "" {
		return
	}
	rows := sh.agents(parentID)
	sh.agentMu.Lock()
	if sh.agentCache == nil {
		sh.agentCache = make(map[string][]AgentSummary)
	}
	sh.agentCache[parentID] = rows
	sh.agentMu.Unlock()
}

// agentList is the paint path's read of the last off-canvas refresh.
func (sh *shell) agentList(parentID string) []AgentSummary {
	sh.agentMu.Lock()
	defer sh.agentMu.Unlock()
	return sh.agentCache[parentID]
}

// agentTree answers the Agents rail section: the top-level session of whoever
// is in front, and every subagent row stored under it, newest first. The rows
// are the source of truth, not the attached GUIs - a finished helper is still
// part of the session's history. The answer depends on the root, not on which
// transcript is selected, so clicking a child does not change the tree.
func (sh *shell) agentTree() (*GUI, []agentNode) {
	// Fyne walks a tree during layout, which a shell built for a geometry test
	// may do before its tab strip exists. No strip means no selected session
	// and therefore no tree to draw.
	if sh.tabs == nil {
		return nil, nil
	}
	root := sh.rootOf(sh.selected())
	if root == nil {
		return nil, nil
	}
	attached := make(map[string]*GUI)
	for _, g := range sh.sessions {
		if g.sessionID != "" {
			attached[g.sessionID] = g
		}
	}
	var children []agentNode
	if sh.agents == nil {
		// A window with no store has only live sessions to show. Without
		// this, a hand-built GUI would have an Agents pane that never saw
		// the children its own shell attached.
		for i := len(sh.sessions) - 1; i >= 0; i-- {
			g := sh.sessions[i]
			if g == root || sh.rootOf(g) != root {
				continue
			}
			children = append(children, agentNode{id: agentNodeID(g), gui: g, created: int64(i)})
		}
	} else {
		for _, row := range sh.agentList(root.sessionID) {
			if row.ID == "" || row.ID == root.sessionID {
				continue
			}
			children = append(children, agentNode{
				id: row.ID, label: row.Title, created: row.CreatedAt, gui: attached[row.ID],
			})
		}
	}
	sort.SliceStable(children, func(i, j int) bool { return children[i].created > children[j].created })
	return root, children
}

// showAgentTab and hideAgentTab are the tree's toggle. They change only tab
// membership: the session, its run and its transcript stay alive, which is the
// difference between hiding a child and closing it.
func (sh *shell) showAgentTab(g *GUI) {
	if g == nil || g.shown || g.item == nil {
		return
	}
	sh.tabs.Append(g.item)
	g.shown = true
	sh.recordDisplayed()
	sh.selectTab(g)
}

func (sh *shell) hideAgentTab(g *GUI) {
	if g == nil || !g.shown || g.item == nil {
		return
	}
	if sh.tabs.Selected() == g.item {
		if root := sh.rootOf(g); root != nil && root.shown && root.item != nil {
			sh.tabs.Select(root.item)
		}
	}
	sh.removeItem(g.item)
	g.shown = false
	sh.recordDisplayed()
	sh.refreshMenus()
}

func (sh *shell) toggleAgentTab(g *GUI) {
	if g == nil {
		return
	}
	if g.shown {
		sh.hideAgentTab(g)
	} else {
		sh.showAgentTab(g)
	}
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

// shownPlace is one tab's place in the strip, as the store records it: 1-based, and
// 0 meaning "no window is showing this".
type shownPlace struct {
	id    string
	order int
}

// displayedQueue is the strip's order waiting to be written, and it is one slot
// rather than a queue of snapshots on purpose: every write restates the whole strip,
// so an older snapshot is not an earlier fact, it is a wrong one. The ids to clear
// are kept apart because they name tabs that are already gone from the snapshot.
type displayedQueue struct {
	clear  []string
	places []shownPlace
}

// recordDisplayed hands the strip's contents to a writer goroutine so the next window
// can restore them in this order. It runs on attach and on close - the only two things
// that can change the answer - and renumbers every tab rather than writing the one
// that moved: the write is a handful of UPDATEs against a handful of tabs, and it is
// what keeps the column a true record instead of a pile of positions no window ever
// held.
//
// The writing does not happen here, because a write is the one statement WAL cannot
// let through: measured against another process holding the write lock, a read on
// this store returned in 0ms while a write waited the full busy_timeout - thirty
// seconds (session.Open) - and then failed with "database is locked". And this runs
// where a click is answered - on attach, which
// is what a startup restore does once per tab while those sessions are also starting,
// and on close. A canvas that waits on the store is a window whose "+" does not
// answer, so the strip is snapshotted here and the write happens on a goroutine, one
// writer at a time, always given the newest snapshot.
//
// A session with no id is skipped, not zeroed. Its row may not exist yet, and
// writing 0 would be a positive claim that no window holds it - the opposite of
// the truth, and the kind of wrong that silently deletes somebody's session from
// next launch.
func (sh *shell) recordDisplayed() {
	if sh.display == nil {
		return
	}
	sh.queueDisplayed("", sh.placesNow())
}

// forgetDisplayed marks one session as no longer displayed, which is what "closed"
// means, and restates the rest of the strip around it. Cleared before the renumber,
// and before quit()'s last-tab path, so a window shut by its final tab leaves no tab
// to resurrect.
func (sh *shell) forgetDisplayed(g *GUI) {
	if sh.display == nil || g == nil || g.sessionID == "" {
		return
	}
	sh.queueDisplayed(g.sessionID, sh.placesNow())
}

// placesNow is the strip as a write, taken on the canvas, where only the canvas may
// read the tab order. It walks the strip, not sessions: a revealed child is
// appended to the strip while its attach order stays put, so writing the latter
// would give the next launch a different order from the one just on screen.
func (sh *shell) placesNow() []shownPlace {
	places := make([]shownPlace, 0, len(sh.tabs.Items))
	order := 0
	for _, item := range sh.tabs.Items {
		g := sh.sessionOf(item)
		// A pane has no session, and a hidden subagent has no tab. Neither belongs
		// in the stored strip: giving a child a position would open a tab for it
		// on the next launch, against the rule that children start in Agents.
		if g == nil || g.sessionID == "" || !g.shown {
			continue
		}
		order++
		places = append(places, shownPlace{id: g.sessionID, order: order})
	}
	return places
}

// displayFlushWait is how long quit() waits for a pending tab-order write. Leaving is
// the human's last command, so a store that will not answer must not be able to hold
// the window open - and a lost write costs the next launch its tab positions, which
// is a bad outcome but not a reason to be stuck.
const displayFlushWait = 2 * time.Second

// queueDisplayed folds one more strip snapshot into the pending write and starts the
// writer if nobody is running. It is called on the canvas and does no I/O itself.
func (sh *shell) queueDisplayed(clear string, places []shownPlace) {
	sh.mu.Lock()
	if sh.shown == nil {
		sh.shown = &displayedQueue{}
	}
	if clear != "" {
		sh.shown.clear = append(sh.shown.clear, clear)
	}
	sh.shown.places = places
	var done chan struct{}
	if !sh.shownBusy {
		// Nobody is writing, so this pass owns the channel quit() waits on. A
		// writer that is already running will find this snapshot when it loops.
		done = make(chan struct{})
		sh.shownDone = done
		sh.shownBusy = true
	}
	sh.mu.Unlock()
	if done != nil {
		go sh.writeDisplayed(done)
	}
}

// writeDisplayed drains the strip's order to the store until nothing is waiting.
// Clears go first: an id closed and then reopened - a restore, a reopen picker - is
// named by both, and the strip's order is the answer that has to survive.
func (sh *shell) writeDisplayed(done chan struct{}) {
	for {
		sh.mu.Lock()
		q := sh.shown
		sh.shown = nil
		sh.mu.Unlock()
		if q == nil {
			sh.mu.Lock()
			sh.shownBusy = false
			sh.mu.Unlock()
			close(done)
			return
		}
		for _, id := range q.clear {
			if err := sh.display.SetShownOrder(id, 0); err != nil {
				slog.Warn("session store: could not clear the closed tab", "session", id, "err", err)
			}
		}
		for _, p := range q.places {
			if err := sh.display.SetShownOrder(p.id, p.order); err != nil {
				// Losing the memory is not worth interrupting a session for: the
				// transcript, the jobs and the run are all unaffected, and the
				// next write restates the whole strip.
				slog.Warn("session store: could not record the open tab",
					"session", p.id, "err", err)
			}
		}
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
		sh.post(sh.tick)
	}
}

// tick is one pass of that refresh, and it is why the strip answers the mouse while
// a run is going. Everything the pass needs is a read: the registry's live count,
// one job row per card, and the tail of every log a command is still writing. The
// reads queue behind the runs' writes whenever the store has only the one connection
// in use, and a result file is as large as the command has made it, so a pass that
// ran where the clicks are answered was a window that stopped answering clicks.
//
// The canvas therefore only says what needs reading and paints what comes back; the
// reading happens on a goroutine. One pass is in flight at a time, because a second
// queued behind a slow disk would only arrive later still, and the pile-up is how a
// lagging store turns into a window that never catches up.
func (sh *shell) tick() {
	if sh.ticking {
		return
	}
	type pass struct {
		g    *GUI
		asks []cardAsk
		live int
	}
	var want []pass
	for _, g := range sh.sessions {
		asks := g.v.cardAsks()
		if !g.loopRunning() && len(asks) == 0 && g.liveJobs() == 0 {
			continue // nothing can have changed: no turn, no work
		}
		want = append(want, pass{g: g, asks: asks})
	}
	if len(want) == 0 {
		return
	}
	var agentRoot string
	if root := sh.rootOf(sh.selected()); root != nil {
		agentRoot = root.sessionID
	}
	sh.ticking = true
	go func() {
		sh.refreshAgents(agentRoot)
		done := make([]pass, 0, len(want))
		for _, p := range want {
			// Both reads block, which is the whole reason they are here.
			p.asks, p.live = readCards(p.g, p.asks), p.g.refreshLiveJobs()
			done = append(done, p)
		}
		sh.post(func() {
			sh.ticking = false
			for _, p := range done {
				if !sh.has(p.g) {
					continue // the tab was closed while its reads were in flight
				}
				p.g.v.applyCards(p.asks)
				p.g.v.refreshStatus()
				p.g.refreshLabel(p.live)
			}
			// After the reads land, because the rail paints from what they
			// published and never queries anything itself.
			sh.rail.refresh()
		})
	}()
}

// flushDisplayed waits for the strip's order to reach the store. Quit is the only
// caller: the whole point of writing off the canvas is that the canvas never waits,
// but a window that leaves while its writer is still running would forget the tabs it
// just closed.
func (sh *shell) flushDisplayed() {
	sh.mu.Lock()
	done := sh.shownDone
	sh.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(displayFlushWait):
		slog.Warn("session store: the tab order did not reach the store before the window closed")
	}
}

// has reports whether this session still has a tab. A read started on the tick's
// goroutine can finish after the human closed the tab, and the answers it brings
// back belong to a transcript nobody is looking at.
func (sh *shell) has(g *GUI) bool { return slices.Contains(sh.sessions, g) }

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
	if sh.quitting.Load() {
		sh.mu.Unlock()
		return
	}
	sh.quitting.Store(true)
	sessions := append([]*GUI(nil), sh.sessions...)
	sh.mu.Unlock()

	// The tab order is the last thing a window owns that outlives it, and it now
	// reaches the store on a goroutine: wait for that write, or the tabs the human
	// just closed come back on the next launch.
	sh.flushDisplayed()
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
		// Both dividers, from wherever they stand now. Ratios, because that is
		// what a Split stores, and skipped while still at the default: a position
		// nobody dragged must not be pinned as a preference (see saveRatio).
		if sh.split != nil {
			saveRatio(sh.settings, settingRailOffset, sh.split.Offset)
		}
		if sh.rail != nil {
			sh.rail.saveSectionOffsets()
		}
		if g := sh.selected(); g != nil {
			saveRatio(sh.settings, settingInputOffset, g.v.inputOffset())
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

// The pane kinds, each named for the door that opens it. They are the registry keys
// *and* the tab titles - newPane takes the title as the kind, and a pane is worth one
// tab, so the words the human reads are enough to tell one from another. They are
// constants because a guard that asks for "settings" and a pane titled "Settings" are
// two panes that never meet.
const (
	newSessionKind = "new session"
	guideKind      = "Help"
	settingsKind   = "settings"
	goalKind       = "set goal"
	setupKind      = "set up mini"
	rememberKind   = "remember"
	memoryKind     = "memory"
)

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
	// One form at a time - but *this* form. Asking for a new session when the
	// settings editor is open used to show the settings editor, which is how a
	// press of the "+" came to look like a dead button.
	if open := sh.pane(newSessionKind); open != nil {
		sh.raisePane(open)
		return nil
	}
	// The item goes back to DocTabs and it appends: that is the CreateTab contract.
	return sh.registerPane(newPane(newSessionKind, sh.newSessionForm())).item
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
	sh.showPane(newPane(newSessionKind, sh.newSessionForm()))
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

// setGoalPane is Session ▸ Set goal…, the window's way of naming the destination
// of a conversation that is already running.
//
// It exists because the destination has exactly one author, and the map enforces
// that by not offering the field to the model at all (docs/polya-rewrite.md
// §2.5) - which is only a workable rule if the human has somewhere to put it.
// Without this pane the sole writer would be `--goal` at launch, and a session
// whose goal becomes clear only halfway through would have no way to say so.
//
// A pane rather than a prompt for the same reason the new-session form is one: the
// human needs a Cancel that is not "press escape and hope", and the current words
// have to be visible to be edited.
func (sh *shell) setGoalPane() {
	g := sh.selected()
	if g == nil || g.loop == nil {
		if g != nil {
			g.v.noteLocal("no session is showing, so there is nothing to set a goal for")
		}
		return
	}
	if open := sh.pane(goalKind); open != nil {
		sh.raisePane(open)
		return
	}
	sh.showPane(newPane(goalKind, sh.goalForm(g)))
}

// goalForm is the one-field form. A multi-line entry, because a destination that
// fits on one line is usually a task title rather than a condition.
func (sh *shell) goalForm(g *GUI) fyne.CanvasObject {
	entry := widget.NewMultiLineEntry()
	entry.SetPlaceHolder("what would count as done, in your own words")
	entry.SetText(g.loop.GoalText())
	commit := func(text string) { go sh.applyGoal(g, text) }
	set := func() { commit(entry.Text) }
	entry.OnSubmitted = func(string) { set() }
	buttons := container.NewHBox(
		widget.NewButtonWithIcon("Set goal", theme.ConfirmIcon(), set),
		widget.NewButtonWithIcon("Clear", theme.DeleteIcon(), func() { commit("") }),
		widget.NewButtonWithIcon("Cancel", theme.CancelIcon(), sh.closePicker),
	)
	return container.NewBorder(nil, buttons, nil, nil, container.NewVBox(
		widget.NewLabel("The destination for this session. The agent can record what it understands "+
			"by it, but it cannot rewrite this."), entry))
}

// applyGoal writes the goal off the canvas thread - SetGoal touches the store -
// and reports the outcome where the window reports everything else. A silent
// success would be the worse half of this: the human has to see the words the map
// now holds, because those are the words the session will be judged against.
func (sh *shell) applyGoal(g *GUI, text string) {
	err := g.loop.SetGoal(text)
	sh.post(func() {
		sh.restoreFocus()
		switch {
		case err != nil:
			g.v.noteLocal("could not set the goal: " + err.Error())
		default:
			sh.closePicker()
			if strings.TrimSpace(text) == "" {
				g.v.noteLocal("goal cleared: the map will ask what counts as done")
				return
			}
			g.v.noteLocal("goal set: " + text)
		}
	})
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

// closeTabFromStrip is the tab's own × - the CloseIntercept, so it sees only presses
// on the strip - and it is the only place that refuses to destroy a session the human
// is not looking at.
//
// DocTabs draws the close icon *inside* the tab button: it occupies the right-hand
// 28 pixels of a tab whose label is clipped to twenty runes, so it is between a third
// and a half of the tab, and it becomes live the moment the pointer enters - which is
// the state a pointer is always in when it clicks. A press meant for a background
// session therefore lands on that session's × often enough to matter, and closing
// cascades: the turn, its jobs, its children, and the tab's place in the next
// window's restore. A tab you are reading can be closed with its ×, exactly as
// before; a tab you are not reading is raised by the press, so the click always does
// the thing the human was looking at the tab for, and the note that explains a
// refused close lands in a transcript they can see.
func (sh *shell) closeTabFromStrip(item *container.TabItem) {
	if g := sh.sessionOf(item); g != nil && sh.tabs.Selected() != item {
		sh.selectTab(g)
		return
	}
	sh.closeTab(item)
}

// closeTab owns a teardown: the guard, the removal, and the session's own ending. ×
// on a session that is still working needs a second press, because closing cascades -
// the session's turn, its background jobs and its children all go with it (decision 11)
// - and a stray click must not end a run twenty minutes into a training job. The
// transcript survives either way: it is in the store, and the tab is only a view of it.
//
// It is also what the menu's ⌘W reaches for, which is why it closes any session, in
// front or not: a keystroke naming a session is not the mis-click this whole change is
// about, and "close the tab I am not looking at" is a legitimate thing to want to do on
// purpose - it is only wrong as a side effect of wanting to *read* it.
func (sh *shell) closeTab(item *container.TabItem) {
	g := sh.sessionOf(item)
	if g == nil {
		// An abandoned pane closes like the form it is. Every pane is registered,
		// so none of them can outlive the thing that would release it - a tab that
		// answered its own × with nothing was the other way this failed.
		sh.closePane(sh.paneOf(item))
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
	// The bar may be describing the tab that just went away.
	sh.refreshMenus()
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
// openList once: one tab per verb, a fetch off the canvas, rows filled by the same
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

// openList puts a session list in the strip and fills it - or raises the list of that
// verb that is already open, because one door presses twice.
func (sh *shell) openList(p listPane) {
	if open := sh.pane(p.title); open != nil {
		sh.raisePane(open) // one list per verb; a second press shows the one already open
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
	// reason the registry holds a pane rather than a tab.
	pane := newPane(p.title, view.content())
	pane.view = view
	sh.showPane(pane)

	// The candidate list is a database read, so it is fetched off the canvas and
	// posted back - the same shape as the opener and the exporter.
	go func() {
		found := p.fetch()
		sh.post(func() {
			if !sh.stillOpen(pane) {
				// Cancelled, or replaced by another list of the same kind, while
				// the read was in flight. Filling it would repaint a pane the human
				// has left and, for a list of two hundred, cost the work of building
				// it.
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
	if open := sh.pane(setupKind); open != nil {
		sh.raisePane(open)
		return
	}
	view := sh.newSetupPane(sh.setupCurrent)
	pane := newPane(setupKind, view.root)
	pane.setup = view
	sh.showPane(pane)
}

// openSettings is Session > Settings: the editor, in a tab of its own.
//
// It is a tab rather than a dialog for the reason it was asked for: a setting worth
// changing is usually worth changing while something is running, and a modal would
// either stop the conversation the human is watching or hide the pane behind it. The
// strip already carries non-conversation tabs -- the wizard, the reopen list, the
// collection list -- and the editor belongs beside them: reachable from any session,
// editable while none of them is idle, and closable like any other tab.
//
// One tab per kind, like every other pane: re-opening shows the one already open, so
// a second set of reads is not started and the human is not asked to choose between
// two forms editing the same scope - and a press of this door cannot be answered by
// somebody else's pane.
func (sh *shell) openSettings() {
	if sh.settingsEdits == nil || len(sh.settingsForm) == 0 {
		if g := sh.selected(); g != nil {
			g.v.noteLocal("this window has no settings to edit")
		}
		return
	}
	if open := sh.pane(settingsKind); open != nil {
		sh.raisePane(open)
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
	pane := newPane(settingsKind, view.root)
	pane.settings = view
	sh.showPane(pane)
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

// reopenPicker is Session > Reopen: a tab in the strip, filled with the
// sessions this window could take back up, filtered as you type, each with a box to
// check and a Restore button pinned to the bottom of the pane.
//
// It reuses sh.picker rather than opening a dialog because that is what the "+"
// established - one tab of each kind, in the tab list, dismissible like any tab -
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

// pickerPane is one tab in the strip that is not a session: what it is, the tab
// DocTabs holds, the view inside it when there is one, and what to do when it closes.
//
// These travel together on purpose. A bare TabItem cannot be released, because nothing
// can tell what was built inside it; a bare view has no tab to remove. And an in-flight
// fetch needs to know whether the pane it was reading for is *still* the pane of its
// kind - a candidate list that arrives after the human cancelled and opened another must
// not populate the dead one, which is exactly what comparing the pane's identity gives
// you for free (see stillOpen).
//
// kind is the registry key, and the rule it carries is one tab per kind: two panes of
// one kind are the same door pressed twice, and two panes of different kinds are two
// doors that both have to open. It is the tab's title, because each door already words
// its tab differently.
type pickerPane struct {
	kind string
	item *container.TabItem
	view *sessionPicker // nil for a form that has no list, like the "+"
	// settings is the settings editor, when this pane is one. It is registered the
	// same way as every other pane because it is one the human can walk away from
	// with a read in flight, and the read has to notice.
	settings *settingsPane
	// setup is the wizard, when this pane is one - a third kind of thing with the
	// same reason attached, since a wizard is walked away from mid-flight and the
	// network requests it started have to notice too.
	setup *setupPane
	// help is the guide, when this pane is one. It is in the registry for the same
	// reason: something the human opens, leaves open while reading a card, and
	// closes with the tab.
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

// ------------------------------------------------------------------- panes --
//
// A pane is a tab that is not a conversation: the "+" form, the reopen list, the
// collection list, the wizard, the settings editor, the guide. They are registered
// in sh.panes by kind, which is what makes every door in the strip open the room it
// advertises - and each kind is still one-at-a-time, because pressing the same door
// twice raises its tab instead of stacking a second copy of the same form.

// pane returns the open pane of this kind, or nil when none is showing.
func (sh *shell) pane(kind string) *pickerPane {
	return sh.paneAt(sh.panes, func(p *pickerPane) bool { return p.kind == kind })
}

// paneOf maps a tab back to the pane it holds, or nil for a session tab.
func (sh *shell) paneOf(item *container.TabItem) *pickerPane {
	if item == nil {
		return nil
	}
	return sh.paneAt(sh.panes, func(p *pickerPane) bool { return p.item == item })
}

func (sh *shell) paneAt(list []*pickerPane, match func(*pickerPane) bool) *pickerPane {
	for _, p := range list {
		if match(p) {
			return p
		}
	}
	return nil
}

// stillOpen reports whether this pane is still the registered pane of its kind. An
// in-flight read asks exactly this question: a candidate list that lands after the
// human closed the pane it was read for - or after a second one of the same kind
// replaced it - must not paint over a tab nobody asked to refill.
func (sh *shell) stillOpen(pane *pickerPane) bool {
	return sh.pane(pane.kind) == pane
}

// registerPane puts a pane in the registry without touching the strip. It is the
// "+" door's path: CreateTab hands its item back to DocTabs, which appends it, and
// appending here as well leaves two copies that one removal cannot clear.
func (sh *shell) registerPane(pane *pickerPane) *pickerPane {
	if old := sh.pane(pane.kind); old != nil {
		// One of each: the previous copy goes away with its view released, so a
		// reopened list is a fresh read rather than the stale one you left.
		sh.closePane(old)
	}
	sh.panes = append(sh.panes, pane)
	sh.rememberPicker()
	return pane
}

// rememberPicker keeps `picker` pointing at the pane a dismiss button most plausibly
// means: the most recently opened one that is not the guide, which is read beside
// the others rather than instead of them. It is recomputed rather than tracked so it
// cannot disagree with the registry.
func (sh *shell) rememberPicker() {
	sh.picker, sh.helpPane = nil, nil
	for _, p := range sh.panes {
		if p.kind == guideKind {
			sh.helpPane = p
		} else {
			sh.picker = p
		}
	}
}

// raisePane brings a pane's tab to the front. A DocTabs Select on an item the strip
// does not hold is a silent no-op, and a silent no-op in a tab bar is a dead button,
// so a pane that somehow lost its tab gets it back here rather than doing nothing.
func (sh *shell) raisePane(pane *pickerPane) {
	if pane == nil {
		return
	}
	if slices.Index(sh.tabs.Items, pane.item) < 0 {
		sh.tabs.Append(pane.item)
	}
	sh.tabs.Select(pane.item)
}

// showPane puts a pane in the strip and in front of the human, or raises the one of
// its kind that is already open. Every door that opens a pane comes through here or
// through registerPane, so "one of each kind, always reachable" is a property of the
// shell rather than something each caller has to remember.
func (sh *shell) showPane(pane *pickerPane) *pickerPane {
	if open := sh.pane(pane.kind); open != nil {
		sh.raisePane(open)
		return open
	}
	sh.registerPane(pane)
	sh.tabs.Append(pane.item)
	sh.tabs.Select(pane.item)
	return pane
}

// closePane takes a pane out of the strip and lets go of what was built inside it.
// Everything that ends one - the Cancel button, a restore that started from it, the
// tab's own × - goes through here, so a pane is released the same way whoever left it
// did.
func (sh *shell) closePane(pane *pickerPane) {
	if pane == nil {
		return
	}
	sh.panes = slices.DeleteFunc(sh.panes, func(p *pickerPane) bool { return p == pane })
	sh.rememberPicker()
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

// closePicker takes away the pane the human is looking at, and the most recently
// opened one when the front tab is a session. It is what a pane's own dismiss button
// calls.
func (sh *shell) closePicker() {
	pane := sh.paneOf(sh.tabs.Selected())
	if pane == nil || pane.kind == guideKind {
		pane = sh.picker
	}
	sh.closePane(pane)
}

// newPane is the ordinary case: a title, a widget, and whoever built it holding the
// view for release and re-filling. The title is also the pane's kind, so each door's
// own words are what keep its tab unique.
func newPane(title string, content fyne.CanvasObject) *pickerPane {
	return &pickerPane{kind: title, item: container.NewTabItem(title, content)}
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

// restoreAgent opens a historical subagent row from the Agents pane. It uses
// the same restorer as Session > Reopen, but stops short of startSession: the
// human is here to read an ended transcript, not to hand that helper a new
// task. The tab is shown because a subagent attaches without one.
func (sh *shell) restoreAgent(id, label string) {
	if id == "" || sh.restorer == nil {
		return
	}
	held := sh.held() // OnSelected is on the canvas thread, where held belongs
	if held[id] {
		if g := sh.sessionByID(id); g != nil {
			sh.post(func() { sh.showAgentTab(g) })
		}
		return
	}
	go func() {
		set, err := sh.restorer(id)
		if err != nil {
			sh.reportRestore(label, err)
			return
		}
		for _, o := range set {
			if held[o.SessionID] {
				continue
			}
			g, err := sh.openSession(o)
			if err != nil {
				sh.reportRestore(label, err)
				continue
			}
			sh.post(func() {
				g.prepareTranscript()
				sh.showAgentTab(g)
				// The restore is for reading, not for starting work: paint
				// the stored turns and land on the newest one, the same way
				// the first frame of a resumed session does.
				g.v.pinned = true
				g.v.follow()
				g.v.refreshStatus()
				if sh.rail != nil {
					sh.rail.refresh()
					sh.rail.agentsTree.Refresh()
				}
			})
		}
	}()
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

// selectOffset steps through the visible tabs by d and wraps, so ⌥→ and ⌥← cycle
// instead of dead-ending. It walks the strip, not sessions: a child revealed later
// sits at the end of sessions but not of the strip, and navigating attach order
// makes the keys disagree with what is on screen.
func (sh *shell) selectOffset(d int) {
	items := sh.tabs.Items
	n := len(items)
	if n < 2 {
		return
	}
	i := slices.Index(items, sh.tabs.Selected())
	if i < 0 {
		i = 0
	}
	for range n {
		i = (i + d + n) % n
		if g := sh.sessionOf(items[i]); g != nil && g.shown {
			sh.selectTab(g)
			return
		}
	}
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
	if g == nil || g.cfg == nil || g.cfg.Mode.Get() == mode {
		return
	}
	g.cfg.Mode.Set(mode)
	if g.ruleSaver != nil {
		if err := g.ruleSaver(g.cfg.PermissionRules()); err != nil {
			g.v.noteLocal("Mode changed for this run only: " + err.Error())
		}
	}
	g.v.noteLocal("Mode: " + mode + " — " + modeGloss(mode))
	// The title already carries the mode; the menu carries the checkmark. Both
	// are per-selection, and menus() reads the selected session as it builds - so
	// this one reinstalls unconditionally, checkmarks included, rather than asking
	// the Skills submenu whether it moved.
	g.v.refreshStatus()
	sh.installMenus()
}

// ------------------------------------------------------------------- menus --

// installMenus builds the menu bar and puts it on the window, remembering both.
func (sh *shell) installMenus() {
	sh.bar = sh.menus()
	sh.menuSig = sh.skillsSignature()
	sh.window.SetMainMenu(sh.bar)
}

// refreshMenus reinstalls the menu bar when the one thing in it that depends on
// runtime state - Session ▸ Skills - would now say something different.
//
// It exists because that submenu is a snapshot. The bar is built once, in newShell,
// when the window has no sessions at all, and nothing rebuilt it when the first tab
// arrived: two conversations open, and Session ▸ Skills still said "No session is
// open", because the answer it shows is the one that was true before either existed.
// A readout that lies about the present is worse than one that is missing, and the
// menu is the only place a human can ask this question at all.
//
// So every event that can move the answer - a tab attached, closed or selected, a
// tool row that might have read a skill - calls this, and the signature comparison
// keeps the cost to the moments where the menu genuinely changes.
func (sh *shell) refreshMenus() {
	if sig := sh.skillsSignature(); sig != sh.menuSig {
		sh.installMenus()
	}
}

// skillsSignature is what Session ▸ Skills would say right now, as one comparable
// string: the labels of its items, with their disabled and ticked state. Comparing
// the answer rather than guessing at what could have changed it is what makes the
// guard exact - a new tab, a closed tab, a switch to a pane and a skill read partway
// through a turn all land here, and none of them needs to be enumerated.
func (sh *shell) skillsSignature() string {
	var b strings.Builder
	for _, it := range sh.skillItems() {
		b.WriteString(it.Label)
		if it.Disabled {
			b.WriteByte('\xd1')
		}
		if it.Checked {
			b.WriteByte('\xd2')
		}
		b.WriteByte('\xd3')
	}
	return b.String()
}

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
	compact := fyne.NewMenuItem("Compact now", func() {
		g := sh.selected()
		if g == nil || !g.loopRunning() {
			return
		}
		g.loop.RequestCompaction()
		g.v.noteLocal("compaction armed: runs before the model's next turn")
	})
	// Compaction belongs to the session like the mode does, so it takes the next
	// option chord in the same family. The item is the shortcut's action as well
	// as the menu's: a chord that called a copy of the handler could drift from
	// what the menu promises, including the note that says the request is armed.
	compact.Shortcut = &desktop.CustomShortcut{KeyName: fyne.Key4, Modifier: fyne.KeyModifierAlt}
	run.Items = append(run.Items, compact)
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
			mi.Checked = g.cfg.Mode.Get() == item.mode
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
	// New session had no menu item at all: the strip's "+" was the only way in,
	// which left two holes at once. The chord is the obvious one - ⌘W closes a
	// session and ⌥ arrows move between them, so opening one was the single
	// session action with no key. The other is quieter: this sheet is generated
	// from these items, so a command that lives only under the mouse is missing
	// from the list of things the window says it can do.
	newItem := fyne.NewMenuItem("New session\u2026", sh.newSessionPane)
	newItem.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyN, Modifier: fyne.KeyModifierShortcutDefault}
	next := fyne.NewMenuItem("Next session", func() { sh.selectOffset(1) })
	next.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyRight, Modifier: fyne.KeyModifierAlt}
	prev := fyne.NewMenuItem("Previous session", func() { sh.selectOffset(-1) })
	prev.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyLeft, Modifier: fyne.KeyModifierAlt}
	export := fyne.NewMenuItem("Export this session's trajectory", func() {
		if g := sh.selected(); g != nil {
			g.export("")
		}
	})
	goal := fyne.NewMenuItem("Set goal\u2026", func() { sh.setGoalPane() })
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
	// Memory is a submenu rather than three flat items for the same reason Skills is:
	// its contents describe whoever is in front, so they belong behind one door that can
	// say "no session is open" in one place instead of three greyed lines.
	memoryItem := fyne.NewMenuItem("Memory", nil)
	memoryItem.ChildMenu = fyne.NewMenu("Memory", sh.memoryItems()...)
	promoteItem := fyne.NewMenuItem("Promote", nil)
	promoteItem.ChildMenu = fyne.NewMenu("Promote", sh.promoteItems()...)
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
		fyne.NewMenu("Session", newItem, next, prev, goal, pause, export, skillsItem, memoryItem, promoteItem,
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
	if g == nil {
		// Two different facts, and this menu used to claim the first one while
		// sessions were open behind a pane tab: nothing is open, versus something
		// is open and is not what is in front.
		if len(sh.sessions) > 0 {
			return []*fyne.MenuItem{
				disabledItem("No session is showing"),
				disabledItem("The tab in front is not a conversation."),
			}
		}
		return []*fyne.MenuItem{disabledItem("No session is open")}
	}
	if g.loop == nil {
		return []*fyne.MenuItem{disabledItem("This session has no skill catalog")}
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

// refreshSkillsMenu is the per-session cue that Session ▸ Skills may now say
// something new: it runs on the toolkit thread, posted from a tool row's
// announcement rather than from the agent goroutine. Whether anything did change is
// the shell's question - it compares the submenu's answer against the installed
// bar's - so a session that is not in front, or a tool call that named no skill,
// costs the comparison and nothing more.
func (g *GUI) refreshSkillsMenu() { g.sh.refreshMenus() }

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
// for manual compaction needs to find it under Run, and a sheet of keystrokes alone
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
	if pane := sh.pane(guideKind); pane != nil {
		// Already open: move it to the requested topic and bring it forward,
		// rather than stacking a second copy of the same document. The two Help
		// items are two doors to one tab.
		if topic != "" {
			pane.help.radio.SetSelected(topic)
		}
		sh.raisePane(pane)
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
	pane := newPane(guideKind, container.NewBorder(nil, nil, left, nil,
		container.NewScroll(body)))
	pane.help = &helpPane{radio: radio}
	sh.showPane(pane)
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
