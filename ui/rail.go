package ui

import (
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/VictorLowther/mini/model"
)

// The rail is live state kept beside the transcript instead of filed above it.
//
// The transcript is a record: one card per message, in order, growing without
// bound, and scrolling back through it is how you ask what happened. That is the
// wrong shape for the three facts worth checking every few minutes - is anything
// still running, where is the plan up to, did it read the skill it claimed to -
// because in a column of history the answer is always further up than where the
// reader is, and the longer a session runs the more that costs. The rail answers
// them from current state instead, in a column the human sized themselves.
//
// It shows the selected session and only that one, for the reason the window title
// already gives: a background tab's tick repainting shared chrome would put a state
// in front of the reader that belongs to a conversation they are not looking at.
// Every source it reads is already session-scoped, so this is one rail following
// the strip rather than N rails kept alive.
type rail struct {
	sh *shell

	agents, jobs, ledger, skills *railSection
	// agentsTree is created once: rebuilding it on every tick would drop the
	// human's expanded branches and selection while the underlying set of
	// sessions had not moved.
	agentsTree *widget.Tree
	// sectionSplits are the three dividers between the four sections. They are
	// vertical, unlike the width divider in shell: each panel takes the share of
	// the rail's height above its own divider, and the last one gets the rest.
	sectionSplits []*container.Split

	// last is what the three bodies currently say, so that a refresh which would
	// change nothing does nothing. The tick calls this every second and the elapsed
	// seconds in a job line make "unchanged" the common answer; rebuilding three
	// widget trees per second to repaint identical text is the failure qwen's
	// layout keys exist to prevent (docs/ledger-ui-survey.md §3.1).
	last                   string
	lastLedger, lastSkills string
	// lastAgents is keyed on the top-level session and its children, never on
	// which transcript is in front. Selecting a child changes the other three
	// sections but must leave this one alone.
	lastAgents string
}

const (
	// railPrefWidth is both the rail's minimum and its default. A Split clamps its
	// offset so neither side falls below the other's minimum
	// (computeSplitLengths, container/split.go), so this one number is what stops
	// the rail being crushed into unreadability, and it is the width the rail gets
	// when nobody has dragged anything - which is why the default needs no pixels
	// of its own to be expressed.
	railPrefWidth = 280

	// railLedgerRows is how many map lines are visible before the region scrolls.
	// The map may hold model.LedgerMaxItems, so the rest is scrolled for and never
	// dropped: a rail that hides the far end of a route is worse than the
	// transcript it replaced.
	railLedgerRows = 8
)

// railSection is one region: a titled card whose body can be replaced without
// touching the title. The title is a string the section owns and re-renders, not
// something read back out of the widget that was showing it.
type railSection struct {
	card  *widget.Card
	title string
}

// set swaps the body under the header. Both go together because the header is a
// child of the card's content rather than Card.Title: a Card paints its title at
// theme.SizeNameHeadingText (widget/card.go:237), which is a second, larger type
// scale the window otherwise never uses - transcript headers are "in the body's own
// font" (see areaCard) - and the rail has no business introducing one.
func (s *railSection) set(body fyne.CanvasObject) {
	// Border gives the body every point left after the header, for all four
	// sections. A VBox sized each child to its own MinSize and threw the slack
	// away, so dragging a divider made the panel taller without giving the
	// Agents tree - or the map's scrolling route - any of that height. The
	// header keeps its own gap because Border already pads its edges.
	s.card.Content = container.NewBorder(railHead(s.title), nil, nil, nil, body)
	s.card.Refresh()
}

func newRail(sh *shell) *rail {
	r := &rail{sh: sh}
	r.agents = &railSection{card: widget.NewCard("", "", nil), title: "Agents"}
	r.jobs = &railSection{card: widget.NewCard("", "", nil), title: "Background jobs"}
	r.ledger = &railSection{card: widget.NewCard("", "", nil), title: "Map"}
	r.skills = &railSection{card: widget.NewCard("", "", nil), title: "Skills read"}
	r.agents.set(emptyNote("No agents yet."))
	r.jobs.set(emptyNote("Nothing is running."))
	r.ledger.set(emptyNote("No map yet."))
	r.skills.set(emptyNote("None read yet."))
	r.agentsTree = newAgentsTree(r)
	r.agents.set(r.agentsTree)
	return r
}

// agentNodeID is a tree node's stable name. A session id is the natural one;
// tests and hand-built GUIs without an id fall back to the tab label so the
// same child keeps its node across refreshes.
func agentNodeID(g *GUI) string {
	if g.sessionID != "" {
		return g.sessionID
	}
	if g.tabLabel != "" {
		return "label:" + g.tabLabel
	}
	return fmt.Sprintf("gui:%p", g)
}

const agentsRootID = "agents:root"

// newAgentsTree builds the Agents panel once. The callbacks read the shell's
// current session set each time Fyne asks, so an attach or a tab toggle is a
// Refresh away rather than a new widget.
func newAgentsTree(r *rail) *widget.Tree {
	find := func(id string) agentNode {
		if id == agentsRootID {
			root, _ := r.sh.agentTree()
			if root == nil {
				return agentNode{}
			}
			return agentNode{id: id, gui: root}
		}
		_, children := r.sh.agentTree()
		for _, n := range children {
			if n.id == id {
				return n
			}
		}
		return agentNode{}
	}
	tree := widget.NewTree(
		func(id widget.TreeNodeID) []widget.TreeNodeID {
			if id != agentsRootID {
				return nil
			}
			_, children := r.sh.agentTree()
			out := make([]widget.TreeNodeID, 0, len(children))
			for _, n := range children {
				out = append(out, n.id)
			}
			return out
		},
		func(id widget.TreeNodeID) bool { return id == agentsRootID },
		func(bool) fyne.CanvasObject { return widget.NewLabel("") },
		func(id widget.TreeNodeID, _ bool, o fyne.CanvasObject) {
			n := find(id)
			label, ok := o.(*widget.Label)
			if !ok || n.id == "" {
				return
			}
			name := n.name()
			if id != agentsRootID && n.gui != nil && !n.shown() {
				name += " · hidden"
			}
			if n.running() {
				name += " · running"
			}
			label.SetText(clipRail(name, 30))
		})
	// Fyne renders a tree from Root down. Leaving it empty starts the walk at
	// "" - which isBranch never calls a branch - so the top-level agent, the
	// node the whole tree belongs to, was never drawn.
	tree.Root = agentsRootID
	tree.OnSelected = func(id widget.TreeNodeID) {
		// Unselect immediately so clicking the same child twice still toggles:
		// a Tree does not fire OnSelected for a node already selected.
		defer tree.UnselectAll()
		if id == agentsRootID {
			_, children := r.sh.agentTree()
			// The top-level transcript is the one thing this click must not
			// hide. Clearing the children is what "back to the top-level
			// agent" means: the tree stays, the helpers' tabs go away.
			for _, child := range children {
				r.sh.hideAgentTab(child.gui)
			}
			if root, _ := r.sh.agentTree(); root != nil {
				if !root.shown {
					r.sh.showAgentTab(root)
				} else {
					r.sh.selectTab(root)
				}
			}
			return
		}
		n := find(id)
		if n.gui != nil {
			r.sh.toggleAgentTab(n.gui)
			return
		}
		// A stored row with no GUI is a finished helper. Clicking it restores
		// its transcript rather than doing nothing: that is the point of
		// listing the whole history.
		r.sh.restoreAgent(n.id, n.name())
	}
	return tree
}

// agentsKey describes the tree without mentioning the selected transcript. A
// click on a child changes g.shown, which does belong in the tree (it labels a
// hidden child), but a click on a child's TAB does not.
func (r *rail) agentsKey() string {
	root, children := r.sh.agentTree()
	if root == nil {
		return "no session"
	}
	parts := []string{agentNodeID(root), root.name(), fmt.Sprint(root.loopRunning())}
	for _, n := range children {
		parts = append(parts, n.id, n.name(), fmt.Sprint(n.shown()), fmt.Sprint(n.running()))
	}
	return strings.Join(parts, "\x01")
}

// content is what the shell puts on the divider's trailing side: four sections
// separated by dividers the human can drag. Each section holds its own scroll, so
// making the map taller costs the Agents tree nothing and vice versa.
//
// The vertical splits are nested rather than peers: Fyne's Split has one divider
// and two sides, so four panels need three of them. The last one gets whatever
// height is left after the first three have taken their shares.
func (r *rail) content() fyne.CanvasObject {
	section := func(c *widget.Card) fyne.CanvasObject {
		scroll := container.NewVScroll(c)
		// A Scroll inherits its content's horizontal minimum. The rail's width
		// floor has to be stated here or one long map row would widen the rail,
		// the outer split and finally the OS window (see railSide.MinSize).
		scroll.SetMinSize(fyne.NewSize(railPrefWidth, 0))
		return scroll
	}
	agents, jobs, ledger, skills := section(r.agents.card), section(r.jobs.card),
		section(r.ledger.card), section(r.skills.card)
	settings := r.sh.settings
	mapSplit := container.NewVSplit(ledger, skills)
	mapSplit.SetOffset(railSectionRatio(settings, settingRailMapOffset, 0.5))
	jobsSplit := container.NewVSplit(jobs, mapSplit)
	jobsSplit.SetOffset(railSectionRatio(settings, settingRailJobsOffset, 0.34))
	agentsSplit := container.NewVSplit(agents, jobsSplit)
	agentsSplit.SetOffset(railSectionRatio(settings, settingRailAgentsOffset, 0.25))
	r.sectionSplits = []*container.Split{agentsSplit, jobsSplit, mapSplit}
	return agentsSplit
}

// saveSectionOffsets records the three panel dividers. It is called with the
// window's other sticky state, on the canvas thread where offsets are readable.
func (r *rail) saveSectionOffsets() {
	if len(r.sectionSplits) != 3 {
		return
	}
	saveRailSectionRatio(r.sh.settings, settingRailAgentsOffset, r.sectionSplits[0].Offset, 0.25)
	saveRailSectionRatio(r.sh.settings, settingRailJobsOffset, r.sectionSplits[1].Offset, 0.34)
	saveRailSectionRatio(r.sh.settings, settingRailMapOffset, r.sectionSplits[2].Offset, 0.5)
}

// refresh re-reads the selected session and rebuilds whatever changed. It runs on
// the canvas thread, called by the tab handler, by the tick that has already done
// the off-thread reading, and by anything that knows a map or a skill set moved.
func (r *rail) refresh() {
	g := r.sh.selected()
	var jobs, ledger, skills fyne.CanvasObject
	var kb, kl, ks string
	ka := r.agentsKey()
	switch {
	case g == nil:
		// Two different facts stated apart, exactly as Session ▸ Skills does it:
		// nothing is open, versus a pane standing in front of open sessions.
		why := emptyNote("No session is open.")
		if len(r.sh.sessions) > 0 {
			why = emptyNote("No session is showing.\nThe tab in front is not a conversation.")
		}
		jobs, ledger, skills = why, why, why
		kb, kl, ks = "no session", "no session", "no session"
	default:
		jobs, kb = r.jobLines(g)
		ledger, kl = r.mapLines(g)
		skills, ks = r.skillLines(g)
	}
	// Each section has its own key. Selecting a subagent changes the three
	// per-session sections but leaves the Agents tree alone; a tick a second
	// later rebuilds nothing at all.
	if ka != r.lastAgents {
		r.lastAgents = ka
		r.agentsTree.Refresh()
		if root, _ := r.sh.agentTree(); root == nil {
			r.agents.set(emptyNote("No agents yet."))
		} else {
			r.agents.set(r.agentsTree)
		}
	}
	if kb != r.last || kl != r.lastLedger || ks != r.lastSkills {
		r.last, r.lastLedger, r.lastSkills = kb, kl, ks
		r.jobs.set(jobs)
		r.ledger.set(ledger)
		r.skills.set(skills)
	}
}

// ------------------------------------------------------------------- jobs --

// jobLines lists what the whole-set read returned, and the text behind it. The
// second result is what rail.refresh compares so an unchanged tick rebuilds
// nothing; every renderer returns one, so the rule is stated once.
//
// Running work is always shown; a finished run stays until the model has been told
// about it, because JobCard already carries that fact and "it ended and nothing has
// reported it" is the one thing the footer count cannot say. Older finished rows
// drop out behind a count, so the region reports the present instead of
// accumulating the session's history - the reason crush retires subagent rows after
// five minutes and qwen after eight seconds (docs/ledger-ui-survey.md §9.2).
func (r *rail) jobLines(g *GUI) (fyne.CanvasObject, string) {
	cards, ok := g.liveJobCards()
	if !ok {
		const why = "No job registry is attached to this window, so it cannot say what is running."
		return emptyNote(why), why
	}
	var lines []string
	finished := 0
	subagents := 0
	for _, c := range cards {
		// A subagent's ending belongs to the Agents panel, whose tree is the
		// stable place to watch it. Listing it here as well would make this
		// section differ between a parent's tab and the child's, and would
		// keep reappearing after the tree already says the child ended.
		if c.Kind == "subagent" {
			subagents++
			continue
		}
		switch {
		case c.Running:
			lines = append(lines, statusMark(model.LedgerActive)+" "+railJobLine(c))
		case c.Notified:
			lines = append(lines, statusMark(model.LedgerPending)+" "+railJobLine(c))
		default:
			finished++
		}
	}
	if len(lines) == 0 {
		why := "Nothing is running."
		if finished > 0 {
			why = fmt.Sprintf("Nothing is running.\n%d finished earlier this session.", finished)
		}
		if subagents > 0 {
			why += "\nSubagents are listed under Agents."
		}
		return emptyNote(why), why
	}
	if finished > 0 {
		lines = append(lines, fmt.Sprintf("… %d finished earlier", finished))
	}
	if subagents > 0 {
		lines = append(lines, fmt.Sprintf("… %d subagent(s) under Agents", subagents))
	}
	return railMono(lines), strings.Join(lines, "\n")
}

// railJobLine is one run in one line. The words come from the same fields the card
// renders and elapsed seconds are formatted the card's way, so the two surfaces
// cannot say different things about one job; the rail is the short form of a
// sentence the card has room to write out (see jobCardHead).
func railJobLine(c JobCard) string {
	name := c.Label
	if name == "" {
		name = firstLine(c.Command)
	}
	if name == "" {
		name = c.ID
	}
	tail := c.State
	switch {
	case c.Kind == "subagent":
		tail = fmt.Sprintf("%d steps · %d tokens", c.Steps, c.Tokens)
	case !c.Running && c.ExitCode != nil:
		tail = fmt.Sprintf("exit %d", *c.ExitCode)
	}
	return fmt.Sprintf("%s · %s · %s", clipRail(name, 24), c.Elapsed.Truncate(time.Second), tail)
}

// -------------------------------------------------------------------- map --

// mapLines is the route: destination, condition, then every item in the order the
// model wrote it, inside a viewport railLedgerRows tall.
//
// The order is the map's own, not a re-sort. codex floats in-progress above
// completed because its plan is a flat checklist; a route is ordered, and
// rearranging it destroys the one thing a route says - what comes next and how much
// is behind. mini's rule that a map has at most one active item is what puts the
// frontier in view without needing to sort for it.
func (r *rail) mapLines(g *GUI) (fyne.CanvasObject, string) {
	if g.loop == nil {
		const why = "No map yet: this session has no run attached."
		return emptyNote(why), why
	}
	doc := g.loop.LedgerMap()
	// A turn in flight is not a session waiting on the human, whatever the map
	// claims: see Ledger.SummaryWhen.
	turn := g.loopRunning()
	if doc.Empty() {
		const why = "No map yet.\n\nThe model draws one with the `ledger` tool when a job is long enough to need a route."
		return emptyNote(why), why
	}
	// Three empty states that mean three different things to a reader, kept apart
	// here as LedgerStatus keeps them apart in the footer: never used, destination
	// without a route, and a route that was cleared.
	if len(doc.Items) == 0 {
		if doc.Objective == "" {
			const why = "Empty map: no destination and no route."
			return emptyNote(why), why
		}
		return container.NewVBox(railText(doc.Objective), railText("No route yet."), railText(doc.SummaryWhen(turn))),
			doc.Objective + "\nno route"
	}

	return mapBody(doc, turn), strings.Join(rowsOf(doc), "\n")
}

// rowsOf is the map's key: the exact lines the rail showed, used to skip a
// repaint when nothing moved. Kept beside mapBody so the two read one document.
func rowsOf(doc model.Ledger) []string {
	var rows []string
	for _, it := range doc.Items {
		line := statusMark(it.Status) + " " + it.Content
		if it.Note != "" {
			line += "\n    " + it.Note
		}
		rows = append(rows, line)
	}
	return rows
}

// railGrowingBody pins whatever context a region needs above and below its
// live data and gives the rest of the panel to the data itself. A VBox in the
// middle would take its children at their MinSize and throw the slack away,
// which is how a taller panel ended up with empty space under a short list.
func railGrowingBody(head, foot, live fyne.CanvasObject) fyne.CanvasObject {
	return container.NewBorder(head, foot, nil, nil, live)
}

// mapBody lays out one map document. The header and summary take what they
// need; the route between them grows with the panel.
func mapBody(doc model.Ledger, turn bool) fyne.CanvasObject {
	var head []fyne.CanvasObject
	if doc.Objective != "" {
		head = append(head, railText(doc.Objective))
	}
	if doc.Condition != "" {
		head = append(head, railText(doc.Condition))
	}
	rows := rowsOf(doc)
	list := container.NewVScroll(railMono(rows))
	// A vertical Scroll reports a minimum height that ignores its content
	// (internal/widget/scroller.go), so an eight-line viewport has to be asked for
	// by name - left alone the enclosing Border gives the region 32 points.
	list.SetMinSize(fyne.NewSize(0, float32(railLedgerRows)*railLineHeight()))
	// The list is the centre of a Border, not a child of a VBox: it gets every
	// point left over after the header and footer. The route is what a human
	// drags that divider to read, so it is the part that grows.
	return railGrowingBody(container.NewVBox(head...), railText(doc.SummaryWhen(turn)), list)
}

// ----------------------------------------------------------------- skills --

// skillLines lists what this session read. This is Session ▸ Skills' data rather
// than a second opinion of it: both ask the loop, so a skill cannot be read in one
// and unread in the other. The menu keeps its click-through; the rail exists because
// read-ness is worth seeing while the model is deciding whether to open something
// again, not a keystroke and a menu away.
func (r *rail) skillLines(g *GUI) (fyne.CanvasObject, string) {
	if g.loop == nil {
		const why = "This session has no skill catalog."
		return emptyNote(why), why
	}
	set := g.loop.SkillsSet()
	if set.Empty() {
		const why = "No skills installed.\n\nAdd one at ~/.agents/skills/<name>/SKILL.md."
		return emptyNote(why), why
	}
	loaded := g.loop.LoadedSkills()
	all := set.All()
	var lines []string
	for _, sk := range all {
		if loaded[sk.Name] {
			lines = append(lines, statusMark(model.LedgerDone)+" "+sk.Name)
		}
	}
	head := fmt.Sprintf("%d of %d read in this session", len(lines), len(all))
	if len(lines) == 0 {
		return container.NewVBox(railText(head),
				railText("None yet.\n\nA skill counts as read once a command named its files.")),
			head
	}
	return railGrowingBody(railText(head), nil, railMono(lines)), head + "\n" + strings.Join(lines, "\n")
}

// ------------------------------------------------------------- geometry --

// eightyColumns is the floor the divider is clamped against on the
// conversation's side: about eighty monospace columns, plus the padding a card is
// drawn inside and the gutter the transcript keeps clear for its own scrollbar.
//
// The conversation needs this stated on its behalf because DocTabs reports no
// minimum width worth the name - left to itself it will accept any rail, and a
// transcript squeezed to ten columns is a window whose divider nobody can use.
//
// Measured rather than typed as a constant so it follows the theme and the display
// scale, and cached against the text size because MinSize runs every repaint frame.
func eightyColumns() float32 {
	monoCell()
	pad := theme.InnerPadding()
	return monoCache.width*80 + pad*4 + scrollbarGutter()
}

// monoCell measures the monospace character the floor and the eight-line viewport
// are both built from, caching it against the theme's text size because MinSize and
// Layout both run every repaint frame.
func monoCell() (w, h float32) {
	size := theme.TextSize()
	if monoCache.size != size {
		monoCache.size = size
		ch := fyne.MeasureText("M", size, fyne.TextStyle{Monospace: true})
		monoCache.width, monoCache.height = ch.Width, ch.Height
	}
	return monoCache.width, monoCache.height
}

// monoCache holds the measured monospace cell. See monoCell.
var monoCache struct {
	size, width, height float32
}

// railLineHeight is one text line in the current theme, from the same measurement
// the width floor uses.
func railLineHeight() float32 {
	_, h := monoCell()
	return h
}

// railSide is the divider's leash, and it is on the rail's side for a specific
// reason. A drag changes a Split's offset, not its size, and Fyne skips a
// container's layout when its size is unchanged (Container.Resize returns early) -
// so a cap bolted onto the conversation's side would never run during the drag it
// exists to police. The rail's own width changes on every pixel of a drag, so this
// layout does run, and it uses the chance to refuse an offset that would leave the
// conversation narrower than eighty columns.
//
// The limit is enforced here rather than as a MinSize because a minimum on the
// conversation's side propagates to the window's own minimum, and Fyne's glfw
// driver grows the OS window to meet a MinSize it cannot fit - the effect
// panelScroll was added to avoid (see guiView). So the transcript's floor is a
// ceiling on the drag, not a demand on the window.
//
// SetOffset early-returns when the value is unchanged (container/split.go), so the
// corrective call converges instead of ping-ponging with the split that made it.
type railSide struct{ split *container.Split }

func (c *railSide) Layout(o []fyne.CanvasObject, s fyne.Size) {
	for _, ch := range o {
		ch.Resize(s)
		ch.Move(fyne.NewPos(0, 0))
	}
	available := c.split.Size().Width - railDividerAllowance
	if available <= 0 {
		return // not laid out yet: nothing to clamp against
	}
	want := eightyColumns()
	if want >= available {
		// The window cannot afford eighty columns and a rail at the same time, so
		// there is no offset that satisfies the floor. Leaving the divider alone is
		// the only answer that respects the human's choice: clamping here would
		// compute a floor of 1.0 and snap the rail to its minimum every time the
		// window is narrow, which reads as the layout being forgotten.
		return
	}
	if floor := float64(want) / float64(available); c.split.Offset < floor {
		c.split.SetOffset(floor)
	}
}

// MinSize states the rail's width and refuses to inherit its content's.
//
// This is the fix for a rail that resized itself and then resized the window. An
// unwrapped RichText reports a MinSize exactly as wide as its longest line, a
// vertical Scroll propagates its content's *width* (internal/widget/scroller.go
// takes a maximum of it), and a Card takes the maximum of its children - so one
// long map row became the rail's minimum, the rail's minimum became the split's,
// and the split's became the window's, where Fyne's glfw driver grows the OS
// window to meet a MinSize it cannot fit. Populating the rail therefore widened it
// and then widened the window, whatever the divider had been dragged to.
//
// So the rail answers with its own number and nothing else, and its contents
// clip to whatever width it is actually given. The height still comes from the
// children: a vertical Scroll's minimum ignores its content's height, so that
// direction was never a risk.
func (c *railSide) MinSize(o []fyne.CanvasObject) fyne.Size {
	m := fyne.NewSize(railPrefWidth, 0)
	for _, ch := range o {
		m.Height = max(m.Height, ch.MinSize().Height)
	}
	return m
}

// railDividerAllowance is the slack left for the divider's own thickness. Fyne's
// divider is theme-derived and a few points wide; over-estimating it only makes the
// transcript a hair wider than the floor.
const railDividerAllowance = 8

var _ fyne.Layout = (*railSide)(nil)

// statusMark is the rail's whole vocabulary, every one of them one cell wide in the
// monospace set. Width is what matters rather than beauty: the rail repaints as
// state changes, and a marker that changes the width of its line changes the height
// of its card and moves the scroll extent under the reader. crush buys the same
// guarantee by recolouring one ● instead of swapping glyphs; this keeps four
// distinct shapes and holds their widths equal instead (docs/ledger-ui-survey.md §1.9).
func statusMark(status string) string {
	switch status {
	case model.LedgerActive:
		return "▶"
	case model.LedgerDone:
		return "✔"
	case model.LedgerAbandoned:
		return "✕"
	default:
		return "□"
	}
}

// railText is one block of rail text: body size, full contrast, and clipped rather
// than wrapped.
//
// The colour is the whole of the first fix. dimRT paints with theme.ColorNameDisabled
// because in the transcript it is the second line under a header, where the loud line
// above it carries the meaning; the rail is nearly all such lines, and Disabled on the
// card's background plate is the lowest-contrast pairing in the window. Everything a
// human is meant to read at a glance is Foreground here, at the cost of hierarchy
// coming from position instead of colour.
//
// Wrapping is off and truncation is an ellipsis because the rail is a fixed column of
// rows: a wrapped map item turns "eight entries visible" into "two and a half entries
// visible", and the route stops reading as a route. The transcript wraps on purpose -
// prose there is meant to be read in full, and its width is the reader's window.
func railText(text string) *widget.RichText {
	return railStyled(text, fyne.TextStyle{})
}

// railHead is a section's header: the body's own size, bold, one line.
func railHead(text string) *widget.RichText {
	return railStyled(text, fyne.TextStyle{Bold: true})
}

// railMono is a section's rows. Monospace so the status marks in a column line up,
// clipped so one line stays one line.
func railMono(lines []string) *widget.RichText {
	return railStyled(strings.Join(lines, "\n"), fyne.TextStyle{Monospace: true})
}

func railStyled(text string, style fyne.TextStyle) *widget.RichText {
	rt := widget.NewRichText(&widget.TextSegment{Text: text,
		Style: widget.RichTextStyle{ColorName: theme.ColorNameForeground, TextStyle: style}})
	rt.Wrapping = fyne.TextWrapOff
	rt.Truncation = fyne.TextTruncateEllipsis
	rt.Selectable = true
	return rt
}

// emptyNote is a region with nothing to show, saying so. The rail is the human's
// chosen geometry and never hides itself, so an empty region is a normal state that
// has to look like one - and "no jobs" and "I cannot ask about jobs" are different
// facts, neither of which is a blank box (docs/ledger-ui-survey.md §3.9).
func emptyNote(text string) fyne.CanvasObject {
	return container.NewVBox(railText(text))
}

// clipRail shortens one field to fit a line without cutting a name in half mid-
// grapheme.
func clipRail(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
