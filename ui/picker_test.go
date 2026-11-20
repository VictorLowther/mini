package ui

// The view half of the session list: what a row shows, what a check means, and
// where the buttons live when the list outgrows the pane. These run against
// sessionPicker directly - the shell's own tests drive the seams and the strip - so
// the view is proved independent of what it is being used to do to the rows.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// pickerTestRows is a small list with something in every column, including the two
// blanks the store can hand over.
// pickerStamp is a moment expressed the way a human reading the column would say
// it: local time. A picker rendering UTC would put every session an hour or six out
// of step with the clock the reader is choosing against.
func pickerStamp(hour, min int) int64 {
	return time.Date(2026, 11, 19, hour, min, 0, 0, time.Local).UnixMilli()
}

func pickerTestRows() []SessionRow {
	stamp := pickerStamp(14, 3)
	return []SessionRow{
		{ID: "one", Name: "quantise the 70b", Dir: "/src/mini", LastActive: stamp},
		{ID: "two", Name: "fix the flaky test", Dir: "/src/other", LastActive: stamp + 60000},
		{ID: "three", Name: "(untitled)", Dir: "no project"},
	}
}

// findButton digs a named button out of a widget tree, which is how a test presses
// what the human presses rather than calling the function the button calls.
func findButton(t *testing.T, o fyne.CanvasObject, label string) *widget.Button {
	t.Helper()
	if b, ok := o.(*widget.Button); ok && b.Text == label {
		return b
	}
	if c, ok := o.(*fyne.Container); ok {
		for _, ch := range c.Objects {
			if b := findButton(t, ch, label); b != nil {
				return b
			}
		}
	}
	if sc, ok := o.(*container.Scroll); ok {
		return findButton(t, sc.Content, label)
	}
	if v, ok := o.(interface{ CreateRenderer() fyne.WidgetRenderer }); ok {
		for _, ch := range v.CreateRenderer().Objects() {
			if b := findButton(t, ch, label); b != nil {
				return b
			}
		}
	}
	return nil
}

func TestPickerRowShowsTheFourColumns(t *testing.T) {
	p := newSessionPicker(pickerSpec{
		heading:     "Restore the sessions this window is not showing.",
		note:        "Each one comes back with the helper tabs that were open beside it.",
		placeholder: "filter",
		actions: []pickerAction{
			{Label: "Restore", Icon: theme.ConfirmIcon(), Do: func([]SessionRow) string { return "" }},
		},
	})
	p.setRows(pickerTestRows())
	p.content().Resize(fyne.NewSize(700, 400))

	if len(p.entries) != 3 {
		t.Fatalf("the list has %d rows, want one per row given", len(p.entries))
	}
	e := p.entries[0]
	// Every column is on the row, and it is its own widget: the first picker
	// composed them into one label, so nothing lined up.
	if e.name.Text != "quantise the 70b" {
		t.Errorf("name column = %q", e.name.Text)
	}
	if e.dir.Text != "/src/mini" {
		t.Errorf("project column = %q", e.dir.Text)
	}
	if e.last.Text != "2026-11-19 14:03" {
		t.Errorf("the last-active column = %q, want the tree's time rendered", e.last.Text)
	}
	if e.check == nil {
		t.Fatal("the row has no checkbox, so nothing can be chosen")
	}
	if e.check.Text != "" {
		t.Errorf("the row's check carries the label %q; the row is the label", e.check.Text)
	}
	// The columns of two rows start at the same place, which is the entire point of
	// four of them, and it is only testable after a layout pass.
	f := p.entries[1]
	for name, pair := range map[string][2]float32{
		"check": {e.check.Position().X, f.check.Position().X},
		"name":  {e.name.Position().X, f.name.Position().X},
		"dir":   {e.dir.Position().X, f.dir.Position().X},
		"last":  {e.last.Position().X, f.last.Position().X},
	} {
		if pair[0] != pair[1] {
			t.Errorf("the %s column starts at %v in one row and %v in the next", name, pair[0], pair[1])
		}
	}
}

func TestPickerFilterNarrowsAndCounts(t *testing.T) {
	p := newSessionPicker(pickerSpec{heading: "restore:", placeholder: "filter",
		actions: []pickerAction{
			{Label: "Restore", Icon: theme.ConfirmIcon(), Do: func([]SessionRow) string { return "" }}}})
	p.setRows(pickerTestRows())

	// Each probe carries the status the filter should leave and how many rows it
	// should leave standing: the count and the list have to agree, because the count
	// is the only thing telling the human whether the row they are hunting for was
	// filtered out or was never there.
	type probe struct {
		query  string
		want   string
		shown  int
		reason string
	}
	for _, tc := range []probe{
		{"", "3 sessions", 3, "no filter at all"},
		{"flaky", "1 session", 1, "a word in one name"},
		{"/src/mini", "1 session", 1, "the project column"},
		{"2026-11-19 14:04", "1 session", 1, "the minute the tree last moved"},
		{"QUANTISE", "1 session", 1, "a name typed in another case"},
		{"nothing matches", "nothing here matches that", 0, "a filter nothing answers"},
	} {
		p.filter.SetText(tc.query)
		p.filter.OnChanged(tc.query)
		if got := p.status.Text; got != tc.want {
			t.Errorf("filter %q (%s) left status %q, want %q", tc.query, tc.reason, got, tc.want)
		}
		if got := len(p.shown); got != tc.shown {
			t.Errorf("filter %q (%s) left %d rows visible, want %d", tc.query, tc.reason, got, tc.shown)
		}
	}
	// And a row this list is not for - the session the strip already holds, say -
	// never appears however little has been typed.
	p.filter.SetText("")
	p.filter.OnChanged("")
	hidden := newSessionPicker(pickerSpec{heading: "restore:", placeholder: "filter",
		skip: func(id string) bool { return id == "one" }})
	hidden.setRows(pickerTestRows())
	if got := len(hidden.shown); got != 2 {
		t.Errorf("%d rows offered with one held, want the other two", got)
	}
	for _, r := range hidden.shown {
		if r.ID == "one" {
			t.Error("the held session was offered anyway")
		}
	}
}

func TestPickerChecksAreTheSelection(t *testing.T) {
	var acted []SessionRow
	p := newSessionPicker(pickerSpec{heading: "restore:", placeholder: "filter",
		actions: []pickerAction{
			// NeedsSelection because it is a verb that acts on rows - the flag the
			// shell's own Restore sets, and the reason a dismiss can be told apart
			// from an action here rather than refused with it.
			{Label: "Restore", Icon: theme.ConfirmIcon(), NeedsSelection: true,
				Do: func(rows []SessionRow) string {
					acted = rows
					return ""
				}}}})
	p.setRows(pickerTestRows())

	// Ticking is what selects: a row's own checkbox, in any order the human likes.
	p.entries[2].check.SetChecked(true)
	p.entries[0].check.SetChecked(true)
	if got := p.status.Text; !strings.Contains(got, "2 checked") {
		t.Errorf("two rows checked reads %q", got)
	}
	test.Tap(findButton(t, p.content(), "Restore"))
	// What comes back is in list order, not click order - the order the strip will
	// be built in is the order the human was shown.
	if len(acted) != 2 || acted[0].ID != "one" || acted[1].ID != "three" {
		t.Errorf("the action received %v, want [one three] in list order", ids2(acted))
	}

	// A check on a row the filter then hides is withdrawn, and the batch is what is
	// left standing: acting on what the human cannot see is the picker answering a
	// question nobody asked it. "two" keeps its tick under the next filter; "one"
	// goes out of sight and loses its.
	p.entries[1].check.SetChecked(true)
	p.entries[0].check.SetChecked(true)
	p.filter.SetText("flaky")
	p.filter.OnChanged("flaky")
	if p.entries[0].check.Checked {
		t.Error("the hidden row is still ticked, so the next press would take it after all")
	}
	acted = nil
	test.Tap(findButton(t, p.content(), "Restore"))
	if len(acted) != 1 || acted[0].ID != "two" {
		t.Errorf("the batch was %v, want only the visible checked row", ids2(acted))
	}

	// With nothing checked a press says so and does nothing.
	acted = nil
	p.entries[1].check.SetChecked(false)
	test.Tap(findButton(t, p.content(), "Restore"))
	if acted != nil {
		t.Error("an empty selection reached the action")
	}
	if got := p.status.Text; !strings.Contains(got, "check at least one") {
		t.Errorf("an empty press left %q", got)
	}
}

// TestPickerDismissNeedsNoSelection is the bug the first version of this view
// shipped with: every press was gated on a non-empty selection, so the Cancel
// button - the one you press precisely when you have decided against the whole
// operation and so have checked nothing - did nothing at all. A button that lies
// about the state of the pane is worse than no button, so the gate belongs to the
// action, not to the view.
func TestPickerDismissNeedsNoSelection(t *testing.T) {
	closed := 0
	p := newSessionPicker(pickerSpec{heading: "restore:", placeholder: "filter",
		actions: []pickerAction{
			{Label: "Restore", Icon: theme.ConfirmIcon(), NeedsSelection: true,
				Do: func([]SessionRow) string { t.Error("restore ran with nothing checked"); return "" }},
			{Label: "Cancel", Icon: theme.CancelIcon(), Do: func([]SessionRow) string {
				closed++
				return ""
			}},
		}})
	p.setRows(pickerTestRows())

	// Nothing checked - the ordinary state on arrival, and the only state the test
	// needs.
	if len(p.targets()) != 0 {
		t.Fatal("setup: the picker arrived with something checked")
	}
	test.Tap(findButton(t, p.content(), "Cancel"))
	if closed != 1 {
		t.Errorf("Cancel with nothing checked reached the action %d times, want once", closed)
	}
	// It still works with a selection, and it works twice: a double press is a
	// human being unsure, not a panic.
	p.entries[0].check.SetChecked(true)
	test.Tap(findButton(t, p.content(), "Cancel"))
	test.Tap(findButton(t, p.content(), "Cancel"))
	if closed != 3 {
		t.Errorf("Cancel fired %d times, want every press through", closed)
	}
}

// TestPickerReleaseEndsTheView is the other half of closing a picker: the tab going
// away is a visual change, and letting go is a different act. A closed list holds up
// to reopenListLimit rows of four widgets each, every one with a closure back into the
// shell, and a stray tap or a candidate read that was already in flight could still
// drive all of it.
func TestPickerReleaseEndsTheView(t *testing.T) {
	var acted []SessionRow
	p := newSessionPicker(pickerSpec{heading: "restore:", placeholder: "filter",
		actions: []pickerAction{
			{Label: "Restore", Icon: theme.ConfirmIcon(), NeedsSelection: true,
				Do: func(rows []SessionRow) string { acted = rows; return "" }}}})
	p.setRows(pickerTestRows())
	if len(p.entries) != 3 {
		t.Fatalf("setup: %d rows built, want 3", len(p.entries))
	}

	p.release()

	if len(p.entries) != 0 || len(p.shown) != 0 {
		t.Errorf("a released view still holds %d rows and %d visible", len(p.entries), len(p.shown))
	}
	if len(p.body.Objects) != 0 {
		t.Errorf("the released rows are still in the list body: %d", len(p.body.Objects))
	}
	// Every later entry point is a no-op rather than a repaint of a pane nobody is
	// looking at - including the fetch that may already be on its way back.
	p.setRows(pickerTestRows())
	p.filter.SetText("")
	p.refilter()
	if len(p.entries) != 0 {
		t.Error("a released view rebuilt its rows")
	}
	// The buttons go with the rest of it, so there is nothing left to press: the
	// pane ended rather than merely hid.
	if b := findButton(t, p.content(), "Restore"); b != nil {
		t.Error("a released view still carries its buttons")
	}
	if acted != nil {
		t.Error("a released view ran an action")
	}
	// And a released view cannot be silently revived: release is an ending, so the
	// second one says nothing more than the first.
	p.release()
}

func TestPickerSelectAllCoversOnlyWhatIsShown(t *testing.T) {
	p := newSessionPicker(pickerSpec{heading: "restore:", placeholder: "filter",
		actions: []pickerAction{
			{Label: "Restore", Icon: theme.ConfirmIcon(), Do: func([]SessionRow) string { return "" }}}})
	p.setRows(pickerTestRows())
	p.filter.SetText("flaky")
	p.filter.OnChanged("flaky")

	p.all.SetChecked(true)
	if len(p.targets()) != 1 || p.targets()[0].ID != "two" {
		t.Errorf("select-all under a filter chose %v, want the one visible row", ids2(p.targets()))
	}
	// Unticking it empties the list again - including any row the filter had hidden
	// while it was checked.
	p.all.SetChecked(false)
	if len(p.targets()) != 0 {
		t.Errorf("clearing select-all left %v checked", ids2(p.targets()))
	}
}

// TestPickerPinsItsActions is the bottom of the pane: the buttons are the Border's
// bottom object, exactly as a session's input box is, so they are on screen whether
// the list holds three rows or three hundred - which is the property the first picker
// lost, with its button below the fold of a window taller than the screen.
func TestPickerPinsItsActions(t *testing.T) {
	p := newSessionPicker(pickerSpec{heading: "restore:", placeholder: "filter",
		actions: []pickerAction{
			{Label: "Restore", Icon: theme.ConfirmIcon(), Do: func([]SessionRow) string { return "" }},
			{Label: "Cancel", Icon: theme.CancelIcon(), Do: func([]SessionRow) string { return "" }}}})
	stamp := pickerStamp(14, 3)
	var many []SessionRow
	for i := range 200 {
		many = append(many, SessionRow{ID: fmt.Sprintf("r%03d", i), Name: fmt.Sprintf("session %d", i),
			Dir: "/src/checkout", LastActive: stamp - int64(i)*60000})
	}
	p.setRows(many)

	// A pane far shorter than the list it holds.
	p.content().Resize(fyne.NewSize(600, 260))
	root := p.root
	restore := findButton(t, root, "Restore")
	cancel := findButton(t, root, "Cancel")
	for name, b := range map[string]*widget.Button{"Restore": restore, "Cancel": cancel} {
		if b == nil {
			t.Fatalf("the %s button is not in the tree at all", name)
		}
		// Its Y is measured inside its own parent (the action bar), so compare
		// against the bar: the bar is the Border's bottom object, and the bottom
		// object of a Border sits at the bottom of the container.
		if b.Size().Width <= 0 || b.Size().Height <= 0 {
			t.Errorf("%s got no size: it is not laid out, so it is not on screen", name)
		}
	}
	if p.bar == nil {
		t.Fatal("the picker has no action bar")
	}
	if p.bar.Position().Y < root.Size().Height-p.bar.Size().Height-1 {
		t.Errorf("the action bar sits at y=%v of a %v pane - that is not the bottom",
			p.bar.Position().Y, root.Size().Height)
	}
	if end := p.bar.Position().Y + p.bar.Size().Height; end > root.Size().Height+1 {
		t.Errorf("the action bar runs to %v, past the bottom of the %v pane", end, root.Size().Height)
	}
	// The list takes the leftover, not the whole pane: that is what leaves room for
	// the bar and the heading at once.
	if p.list.Size().Height >= root.Size().Height {
		t.Errorf("the list was given %v of a %v pane, so something else is off screen",
			p.list.Size().Height, root.Size().Height)
	}
	if p.list.Size().Height <= 0 {
		t.Error("the list got no viewport")
	}
	// And the buttons do not move when the list changes length: they are pinned, not
	// stacked under the rows.
	before := p.bar.Position().Y
	p.filter.SetText("session 1")
	p.filter.OnChanged("session 1")
	if p.bar.Position().Y != before {
		t.Errorf("the action bar moved from %v to %v when the list shrank", before, p.bar.Position().Y)
	}
}

// TestPickerServesADeleteToo is the reason the view is not called reopenPicker's
// body: which rows, which columns, which filter - all identical between taking
// sessions back up and collecting them. What differs is the heading and the button,
// so this builds the same widget over the same rows with a Delete action and checks
// it answers to it, which is the whole generality requirement in one test.
func TestPickerServesADeleteToo(t *testing.T) {
	var asked []string
	del := pickerAction{Label: "Delete", Icon: theme.DeleteIcon(), Do: func(rows []SessionRow) string {
		for _, r := range rows {
			asked = append(asked, r.ID)
		}
		p := len(rows)
		return fmt.Sprintf("%d session%s deleted", p, map[bool]string{true: "", false: "s"}[p == 1])
	}}
	p := newSessionPicker(pickerSpec{
		heading:     "Delete these sessions and everything under them:",
		note:        "A session is deleted with its subagents and their result files.",
		placeholder: "filter",
		actions: []pickerAction{
			del,
			{Label: "Cancel", Icon: theme.CancelIcon(), Do: func([]SessionRow) string { return "" }},
		},
	})
	p.setRows(pickerTestRows())

	p.entries[0].check.SetChecked(true)
	p.entries[1].check.SetChecked(true)
	test.Tap(findButton(t, p.content(), "Delete"))

	if len(asked) != 2 || asked[0] != "one" || asked[1] != "two" {
		t.Errorf("the delete action received %v, want [one two]", asked)
	}
	if got := p.status.Text; got != "2 sessions deleted" {
		t.Errorf("the action's line did not reach the status: %q", got)
	}
	// No restore-only state leaked into the widget: the rows it was given never
	// mention restoring, and the view never asked what the buttons meant.
	for _, e := range p.entries {
		if e.row.Dir == "" {
			t.Error("a row arrived without its project column")
		}
	}
}

// ids2 names the rows an action was given, for a failure message a human can read.
func ids2(rows []SessionRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}
