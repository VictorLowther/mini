package ui

import (
	"fmt"
	"image/color"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/VictorLowther/mini/model"
)

// layoutProbe logs, once per width change, the size every surface in the column
// was actually handed (MINI_DEBUG_LAYOUT=1, DEBUG level so it lands in
// --log-file). It changes nothing about rendering: the widths reported here were
// the only trustworthy measurement of a real drag in this whole investigation,
// and they exonerated the layout chain.
var layoutProbe = os.Getenv("MINI_DEBUG_LAYOUT") != ""

// isMacOS picks the platform-conventional modifier for the GUI's chords
// (Fyne's KeyModifierShortcutDefault already is ⌘ on macOS and Ctrl
// elsewhere; the copy-shortcut quirk below is the driver's own routing).
const isMacOS = runtime.GOOS == "darwin"

// thinkingMods is the thinking-toggle modifier chord per platform: Ctrl on
// its own everywhere except macOS, where plain ⌘T stays free for future tabs
// and the Control-Command form is used (Option chords would also insert their
// characters into the entry).
func thinkingMods() fyne.KeyModifier {
	if isMacOS {
		return fyne.KeyModifierShortcutDefault | fyne.KeyModifierControl
	}
	return fyne.KeyModifierShortcutDefault
}

// thinkingKeyName names the thinking-toggle chord the way the platform's
// conventions do, so the hidden-thinking marker always names the real key.
func thinkingKeyName() string {
	if isMacOS {
		return "⌃⌘T"
	}
	return "ctrl+t"
}

func hiddenThinkingMarker(reasoning string) string {
	return fmt.Sprintf("[thinking hidden: %d chars · %s]", len(reasoning), thinkingKeyName())
}

// guiView owns every widget. Its methods are called on the toolkit goroutine
// only: cross-goroutine work posts through GUI.post, and Fyne-originated
// callbacks (keys, menu actions) already run there. Never fyne.Do from
// inside a view method.
type guiView struct {
	gui *GUI
	win fyne.Window

	body   *fyne.Container // virtualized transcript: spacers plus the rows in view (see virtualLayout)
	center *fyne.Container // middle column: transcript, question card
	// rootC is the session's whole widget tree. It is a CanvasObject rather than a
	// container because its top level is now the divider: a Split is a widget, and
	// the only reader of this field asks it for its size.
	rootC  fyne.CanvasObject
	scroll *container.Scroll
	// panelScroll caps what the question card contributes to the window's
	// MinSize. Without it the card reports a minimum that follows its
	// content's height, and the glfw driver's fitContent grows the OS window
	// to match; with it the content scrolls inside the card and only the
	// user resizes the window.
	panelScroll *container.Scroll
	panel       *fyne.Container // question panel content, swapped per prompt
	card        *widget.Card    // the bordered box holding the panel
	row         *fyne.Container // the input region (prefill, input), for the probe
	// inputSplit is the divider between the conversation and the input, and the
	// object that holds the human's choice of how tall the input is.
	inputSplit *container.Split
	status     *widget.Label
	prefill    *widget.Label // the "the model is still working" line, shown only while a call waits
	editor     *chatInput

	wasRunning bool

	// streaming coalescing: sushi emits a chunk every few milliseconds;
	// re-wrapping every live surface per chunk is a repaint storm that pegs
	// a core.
	paintGap     time.Duration
	lastFlush    time.Time
	flushPending bool

	// Leaving the app is never a prompt: /quit or the native quit hotkey only.

	// committed is the transcript source of truth the widgets are rendered
	// from; the thinking toggle rebuilds every block from it.
	committed []block
	// transient is the index in committed of one note that exists only until the
	// human acts on it - the resume banner today (guiView.noteLocalTransient) - or -1
	// when there is nothing to retire.
	transient int
	// pinned is the human's intent to watch the working edge, not a geometry
	// reading: it changes only when a scroll they caused lands away from the
	// bottom (see the scroll callback in root), and it is acted on by follow().
	pinned bool
	// following guards the programmatic trips to the bottom, because the scroller
	// reports them through the same callback as a drag - and an unguarded one
	// would read our own follow as the human scrolling up.
	following bool

	// live is the streaming turn's incremental renderer; liveRow is its place
	// in the transcript - a row of the same virtual scroll the committed cards
	// live in, appended as a pseudo-block after the last committed row. A
	// separate docked region made the transcript's viewport height change as
	// the stream grew (the scrollbar jumps under the reader); sharing one
	// scroll means one region whose size only the window controls. liveSeen
	// records whether liveRow is currently materialized in the window.
	live     *liveArea
	liveRow  *fyne.Container
	liveSeen bool

	// pending is the transcript's waiting region: messages the loop has been
	// given but has not taken yet (guiView.appendPending). pendingRow is its
	// place in the scroll - a tail after the live row, attached and detached by
	// the same window rule that carries liveRow - so the working edge reads
	// completed cards, then the work in flight, then what is waiting on it.
	pending     []block
	pendingRow  *fyne.Container
	pendingSeen bool

	// Virtualization state. Fyne walks the whole object tree every repaint
	// frame (EnsureMinSize + paint), and the driver repaints at frame rate no
	// matter what changed - so the live tree must stay proportional to the
	// viewport, not to the session. Only blocks inside the window
	// [winFirst, winLast) exist as widgets; blockH carries each block's
	// height - estimated until the row is measured, then actual - and two
	// spacer rectangles stand in for everything above and below the window.
	blockH   []float32
	winFirst int
	winLast  int
	// winRows holds the materialized rows, ascending by block index and
	// always exactly the window - rows enter and leave one at a time at the
	// edges, never rebuilt wholesale, so scrolling costs one widget tree per
	// exposed row and nothing for what stays in view. Fyne's per-object
	// caches expire a beat after detach (cache.canvasInfo), which is fine
	// for edge churn and fatal for rebuild storms.
	winRows []transcriptRow
	topPad  *canvas.Rectangle
	botPad  *canvas.Rectangle
	lastVP  fyne.Size

	inRecompute   bool
	recalcPending bool

	// expanded names the cards the human has asked to see in full, by transcript
	// index. It is view state, not block state: the block carries both bodies and
	// decides neither, so a resumed transcript and a mockup render the short form
	// and only this window remembers who clicked. Indices shift when a row is
	// removed, which retireTransient is the only place that does.
	expanded map[int]bool

	// probeW is the centre width the probe last reported, so it logs per width
	// change rather than once per layout pass.
	probeW float32
}

// probe reports the width every surface in the column was handed. Called from
// the centre layout, which runs on every resize.
func (v *guiView) probe(given fyne.Size) {
	if !layoutProbe || given.Width == v.probeW {
		return
	}
	v.probeW = given.Width
	slog.Debug("layout probe", "given", given,
		"canvas", v.win.Canvas().Size(), "root", v.rootC.Size(),
		"bottom", v.bottomRowSize(), "editor", v.editor.Size(),
		"center", v.center.Size(), "scroll", v.scroll.Size())
}

// bottomRowSize is the fixed bottom row's current size, or the zero size before
// root() has built it.
func (v *guiView) bottomRowSize() fyne.Size {
	if v.row == nil {
		return fyne.Size{}
	}
	return v.row.Size()
}

// inputLayout stacks the waiting line above the entry and gives the entry
// whatever height is left.
//
// A VBox cannot express this, and the difference is the whole behaviour of the
// divider: vBoxLayout resizes every non-spacer child to that child's own MinSize
// and throws the remainder away (layout/boxlayout.go:104-107). Under a VBox, then,
// dragging the input divider made the region taller while the entry stayed exactly
// three lines - which reads as the input sliding upward instead of growing.
// Stretching the last visible child is the missing half.
type inputLayout struct{}

func (l *inputLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	pad := theme.Padding()
	visible := 0
	for _, c := range o {
		if c.Visible() {
			visible++
		}
	}
	if visible == 0 {
		return
	}
	y, seen := float32(0), 0
	for _, c := range o {
		if !c.Visible() {
			continue // the waiting line is hidden most of the time, and a hidden
			// child must cost nothing here just as it does in a VBox
		}
		seen++
		h := c.MinSize().Height
		if seen == visible {
			// The entry is last, so it absorbs the slack the VBox would discard.
			h = max(h, s.Height-y-pad*float32(visible-1))
		}
		c.Move(fyne.NewPos(0, y))
		c.Resize(fyne.NewSize(s.Width, h))
		y += h + pad
	}
}

func (l *inputLayout) MinSize(o []fyne.CanvasObject) fyne.Size {
	pad := theme.Padding()
	var m fyne.Size
	add := false
	for _, c := range o {
		if !c.Visible() {
			continue
		}
		cm := c.MinSize()
		m.Width = max(m.Width, cm.Width)
		m.Height += cm.Height
		if add {
			m.Height += pad
		}
		add = true
	}
	return m
}

var _ fyne.Layout = (*inputLayout)(nil)

// inputMinLines is how many lines the input box is when nobody has dragged its
// divider, and the floor it can never be dragged below. Three is Fyne's own default
// for a multi-line Entry (widget/entry.go's multiLineRows), restated here as a name
// because it is a promise this window makes: a one-line input is unusable for the
// multi-sentence steering the input exists to take, and a floor expressed as the
// widget's minimum is enforced by the split's clamp rather than by code watching the
// drag.
const inputMinLines = 3

func newGUIView(g *GUI, w fyne.Window) *guiView {
	v := &guiView{gui: g, win: w, transient: -1, expanded: map[int]bool{}}
	v.topPad = canvas.NewRectangle(color.Transparent)
	v.botPad = canvas.NewRectangle(color.Transparent)
	v.body = container.New(virtualLayout{v}, v.topPad, v.botPad)
	v.scroll = container.NewVScroll(v.body)
	v.editor = newChatInput(v)
	v.panel = container.NewVBox()
	v.panelScroll = container.NewVScroll(v.panel)
	v.card = widget.NewCard("", "", v.panelScroll)
	v.card.Hide()
	v.status = widget.NewLabel("")
	v.status.Importance = widget.LowImportance
	v.prefill = widget.NewLabel("")
	// The one line in the bottom row that is not there most of the time: it only
	// speaks while a request is waiting for its first chunk, and a permanent blank
	// row above the input would cost the transcript a line to say nothing.
	v.prefill.Hide()
	v.pinned = true // new output follows the tail until the user scrolls up
	v.paintGap = 80 * time.Millisecond
	return v
}

// inputOffset is where the input divider stands, as the fraction the shell stores.
func (v *guiView) inputOffset() float64 {
	if v.inputSplit == nil {
		return defaultSplitOffset
	}
	return v.inputSplit.Offset
}

// applyInputOffset restores a remembered divider, and with nothing remembered
// leaves the input at its three-line minimum. It is safe before layout: a Split
// keeps the fraction and clamps it against both children's minimums on every
// layout pass, so a value applied now takes effect as soon as the window has a
// size - the clamp, not this call, decides the pixels.
func (v *guiView) applyInputOffset(ratio float64) {
	if v.inputSplit != nil && ratio != defaultSplitOffset {
		v.inputSplit.SetOffset(ratio)
	}
}

func (v *guiView) root() fyne.CanvasObject {
	v.center = container.New(centerLayout{v}, v.scroll, v.card)
	// Two regions, split by a divider the human drags. The status line stays with
	// the conversation and the prefill line goes with the input: prefill shows and
	// hides itself while a request waits for its first chunk, and since a Split
	// sizes its children by a fraction, a line appearing on the conversation's side
	// would take that height off the input without anyone touching the divider.
	// Joined to the entry, the pair grows together and the divider does not move.
	above := container.NewBorder(nil, container.NewVBox(v.status), nil, nil, v.center)
	below := container.New(&inputLayout{}, v.prefill, v.editor)
	v.row = below
	v.inputSplit = container.NewVSplit(above, below)
	// The input's floor is three lines, stated as the widget's own minimum so the
	// split's clamp enforces it: an offset of 1 leaves the trailing side exactly its
	// MinSize, which is what makes "three lines by default, never fewer" need no
	// pixel arithmetic and no re-derivation when the window changes size.
	v.editor.SetMinRowsVisible(inputMinLines)
	// Set explicitly, because Fyne's own default is 0.5 - half the window for the
	// input - which would leave the transcript a strip and push rows out of the
	// materialized window. An offset of 1.0 is the clamp's name for "trailing side
	// at its minimum", so the input opens at three lines and the conversation keeps
	// the rest (see defaultSplitOffset in prefs.go).
	v.inputSplit.SetOffset(defaultSplitOffset)
	v.rootC = v.inputSplit
	// Every scroll movement may cross a window boundary; the window is the
	// tree, so the tree follows the thumb. The same callback is where the reader's
	// hold on the working edge is read: a programmatic ScrollToOffset assigns the
	// offset without calling back, but ScrollToBottom goes through scrollBy and
	// DOES fire this - so every bottom we cause ourselves travels inside follow(),
	// which holds `following` across the call, or our own follow would read as a
	// drag upward.
	v.scroll.OnScrolled = func(fyne.Position) {
		if !v.following {
			// Only a human scroll arrives here unguarded, so this is the one
			// place the hold may be lost - and it must be the only one. Deriving
			// pinned from geometry on every content change un-pinned a transcript
			// nobody had touched: a card measured taller than its estimate, or the
			// question card taking a strip of viewport, both move the bottom away
			// from an offset that was the bottom a moment ago.
			v.pinned = v.atBottom()
		}
		v.recomputeWindow()
		v.repaint(v.scroll)
	}
	return v.rootC
}

// virtualLayout lays the transcript window out between its spacers: the
// content's total height is always sum(blockH) plus the live row's height,
// so the scroll bars describe the whole session - streaming turn included -
// while only the rows in view exist as widgets. Heights are re-measured
// through the rows' own MinSize each pass - wrapping changes them, and the
// estimates only steer until the first real measurement.
type virtualLayout struct{ v *guiView }

func (l virtualLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	v := l.v
	// Cards stop short of the viewport's right edge so the transcript's
	// scrollbar stands in a clear strip (see scrollbarGutter). The live row
	// shares the width: it is a card like any other, newest in the column.
	rw := max(s.Width-scrollbarGutter(), 0)
	y := v.cumHeight(v.winFirst)
	v.topPad.Resize(fyne.NewSize(rw, y))
	v.topPad.Move(fyne.Position{})
	for _, ref := range v.winRows {
		h := ref.c.MinSize().Height
		if ref.idx < len(v.blockH) {
			v.blockH[ref.idx] = h
		}
		ref.c.Resize(fyne.NewSize(rw, h))
		ref.c.Move(fyne.NewPos(0, y))
		y += h
	}
	if v.liveSeen && v.liveRow != nil {
		h := v.liveRow.MinSize().Height
		v.liveRow.Resize(fyne.NewSize(rw, h))
		v.liveRow.Move(fyne.NewPos(0, y))
		y += h
	}
	if v.pendingSeen && v.pendingRow != nil {
		h := v.pendingRow.MinSize().Height
		v.pendingRow.Resize(fyne.NewSize(rw, h))
		v.pendingRow.Move(fyne.NewPos(0, y))
		y += h
	}
	// Below the window: whatever history is not materialized, plus any
	// slack when the whole session is shorter than the viewport.
	below := max(v.totalHeight()-y, 0)
	v.botPad.Resize(fyne.NewSize(rw, max(below, s.Height-y)))
	v.botPad.Move(fyne.NewPos(0, y))
	// A viewport change (window drag) moves the window's edges without
	// touching the scroll offset: defer a recompute to after this layout.
	if vs := v.scroll.Size(); vs != v.lastVP {
		v.lastVP = vs
		v.scheduleRecompute()
	}
}

func (l virtualLayout) MinSize(o []fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(0, l.v.totalHeight())
}

// cumHeight is the transcript offset where block i begins; totalHeight is
// where the virtual content ends. O(blocks) float adds per call - blocks are
// hundreds, and this replaces walking tens of thousands of widgets.
// transcriptRow binds a materialized row to its block index: the body's
// object slice is ordered by creation, not by position, so the window's own
// ordering is this slice's invariant.
type transcriptRow struct {
	idx int
	c   *fyne.Container
	// body is the card's own text widget when the row has one whose content
	// changes while it is on screen - a tool card tracking a job. Keeping the
	// handle is what lets the tick rewrite those lines in place instead of
	// rebuilding rows, and rebuilding rows is what made the transcript jump once a
	// second under a running job.
	body *widget.RichText
}

func (v *guiView) cumHeight(i int) float32 {
	if i > len(v.blockH) {
		i = len(v.blockH)
	}
	var h float32
	for _, b := range v.blockH[:i] {
		h += b
	}
	return h
}

// totalHeight is the whole session's scroll extent: every committed block
// (measured or estimated) plus the live streaming row when one is in flight.
func (v *guiView) totalHeight() float32 {
	h := v.cumHeight(len(v.blockH))
	if v.liveRow != nil {
		h += v.liveRow.MinSize().Height
	}
	h += v.pendingHeight()
	return h
}

// liveContentHeight is the natural height of the streaming turn, 0 when none
// is in flight.
func (v *guiView) liveContentHeight() float32 {
	if v.liveRow == nil {
		return 0
	}
	return v.liveRow.MinSize().Height
}

// scrollbarGutter is the clear strip kept between a card's right edge and
// the scroll viewport's. Fyne draws the transcript's vertical bar at the
// viewport edge, and scrollable cards - grids, code tails, the streaming
// row - draw theirs there too: without the gutter the two bars stack into
// one column and grabbing the transcript bar is a coin flip on which
// scrollbar answers.
func scrollbarGutter() float32 { return theme.ScrollBarSize() + theme.Padding() }

// estimateBlockHeight is the scrollbar's placeholder opinion about a block
// it has not rendered: line counts against the theme's text metrics. The
// first real layout replaces it with the measured height.
func estimateBlockHeight(b block) float32 {
	lines := float32(len(b.transcript))
	if lines == 0 {
		text := strings.TrimRight(b.text, "\n")
		lines = float32(strings.Count(text, "\n") + 1)
	}
	cards := float32(1)
	if b.kind == "assistant" && b.reasoning != "" {
		cards = 2
	}
	pad := theme.Padding()
	return lines*theme.TextSize()*1.5 + cards*4*pad + cards*cardGap()
}

// newRow materializes one block as a row of cards, with the row owning the gap
// after its last card so every adjacent pair in the transcript is equally spaced.
func (v *guiView) newRow(i int) *fyne.Container {
	b := v.shown(i)
	cards := blockCards(b, v.gui.showReasoning())
	v.attachCardActions(i, cards)
	return container.New(cardStackLayout{trailing: true}, cards...)
}

// shown is the block as this view is painting it: collapsed, unless the human
// expanded this row. Every site that measures or rewrites a card goes through it,
// because a height computed from the full body under a card showing three lines is a
// scrollbar that lies, and a refresh that patches the full body into a collapsed
// card unprompts the summary the human asked for.
func (v *guiView) shown(i int) block {
	if i < 0 || i >= len(v.committed) {
		// The window is rebuilt from indices the caller just computed, so this is
		// unreachable in anger; a zero block is the answer that cannot panic in the
		// paint path, which is the one place a crash takes the window with it.
		return block{}
	}
	if v.expanded[i] {
		return v.committed[i]
	}
	return v.committed[i].collapsed()
}

// cardLines is the text the row at i should be showing right now.
func (v *guiView) cardLines(i int) []string { return v.shown(i).transcript }

// attachCardActions gives a card its controls, which are at most two: the End
// button of a card whose job is still running, and the Expand button of a card
// showing a short form. The first is offered only when the window was handed a way
// to reach the registry - a button that cannot end anything is the lying affordance
// §8.6 says not to ship - and the second only when collapsing actually hid
// something, for the same reason. Neither is built in blockCards because that
// function is a pure mapping from a block to its widgets, and the registry, the
// index of a row and the human's own clicks are none of its business.
//
// Whether the job is running comes from the block, not from a query. This runs every
// time a row is materialized - which is every time the visible range moves, so on
// every scroll and every recompute - and the store answers one statement at a time,
// behind whatever the runs are writing: a scroll that waits on the registry is a
// window that stops answering the mouse. The tick keeps the answer a second at most
// out of date, and applyCards rebuilds the row when it changes.
func (v *guiView) attachCardActions(i int, cards []fyne.CanvasObject) {
	b := v.committed[i]
	var acts []fyne.CanvasObject
	if b.job != "" && v.gui.jobEnd != nil && b.isRunning() {
		acts = append(acts, v.endButton(b.job))
	}
	if b.expandable() {
		acts = append(acts, v.expandButton(i, v.expanded[i]))
	}
	if len(acts) == 0 {
		return
	}
	for _, c := range cards {
		if a, ok := c.(*area); ok {
			a.setActions(acts...)
			return
		}
	}
}

// expandButton is a card's way back to what its short form left out: the contents a
// `read` returned, the digest a job update was collapsed from. One press in each
// direction and no arming, because unlike ending a job this cannot cost anything -
// and a confirmation on a control that only shows more text is the ceremony that
// teaches people to distrust the ceremony.
func (v *guiView) expandButton(i int, on bool) *widget.Button {
	icon := theme.MenuDropDownIcon()
	if on {
		icon = theme.MenuDropUpIcon()
	}
	b := widget.NewButtonWithIcon("", icon, nil)
	b.Importance = widget.LowImportance
	b.OnTapped = func() { v.toggleExpand(i) }
	return b
}

// toggleExpand flips one card between its short form and its whole body, and
// rebuilds the row rather than patching it: the text and the control's own word both
// change, and rewriteCardLines can do only the first. A rebuild is what a human who
// just clicked a card is waiting for anyway; the per-second job refresh deliberately
// does not rebuild, because that one arrives under a reader who asked for nothing.
func (v *guiView) toggleExpand(i int) {
	if i < 0 || i >= len(v.committed) {
		return
	}
	v.expanded[i] = !v.expanded[i]
	if i < len(v.blockH) {
		v.blockH[i] = estimateBlockHeight(v.shown(i))
	}
	v.refreshCommitted()
}

// endArmWindow is how long the first press stays remembered - the same courtesy a
// tab's × extends, for the same reason.
const endArmWindow = 10 * time.Second

// endButton is a job card's way out: Manager.Get(id) then (*Run).Kill(), the pair
// job_kill already reaches through, offered to the human who is watching the card
// and did not ask for the run. The first press arms - ending a job that has been
// training for twenty minutes must not cost a brush past a button - and Kill waits
// through the unwind, so it runs off-thread and the card's state comes back from
// the registry on the next refresh.
func (v *guiView) endButton(jobID string) *widget.Button {
	// No text: the icon is the affordance, so the confirmation has to be a
	// different icon rather than a longer word on the border.
	b := widget.NewButtonWithIcon("", theme.MediaStopIcon(), nil)
	b.Importance = widget.DangerImportance
	var armed time.Time
	b.OnTapped = func() {
		if time.Since(armed) > endArmWindow {
			armed = time.Now()
			b.SetIcon(theme.WarningIcon())
			return
		}
		armed = time.Time{}
		b.Disable()
		go func() {
			err := v.gui.jobEnd(jobID)
			v.gui.post(func() {
				if err != nil {
					b.Enable()
					b.SetIcon(theme.MediaStopIcon())
					v.noteLocal("could not end job " + jobID + ": " + err.Error())
					return
				}
				v.noteLocal("ended job " + jobID)
				v.refreshJobCards()
			})
		}()
	}
	return b
}

// recomputeWindow rescans the cumulative heights against the viewport
// (+/- one viewport of margin) and rebuilds the materialized row set when
// the window moves. Scrolling back re-materializes rows from the block data
// - the store and committed remain the truth; widgets are disposable.
func (v *guiView) recomputeWindow() {
	if v.inRecompute {
		return
	}
	v.inRecompute = true
	defer func() { v.inRecompute = false }()

	n := len(v.committed)
	if n == 0 {
		v.setWindow(0, 0)
		return
	}
	vp := v.scroll.Size().Height
	off := v.scroll.Offset.Y
	if vp <= 0 {
		// Pre-show: the transcript opens pinned to the newest turn, so aim a
		// generous stand-in viewport at the tail; start() recomputes once the
		// real geometry exists.
		vp = 640
		off = max(v.totalHeight()-vp, 0)
	}
	top := max(off-vp, 0)
	bottom := off + 2*vp

	first, last, started := 0, 0, false
	cum := float32(0)
	for i, h := range v.blockH {
		if !started && cum+h > top {
			first = i
			started = true
		}
		if cum < bottom {
			last = i + 1
		}
		cum += h
	}
	if !started {
		first, last = n-1, n
	}
	if last < first {
		last = first
	}
	v.setWindow(first, last)
}

// setWindow moves the materialized window incrementally: rows still in
// range keep their widgets (and their measured heights, textures, rasterized
// glyphs), rows past either edge leave through Container.Remove, and only
// newly exposed blocks get newRow. The live row is not a winRows member - it
// rides along whenever the window reaches the transcript's end - so scroll
// transitions attach and detach it, and streaming that leaves the window
// alone still finds it present.
func (v *guiView) setWindow(first, last int) {
	moved := first != v.winFirst || last != v.winLast
	if moved {
		v.winFirst, v.winLast = first, last

		// Evict from the head and tail; the window is contiguous, so leaving
		// rows are always at the ends of winRows.
		for len(v.winRows) > 0 && v.winRows[0].idx < first {
			v.body.Remove(v.winRows[0].c)
			v.winRows = v.winRows[1:]
		}
		for len(v.winRows) > 0 && v.winRows[len(v.winRows)-1].idx >= last {
			v.body.Remove(v.winRows[len(v.winRows)-1].c)
			v.winRows = v.winRows[:len(v.winRows)-1]
		}
		// Fill any holes below/above what survives (a jump - rebuild, resize,
		// or a fast drag - degrades to a full materialize of the new window).
		var built []transcriptRow
		if len(v.winRows) == 0 {
			for i := first; i < last; i++ {
				built = append(built, v.buildRow(i))
			}
		} else {
			lo := v.winRows[0].idx
			hi := v.winRows[len(v.winRows)-1].idx + 1
			for i := first; i < lo; i++ {
				built = append(built, v.buildRow(i))
			}
			built = append(built, v.winRows...)
			for i := hi; i < last; i++ {
				built = append(built, v.buildRow(i))
			}
		}
		v.winRows = built
	}
	if v.setLiveShown(v.liveRow != nil && last == len(v.committed)) ||
		v.setPendingShown(v.pendingRow != nil && last == len(v.committed)) || moved {
		// Rows live in body.Objects by creation order; layout positions from
		// winRows, so slice order only affects paint order - and the window
		// never overlaps itself.
		v.body.Layout.Layout(v.body.Objects, v.body.Size())
	}
}

// setLiveShown attaches or detaches the streaming row as the window reaches
// or leaves the transcript's end. Returns whether that changed anything.
func (v *guiView) setLiveShown(want bool) bool {
	if v.liveSeen == want || v.liveRow == nil && want {
		return false
	}
	if want {
		v.body.Add(v.liveRow)
	} else {
		v.body.Remove(v.liveRow)
	}
	v.liveSeen = want
	return true
}

func (v *guiView) buildRow(i int) transcriptRow {
	row := v.newRow(i)
	v.body.Add(row)
	r := transcriptRow{idx: i, c: row}
	if v.committed[i].live() {
		r.body = liveCardText(row)
	}
	return r
}

// liveCardText finds the text widget a card's lines live in, so an update that
// changes only those lines can be applied to the widget. nil means the card has no
// such single widget - a code accordion, say - and its caller rebuilds the row
// instead, which is correct and merely less cheap.
func liveCardText(o fyne.CanvasObject) *widget.RichText {
	switch t := o.(type) {
	case *area:
		return liveCardText(t.body)
	case *container.Scroll:
		if rt, ok := t.Content.(*widget.RichText); ok && len(rt.Segments) == 1 {
			if _, ok := rt.Segments[0].(*widget.TextSegment); ok {
				return rt
			}
		}
	case *fyne.Container:
		for _, c := range t.Objects {
			if rt := liveCardText(c); rt != nil {
				return rt
			}
		}
	}
	return nil
}

// rewriteCardLines replaces a materialized card's text in place and lets the scroll
// know the row may measure differently now. It returns false when the row is on
// screen and cannot be rewritten in place, which is the caller's cue to rebuild.
func (v *guiView) rewriteCardLines(i int, lines []string) bool {
	for k := range v.winRows {
		if v.winRows[k].idx != i {
			continue
		}
		rt := v.winRows[k].body
		if rt == nil {
			return false
		}
		rt.Segments[0].(*widget.TextSegment).Text = strings.Join(lines, "\n")
		rt.Refresh()
		if i < len(v.blockH) {
			v.blockH[i] = v.winRows[k].c.MinSize().Height
		}
		v.relayoutTranscript()
		return true
	}
	// Not materialized: the row will be built from the numbers the caller already
	// stored, so only the height estimate is ours to correct.
	if i < len(v.blockH) {
		v.blockH[i] = estimateBlockHeight(v.shown(i))
	}
	return true
}

// scheduleRecompute defers a window update out of a layout pass (a viewport
// resize mid-paint must not rebuild the tree it is measuring); one flight
// at a time.
func (v *guiView) scheduleRecompute() {
	if v.recalcPending {
		return
	}
	v.recalcPending = true
	time.AfterFunc(0, func() {
		v.gui.post(func() {
			v.recalcPending = false
			v.recomputeWindow()
			v.repaint(v.scroll)
		})
	})
}

// The middle column is where content grows, and growth must stop at the
// window edge: the glfw driver resizes the window up to the content tree's
// MinSize (fitContent), so nothing inside it may report a minimum that
// follows the transcript's length. centerLayout therefore distributes the
// height the window actually has: the question card keeps its natural height
// (it is the interactive surface) and the transcript takes the rest. The
// streaming turn lives inside that transcript as its newest row, so the
// scroll region's size is a function of the window alone - only the question
// card ever moves its top edge - and content outgrowing the space scrolls
// inside the card or inside the transcript, never resizes the window.
type centerLayout struct{ v *guiView }

func (l centerLayout) Layout(o []fyne.CanvasObject, s fyne.Size) {
	scroll, card := o[0], o[1]
	cardH := min(l.v.questionCardHeight(), s.Height)
	scrollH := max(s.Height-cardH, 0)
	scroll.Resize(fyne.NewSize(s.Width, scrollH))
	scroll.Move(fyne.Position{})
	card.Resize(fyne.NewSize(s.Width, cardH))
	card.Move(fyne.NewPos(0, scrollH))
	l.v.probe(s)
}

func (l centerLayout) MinSize(o []fyne.CanvasObject) fyne.Size {
	var w float32
	h := float32(0)
	for _, c := range o {
		m := c.MinSize()
		if m.Width > w {
			w = m.Width
		}
		h += m.Height
	}
	return fyne.NewSize(w, h)
}

// questionCardHeight is the card's natural height for the current panel:
// the card's own chrome (measured around the empty panelScroll) plus what
// the panel content needs, never below the card's minimum and 0 while hidden.
func (v *guiView) questionCardHeight() float32 {
	if !v.card.Visible() {
		return 0
	}
	chrome := v.card.MinSize().Height - v.panelScroll.MinSize().Height
	return max(v.card.MinSize().Height, chrome+v.panel.MinSize().Height)
}

// start shows the window and puts the focus on the input - input must always
// work, the rule chatInput.FocusLost enforces by re-focusing even on Blur.
func (v *guiView) start() {
	v.win.Show()
	v.focusEditor()
	// The transcript was built before the scroll had a height, so it is
	// stacked above the fold; land on the newest turn.
	v.pinned = true
	v.follow()
	v.refreshStatus()
}

func (v *guiView) focusEditor() {
	v.win.Canvas().Focus(v.editor)
}

// ------------------------------------------------------------ the transcript --

// live reports a card whose text changes while it is on screen: a call backed by a
// job, or a foreground call whose result file the loop pointed us at.
func (b block) live() bool {
	return b.job != "" || (b.state == "running" && b.log != "")
}

// markCardRunning turns the card a call was issued into into the card that shows
// what that call has printed so far. The path is the loop's own result file, opened
// before the command ran, which is the only reason a foreground call can have a live
// card: after the call there is only the result.
func (v *guiView) markCardRunning(action model.Action, path string) {
	i := v.openCard(block{tcid: action.ToolCallID, cmd: action.Command})
	if i < 0 {
		return // a call this transcript never announced (print mode, a replay)
	}
	v.committed[i].state = "running"
	v.committed[i].log = path
	head := "$ " + action.Command
	if t := v.committed[i].transcript; len(t) > 0 && strings.HasPrefix(t[0], "$ ") {
		head = t[0]
	}
	// The one read the canvas path does, and the only moment it can be: the loop
	// has just opened this file, so it is empty and the read is an open and a stat.
	// Seeding the tail here is what lets the next refresh answer "unchanged" from
	// the cache instead of reading the log again.
	t, _ := logTail{path: path}.refresh()
	v.committed[i].tail = t
	lines := liveCardLines(head, path, t.text)
	v.committed[i].transcript = lines
	if !v.rewriteCardLines(i, v.cardLines(i)) {
		v.refreshCommitted()
		return
	}
	v.repaint(v.scroll)
}

// liveCardLines is what a running card can truthfully say right now: the command,
// then the tail of the file it is still appending to. The tail is the same bounded
// window the model is given for the same path (see model.LiveView), so the card and
// the conversation cannot grow two different ideas about what a command printed - and
// the tail is handed in rather than read here, because the read belongs off the
// canvas thread and this only renders what came back.
func liveCardLines(head, log, body string) []string {
	if log == "" {
		return []string{head, "running"}
	}
	if strings.TrimSpace(body) == "" {
		return []string{head, "running - no output yet"}
	}
	return append([]string{head}, strings.Split(strings.TrimRight(body, "\n"), "\n")...)
}

// issueCard puts a tool call that has just been asked for into the transcript,
// before the job backing it exists. Created here rather than when the result
// arrives is the point: a call that runs for two minutes has to say so for two
// minutes, in the same column as everything else, and not in a panel that grows
// over the window and covers the tabs.
func (v *guiView) issueCard(b block) {
	v.appendBlock(b)
}

// openCard is the index of the in-flight card tracking a tool call, or -1. The
// search runs from the tail because the call being answered is the newest one.
// A card in state "ended" still counts: settling happens as a message enters the
// history, and the settle can arrive a moment before the observation it belongs to.
// A late result revives the card it was issued into rather than drawing a second
// card for the same call, which is the promise this function exists to keep.
//
// When there is no tool-call id to match on, the fallback pairs by command text -
// and then the newest match is the wrong answer, because a batch of identical
// commands has one newest card and N results that all want it. Since the loop
// reports a batch in issue order, the right pairing is oldest-first: the first
// unanswered card of the run gets the first result, the second card gets the
// second, and every call ends up with its own card and its own output. Walking
// back only over cards that are still open and still carry the same command
// keeps the run to the batch it came from, so an older unanswered card from a
// different turn cannot be pulled in as if it were part of it.
func (v *guiView) openCard(b block) int {
	for i := len(v.committed) - 1; i >= 0; i-- {
		c := &v.committed[i]
		if c.kind != "tool" || c.state == "finished" {
			continue
		}
		if b.tcid != "" && c.tcid == b.tcid {
			return i
		}
		if b.tcid == "" && b.cmd != "" && c.tcid == "" && c.cmd == b.cmd {
			for j := i - 1; j >= 0; j-- {
				d := &v.committed[j]
				if d.kind != "tool" || d.state == "finished" || d.tcid != "" || d.cmd != b.cmd {
					break
				}
				i = j
			}
			return i
		}
	}
	return -1
}

// settleCards marks every card that was issued but never answered as ended. A
// cancelled step, a refused batch or a run that simply stopped leaves those calls
// without an observation, and a transcript full of cards claiming work is happening
// beside an idle window is the confusion the cards exist to remove. A card backed by
// a job is not settled: it really is still running.
func (v *guiView) settleCards() {
	changed := false
	for i := range v.committed {
		b := &v.committed[i]
		if b.state != "created" || b.job != "" {
			continue
		}
		head := ""
		if len(b.transcript) > 0 {
			head = b.transcript[0]
		}
		b.state = "ended"
		b.transcript = []string{head, "ended without a result"}
		// A call that never answered has nothing a short form could hide, so the
		// short form goes with it - an expanded card would otherwise be offering to
		// show the body the result never produced.
		b.short = nil
		changed = true
		v.rewriteCardLines(i, v.cardLines(i))
	}
	if changed {
		v.relayoutTranscript()
	}
}

// noteLocal appends UI feedback as ONE card, lines and all. The old per-line split
// was harmless while a note was a bare row; now that every card carries chrome,
// printing the help block line by line would draw eight bubbles for one message and
// blow the transcript's row budget with it.
func (v *guiView) noteLocal(text string) {
	if text = strings.TrimRight(text, "\n"); text != "" {
		v.appendBlock(block{kind: "note", text: text})
	}
}

// noteLocalTransient draws a note that is worth exactly one read. The resume banner
// tells the human which session was loaded and where it stopped; the moment they
// start typing they have acted on that, and a row that keeps repeating it at the
// top of every exchange is noise that pushes the first real turns up out of view.
// It is retired on the first keystroke (chatInput.TypedRune), not on submit, so the
// banner is gone before the message it prompted is even written.
func (v *guiView) noteLocalTransient(text string) {
	if text = strings.TrimRight(text, "\n"); text == "" {
		return
	}
	v.appendBlock(block{kind: "note", text: text})
	v.transient = len(v.committed) - 1
}

// retireTransient removes the one transient note, if it is still there. Appends
// only ever add at the end, so the recorded index stays valid until this runs;
// removing a row from the middle shifts every later index, and the slot is cleared
// first so a second keystroke cannot evict somebody else's card. The surviving
// cards keep their measured heights: rebuilding them from estimates would put
// follow() short of the real tail, which is where a resumed session used to land.
func (v *guiView) retireTransient() {
	i := v.transient
	v.transient = -1
	if i < 0 || i >= len(v.committed) {
		return
	}
	v.committed = append(v.committed[:i], v.committed[i+1:]...)
	v.blockH = append(v.blockH[:i], v.blockH[i+1:]...)
	// The expanded set is keyed by index, so it shifts with the rows. Shifted
	// rather than cleared: a card the human opened stays open, and the row that
	// left is the one note that had no short form to expand in the first place.
	for k := range v.expanded {
		switch {
		case k == i:
			delete(v.expanded, k)
		case k > i:
			v.expanded[k-1] = true
			delete(v.expanded, k)
		}
	}
	kept := v.winRows[:0]
	for _, row := range v.winRows {
		switch {
		case row.idx == i:
			v.body.Remove(row.c)
		case row.idx > i:
			row.idx--
			kept = append(kept, row)
		default:
			kept = append(kept, row)
		}
	}
	v.winRows = kept
	v.winFirst, v.winLast = -1, -1 // defeat setWindow's no-change shortcut
	v.afterContentChange()
}

// atBottom reports whether the transcript is showing its newest row.
//
// A scroll that has not been laid out yet - zero height, as during the pre-Show
// transcript build - counts as at the bottom: the transcript opens pinned so it
// follows new turns, and reading an unmeasured viewport as "scrolled up" is the
// bug that once left the view showing two cards forever. The tolerance is a line
// rather than a pixel, because the last row can measure a hair above the fold and
// demanding equality would drop the hold over it.
func (v *guiView) atBottom() bool {
	view := v.scroll.Size().Height
	if view <= 0 {
		return true
	}
	return v.scroll.Offset.Y >= v.body.MinSize().Height-view-theme.TextSize()
}

// follow moves the transcript to the working edge without letting the scroll
// callback mistake it for the human scrolling.
func (v *guiView) follow() {
	v.following = true
	v.scroll.ScrollToBottom()
	v.following = false
}

// relayoutTranscript re-establishes the scroll after the content grew - by
// a commit or by the live row streaming: resize the content to its new
// minimum (existing children early-return from Resize at the same size),
// follow the tail when pinned, and repaint. Deliberately NOT
// scroll.Refresh(): that Refresh()es every committed bubble - re-wrapping
// all prose and re-parsing every card - the repaint storm the profile
// caught (textRenderer.Refresh + wrapWordLines dominating, hundreds of
// MB/s on a long transcript).
func (v *guiView) relayoutTranscript() {
	// A freshly-built live row reports min height at whatever width it last
	// saw - zero before its first layout - so lay it out at the row width
	// before measuring it into the content height. Committed rows get the
	// same treatment inside virtualLayout.Layout each pass.
	v.layoutLiveRow(v.scroll.Size().Width)
	v.layoutPendingRow(v.scroll.Size().Width)
	if vs := v.scroll.Size(); vs.Height > 0 {
		min := v.body.MinSize()
		v.body.Resize(fyne.NewSize(max(min.Width, vs.Width), max(min.Height, vs.Height)))
	}
	if v.pinned {
		v.follow() // keep the newest row - live or committed - in view
	}
	v.repaint(v.scroll)
}

// layoutLiveRow sizes the streaming row to the transcript's content width and
// lays it out, so its measured height is real before it is summed into the
// scroll extent. No-op when no turn is in flight.
func (v *guiView) layoutLiveRow(width float32) {
	if v.liveRow == nil || width <= 0 {
		return
	}
	rw := max(width-scrollbarGutter(), 0)
	v.liveRow.Resize(fyne.NewSize(rw, v.liveRow.MinSize().Height))
	v.liveRow.Layout.Layout(v.liveRow.Objects, v.liveRow.Size())
}

func (v *guiView) afterContentChange() {
	v.recomputeWindow()
	v.relayoutTranscript()
	v.refreshStatus()
}

// repaint asks the canvas to redraw one object's region. After layout-only
// updates nothing has marked the new widgets dirty, and this is the cheap
// replacement for the Refresh() cascade: it re-rasterises the pixels without
// re-wrapping or re-celling a single widget.
func (v *guiView) repaint(o fyne.CanvasObject) {
	if c := fyne.CurrentApp().Driver().CanvasForObject(v.scroll); c != nil {
		c.Refresh(o)
	}
}

func (v *guiView) appendBlock(b block) {
	v.committed = append(v.committed, b)
	// The estimate is of the row as it will be painted, which is the short form for
	// any card that has one.
	v.blockH = append(v.blockH, estimateBlockHeight(v.shown(len(v.committed)-1)))
	v.afterContentChange()
}

// A card that tracks live work has to ask something outside the window about it: the
// registry for a job row, the disk for the log a command is still writing. That is
// split in three, because none of it belongs on the thread that paints and answers
// the mouse: a job row is a query and a result file is as large as the command has
// made it - see model.LiveView for what that used to cost every second - and a store
// that a second process can hold the write lock on for thirty seconds (session.Open's
// busy_timeout) is not a thing to wait on between two clicks.
//
//	cardAsks   on the canvas: which cards are live, and what each will have to read
//	readCards  on any goroutine: the only I/O
//	applyCards on the canvas: paint the answers, matched to the card each belongs to
type cardAsk struct {
	// tcid and job say which card this is. A read is answered some time after it
	// was asked, and the transcript can have grown, been re-painted, or had the
	// card settle in between, so an answer is matched by identity and never by the
	// index the ask came from.
	tcid, job string
	// head is the card's first line as it stands; log is the file a foreground
	// call writes; tail is the last read's identity, so an unchanged log is not
	// read again.
	head, log string
	tail      logTail
	// lines and running are the answer, and answered says the read ran - which is
	// how applyCards tells "nothing to show" from "never asked".
	lines    []string
	running  bool
	answered bool
}

// cardAsks is the canvas half of a refresh: the live cards and what each needs read.
// It does no I/O of its own, which is what lets the ticker ask before deciding
// whether the work is worth starting at all.
func (v *guiView) cardAsks() []cardAsk {
	if v.gui == nil {
		return nil
	}
	var asks []cardAsk
	for i := range v.committed {
		b := &v.committed[i]
		var a cardAsk
		switch id := b.job; {
		case id != "" && v.gui.jobs != nil:
			a = cardAsk{tcid: b.tcid, job: id, tail: b.tail}
			if len(b.transcript) > 0 {
				a.head = b.transcript[0]
			}
		case id == "" && b.live():
			// A foreground call, following the file the loop opened for it before
			// executing: the card tracks the command instead of appearing only
			// when it ends.
			head := "$ " + b.cmd
			if len(b.transcript) > 0 && strings.HasPrefix(b.transcript[0], "$ ") {
				head = b.transcript[0]
			}
			a = cardAsk{tcid: b.tcid, head: head, log: b.log, tail: b.tail}
		default:
			continue
		}
		asks = append(asks, a)
	}
	return asks
}

// readCards asks the registry and the disk the questions the asks were built from.
// Any goroutine - that is the entire reason for the split. A card that settled while
// its read was in flight is not special here: applyCards finds no card to put the
// answer on and drops it.
func readCards(g *GUI, asks []cardAsk) []cardAsk {
	for k := range asks {
		a := &asks[k]
		if a.job != "" {
			card, found := g.jobs.JobCard(a.job)
			if card.ID == "" {
				card.ID = a.job
			}
			// The log is named by the row, not by the card, so a row that moved -
			// or arrived without one - starts a fresh read rather than reusing the
			// tail of somebody else's file.
			t := a.tail
			if t.path != card.OutputPath {
				t = logTail{path: card.OutputPath}
			}
			t, _ = t.refresh()
			*a = cardAsk{tcid: a.tcid, job: a.job, head: a.head, log: a.log, tail: t,
				lines: jobCardBody(card, found, t.text), running: found && card.Running, answered: true}
			continue
		}
		t, _ := a.tail.refresh()
		a.lines, a.tail, a.running, a.answered = liveCardLines(a.head, a.log, t.text), t, true, true
	}
	return asks
}

// applyCards paints the answers and reports whether any card still has work behind
// it, which is how the ticker learns it can stop watching this session.
func (v *guiView) applyCards(asks []cardAsk) (stillRunning bool) {
	rebuilt := false
	for _, a := range asks {
		if !a.answered {
			continue
		}
		i := v.cardIndex(a)
		if i < 0 {
			continue // the card settled, or the transcript it lived in is gone
		}
		if a.running {
			stillRunning = true
		}
		v.committed[i].tail = a.tail
		// The control this card carries depends on whether its job is live, so a
		// refresh that changes that answer rebuilds the row rather than rewriting
		// its text. Compared against what the row shows now - which is why the
		// first answer agrees with the default and rebuilds nothing, while a first
		// answer that contradicts it (the job is already gone) rebuilds at once.
		was := v.committed[i].isRunning()
		v.committed[i].asked, v.committed[i].running = true, a.running
		if was != v.committed[i].isRunning() {
			rebuilt = true
		}
		// Compared on what the card *shows*, not on what the job printed: a
		// collapsed agent card is one line whose text does not move while the child
		// works, and repainting it every second would shift the transcript for a
		// difference nobody can see. The full body is stored either way, so a card
		// the human expands shows the tail as of now, not as of the tick they
		// happened to click on.
		before := v.cardLines(i)
		v.committed[i].transcript = a.lines
		after := v.cardLines(i)
		if equalLines(before, after) {
			continue
		}
		// In place when the card is on screen. Evicting every row here is what
		// made the transcript lurch once a second: the rebuild moved the
		// scroll offset under a reader who had not touched it.
		if !v.rewriteCardLines(i, after) {
			rebuilt = true
		}
	}
	if rebuilt {
		v.refreshCommitted()
	}
	return stillRunning
}

// cardIndex finds the card an answer belongs to: by tool call where there is an id
// to match on, and by the file it follows otherwise. The search runs from the tail
// because the live work is the newest thing in the transcript.
func (v *guiView) cardIndex(a cardAsk) int {
	for i := len(v.committed) - 1; i >= 0; i-- {
		b := &v.committed[i]
		switch {
		case a.job != "" && b.job == a.job && (a.tcid == "" || b.tcid == a.tcid):
			return i
		case a.job == "" && a.log != "" && b.job == "" && b.log == a.log && b.live():
			return i
		}
	}
	return -1
}

// refreshJobCards re-renders every card that tracks live work and reports whether any
// of them still is. It is the synchronous form - ask, read and paint in one call -
// for the callers that are already off the canvas or that need the answer before they
// can answer a press. The ticker does not use it: see shell.tick.
func (v *guiView) refreshJobCards() (stillRunning bool) {
	if v.gui == nil || len(v.committed) == 0 {
		return false
	}
	return v.applyCards(readCards(v.gui, v.cardAsks()))
}

// refreshCommitted re-materializes the visible rows after committed content
// changed in place. It is rebuildAll without the detach of the streaming area and
// without resetting heights that did not change: the live turn must survive a
// card refresh in the middle of a run, because the job a card watches is usually
// the reason the next turn is being written.
func (v *guiView) refreshCommitted() {
	for _, ref := range v.winRows {
		v.body.Remove(ref.c)
	}
	v.winRows = nil
	v.winFirst, v.winLast = -1, -1 // defeat setWindow's no-change shortcut
	v.recomputeWindow()
	v.centerResized()
	v.repaint(v.scroll)
}

func equalLines(a, b []string) bool {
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

// commitBlock places a finished block in the transcript, replacing the
// in-flight turn's live area when it is the committed form of that same turn -
// the live-block rule, so a turn is rendered once and already carries its
// header while streaming.
func (v *guiView) commitBlock(b block) {
	// One call, one card: the observation that answers a call rewrites the card
	// that call was issued into, rather than drawing a second card for the same
	// work below it.
	if i := v.openCard(b); i >= 0 {
		b.tcid = v.committed[i].tcid
		b.state = "finished"
		if b.job != "" {
			b.state = "running"
		}
		v.committed[i] = b
		// A card that gained a job is a different shape, not just different text:
		// it now tracks the registry on every tick and may carry a control. That
		// transition happens once per handoff, so the row is rebuilt for it;
		// everything quieter - a result landing in a card that already existed -
		// is rewritten in place.
		if b.job != "" {
			// A handoff is the one change to the live-job count this window
			// causes itself, and the footer should not wait for the next tick to
			// say so: ask off-thread and repaint when the answer lands.
			v.gui.refreshLiveJobsSoon()
		}
		if b.job != "" || !v.rewriteCardLines(i, v.cardLines(i)) {
			v.refreshCommitted()
			return
		}
		v.repaint(v.scroll)
		return
	}
	if v.live != nil {
		if b.kind != "assistant" {
			// Something else ended the turn: keep what streamed as its own
			// entry rather than letting a later commit replace it.
			lb := v.finalizeLive()
			v.detachLive()
			v.appendBlock(lb)
		} else {
			v.detachLive()
		}
	}
	v.appendBlock(b)
}

// ------------------------------------------------------------------ waiting --

// appendPending puts a queued message's card at the bottom of the transcript,
// below the work in flight. It stays there until the loop delivers the message,
// which strips the mark and moves it into the committed stream at its own step
// position (GUI.Message).
func (v *guiView) appendPending(b block) {
	b.queued = true
	v.pending = append(v.pending, b)
	v.rebuildPendingRow()
	v.afterContentChange()
}

// takePending removes the waiting card this delivered message answers, and says
// whether there was one.
//
// Matching is FIFO on the three fields that identify a queued row - kind, subtype
// and text - because the loop drains its queue in the order the cards were drawn,
// and a card must leave the waiting region for the message that answers *it*, not
// for whichever waiting row happens to look alike. Two identical messages queued
// back to back therefore still retire in pairs, oldest first.
func (v *guiView) takePending(b block) bool {
	for i, p := range v.pending {
		if p.kind == b.kind && p.subtype == b.subtype && p.text == b.text {
			v.pending = append(v.pending[:i], v.pending[i+1:]...)
			v.rebuildPendingRow()
			return true
		}
	}
	return false
}

// rebuildPendingRow re-materializes the waiting region from v.pending.
//
// The whole region is rebuilt rather than virtualized like the committed history,
// and that is the point: it is a handful of messages sitting at the working edge,
// while the index space the scroll window, blockH and every card lookup by index
// are written against stays exactly "committed history". Growing that index space
// with rows that come and go is how the two would drift apart.
func (v *guiView) rebuildPendingRow() {
	if len(v.pending) == 0 {
		v.detachPending()
		return
	}
	cards := make([]fyne.CanvasObject, 0, len(v.pending)+1)
	for _, b := range v.pending {
		cards = append(cards, blockCards(b, v.gui.showReasoning())...)
	}
	if v.pendingRow == nil {
		v.pendingRow = container.New(cardStackLayout{trailing: true}, cards...)
		return
	}
	v.pendingRow.Objects = cards
	if v.pendingSeen {
		v.pendingRow.Refresh()
	}
}

// pendingCount is how many messages are waiting, independent of whether the row
// is currently materialized - the region's state is v.pending, and its row is only
// what the scroll window happens to be showing of it.
func (v *guiView) pendingCount() int { return len(v.pending) }

// pendingHeight is the waiting region's natural height, 0 when nothing waits.
func (v *guiView) pendingHeight() float32 {
	if v.pendingRow == nil {
		return 0
	}
	return v.pendingRow.MinSize().Height
}

// layoutPendingRow sizes the waiting region to the transcript's content width so
// its measured height is real before it is summed into the scroll extent.
func (v *guiView) layoutPendingRow(width float32) {
	if v.pendingRow == nil || width <= 0 {
		return
	}
	rw := max(width-scrollbarGutter(), 0)
	v.pendingRow.Resize(fyne.NewSize(rw, v.pendingRow.MinSize().Height))
	v.pendingRow.Layout.Layout(v.pendingRow.Objects, v.pendingRow.Size())
}

// setPendingShown attaches or detaches the waiting row as the window reaches or
// leaves the transcript's end, mirroring setLiveShown. Returns whether that
// changed anything.
func (v *guiView) setPendingShown(want bool) bool {
	if v.pendingSeen == want || v.pendingRow == nil && want {
		return false
	}
	if want {
		v.body.Add(v.pendingRow)
	} else {
		v.body.Remove(v.pendingRow)
	}
	v.pendingSeen = want
	return true
}

// detachPending takes the waiting region out of the transcript and forgets it.
func (v *guiView) detachPending() {
	v.pending = nil
	if v.pendingRow == nil {
		return
	}
	if v.pendingSeen {
		v.body.Remove(v.pendingRow)
		v.pendingSeen = false
	}
	v.pendingRow = nil
}

// detachLive retires the streaming row: the committed card that replaces it
// arrives through appendBlock, so the transcript swaps the live tail for the
// finished one in the same scroll region it already occupied.
func (v *guiView) detachLive() {
	v.live = nil
	if v.liveRow == nil {
		return
	}
	if v.liveSeen {
		v.body.Remove(v.liveRow)
		v.liveSeen = false
	}
	v.liveRow = nil
}

// finalizeLive turns the streaming row into the committed block it was showing.
//
// It reads the live area rather than the GUI's stream buffers on purpose: those
// are retired on the agent goroutine the moment any row reaches the transcript
// (ui/blocks.go messageBlock), and this runs later on the toolkit goroutine, so
// by now the buffers have moved on - to the *next* turn's text, or to empty.
// liveStream keeps the full source of both sections even while thinking is
// collapsed, so the card carries exactly what the human was watching.
func (v *guiView) finalizeLive() block {
	live := block{kind: "assistant", interrupted: true}
	if v.live == nil {
		return live
	}
	if v.live.content != nil {
		live.text = v.live.content.src
	}
	if v.live.thinking != nil {
		live.reasoning = v.live.thinking.src
	}
	return live
}

// streamChunk updates the live surfaces from the stream buffers cheaply (one
// string copy per segment) and coalesces the expensive repaint - full re-wrap
// plus the scroll relayout cascade - to at most one per paintGap, leading
// edge first so the first chunk of a turn paints immediately.
func (v *guiView) streamChunk() {
	g := v.gui
	reasoning, content := g.StreamText()
	if reasoning == "" && content == "" {
		return
	}
	if v.live == nil {
		v.live = newLiveArea()
		// The streaming turn is the transcript's newest row - same scroll,
		// same gutter, same tail the pinned view follows. It grows the
		// scroll's content, never the viewport that holds it.
		v.liveRow = container.New(cardStackLayout{trailing: true}, v.live.box)
		v.setLiveShown(v.winLast == len(v.committed))
	}
	v.live.setText(reasoning, content, g.showReasoning())
	if v.paintGap <= 0 || time.Since(v.lastFlush) >= v.paintGap {
		v.flushLive()
		return
	}
	if v.flushPending {
		return
	}
	v.flushPending = true
	wait := v.paintGap - time.Since(v.lastFlush)
	time.AfterFunc(wait, func() { g.post(func() { v.flushLive() }) })
}

// flushLive repaints the streaming row only: the live surfaces re-wrap, the
// row's measured height grows the scroll content (the pinned view follows,
// history stays put), and every other row early-returns from Resize because
// its size did not change - that is what keeps a flush O(live) instead of
// O(transcript).
func (v *guiView) flushLive() {
	v.flushPending = false
	v.lastFlush = time.Now()
	if v.live != nil {
		v.live.refresh()
	}
	if v.liveSeen {
		v.relayoutTranscript()
	}
	v.refreshStatus()
}

// layoutCenter re-runs centerLayout against the column's current size. It
// goes straight to the center instead of re-laying the border: the border
// sizes its center with Resize, which early-returns when the height did not
// change - and with the fixed chrome moved out of the center, a streaming
// flush rarely changes it. That early-return is what left the live area's
// size stale between turns.
func (v *guiView) layoutCenter() {
	if v.center != nil {
		v.center.Layout.Layout(v.center.Objects, v.center.Size())
	}
}

// centerResized is what the callers that *change* the center column want: re-lay
// it, then keep holding the working edge. The question card taking or giving back
// its share of the column changes the transcript's viewport, so an offset that was
// the bottom stops being one - and a view following the tail must not lose it
// because a prompt went up or came down. That happens several times a turn, which
// is how the old geometry-derived pin came to read the panel as the human scrolling
// away. It is a separate call rather than a rule inside layoutCenter because
// layoutCenter is also how the column is re-laid from inside a layout pass, and a
// scroll is not the place to mutate the tree.
func (v *guiView) centerResized() {
	v.layoutCenter()
	if v.pinned {
		v.follow()
	}
}

// rebuildAll re-renders every block (the thinking toggle changes how past
// turns look): heights return to estimates - visibility was exactly what
// changed them - and the window rebuilds its rows from the new state.
func (v *guiView) rebuildAll() {
	for i := range v.committed {
		v.blockH[i] = estimateBlockHeight(v.shown(i))
	}
	v.detachLive()
	// Waiting cards are built by the same blockCards, so a thinking toggle that
	// rebuilt everything else would leave them rendering the old visibility.
	if len(v.pending) > 0 {
		v.rebuildPendingRow()
	}
	// Every materialized row is stale now (visibility changed what it
	// renders): evict all of them and let the window rebuild from the new
	// state.
	for _, ref := range v.winRows {
		v.body.Remove(ref.c)
	}
	v.winRows = nil
	v.winFirst, v.winLast = -1, -1 // defeat setWindow's no-change shortcut
	v.recomputeWindow()
	// Re-stream the turn in flight from its buffers, if any.
	v.streamChunk()
	// A rebuild replaces every row, so the content is taller or shorter than what
	// was there before: re-lay the column and stay on the tail if that is what the
	// view has been doing.
	v.centerResized()
}

func (v *guiView) toggleThinking() {
	on := v.gui.ToggleReasoning()
	v.rebuildAll()
	v.noteLocal(map[bool]string{true: "thinking shown", false: "thinking hidden"}[on])
}

// ------------------------------------------------------------------ the view --

func dimStyle() widget.RichTextStyle {
	return widget.RichTextStyle{ColorName: theme.ColorNameDisabled}
}

// plainRT, dimRT and signalRT are the three colours transcript text comes in.
func plainRT(text string) *widget.RichText {
	return selectableRT(widget.NewRichText(&widget.TextSegment{Text: text}))
}

func dimRT(text string) *widget.RichText {
	return selectableRT(widget.NewRichText(&widget.TextSegment{Text: text, Style: dimStyle()}))
}

// signalRT is HighImportance made explicit: the colour errorRT used to paint
// with, now that the widget it came from is gone.
func signalRT(text string) *widget.RichText {
	return selectableRT(widget.NewRichText(&widget.TextSegment{Text: text,
		Style: widget.RichTextStyle{ColorName: theme.ColorNamePrimary}}))
}

// selectableRT is the invariant on every transcript body: wrapped, and selectable
// by mouse so ⌘C has something to copy. Fyne put selection into RichText in 2.9
// (RichText.Selectable), which is why every card body can now be the widget that
// renders its markdown; before that, selection lived only in Label and Entry, and
// its geometry calls into the RichText provider are unexported, so a styled block
// had to choose between its formatting and the clipboard.
//
// Mono bodies set Wrapping themselves - see monoRT.
func selectableRT(rt *widget.RichText) *widget.RichText {
	rt.Wrapping = fyne.TextWrapWord
	rt.Selectable = true
	return rt
}

// markdownRT renders a block with fyne's own markdown parser, and it selects: the
// text that reaches the clipboard is the rendered text, so the ** and ` markers
// stay on the screen where they belong.
func markdownRT(text string) *widget.RichText {
	return selectableRT(widget.NewRichTextFromMarkdown(text))
}

// messageKindLabel names a message block's area and picks its side: text the
// human typed sits right-justified like a sent chat bubble, and harness-authored
// feedback stays on the left so the two never read alike.
func messageKindLabel(b block) (label string, align fyne.TextAlign) {
	switch {
	case len(b.transcript) > 0:
		return "tool call", fyne.TextAlignLeading
	case b.kind == "assistant":
		return "LLM output", fyne.TextAlignLeading
	case b.kind == "user":
		// The human's side when they spoke. `typed` is that answer, carried from
		// the site that wrote the message; the named subtypes only back-fill
		// transcripts written before it was, and they earn their place because
		// those wrappers quote the human rather than report on them: "" is an
		// unwrapped entry (the first task, a human-mode command),
		// "UserSteering" is steering, and "UserNewTask" is whatever was typed at
		// the ready line - the session going on, not a discrete task, whatever
		// the sentence handed to the model calls it. Everything else stays left:
		// a rejection, a format error, a job update, a parent's message to a
		// child, "Temporary interruption caught." - the harness talking *about*
		// an exchange must not borrow the human's side of the transcript.
		// The same rule the ledger uses to retire a human floor, in one place
		// (model.TypedByHuman). b.typed is the answer carried from the site that
		// wrote the message; the subtypes back-fill transcripts written before it.
		if b.typed || model.TypedByHuman(model.Message{
			"extra": map[string]any{"interrupt_type": b.subtype},
		}) {
			return "user", fyne.TextAlignTrailing
		}
		return "harness", fyne.TextAlignLeading
	default:
		return b.kind, fyne.TextAlignLeading
	}
}

// quitKeyName names the native quit hotkey the notes point at.
func quitKeyName() string {
	if isMacOS {
		return "⌘Q"
	}
	return "Ctrl+Q"
}

// ------------------------------------------------------------------ bubbles --
//
// The transcript's message areas are speech bubbles in the style of
// apptrix.org/components/widget/chat (the Fyne add-ons gallery chat widget
// that defines this UI's reference look): a rounded body with a tail flaring to
// a point on the sender's side.
//
// The kind is carried by a coloured **outline**, not by a tinted fill. The
// fills were each accent blended 16-20% onto the theme background, which asked
// the reader to decode a surface hue while reading the text sitting on it; side
// by side the pale tints were near-identical at a glance and only the violet
// was nameable. Outlines take the same hues at full intensity and leave the
// interior the plain theme surface, so body text sits on one background
// throughout the transcript and the colour lives where it costs nothing.
//
// Opaque still matters as much as the widget did: the first cut used low-alpha
// fills on a raw canvas rectangle and rendered effectively invisible. That
// failure is why the interior is a solid surface rather than nothing, and why
// the stroke has a floor - see bubbleSurface and bubbleStrokeWidth.

// bubbleAccent is each kind's hue. The hues are the ones the tinted design
// already used; what changed is that they are painted at full intensity instead
// of blended down. They stay far apart (blue, violet, green, amber, slate) so
// the five kinds are tellable at a glance on both theme variants, and they are
// fixed rather than theme colour names for the reason that has not changed:
// ColorNamePrimary (user) and ColorNameHyperlink (LLM output) are both blue in
// the default theme, so two kinds would share a colour by construction.
//
// Every entry names A: 0xff explicitly and that is not decoration. As blend
// inputs these hues went through blendOnto, which set alpha on the result and
// never read it, so a zero alpha here was harmless - and a three-field literal
// silently produces one. Painted straight as a stroke, that same zero is a
// fully transparent line: the bubble is there, the frame is invisible, and
// nothing fails. Opaque is the property, exactly as it was for the fills.
var bubbleAccent = map[string]color.NRGBA{
	"user":       {R: 0x3b, G: 0x82, B: 0xf6, A: 0xff}, // blue
	"harness":    {R: 0xe0, G: 0x8a, B: 0x14, A: 0xff}, // amber
	"thinking":   {R: 0x8a, G: 0x93, B: 0xa6, A: 0xff}, // slate
	"tool call":  {R: 0x2f, G: 0xa9, B: 0x5c, A: 0xff}, // green
	"LLM output": {R: 0x8b, G: 0x5c, B: 0xf6, A: 0xff}, // violet
}

// bubbleNeutral is the outline for every kind without a hue of its own: notes,
// the exit marker, errors, system blocks and the free-form compaction titles.
// Unlabelled feedback is meant to recede behind the five kinds that carry
// meaning, and it does: uncoloured text on a plain background needs its frame
// to be the least assertive thing in the row.
var bubbleNeutral = color.NRGBA{R: 0x6b, G: 0x72, B: 0x80, A: 0xff} // slate

// bubbleSurface is a bubble's interior: the theme background, uncoloured and
// opaque. Uncoloured because the outline is the kind marker now. Opaque because
// a bubble is not the only thing under a transcript row - the scroll's padding
// rectangles and whatever the row did before it paint first - so a transparent
// interior showed them through the body.
func bubbleSurface() color.Color { return theme.Color(theme.ColorNameBackground) }

// bubbleOutline is a kind's stroke colour: the same hue the fill used, turned up
// to full strength. "Same colour, brighter" is the whole redesign - a hue at 20%
// onto the background reads as a slightly warm grey, and an outline that faint
// is indistinguishable from the neutral ones, which is how the five kinds stop
// being five.
func bubbleOutline(label string) color.Color {
	if accent, ok := bubbleAccent[label]; ok {
		return accent
	}
	return bubbleNeutral
}

// bubbleStrokeWidth is the outline's weight: half the theme padding, so it
// scales with the theme like every other spatial value in this file. The floor
// of one point is deliberate and is the second hard pixel here (the other is the
// tip softening in points): a stroke that rounds down to nothing is the
// invisible-bubble failure this section has been burned by twice, and that is
// worth more than theme purity at a padding of one.
func bubbleStrokeWidth(w fyne.Widget) float32 {
	return max(theme.SizeForWidget(theme.SizeNamePadding, w)/2, 1)
}

// bubbleTailDrop/tailBase: how far the tail hangs below the body and how much
// of the bottom edge it flares from; content must stay clear of the drop.
func bubbleTailDrop(w fyne.Widget) float32 {
	return theme.SizeForWidget(theme.SizeNamePadding, w) * 1.5
}

func bubbleTailBase(w fyne.Widget) float32 {
	return theme.SizeForWidget(theme.SizeNamePadding, w) * 2
}

// bubble is the speech-bubble background: a rounded body with a tail to a
// point on the sender's side, an opaque theme-surface interior and the kind's
// colour as the outline. It is a real widget (not a raw canvas shape) so the
// container renderers treat it like any other object, and it is a single
// ArbitraryPolygon rather than two shapes stacked to fake a border: the Fyne
// primitive strokes the path itself, in both painters.
type bubble struct {
	widget.BaseWidget
	label string
	mine  bool
	shape *canvas.ArbitraryPolygon
	// topInset lowers the top edge from the widget's own top so the stroke
	// passes through the middle of the title strip painted over it.
	topInset float32
}

func newBubble(label string, mine bool) *bubble {
	shape := canvas.NewArbitraryPolygon(nil, bubbleSurface())
	shape.StrokeColor = bubbleOutline(label)
	b := &bubble{label: label, mine: mine, shape: shape}
	b.ExtendBaseWidget(b)
	// StrokeWidth is left to Layout: it is a theme lookup against the widget,
	// and reading it here would ask the base widget for its size before it has
	// been extended.
	return b
}

func (b *bubble) points(s fyne.Size) ([]fyne.Position, []float32) {
	w, h := s.Width, s.Height
	top := min(b.topInset, h)
	drop := min(bubbleTailDrop(b), h-top)
	base := min(bubbleTailBase(b), w)
	body := h - drop
	radius := theme.SizeForWidget(theme.SizeNamePadding, b)
	// The tip is barely softened; rounding it would blunt the tail.
	tip := min(radius/4, 1)
	if b.mine {
		return []fyne.Position{
			{X: 0, Y: top},
			{X: w, Y: top},
			{X: w, Y: h},           // the point, below the body, on our side
			{X: w - base, Y: body}, // the tail flares from here
			{X: 0, Y: body},
		}, []float32{radius, radius, tip, 0, radius}
	}
	return []fyne.Position{
		{X: 0, Y: top},
		{X: w, Y: top},
		{X: w, Y: body},
		{X: base, Y: body}, // the tail flares from here
		{X: 0, Y: h},       // the point, below the body, on the sender's side
	}, []float32{radius, radius, radius, 0, tip}
}

func (b *bubble) CreateRenderer() fyne.WidgetRenderer {
	return &bubbleRenderer{b: b}
}

type bubbleRenderer struct {
	b       *bubble
	laid    fyne.Size
	laidTop float32
}

func (r *bubbleRenderer) Layout(s fyne.Size) {
	// Parents re-run Layout on every container refresh (each streaming flush
	// relayouts the whole transcript); re-rasterising an unchanged polygon is
	// pure CPU burn, so only repaint when the size or the border position moved.
	if s == r.laid && r.laidTop == r.b.topInset {
		return
	}
	r.laid = s
	r.laidTop = r.b.topInset
	r.b.shape.FillColor = bubbleSurface()
	r.b.shape.StrokeColor = bubbleOutline(r.b.label)
	r.b.shape.StrokeWidth = bubbleStrokeWidth(r.b)
	r.b.shape.Points, r.b.shape.CornerRadii = r.b.points(s)
	r.b.shape.Resize(s)
	canvas.Refresh(r.b.shape)
}

func (r *bubbleRenderer) MinSize() fyne.Size { return fyne.Size{} }

func (r *bubbleRenderer) Objects() []fyne.CanvasObject { return []fyne.CanvasObject{r.b.shape} }

func (r *bubbleRenderer) Refresh() {
	r.laid = fyne.Size{}
	r.Layout(r.b.Size())
}

func (r *bubbleRenderer) Destroy() {}

// area is one message's text area: the bubble behind, the header/metrics line
// and the body in front, inset so nothing sits over the tail. It is a real
// widget, not a bare container wrapper: the GL painter's type-switch handles
// fyne.Widget and *fyne.Container, and a struct that merely embeds a container
// matches neither, so it draws nothing on screen while the forgiving software
// test painter makes it look fine headless.
type area struct {
	widget.BaseWidget
	label  string
	header *widget.RichText
	// actions rides the card's top border: it is the control for the text
	// underneath it, and a row of its own would spend a line the transcript
	// cannot afford.
	actions *fyne.Container
	body    fyne.CanvasObject
	bubble  *bubble
	stack   *fyne.Container
	// content holds the body alone; the title is painted over the bubble's
	// top edge. titleHeight is the inset the body leaves for that strip.
	content     *fyne.Container
	titleHeight float32
}

// setActions gives a card its controls. Call it while the card is being built:
// blockCards is a pure function of the block, and only the view knows what a
// button may legitimately do - so the wiring happens in newRow, before the row
// reaches the canvas, and nothing has to be refreshed afterwards.
func (a *area) setActions(objs ...fyne.CanvasObject) {
	a.actions.Objects = objs
	// A button is taller than a line of text. Cards with a control need a
	// deeper inset so the button does not sit on the first line of output.
	pad := theme.Padding()
	top := max(a.titleHeight, a.actions.MinSize().Height)
	a.content.Layout = layout.NewCustomPaddedLayout(top, bubbleTailDrop(a)+pad, pad, pad)
	a.bubble.topInset = top / 2
	a.bubble.Refresh()
	a.content.Refresh()
	a.Refresh()
}

// cardTitleLayout puts the title and controls on the bubble's top stroke. Both
// sit on opaque patches of the card's own surface, which break the outline the
// way a fieldset legend breaks its frame; the line between them is the bubble's
// own stroke, still painted where neither patch covers it. MinSize is empty so
// the strip never adds height of its own - the body's inset is the only space
// the title costs.
type cardTitleLayout struct{}

func (cardTitleLayout) MinSize([]fyne.CanvasObject) fyne.Size { return fyne.Size{} }

func (cardTitleLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	titleBG, header, actionsBG, actions := objs[0], objs[1], objs[2], objs[3]
	// The patch hides the outline with the card's own surface, so it has to
	// follow a theme change the same way the bubble's fill does.
	for _, patch := range []fyne.CanvasObject{titleBG, actionsBG} {
		if rect, ok := patch.(*canvas.Rectangle); ok {
			rect.FillColor = bubbleSurface()
			rect.Refresh()
		}
	}
	title := header.MinSize()
	acts := actions.MinSize()
	h := max(title.Height, acts.Height)
	gap := theme.Padding() / 2
	// Leave a run of frame visible outside both ends. Four paddings is 16px
	// in the default theme: enough to read as a line, not a gap in the card.
	inset := theme.Padding() * 4

	header.Resize(fyne.NewSize(title.Width, title.Height))
	header.Move(fyne.NewPos(inset, (h-title.Height)/2))
	titleBG.Resize(fyne.NewSize(title.Width+2*gap, h))
	titleBG.Move(fyne.NewPos(inset-gap, 0))

	if acts.Width > 0 {
		x := size.Width - inset - acts.Width
		actions.Resize(fyne.NewSize(acts.Width, acts.Height))
		actions.Move(fyne.NewPos(x, (h-acts.Height)/2))
		actionsBG.Resize(fyne.NewSize(acts.Width+2*gap, h))
		actionsBG.Move(fyne.NewPos(x-gap, 0))
	} else {
		actions.Resize(fyne.NewSize(0, 0))
		actions.Move(fyne.NewPos(0, 0))
		actionsBG.Resize(fyne.NewSize(0, 0))
		actionsBG.Move(fyne.NewPos(0, 0))
	}
}

func (a *area) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(a.stack)
}

// areaColor is each kind's header colour, and the answer is the same for every
// kind: the plain theme foreground. Under a tinted fill this was a readability
// fix (same-hue text on same-hue surface - blue on blue, amber on amber - was
// near-unreadable). With the outline carrying the kind it is a redundancy fix:
// a coloured header would say again what the frame already said, in a place
// where it competes with the text. The parameter stays so a future per-kind
// header colour is one function rather than a fourth stringly-coupled site; it
// ignoring its argument today is the honest shape of "no per-kind header
// colour", not a half-finished tint.
func areaColor(string) fyne.ThemeColorName { return theme.ColorNameForeground }

// areaCard builds one transcript text area for a message kind: an outlined
// speech bubble - opaque theme surface inside, the kind's hue on the frame -
// with the title, tokens and generation time written into its top border and
// the body immediately below.
//
// label is the kind: it keys the outline colour, the bubble, and every lookup
// that finds a card by what it is. title is what the human reads there - the
// same word for most cards, but a tool's own name for a tool result. pre names
// the region ("pending user") and mark what happened to the turn ("LLM output
// · interrupted"); both qualify the title rather than the kind, because turning
// a state into a kind would move the card into a different vocabulary to save
// a word.
func areaCard(pre, label, title, mark string, m metrics, body fyne.CanvasObject, align fyne.TextAlign) *area {
	mine := align == fyne.TextAlignTrailing
	header := widget.NewRichText(&widget.TextSegment{
		Text:  cardHeaderText(pre, title, mark, m),
		Style: widget.RichTextStyle{ColorName: areaColor(label), Alignment: align},
	})
	// A border legend is one line. Wrapping it would make the inset grow with
	// the card's width, which is the line of height this change removes.
	header.Wrapping = fyne.TextWrapOff
	if rt, ok := body.(*widget.RichText); ok {
		alignRT(rt, align)
	} else if align != fyne.TextAlignLeading {
		alignTree(body, align)
	}
	pad := theme.Size(theme.SizeNamePadding)
	titleHeight := header.MinSize().Height
	b := newBubble(label, mine)
	b.topInset = titleHeight / 2
	actions := container.NewHBox()
	content := container.New(layout.NewCustomPaddedLayout(titleHeight, bubbleTailDrop(b)+pad, pad, pad), body)
	a := &area{
		label:       label,
		header:      header,
		actions:     actions,
		body:        body,
		bubble:      b,
		content:     content,
		titleHeight: titleHeight,
		stack: container.NewStack(b, content, container.New(cardTitleLayout{},
			canvas.NewRectangle(bubbleSurface()), header,
			canvas.NewRectangle(bubbleSurface()), actions)),
	}
	a.ExtendBaseWidget(a)
	return a
}

// cardHeaderText is an area's header: the region word, the message kind, the
// turn's qualifier, then the token split and the generation time. The prefix runs
// into the kind with a space, because it is a word about the kind ("pending
// user"); the rest are separate facts and take the bullet. Empty parts are
// omitted, and so are zeros - and cost is not among the parts at all, because a
// card prices one turn and per-million pricing rounds that to nothing.
func cardHeaderText(pre, label, mark string, m metrics) string {
	parts := []string{strings.TrimSpace(pre + " " + label)}
	if mark != "" {
		parts = append(parts, mark)
	}
	// Tokens, then time - and no money. Under per-million pricing a single
	// turn's cost rounds to "$0.00" often enough to mislead, so money is a
	// run-level figure and belongs to the footer alone (ui/blocks.go costText).
	if t := tokenText(m.In, m.Out, m.Tokens); t != "" {
		parts = append(parts, t)
	}
	if m.Elapsed > 0 {
		parts = append(parts, fmt.Sprintf("%.1fs", m.Elapsed))
	}
	return strings.Join(parts, " · ")
}

// alignRT sets the row alignment of every text segment (user entries trail).
func alignRT(rt *widget.RichText, align fyne.TextAlign) {
	if align == fyne.TextAlignLeading {
		return
	}
	for _, s := range rt.Segments {
		if ts, ok := s.(*widget.TextSegment); ok {
			st := ts.Style
			st.Alignment = align
			ts.Style = st
		}
	}
}

// monoBlock renders fixed-width lines as one monospace RichText that scrolls
// sideways instead of reflowing: the columns of `$ cmd` / `exit N` /
// output are the point. The block is deliberately a single widget -
// widget.TextGrid materializes a canvas.Text and a rectangle per *cell*, and
// Fyne walks every object in the tree on every repaint frame (EnsureMinSize
// + paint), so a screenful of output rendered as a grid measured at roughly
// a fifth of a core sitting idle. Wrapping off means MinSize reports the
// widest real line; the horizontal scroller owns the overflow, so long
// output never pushes the transcript (or the window) wider than it is.
func monoBlock(lines []string) fyne.CanvasObject {
	// Wraps the shared selectable monospace text in a horizontal scroller: the
	// columns of `$ cmd` / `exit N` / output are the point, so the text must
	// not reflow, and the scroller owns the overflow. MinSize reports the widest
	// real line, which is what keeps a long result from pushing the transcript -
	// or the window - wider than it is.
	//
	// TextGrid remains the wrong tool for the reason this file already records:
	// a canvas.Text and a rectangle per *cell*, walked every frame.
	return container.NewHScroll(monoRT(lines))
}

// transcriptGrid renders a tool block's lines as fixed-width text inside a
// scrollable card: monoBlock for the widget choice, and a hard growth cap
// here. A card shows about ten lines and no more - taller output scrolls
// inside the card instead of pushing the transcript (and the model's
// attention) around it. The viewport height is min(content, cap): short
// results stay exactly their size, long ones stop at ten measured lines and
// grow vertical scrollbars, which is what Scroll.SetMinSize expresses - a
// floor the layout may not squeeze below, and no taller.
func transcriptGrid(lines []string) fyne.CanvasObject {
	txt := monoRT(lines)
	sc := container.NewScroll(txt)
	line := fyne.MeasureText("M", theme.TextSize(), fyne.TextStyle{Monospace: true}).Height
	capH := 10 * line
	if h := txt.MinSize().Height; h < capH {
		capH = h
	}
	sc.SetMinSize(fyne.NewSize(0, capH))
	return sc
}

// monoRT is the one monospace text widget behind both the capped transcript card
// and the scrolling monoBlock: a single selectable run rather than a cell grid.
// Wrapping stays off so the columns line up and the horizontal scroller owns the
// overflow; selection is the RichText's own, so a drag across output keeps the
// line breaks the reader sees.
func monoRT(lines []string) *widget.RichText {
	rt := widget.NewRichText(&widget.TextSegment{Text: strings.Join(lines, "\n"),
		Style: widget.RichTextStyle{TextStyle: fyne.TextStyle{Monospace: true}}})
	rt.Wrapping = fyne.TextWrapOff
	rt.Selectable = true
	return rt
}

func exitRT(b block) *widget.RichText {
	rt := widget.NewRichText(
		&widget.TextSegment{Text: "✓ " + b.title + "\n", Style: widget.RichTextStyle{ColorName: theme.ColorNameSuccess}},
		&widget.TextSegment{Text: b.text, Style: dimStyle()})
	rt.Wrapping = fyne.TextWrapWord
	rt.Selectable = true // both colours of the line copy as one selection
	return rt
}

// interruptedMark is the one word a card carries when its turn was cut off
// mid-generation. It is deliberately not an icon: the tab strip already uses ⚠
// for "a prompt is waiting here" (decision 15), and a second meaning for the same
// glyph in the same window is how a marker stops being readable.
const interruptedMark = "interrupted"

// pendingPrefix is the word on a waiting card's label: the message is the loop's
// but not yet the conversation's, and the prefix is what keeps "user" from
// reading as a turn that already happened.
const pendingPrefix = "pending"

// blockCards renders one transcript entry as the bordered text areas it
// contains: an assistant turn becomes a "thinking" area and an "LLM output"
// area, a tool result is a "tool call" grid, and input-box entries are
// right-justified "user" areas. Notes, errors and the exit marker stay plain
// rows: they are UI feedback, not message text.
func blockCards(b block, showThinking bool) []fyne.CanvasObject {
	// One word for both of a turn's cards: an interrupted turn is one event, and
	// marking only the prose while the thinking above it stayed unmarked would
	// leave half the story to be inferred.
	mark := ""
	if b.interrupted {
		mark = interruptedMark
	}
	pre := ""
	if b.queued {
		pre = pendingPrefix
	}
	if len(b.transcript) > 0 || b.kind == "user" || b.kind == "system" {
		label, align := messageKindLabel(b)
		// The kind stays "tool call" for colour and lookup, but the reader
		// needs the tool that answered: "read" and "bash" are not the same
		// event. Old transcripts carried no tool name, and bash was the only
		// thing that could have run then.
		title := label
		if label == "tool call" {
			title = b.tool
			if title == "" {
				title = model.ToolBash
			}
		}
		if len(b.transcript) > 0 {
			return []fyne.CanvasObject{areaCard(pre, label, title, mark, b.stats, transcriptGrid(b.transcript), align)}
		}
		return []fyne.CanvasObject{areaCard(pre, label, title, mark, b.stats, mdBody(b.text), align)}
	}
	switch b.kind {
	case "assistant":
		var cards []fyne.CanvasObject
		if b.reasoning != "" {
			// Foreground text, not the dimmed styling notes get. That used to
			// be because dim grey was illegible on the tinted fill; the fill
			// is gone and the choice stays, because what marks this card as
			// reasoning is its slate outline, not a faded type weight.
			body := mdBody(b.reasoning)
			if !showThinking {
				body = plainRT(hiddenThinkingMarker(b.reasoning))
			}
			cards = append(cards, areaCard(pre, "thinking", "thinking", mark, b.stats, body, fyne.TextAlignLeading))
		}
		// A tool-call-only turn has empty content: no prose to show, so emit
		// no LLM output bubble rather than an empty violet frame. The turn's
		// real output is the tool call result that follows.
		if b.text != "" {
			cards = append(cards, areaCard(pre, "LLM output", "LLM output", mark, b.stats, mdBody(b.text), fyne.TextAlignLeading))
		}
		return cards
	case "exit":
		// A card like every other: the ✓ marker and the exit text stay two
		// colours in one body, and the header says what the row is.
		return []fyne.CanvasObject{areaCard(pre, "exit", "exit", mark, metrics{}, exitRT(b), fyne.TextAlignLeading)}
	case "compaction":
		// Its own card, in the transcript's flow: the session's story keeps
		// one continuous scroll across the boundary.
		return []fyne.CanvasObject{areaCard(pre, b.title, b.title, mark, metrics{}, mdBody(b.text), fyne.TextAlignLeading)}
	case "error":
		// The text most likely to be pasted somewhere else, and the one that used
		// to need retyping: it is selectable like every other body now, in the
		// same signal colour errorRT painted with.
		return []fyne.CanvasObject{areaCard(pre, "error", "error", mark, metrics{}, signalRT(b.text), fyne.TextAlignLeading)}
	default: // notes: UI feedback, the session header, command results
		return []fyne.CanvasObject{areaCard(pre, "note", "note", mark, metrics{}, dimRT(b.text), fyne.TextAlignLeading)}
	}
}

// mdBody packs mdBlocks into the single object an areaCard wants.
func mdBody(src string) fyne.CanvasObject {
	blocks := mdBlocks(src)
	if len(blocks) == 0 {
		return markdownRT("")
	}
	if len(blocks) == 1 {
		return blocks[0]
	}
	return container.NewVBox(blocks...)
}

// cardGap is the one vertical distance between any two transcript cards. Its
// value is the theme padding the live turn's plain VBox happened to give
// thinking and LLM output - that was never a rule, just the absence of a
// spacer. Everywhere else paid for a label-height spacer as well, which is
// what made the transcript uneven. The narrow gap is now deliberate and
// universal.
func cardGap() float32 { return theme.Padding() }

// cardStackLayout stacks cards with exactly cardGap between them. A VBox adds
// its own padding, and the old label-height spacer added a line on top of that
// - which is why two cards inside one live turn sat close together while every
// other pair of cards sat a whole line apart. There is no spacer widget now:
// the gap is the layout's, so every row pays it the same way. trailing says
// whether the row owns the gap after its last card. Committed and pending rows
// do, because the next row starts after it; the live turn's inner box does not,
// because its outer row owns that one.
type cardStackLayout struct{ trailing bool }

func (l cardStackLayout) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var h float32
	cards := 0
	for _, o := range objs {
		if !o.Visible() {
			continue
		}
		h += o.MinSize().Height
		cards++
	}
	if cards == 0 {
		return fyne.Size{}
	}
	gaps := cards - 1
	if l.trailing {
		gaps++
	}
	return fyne.NewSize(0, h+float32(gaps)*cardGap())
}

func (l cardStackLayout) Layout(objs []fyne.CanvasObject, s fyne.Size) {
	y := float32(0)
	for _, o := range objs {
		if !o.Visible() {
			continue
		}
		h := o.MinSize().Height
		o.Resize(fyne.NewSize(s.Width, h))
		o.Move(fyne.NewPos(0, y))
		y += h + cardGap()
	}
}

// liveArea is the streaming turn: a bordered area per kind ("thinking" and
// "LLM output"), each rendering its markdown incrementally the way
// scanBlocks describes - a block that has closed is parsed exactly once and
// its widget kept; only the open tail is re-parsed per flush, with an
// unterminated fence closed for the preview so raw fence syntax never shows.
// The areas appear as their kinds start streaming; the header gains its
// metrics when the message lands.
type liveArea struct {
	box      *fyne.Container
	thinking *liveStream
	content  *liveStream
}

// liveStream is one section's incremental state: the closed block widgets,
// the re-rendered tail holder, and the scanner cursor over the source.
type liveStream struct {
	src     string
	sec     *fyne.Container // closed blocks, then tail
	tail    *fyne.Container // slot holding the open tail's render
	cur     int             // scan cursor: bytes of complete lines seen
	open    int             // start of the block still open: the tail's text
	inFence bool
	fence   string
	hidden  bool
}

func newLiveArea() *liveArea {
	// No trailing gap here: the outer live row owns the one after the last
	// streaming card, just as a committed row does.
	return &liveArea{box: container.New(cardStackLayout{})}
}

// setText keeps both sections current; the string copies here are cheap, the
// parsing happens inside update, throttled by the streamChunk paint gap.
func (l *liveArea) setText(reasoning, content string, show bool) {
	if reasoning != "" {
		l.ensure(&l.thinking, "thinking")
		l.thinking.set(show, reasoning)
	}
	if content != "" {
		l.ensure(&l.content, "LLM output")
		l.content.set(true, content)
	}
}

func (l *liveArea) ensure(stream **liveStream, label string) {
	if *stream != nil {
		return
	}
	s := &liveStream{}
	s.tail = container.NewVBox(markdownRT(""))
	s.sec = container.NewVBox(s.tail)
	*stream = s
	// No mark here: this is the turn in flight, and what it will have been is
	// not known until it commits.
	l.box.Add(areaCard("", label, label, "", metrics{}, s.sec, fyne.TextAlignLeading))
}

// set renders one section: thinking hidden behind the toggle collapses to
// the marker (its blocks discarded, rescanned if shown again); visible text
// advances the incremental parse.
func (s *liveStream) set(show bool, src string) {
	s.src = src
	if !show {
		if !s.hidden {
			s.sec.Objects = []fyne.CanvasObject{s.tail}
			s.cur, s.open, s.inFence, s.fence = 0, 0, false, ""
			s.hidden = true
		}
		s.tail.Objects = []fyne.CanvasObject{plainRT(hiddenThinkingMarker(src))}
		s.tail.Refresh()
		return
	}
	if s.hidden {
		s.sec.Objects = []fyne.CanvasObject{s.tail}
		s.cur, s.open, s.inFence, s.fence = 0, 0, false, ""
		s.hidden = false
	}
	s.update()
}

func (s *liveStream) update() {
	added := false
	cur, open, inFence, fence := scanBlocks(s.src, s.cur, s.open, s.inFence, s.fence, false, func(raw string, isFence bool, info string, lines []string) {
		var w fyne.CanvasObject = markdownRT(raw)
		if isFence {
			w = codeCard(info, lines)
		}
		// Closed blocks enter above the tail holder: order is history.
		n := len(s.sec.Objects)
		objs := make([]fyne.CanvasObject, 0, n+1)
		objs = append(objs, s.sec.Objects[:n-1]...)
		s.sec.Objects = append(append(objs, w), s.tail)
		added = true
	})
	s.cur, s.open, s.inFence, s.fence = cur, open, inFence, fence
	tail := s.src[s.open:]
	if s.inFence {
		// The open fence, closed for the preview: the reader sees code, not
		// the syntax of a block that is not finished yet.
		tail += "\n" + s.fence + "\n"
	}
	s.tail.Objects = []fyne.CanvasObject{markdownRT(tail)}
	s.tail.Refresh()
	if added {
		s.sec.Refresh() // layout for the new blocks; tail-only updates skip it
	}
}

// refresh re-wraps the live surfaces (the O(length) passes) after a flush or
// a width change. Closed blocks pay only a re-wrap; their markdown is never
// re-parsed.
func (l *liveArea) refresh() {
	for _, s := range []*liveStream{l.thinking, l.content} {
		if s == nil {
			continue
		}
		for _, o := range s.sec.Objects {
			if r, ok := o.(interface{ Refresh() }); ok {
				r.Refresh()
			}
		}
	}
}

// -------------------------------------------------------------------- status --

func (v *guiView) refreshStatus() {
	g := v.gui
	// Only push strings that actually changed: this runs on every content
	// change (including the streaming flush), and SetText/SetTitle repaint
	// the label and the whole window frame.
	if text := g.RunStats(); text != v.status.Text {
		v.status.SetText(text)
	}
	// The title is the window's, and only the visible session speaks for it: a
	// background tab's tick retitling the window would make the mode in the title
	// bar belong to a session nobody is looking at. What was last applied is
	// therefore remembered on the shell, not on this view - a tab that set the
	// string while hidden would count it as applied and never show it when the
	// human finally selects it.
	if title := "mini · " + g.cfg.Mode.Get(); g.sh.isCurrent(g) && title != g.sh.lastTitle {
		g.sh.lastTitle = title
		v.win.SetTitle(title)
	}
	if running := g.loopRunning(); running != v.wasRunning {
		if !running {
			// Belt for the paths that never produce a result message: a
			// cancelled step, a refused action, a run that ended on an error.
			// Without this the last thing a stopped session shows is a card
			// claiming work is happening, which is the exact confusion the
			// card exists to remove (Issuer).
			g.SettleCalls()
		}
		v.wasRunning = running
		// The menu bar draws its dropdowns when opened, so the field alone
		// carries the state; there is nothing to invalidate. It is the window's
		// item and this session's run, so only the visible tab drives it -
		// otherwise the one enabled action in the menu stops a turn in whichever
		// background session ticked last.
		if item := g.sh.cancelItem; item != nil && g.sh.isCurrent(g) {
			item.Disabled = !running
		}
	}
}

// setPrefill paints the line between the footer and the input box, and clears it
// with nil. It is the answer to "is this window dead?": a resumed conversation
// re-sends its whole stored context, and once the system prompt has changed under
// it none of that context is in the server's prefix cache, so the first token can
// be minutes away. Until this line existed the window said nothing at all for
// those minutes, which reads exactly like a hang.
//
// Only the elapsed branch runs today. The counts branch below is kept because the
// model still carries the fields and the restore path is real (see
// TODO(prefill-provenance) in model/prefill.go), but nothing populates them:
// sushi's prefill_tokens_live/expected name the server's one in-flight prefill, not
// this request's, and there is no join key on the sessions[] row that would change
// that. A percentage that quietly belongs to another tab's prompt is worse than the
// plain "still working" line, which already answers the question the user came to
// the window to ask.
func (v *guiView) setPrefill(p *model.Prefill) {
	text := ""
	if p != nil {
		secs := int(p.Elapsed / time.Second)
		if p.Expected > 0 {
			text = fmt.Sprintf("prefilling %dk/%dk tok (%d%%) · %ds",
				p.Live/1000, p.Expected/1000, min(int(p.Live*100/p.Expected), 100), secs)
		} else {
			text = fmt.Sprintf("waiting for the model · %ds", secs)
		}
	}
	if text == "" {
		if v.prefill.Visible() {
			v.prefill.Hide()
		}
		return
	}
	if text != v.prefill.Text {
		v.prefill.SetText(text)
	}
	if !v.prefill.Visible() {
		v.prefill.Show()
	}
}

// ---------------------------------------------------------------- questions ---

// setPanel owns the one panel below the transcript, and only questions put
// anything in it now: in-flight tool calls are cards in the transcript, where they
// can grow with the conversation instead of a second UI that could fill the window
// and cover the tab strip.
func (v *guiView) setPanel(objs ...fyne.CanvasObject) {
	v.panel.Objects = objs
	if len(objs) == 0 {
		v.card.Hide()
	} else {
		v.card.Show()
	}
	v.panel.Refresh()
	v.card.Refresh()
	// The card's share of the center column depends on whether it is up and how
	// tall its content is; layout-only, the same rule as flushLive - but the
	// transcript's viewport just changed size, so a view that is holding the
	// working edge follows it again.
	v.centerResized()
}

func (v *guiView) showQuestion(q Question) {
	switch q.Kind {
	case AskConfirm:
		v.setPanel(plainRT(displayTitle(q)), monoBlock(panelActionLines(q.Actions)), dimRT(panelConfirmHint))
	default: // new-task, human, interruption, task
		v.setPanel(plainRT(displayTitle(q)))
	}
	v.refreshStatus()
}

// questionResolved hides the panel: the answer came from this goroutine, so
// there is no message pump that would notice HasQuestion going false.
func (v *guiView) questionResolved() {
	v.setPanel()
}

func (v *guiView) hideQuestion() {
	if v.gui.HasQuestion() {
		return
	}
	v.questionResolved()
}

const (
	limitLabelSteps = "New step limit: "
	limitLabelCost  = "New cost limit: "
)

func (v *guiView) showRunDone() {
	info, err := v.gui.result()
	status, _ := info["exit_status"].(string)
	switch {
	case err != nil && status == "":
		v.appendBlock(block{kind: "error", text: "run ended: " + err.Error()})
		v.appendBlock(block{kind: "note", text: "press " + quitKeyName() + " to leave"})
	default:
		if status == "" {
			status = "stopped"
		}
		v.appendBlock(block{kind: "note", text: "run finished: " + status})
		// Only the last session leaves the window with nothing to show.
		// A subagent's tab ending must not close the tab its human is reading,
		// which is the one place its report was just written.
		if v.gui.sh.liveSessions() <= 1 {
			v.gui.sh.quit()
		}
	}
	v.refreshStatus()
}

// esc is the cancel key: it interrupts the command in flight while the agent
// works; at idle it does nothing, because leaving is deliberate - the native quit
// hotkey, or closing the window. It used also to dismiss the limits
// prompt, which went with the limits themselves (§5.14).
func (v *guiView) esc() {
	if v.gui.paused() {
		// Nothing is in flight to interrupt, and saying "cancelling this turn"
		// while a session is parked at its boundary would be a lie with a note
		// attached. The way out of a hold is the way into it.
		v.noteLocal("nothing is running: this session is held at its step boundary. Session ▸ Pause/resume carries on.")
		return
	}
	if v.gui.loopRunning() {
		v.gui.CancelCurrentTurn()
		v.noteLocal("cancelling this turn…")
	}
}

// ------------------------------------------------------------------ the loop --

// handleInput routes a submitted line to the pending question, or to a new
// turn. Mirror of tuiModel.handleInput; the answer semantics (RePrompt, mode
// switches) belong to Interactive, never to the view.
func (v *guiView) handleInput(text string) {
	g := v.gui
	q := g.PendingQuestion()
	if !g.HasQuestion() {
		// Input is never dropped: what is typed here is queued as steering and
		// lands in the history before the model's next call. There is no command
		// branch, because nothing in this window takes commands from the text
		// field — they are menu items and chords, so a leading "/" is just the
		// first character of a sentence the human meant to send.
		if text == "" {
			if !g.loopRunning() {
				v.noteLocal("nothing is waiting for input")
			}
			return
		}
		if !g.loopRunning() {
			v.noteLocal("the run has ended: press " + quitKeyName() +
				" to leave, or + to start another session")
			return
		}
		// Queuing is all this does. The card is drawn by the loop's queue
		// notice (GUI.MessageQueued), which puts it in the waiting region below
		// the work in flight - so a typed line no longer cuts in above the turn
		// that is still being written, and the transcript needs no sentence
		// explaining that the message has not been delivered: where it is
		// sitting says so.
		g.queueSteering(text)
		return
	}
	switch q.Kind {
	case AskTask:
		if text == "" {
			v.noteLocal("please describe the task")
			return
		}
		g.resolve(Answer{Text: text})
	case AskConfirm:
		// Empty input confirms the batch; anything else is the human's reason
		// for not running it, and it goes to the model verbatim. The old "/y"
		// shortcut is gone with the rest of the command line: a window that has
		// a mode menu does not also need a magic word in the rejection box, and
		// typing "yes" there used to read as a comment rather than consent.
		if text == "" {
			g.resolve(Answer{})
			return
		}
		g.resolve(Answer{Reject: true, Text: text})
	case AskInterrup:
		g.resolve(Answer{Text: text})
	default: // new-task, human, interruption
		g.resolve(Answer{Text: text})
	}
}

// requestCompaction arms the loop's manual compaction; the event itself runs
// on the agent goroutine before the next model call, never from the toolkit
// thread (compaction is an LLM call; the toolkit loop must not hold it).
func (v *guiView) requestCompaction() {
	if v.gui.loop == nil {
		return
	}
	if !v.gui.loop.Running() {
		v.noteLocal("the agent is not running: nothing to compact")
		return
	}
	v.gui.loop.RequestCompaction()
	v.noteLocal("compaction armed: the earlier context will be summarized into a card before the model's next turn")
}

// ---------------------------------------------------------------- chatInput --

// chatInput is the message entry. The input focus never leaves it: dialogs
// read from here rather than moving focus, so an answer is always typeable.
type chatInput struct {
	*widget.Entry
	v *guiView

	// Modifier state: fyne.KeyEvent carries no modifiers, but KeyDown/KeyUp
	// report the chord's modifier before TypedKey arrives.
	shift  bool
	option bool
}

func newChatInput(v *guiView) *chatInput {
	// Built as a struct, NOT with widget.NewMultiLineEntry(): that constructor
	// ends in e.ExtendBaseWidget(e), and ExtendBaseWidget is first-write-wins, so
	// the wrapper's claim below would be a silent no-op. Lose the claim and
	// internal/cache keys the wrapper's renderer and the inner entry's renderer
	// apart - Renderer stores under the widget it was asked for while every
	// lookup re-resolves through super() - and each miss runs
	// Entry.CreateRenderer again, which rebuilds e.content/e.scroll from scratch.
	// Two renderers, two scrolls: Resize(1272) laid out a scroll that was never
	// painted while the painted one kept the width the window was created at. That
	// is this widget's four symptoms at once - the box not following the window,
	// no caret after the first character, text that never wraps, no growth or
	// scrolling past a few lines.
	//
	// The keyed literal sets what the constructor would have, minus the claim.
	e := &widget.Entry{MultiLine: true, Wrapping: fyne.TextWrapWord}
	e.PlaceHolder = "message · enter sends · shift+enter adds a newline · /h commands"
	c := &chatInput{Entry: e, v: v}
	c.ExtendBaseWidget(c) // now the first call, so it lands: one identity, one renderer
	return c
}

func (c *chatInput) KeyDown(key *fyne.KeyEvent) {
	c.Entry.KeyDown(key)
	switch key.Name {
	case desktop.KeyShiftLeft, desktop.KeyShiftRight:
		c.shift = true
	case desktop.KeyAltLeft, desktop.KeyAltRight: // the macOS Option key
		c.option = true
	}
}

func (c *chatInput) KeyUp(key *fyne.KeyEvent) {
	c.Entry.KeyUp(key)
	switch key.Name {
	case desktop.KeyShiftLeft, desktop.KeyShiftRight:
		c.shift = false
	case desktop.KeyAltLeft, desktop.KeyAltRight:
		c.option = false
	}
}

// FocusLost reclaims the caret: tapping a non-focusable object (a bubble, the
// scroll bar, blank space) makes Fyne clear canvas focus, and an entry that
// never gets focus back is the "input box stopped accepting input" bug.
// The reclaim is deferred: FocusLost fires *before* the focus manager records the
// loss, so an inline Focus(c) would early-return against the still-registered
// focus.
//
// It is also limited to the visible session. With a tab per session the window
// holds several inputs, and a background tab reclaiming a focus it no longer owns
// would type into a transcript the human cannot see - the same bug with the sign
// changed. (A card's text selection also holds focus legitimately; that is what
// Edit > Copy hands back.)
func (c *chatInput) FocusLost() {
	c.Entry.FocusLost()
	time.AfterFunc(0, func() {
		c.v.gui.post(func() {
			// Both guards, and why: Fyne's FocusManager silently declines to focus
			// content whose ancestor is hidden (internal/app/focus_manager.go), which
			// is most of the protection a background tab needs - but a tab that has
			// been deselected is not hidden *instantly*, and during DocTabs'
			// transition the outgoing view is still visible, so without the
			// isCurrent test the hidden session can win the caret in that window and
			// the visible one stops accepting typing.
			if c.v.win.Canvas().Focused() == nil && c.v.gui.sh.isCurrent(c.v.gui) {
				c.v.win.Canvas().Focus(c)
			}
		})
	})
}

func (c *chatInput) TypedKey(key *fyne.KeyEvent) {
	v := c.v
	switch key.Name {
	case fyne.KeyEscape:
		// Never forward: the entry ignores Escape, and it is the run's
		// always-available cancel.
		v.esc()
		return
	case fyne.KeyReturn, fyne.KeyEnter:
		// Shift (+ ⌥ on macOS) gives the native newline; enter sends.
		if c.shift || (isMacOS && c.option) {
			c.Entry.TypedKey(key)
		} else {
			c.submit()
		}
		return
	}
	c.Entry.TypedKey(key)
}

func (c *chatInput) TypedRune(r rune) {
	// Typing is the act the resume banner was waiting for; it comes out before
	// the first character lands, so the banner never sits there through a whole
	// message.
	c.v.retireTransient()
	v := c.v
	if r == 'y' && c.Text == "" && v.gui.HasQuestion() && v.gui.PendingQuestion().Kind == AskConfirm {
		// A bare y confirms an empty editor; anything typed is the rejection
		// comment.
		v.gui.resolve(Answer{Text: ""})
		return
	}
	c.Entry.TypedRune(r)
}

// TypedShortcut intercepts the platform-modifier chords the driver builds
// before the entry's editing bindings see them. Everything else must go
// through so copy, paste, undo and word movement keep working.
func (c *chatInput) TypedShortcut(s fyne.Shortcut) {
	v := c.v
	if cs, ok := s.(*desktop.CustomShortcut); ok {
		switch {
		case cs.KeyName == fyne.KeyT && cs.Modifier == thinkingMods():
			v.toggleThinking()
			return
		case cs.KeyName == fyne.KeyV && cs.Modifier == fyne.KeyModifierShortcutDefault|fyne.KeyModifierShift:
			// Fyne's clipboard carries text, so a pasted image means an image
			// path on the clipboard. Plain paste still edits text as usual.
			path := strings.TrimSpace(v.gui.sh.window.Clipboard().Content())
			if path != "" {
				v.gui.attachImages([]string{path})
			}
			return
		case (cs.KeyName == fyne.KeyReturn || cs.KeyName == fyne.KeyEnter) && cs.Modifier == fyne.KeyModifierShortcutDefault:
			c.Entry.TypedKey(&fyne.KeyEvent{Name: fyne.KeyReturn}) // native newline
			return
		}
	}
	c.Entry.TypedShortcut(s)
}

// submit sends the text. Enter always submits and Shift+Enter (or ⌥Enter on
// macOS) always inserts a newline at the cursor: multi-line input is a
// keystroke here, never a mode the user can get stuck in.
func (c *chatInput) submit() {
	value := c.Text
	c.Entry.SetText("")
	c.v.handleInput(strings.TrimSpace(value))
}
