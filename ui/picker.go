package ui

// picker.go is the window's session list: the multi-select table a Session menu
// fills, whatever it means to do with what comes back. It exists because two of
// this window's jobs are the same job - "which of my sessions do you mean?" asked
// of a list you filter, tick, and then act on in a batch - and building that twice
// is how the two drift apart on the one property that broke first: whether the list
// can be longer than the screen.
//
// The view knows nothing about restoring, deleting, or the store. It shows rows,
// keeps checks, filters, and hands the checked rows to the buttons it was built
// with. The actions are data (`pickerAction`), so a collection picker is a different
// set of buttons and a different heading over the same widget - not a second
// implementation of scrolling, filtering and selection that someone has to remember
// to fix in both places.

import (
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// sessionTimeLayout is how mini writes the moment a session last moved. One const
// because the filter matches on the rendered text: what a row shows and what typing
// finds have to be the same string, or a column you can see is a column you cannot
// search.
const sessionTimeLayout = "2006-01-02 15:04"

// SessionRow is one row of a session list: the four columns a person reads a
// session by - the check, the name, the checkout, the last activity - plus the id
// that addresses it.
//
// The columns are separate fields rather than one composed label because separate is
// what makes them line up. The first picker ran everything through summaryLabel into
// a single string, so a long project path pushed every timestamp to a different
// place and no two rows could be compared by eye down a column.
type SessionRow struct {
	ID string
	// Name is what the session was called, which is the thing a human remembers.
	Name string
	// Dir is the checkout the session ran in. Two sessions can genuinely share a
	// name, and the project is what tells them apart.
	Dir string
	// LastActive is unix milliseconds, as the store keeps it, and it is the newest
	// activity anywhere in the row's tree - its subagents included
	// (session.Store.TreeActivity). It matters because a parent that delegated the
	// work an hour ago and has said nothing since is not an hour stale, and
	// ranking it as though it were puts two attempts at the same task in the wrong
	// order in the one list whose job is telling them apart.
	LastActive int64
}

// stamp is the row's fourth column, and 0 means the store had nothing to say.
func (r SessionRow) stamp() string {
	if r.LastActive == 0 {
		return "unknown"
	}
	return time.UnixMilli(r.LastActive).Format(sessionTimeLayout)
}

// text is the row as one lowercase line, which is what the filter matches: typing
// part of a name, a path or a date narrows the list to the rows it was found in, and
// the only text worth matching is the text the column shows.
func (r SessionRow) text() string {
	return strings.ToLower(r.Name + " " + r.Dir + " " + r.stamp())
}

// pickerAction is one button of a picker's pinned action bar. Do takes the rows the
// human has checked - all of them, in the order the list shows them - and returns
// the line to leave in the status. "" means the picker has nothing left to say,
// which is right for a button that closes it.
//
// Do runs on the canvas thread, so an action that blocks (claiming a session,
// reading the database, deleting a tree) is the caller's business: it starts a
// goroutine and returns, exactly as the restore does.
type pickerAction struct {
	Label string
	Icon  fyne.Resource
	Do    func(rows []SessionRow) string
	// NeedsSelection marks the verbs that act ON rows - Restore, Delete - and is
	// the only reason a button press can be refused for having nothing checked.
	// It defaults to false, and it has to: the first version gated *every* press
	// on a non-empty selection, which made the Cancel button - the one you press
	// precisely when you have decided against the whole operation and so have
	// checked nothing - look dead. A dismiss that dismisses nothing is worse than
	// a missing button, because it is a button that lies about the state of the
	// pane.
	NeedsSelection bool
}

// pickerEntry is one row with the widgets that draw it.
//
// Rows are built when the candidates arrive and the filter only shows and hides
// them, which is what makes typing cheap - two hundred rows are measured once, not
// per keystroke - and what keeps a checkbox addressable: the widget belongs to the
// row it was built for, so the tick that reaches the map is the one the human made,
// with no item indices to translate and no recycled cell to get the wrong row.
type pickerEntry struct {
	row   SessionRow
	box   *fyne.Container
	check *widget.Check
	name  *widget.Label
	dir   *widget.Label
	last  *widget.Label
	// picker is who the row reports a tick to. It is set when the row joins a
	// list, because a checkbox that updates a map nobody owns is a checkbox whose
	// state is a guess.
	picker *sessionPicker
}

// sessionPicker is the window's multi-select session list: a heading, a filter, the
// scrollable rows, and the action bar pinned to the bottom of the pane.
type sessionPicker struct {
	// skip answers "is this row already dealt with here" - for the restore it is
	// the strip, which will not take a second tab on a session it is showing. It is
	// a predicate and not a list because the answer changes while the picker is
	// open, and it is asked again on every filter pass.
	skip func(id string) bool

	entries []*pickerEntry
	// shown is what the filter leaves, in the order the list renders it. The
	// buttons act on `shown` ∩ checked, never on checked alone: a row the human
	// filtered out of sight is a row they stopped asking about, and restoring one
	// they cannot see is the picker answering a question nobody asked it.
	shown []SessionRow

	heading *widget.Label
	// sub is the optional line under the heading, nil when the spec had no note.
	sub    *widget.Label
	filter *widget.Entry
	status *widget.Label
	all    *widget.Check
	// verbs is the action bar's right-hand box, kept as a stable object so an action
	// can be replaced in place. Rebuilding the bar would mean swapping a child of the
	// container the root lays out, which is a thing that can only be done by index -
	// and an index into a layout's object order is a promise about someone else's
	// code.
	verbs *fyne.Container
	body  *fyne.Container
	list  *container.Scroll
	// bar is the pinned action row, and root the container that pins it. Both are
	// kept because "is the button on screen" is a question about the layout, and a
	// test that cannot ask it has to settle for trusting it.
	bar  *fyne.Container
	root *fyne.Container
	// syncing is set while the view changes checkboxes itself. Fyne fires a
	// check's OnChanged for a programmatic SetChecked, and "select all" that
	// re-enters the picker's own handler per row would re-count and re-lay out a
	// hundred times over.
	syncing bool
	// released is set when the pane's tab closes. See release.
	released bool
}

// pickerSpec is everything the view needs to be told, named rather than positional
// because the whole point of it is that more than one question gets asked of the same
// list, and a fourth and fifth argument in order would be a call site nobody can
// read.
type pickerSpec struct {
	// heading is the sentence above the filter, and the only place the picker says
	// what it is for.
	heading string
	// note is the smaller line under it, for the one thing a human should know
	// before choosing - for the restore, that a check brings back more than the row
	// it is on. "" for no note.
	note string
	// placeholder is the filter's, and names the columns it searches.
	placeholder string
	// skip answers "is this row already dealt with here".
	skip func(id string) bool
	// actions are the buttons, in the order they appear. Callers pass their own
	// verbs and, usually, a Cancel. They may be set after construction instead, by
	// a caller that needs the view in hand to say what its buttons do - see
	// setActions.
	actions []pickerAction
}

// newSessionPicker builds the view. The heading and the note wrap rather than
// truncate: a label that reports its full text as its minimum width is a label that
// decides how wide the window has to be, and a sentence explaining what a check does
// is not something to lose off the right-hand edge.
func newSessionPicker(spec pickerSpec) *sessionPicker {
	p := &sessionPicker{skip: spec.skip}
	p.heading = widget.NewLabel(spec.heading)
	p.heading.Wrapping = fyne.TextWrapWord
	if spec.note != "" {
		p.sub = widget.NewLabel(spec.note)
		p.sub.Wrapping = fyne.TextWrapWord
		p.sub.Importance = widget.LowImportance
	}
	p.filter = widget.NewEntry()
	p.filter.PlaceHolder = spec.placeholder
	p.status = widget.NewLabel("")
	p.status.Importance = widget.LowImportance
	p.status.Truncation = fyne.TextTruncateEllipsis
	// The status lives in the pinned bar, and truncates, for one reason: the
	// message it carries is often the answer to a button press - "press again to
	// confirm" - and a line the human has to look away from the button to find is a
	// warning that arrives after the click. Truncation is what stops a long one
	// pushing the buttons off the right-hand edge it is sharing the row with.

	p.body = container.NewVBox()
	// The list is scrolled, and never left directly in the layout, for a reason
	// that cost a window off the screen once: a plain column's MinSize is the sum
	// of its rows, a tab strip's MinSize is the maximum over every tab it holds -
	// an unselected picker included - and the glfw window clamps Resize *up* to its
	// content's MinSize (internal/driver/glfw/window.go:91). So the number of
	// sessions in the database would decide how tall the window has to be. A
	// Scroll's MinSize is a constant of its own, so the rows scroll inside the
	// height the window already had.
	p.list = container.NewScroll(p.body)
	p.all = widget.NewCheck("all", func(on bool) {
		if p.syncing {
			return
		}
		p.setCheckedAll(on)
	})

	buttons := make([]fyne.CanvasObject, 0, len(spec.actions))
	for _, a := range spec.actions {
		button := widget.NewButtonWithIcon(a.Label, a.Icon, func() { p.run(a) })
		buttons = append(buttons, button)
	}
	// The action bar is the Border's bottom object, which is how a session's input
	// box stays put (fyneview.go guiView.root): the rows scroll between the heading
	// and the buttons, and the buttons are on screen whatever the list's length -
	// including when it is long enough to scroll, which is exactly when the first
	// picker put them off the end of the window.
	p.verbs = container.NewHBox(buttons...)
	p.bar = container.NewBorder(nil, nil,
		container.NewHBox(p.all, p.status), p.verbs)
	head := []fyne.CanvasObject{p.heading}
	if p.sub != nil {
		head = append(head, p.sub)
	}
	p.root = container.NewBorder(
		container.NewVBox(append(head, p.filter)...), p.bar, nil, nil, p.list)

	p.filter.OnChanged = func(string) { p.refilter() }
	p.refilter()
	return p
}

// content is the widget to put in the tab.
func (p *sessionPicker) content() fyne.CanvasObject { return p.root }

// setActions replaces the buttons in the pinned bar.
//
// It exists because the pane that needs a view in hand to say what its buttons do
// cannot have one at the moment it is constructed - the view is built from the spec
// that carries the actions, so a self-reference would be the alternative. It also
// gives an action somewhere to put a second verb: an armed confirm is a different
// button from the one that armed it, and redrawing the bar says so where the finger
// already is.
func (p *sessionPicker) setActions(actions ...pickerAction) {
	if p.released {
		return
	}
	buttons := make([]fyne.CanvasObject, 0, len(actions))
	for _, a := range actions {
		a := a
		buttons = append(buttons, widget.NewButtonWithIcon(a.Label, a.Icon, func() { p.run(a) }))
	}
	p.verbs.Objects = buttons
	p.verbs.Refresh()
	p.root.Refresh()
}

// setRows replaces the list with what a fetch just found. Checks do not survive it:
// they were made against rows that are gone, and keeping them would let a stale
// index decide what a button acts on.
func (p *sessionPicker) setRows(rows []SessionRow) {
	if p.released {
		return
	}
	for _, e := range p.entries {
		p.body.Remove(e.box)
	}
	p.entries = make([]*pickerEntry, 0, len(rows))
	for _, r := range rows {
		e := newPickerEntry(r)
		e.picker = p
		p.entries = append(p.entries, e)
		p.body.Add(e.box)
	}
	p.syncAllState()
	p.refilter()
	p.list.ScrollToTop()
}

// targets is what an action receives: the checked rows that are on screen, in list
// order.
func (p *sessionPicker) targets() []SessionRow {
	out := make([]SessionRow, 0, len(p.shown))
	for _, r := range p.shown {
		if e := p.entry(r.ID); e != nil && e.check.Checked {
			out = append(out, r)
		}
	}
	return out
}

// say puts a line in the status, for an action that stays on the pane.
func (p *sessionPicker) say(text string) { p.status.SetText(text) }

// clearChecks empties the selection, for an action that consumed the rows it was
// given and leaves the list up: the checks that did their work must not sit there
// inviting the human to do it twice.
func (p *sessionPicker) clearChecks() {
	p.syncing = true
	for _, e := range p.entries {
		if e.check.Checked {
			e.check.SetChecked(false)
		}
	}
	p.syncing = false
	p.refilter()
}

func (p *sessionPicker) entry(id string) *pickerEntry {
	for _, e := range p.entries {
		if e.row.ID == id {
			return e
		}
	}
	return nil
}

// refilter decides which rows are on screen, and is the only place that does. It
// runs on every keystroke and after every fetch, and it re-asks `skip` each time, so
// a session that gained a tab while the picker was open drops out of the list rather
// than offering a second handle on it.
func (p *sessionPicker) refilter() {
	if p.released {
		return
	}
	q := strings.ToLower(strings.TrimSpace(p.filter.Text))
	kept := make([]SessionRow, 0, len(p.entries))
	checked := 0
	for _, e := range p.entries {
		want := (q == "" || strings.Contains(e.row.text(), q)) &&
			!(p.skip != nil && p.skip(e.row.ID))
		if want != e.box.Visible() {
			if want {
				e.box.Show()
			} else {
				e.box.Hide()
			}
		}
		if !want {
			// A check the filter has just hidden is withdrawn, not remembered.
			// Leaving it set would put a row the human cannot see into the batch
			// the next button press acts on.
			if e.check.Checked {
				p.syncing = true
				e.check.SetChecked(false)
				p.syncing = false
			}
			continue
		}
		kept = append(kept, e.row)
		if e.check.Checked {
			checked++
		}
	}
	p.shown = kept
	p.sizeList(len(kept))
	p.syncAllState()

	switch {
	case len(p.entries) == 0:
		p.status.SetText("no sessions to choose from")
	case len(kept) == 0:
		p.status.SetText("nothing here matches that")
	default:
		n := fmt.Sprintf("%d session%s", len(kept), plural(len(kept)))
		if checked > 0 {
			n += fmt.Sprintf(" \u00b7 %d checked", checked)
		}
		p.status.SetText(n)
	}
}

// newPickerEntry builds one row: the check, then the three text columns. Each label
// truncates with an ellipsis, which is what keeps a pathological title from making
// the row - and so the list - wider than the pane: the column keeps its share of the
// width and the text stops where the column does.
func newPickerEntry(r SessionRow) *pickerEntry {
	e := &pickerEntry{row: r, name: pickerCell(), dir: pickerCell(), last: pickerCell()}
	e.check = widget.NewCheck("", nil)
	e.name.SetText(r.Name)
	e.dir.SetText(r.Dir)
	e.last.SetText(r.stamp())
	// The handler is installed once, on the row this entry is - rows are never
	// reused for another session - and it only ever reports a human tick: the view
	// changes state with `syncing` up.
	e.check.OnChanged = func(bool) {
		// Only a human tick reaches here with the flag down; the view's own
		// changes are batched into the refilter that caused them.
		if p := e.picker; p != nil && !p.syncing {
			p.refilter() // keeps the checked count in the status honest
		}
	}
	e.box = container.NewBorder(nil, nil, e.check, e.last,
		container.NewGridWithColumns(2, e.name, e.dir))
	return e
}

// pickerCell is one column of text in a row.
func pickerCell() *widget.Label {
	l := widget.NewLabel("")
	l.Truncation = fyne.TextTruncateEllipsis
	return l
}

// setCheckedAll is the "all" check: it applies to the rows the filter leaves, since
// ticking a hidden row is ticking something the human is not looking at.
func (p *sessionPicker) setCheckedAll(on bool) {
	p.syncing = true
	for _, r := range p.shown {
		if e := p.entry(r.ID); e != nil && e.check.Checked != on {
			e.check.SetChecked(on)
		}
	}
	p.syncing = false
	p.refilter()
}

// syncAllState keeps "all" honest: ticked when every visible row is ticked,
// unticked otherwise. It is deliberately not a partial state: Fyne renders a partial
// check as a dash, and a dash on a control that cycles to "some" rather than to
// "none" is a second meaning for the same box.
func (p *sessionPicker) syncAllState() {
	all := len(p.shown) > 0
	for _, r := range p.shown {
		if e := p.entry(r.ID); e == nil || !e.check.Checked {
			all = false
			break
		}
	}
	if p.all.Checked != all {
		p.syncing = true
		p.all.SetChecked(all)
		p.syncing = false
	}
}

// run is a button press. For a verb that acts on rows, no check is an answer: it
// says so and does nothing, which is what the first picker's "pick a session to
// reopen first" meant. For every other button - above all Cancel - the empty
// selection is the ordinary case and the press goes straight through.
func (p *sessionPicker) run(a pickerAction) {
	if p.released {
		return
	}
	rows := p.targets()
	if a.NeedsSelection && len(rows) == 0 {
		p.say("check at least one session first")
		return
	}
	if text := a.Do(rows); text != "" {
		p.say(text)
	}
}

// release lets the view go when its tab closes.
//
// A closed picker is otherwise a surprisingly heavy thing to leave behind: every
// row holds four widgets and a closure back into the shell, the list holds up to
// reopenListLimit of them, and the buttons hold a closure each that reaches the
// shell too. The strip stops *showing* them when the tab is removed, which is not
// the same as letting them go - and worse, an in-flight candidate read or a stray
// tap could still drive the widget tree of a pane that no longer exists.
//
// So the rows are dropped, the handlers are cut, and `released` turns the rest of
// the view's entry points into no-ops: closing is then an event that ended the
// pane rather than a visual change to it.
func (p *sessionPicker) release() {
	if p.released {
		return
	}
	p.released = true
	for _, e := range p.entries {
		p.body.Remove(e.box)
		e.check.OnChanged = nil
		e.picker = nil
	}
	p.entries = nil
	p.shown = nil
	p.verbs.Objects = nil
	p.all.OnChanged = nil
	p.filter.OnChanged = nil
}

// pickerMinRows is the smallest viewport the candidate list asks for. A floor and
// not a height: the border hands the list whatever the window has left over, which
// at the default window size is a dozen rows or more. Three is enough to read a name
// and its checkout in a window someone has dragged short, and small enough that the
// list never becomes the tallest thing the strip has to make room for - which is the
// original bug, just bounded, if it is set any higher.
const pickerMinRows = 3

// sizeList sets that floor from the rows themselves: the shorter of the whole list
// and pickerMinRows, measured at the height a row actually takes in this theme. The
// body is a VBox, so its minimum is the visible rows and their padding summed -
// divide by how many are visible and the row height falls out instead of being
// guessed at. Called on every filter pass, because two matching sessions should not
// hold open a hole sized for two hundred.
func (p *sessionPicker) sizeList(rows int) {
	if rows <= 0 {
		p.list.SetMinSize(fyne.NewSize(0, theme.Padding()))
		return
	}
	per := p.body.MinSize().Height / float32(rows)
	p.list.SetMinSize(fyne.NewSize(0, per*float32(min(rows, pickerMinRows))))
}
