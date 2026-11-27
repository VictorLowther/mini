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

	jobs, ledger, skills *railSection

	// last is what the three bodies currently say, so that a refresh which would
	// change nothing does nothing. The tick calls this every second and the elapsed
	// seconds in a job line make "unchanged" the common answer; rebuilding three
	// widget trees per second to repaint identical text is the failure qwen's
	// layout keys exist to prevent (docs/ledger-ui-survey.md §3.1).
	last string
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
	s.card.Content = container.NewVBox(railHead(s.title), body)
	s.card.Refresh()
}

func newRail(sh *shell) *rail {
	r := &rail{sh: sh}
	r.jobs = &railSection{card: widget.NewCard("", "", nil), title: "Background jobs"}
	r.ledger = &railSection{card: widget.NewCard("", "", nil), title: "Map"}
	r.skills = &railSection{card: widget.NewCard("", "", nil), title: "Skills read"}
	r.jobs.set(emptyNote("Nothing is running."))
	r.ledger.set(emptyNote("No map yet."))
	r.skills.set(emptyNote("None read yet."))
	return r
}

// content is what the shell puts on the divider's trailing side: one scroll column,
// so a long job list or a full map costs nobody else's height.
func (r *rail) content() fyne.CanvasObject {
	scroll := container.NewVScroll(container.NewVBox(
		r.jobs.card, blockSpacer(), r.ledger.card, blockSpacer(), r.skills.card,
	))
	// The rail's width floor, stated where Fyne will read it. A Split clamps its
	// offset against each side's MinSize, and a Scroll reports a *horizontal*
	// minimum taken from its content (internal/widget/scroller.go), which for a
	// column of cards is whatever the widest line happens to be. Stating the floor
	// here is what makes railPrefWidth mean three things at once - the default
	// width, the minimum, and the number the transcript's floor is measured against.
	scroll.SetMinSize(fyne.NewSize(railPrefWidth, 0))
	return scroll
}

// refresh re-reads the selected session and rebuilds whatever changed. It runs on
// the canvas thread, called by the tab handler, by the tick that has already done
// the off-thread reading, and by anything that knows a map or a skill set moved.
func (r *rail) refresh() {
	g := r.sh.selected()
	var jobs, ledger, skills fyne.CanvasObject
	var kb, kl, ks string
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
	key := kb + "\x00" + kl + "\x00" + ks
	if key == r.last {
		return
	}
	r.last = key
	r.jobs.set(jobs)
	r.ledger.set(ledger)
	r.skills.set(skills)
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
	for _, c := range cards {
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
		return emptyNote(why), why
	}
	if finished > 0 {
		lines = append(lines, fmt.Sprintf("… %d finished earlier", finished))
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

	var head []fyne.CanvasObject
	if doc.Objective != "" {
		head = append(head, railText(doc.Objective))
	}
	if doc.Condition != "" {
		head = append(head, railText(doc.Condition))
	}
	var rows []string
	for _, it := range doc.Items {
		line := statusMark(it.Status) + " " + it.Content
		if it.Note != "" {
			// Notes are kept whole, including on abandoned rows: they are the
			// session's own words about why a trail is dead, which is the reason
			// the status exists at all. A count of abandoned items tells nobody
			// not to walk back into the same wall.
			line += "\n    " + it.Note
		}
		rows = append(rows, line)
	}
	list := container.NewVScroll(railMono(rows))
	// A vertical Scroll reports a minimum height that ignores its content
	// (internal/widget/scroller.go), so an eight-line viewport has to be asked for
	// by name - left alone the enclosing VBox gives the region 32 points.
	list.SetMinSize(fyne.NewSize(0, float32(railLedgerRows)*railLineHeight()))
	body := append(append(head, list), railText(doc.Summary()))
	return container.NewVBox(body...), strings.Join(rows, "\n")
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
	return container.NewVBox(railText(head), railMono(lines)), head + "\n" + strings.Join(lines, "\n")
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
