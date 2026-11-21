package ui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// The settings pane: one tab, beside the conversations, that edits what mini
// remembers. It reads and writes the two scopes the precedence ladder has for stored
// settings -- the install's own, and one checkout's -- and it says which one it is
// editing in every control that could otherwise be ambiguous, because a Save that
// quietly wrote globally when the human meant this project is a wrong answer that
// looks like it worked.
//
// It reaches the store through SettingsStore below, so the package still does not
// import session: the pane is testable with a map, and a window can be built against
// no database at all.

// SettingsScopeGlobal is the pane's default scope and the label it shows for it: the
// empty project string means the global settings table, and "Global" is the one word
// that makes that obvious next to a list of paths.
const SettingsScopeGlobal = "Global"

// SettingsKind decides which widget a field gets and how its value is parsed back.
type SettingsKind int

const (
	SettingText SettingsKind = iota
	SettingNumber
	SettingBool
	SettingChoice
	// SettingSecret is a credential: a password entry, never prefilled, and shown
	// only as "already set" -- see loadSecret.
	SettingSecret
)

// SettingsField is one editable setting. Key is the dotted config path -- the same
// string that names it in mini.yaml, in the settings table and in `mini config set`
// -- because a pane that had to translate between two vocabularies would be a pane
// with two places to be wrong.
type SettingsField struct {
	Key     string
	Label   string
	Hint    string
	Kind    SettingsKind
	Choices []string
	// Default is the shipped value, shown so the human can see what Revert returns
	// to without having to trust the word "default".
	Default string
}

// SettingsSection groups fields the way the config file does, so a reader who knows
// mini.yaml knows where to look.
type SettingsSection struct {
	Title  string
	Fields []SettingsField
}

// SettingsStore is the seam. project "" is the global scope in both directions, which
// keeps the pane free of a second concept of "which table".
type SettingsStore interface {
	LoadSettings(project string) (map[string]string, error)
	SaveSettings(project string, set map[string]string, unset []string) error
	ListProjects() ([]string, error)
}

// settingsRow is one field's widgets plus the value it was loaded with, which is what
// makes Save able to tell a change from an untouched form -- and what makes Revert a
// fact about the stored value rather than a guess from the text in the box.
type settingsRow struct {
	field SettingsField
	name  *widget.Label
	// hint is the small line under the control. nil when the field has nothing to
	// explain -- a placeholder label would add the vertical rhythm of a row that says
	// nothing.
	hint   *widget.Label
	text   *widget.Entry
	check  *widget.Check
	pick   *widget.Select
	revert *widget.Button
	stored string // as loaded; "" means nothing is remembered at this scope
	// hadValue is a secret's stand-in for `stored`: the credential itself never reaches
	// this package -- the caller redacts it -- and the pane still has to know whether
	// one is set, both to offer Revert and to make an untouched field mean "keep it"
	// rather than "clear it". That distinction is the difference between a blank box
	// and a wiped credential.
	hadValue bool
	// canRevert mirrors whether Revert is enabled. Fyne's Button has no reader for
	// its disabled state, and the pane's own contract -- "a key is remembered here"
	// -- is the thing tests and callers actually care about, so it is tracked rather
	// than inferred from a widget that cannot be asked.
	canRevert bool
	reverted  bool // the human pressed Revert: Save forgets the key
}

// current reads what the widget holds now, as the string the store keeps. An empty
// result means "unset at this scope" for every kind, which is the one rule the pane
// states out loud rather than leaves to be inferred.
func (r *settingsRow) current() string {
	if r.reverted {
		return ""
	}
	switch r.field.Kind {
	case SettingBool:
		if r.check != nil {
			return fmt.Sprintf("%t", r.check.Checked)
		}
	case SettingChoice:
		if r.pick != nil {
			return r.pick.Selected
		}
	default:
		if r.text != nil {
			return strings.TrimSpace(r.text.Text)
		}
	}
	return ""
}

// settingsPane is the view. Reads and writes happen off the canvas and arrive back
// through sh.post, like every other seam here; `token` is how a late answer learns it
// is no longer the one the pane asked for.
type settingsPane struct {
	sh       *shell
	store    SettingsStore
	sections []SettingsSection

	root   *fyne.Container
	status *widget.Label
	scope  *widget.Select
	path   *widget.Entry
	save   *widget.Button

	rows map[string]*settingsRow
	// ordered is the same rows in display order: the label column has to be measured
	// across every row before any row is laid out, and map iteration would give a
	// different order every run.
	ordered    []*settingsRow
	labelWidth float32
	project    string // "" is global
	// scopes is the picker's list, project values, in display order.
	scopes []string

	mu       sync.Mutex
	token    int
	released bool
	busy     bool
}

func (sh *shell) newSettingsPane() *settingsPane {
	p := &settingsPane{
		sh:       sh,
		store:    sh.settingsEdits,
		sections: sh.settingsForm,
		rows:     map[string]*settingsRow{},
		scopes:   []string{""},
	}

	p.status = widget.NewLabel("loading…")
	p.status.Importance = widget.LowImportance
	p.status.Wrapping = fyne.TextWrapWord

	p.scope = widget.NewSelect([]string{SettingsScopeGlobal}, func(label string) {
		p.setScope(p.scopeIndex(label))
	})
	p.scope.SetSelected(SettingsScopeGlobal)

	p.path = widget.NewEntry()
	p.path.PlaceHolder = "or a project path: /path/to/checkout"
	usePath := widget.NewButton("Edit this project", p.onUsePath)

	// The scope and the path box each get their own line. They used to share a
	// border row -- one region left, one right, an empty centre -- which is the shape
	// that turns a settings pane into two columns of text with a canyon down the
	// middle: the controls are pushed to whichever edge their container was told
	// about, and everything between is unused canvas.
	scopeRow := container.NewHBox(widget.NewLabel("Editing:"), p.scope)
	pathRow := container.NewBorder(nil, nil, nil, usePath, p.path)

	body := container.NewVBox()
	for _, sec := range p.sections {
		title := widget.NewLabel(sec.Title)
		titleEmphasis(title)
		body.Add(title)
		for _, f := range sec.Fields {
			p.addRow(f)
		}
	}
	// One label column for the whole form, as wide as the widest label. Sized AFTER
	// the rows exist because the only honest measure of a label's width is the label,
	// and giving every row its own column width is how controls end up starting at a
	// different x on every line -- which reads as a broken table rather than a form.
	p.fitLabels()
	body.Objects = nil
	for _, r := range p.ordered {
		body.Add(r.line(p.labelWidth))
	}

	p.save = widget.NewButton("Save", p.onSave)
	p.save.Importance = widget.HighImportance
	footer := container.NewHBox(
		p.save,
		widget.NewButton("Reload", p.reload),
		widget.NewButton("Close", func() { sh.closePicker() }),
	)

	p.root = container.NewBorder(
		container.NewVBox(scopeRow, pathRow, p.status),
		container.NewBorder(nil, nil, nil, footer, nil),
		nil, nil,
		container.NewScroll(body),
	)
	return p
}

// titleEmphasis is where a section heading would be made to look like one. It is a
// function rather than a style today because the pane should not invent a look the
// rest of the window does not share; if the transcript grows a heading treatment, this
// is the one line that adopts it.
func titleEmphasis(l *widget.Label) {}

// addRow builds the widgets for one setting. It deliberately does NOT place them:
// the label column has to be measured across the whole form first, so layout happens
// in settingsRow.line once fitLabels has settled the width.
func (p *settingsPane) addRow(f SettingsField) {
	r := &settingsRow{field: f, name: widget.NewLabel(f.Label)}
	// Registered before anything else, because every later step -- paint, Save,
	// Revert -- finds its field through this map. A row that is drawn but not
	// registered shows the right values and silently saves none of them, which is a
	// failure with no symptom at all.
	p.rows[f.Key] = r
	p.ordered = append(p.ordered, r)

	switch f.Kind {
	case SettingBool:
		r.check = widget.NewCheck("", nil)
	case SettingChoice:
		choices := append([]string(nil), f.Choices...)
		r.pick = widget.NewSelect(choices, nil)
		if len(choices) > 0 {
			r.pick.SetSelected(choices[0])
		}
	default:
		if f.Kind == SettingSecret {
			r.text = widget.NewPasswordEntry()
		} else {
			r.text = widget.NewEntry()
		}
		r.text.PlaceHolder = "not set (default: " + f.Default + ")"
	}

	if f.Hint != "" {
		r.hint = widget.NewLabel(f.Hint)
		r.hint.Importance = widget.LowImportance
		r.hint.Wrapping = fyne.TextWrapWord
	}
	r.revert = widget.NewButton("Revert", func() { p.onRevert(f.Key) })
	r.revert.Importance = widget.LowImportance
	// Revert belongs under the label, not out at the trailing edge of the row. At the
	// far right it sat a full canvas-width away from the value it acts on, which is
	// the same mistake as the empty middle: the eye has to travel from a control to a
	// verb that may or may not have been about it.
}

// line assembles one row: label column at the form's shared width, Revert beside it,
// the control taking everything left over, and the hint running under the whole thing.
//
// The control is the CENTRE of a border rather than a sibling in an hbox, and that is
// the whole fix for the layout: a hbox gives each child its minimum width and leaves
// the remainder as dead space, so long labels were crammed into a narrow left column
// (wrapping to three lines) while short controls huddled against the right edge. Here
// the label gets exactly the width one line of the longest label needs, the field gets
// the rest, and there is no third region for the layout to leave empty.
func (r *settingsRow) line(labelWidth float32) *fyne.Container {
	left := container.New(labelColumn{width: labelWidth}, r.name)
	top := container.NewBorder(nil, nil, left, r.revert, r.control())
	if r.hint == nil {
		return top
	}
	// The hint spans the full width beneath the row. Kept out of the label column: a
	// sentence squeezed into a column sized for two words is what made the pane look
	// wrapped beyond reading.
	return container.NewVBox(top, r.hint)
}

// control is the widget this row edits. Every kind returns the widget itself rather
// than a wrapper, for a reason that was a bug: the entries were direct children of the
// row while the checkbox and the dropdown sat inside an extra container, so they were
// positioned in a different coordinate space -- left-aligned by their wrapper, but no
// longer starting where the entries started, and uncomparable to anything. One
// structural shape for all five kinds also means every control spans the same column
// width and its right edge lines up with the rest of the form, which is what a table
// of settings is supposed to look like.
func (r *settingsRow) control() fyne.CanvasObject {
	switch r.field.Kind {
	case SettingBool:
		return r.check
	case SettingChoice:
		return r.pick
	default:
		return r.text
	}
}

// fitLabels measures the longest label in the form and gives every row that width, so
// the control column starts at one x for the whole pane.
//
// Measured rather than fixed: the labels come from the caller's form, which is derived
// from mini.yaml, so any constant here would be wrong the first time somebody reworded
// a label -- too small and the labels wrap, which is the bug; too large and the
// controls shrink, which is the same bug rotated. The slack covers the small
// difference between a label's text width and the room its renderer asks for.
func (p *settingsPane) fitLabels() {
	const slack = float32(12)
	width := float32(0)
	for _, r := range p.ordered {
		if w := r.name.MinSize().Width; w > width {
			width = w
		}
	}
	p.labelWidth = width + slack
}

// labelColumn is a fixed-width cell: one column, shared by every row, so the form
// reads as a table rather than as a staircase.
type labelColumn struct{ width float32 }

func (l labelColumn) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(fyne.NewSize(l.width, size.Height))
	}
}

func (l labelColumn) MinSize(objs []fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(l.width, 0)
}

// scopeLabel is how a project appears in the picker. The empty scope is the install
// itself and gets the word that says so.
func scopeLabel(project string) string {
	if project == "" {
		return SettingsScopeGlobal
	}
	return project
}

func (p *settingsPane) scopeIndex(label string) string {
	if label == SettingsScopeGlobal {
		return ""
	}
	return label
}

func (p *settingsPane) setScope(project string) {
	p.mu.Lock()
	if project == p.project {
		p.mu.Unlock()
		return
	}
	p.project = project
	p.mu.Unlock()
	p.reload()
}

// onUsePath takes a typed directory through the caller's resolver, so the pane cannot
// invent a project identity the sessions in the store would not agree with -- the path
// a session was created under is what keys its settings, and only cmd/mini knows how a
// directory becomes that string.
func (p *settingsPane) onUsePath() {
	typed := strings.TrimSpace(p.path.Text)
	if typed == "" {
		p.say("type a directory to edit the settings of one checkout, or pick a project above")
		return
	}
	if p.sh.resolveProject == nil {
		p.say("this window cannot resolve a path to a project")
		return
	}
	project := p.sh.resolveProject(typed)
	if project == "" {
		p.say("that is not a project directory mini would recognise: " + typed)
		return
	}
	found := false
	for _, have := range p.scopes {
		if have == project {
			found = true
			break
		}
	}
	if !found {
		p.scopes = append(p.scopes, project)
		sort.Strings(p.scopes[1:])
		labels := make([]string, 0, len(p.scopes))
		for _, s := range p.scopes {
			labels = append(labels, scopeLabel(s))
		}
		p.scope.Options = labels
		p.scope.Refresh()
	}
	p.scope.SetSelected(scopeLabel(project))
	p.path.SetText("")
	p.setScope(project)
}

// reload reads the current scope off the canvas thread. Every store call here is
// bounded and can block behind a running turn's write, so none of them may happen
// inside a widget callback.
func (p *settingsPane) reload() {
	p.mu.Lock()
	p.token++
	want := p.token
	project := p.project
	p.mu.Unlock()

	go func() {
		values, err := p.store.LoadSettings(project)
		if err != nil {
			p.sh.post(func() { p.say("could not read the settings: " + err.Error()) })
			return
		}
		p.sh.post(func() { p.paint(want, values) })
	}()
}

// paint fills the form, and the token check is the whole point: a reply to an earlier
// scope must not land on the one the human is now looking at, which would put
// somebody's project values into a form labelled Global and make the next Save exact
// and wrong.
func (p *settingsPane) paint(token int, values map[string]string) {
	p.mu.Lock()
	stale := token != p.token || p.released
	project := p.project
	p.mu.Unlock()
	if stale {
		return
	}
	for key, r := range p.rows {
		stored := values[key]
		r.stored = stored
		r.reverted = false
		switch r.field.Kind {
		case SettingBool:
			// A toggle has no blank state, so an unset one is shown AT its default
			// and remembered as showing that -- otherwise opening the pane and
			// pressing Save writes a value for every checkbox the human never
			// touched, which is precisely how a default stops being a default and
			// becomes a preference nobody expressed (docs/config-inventory.md 1).
			shown := stored
			if shown == "" {
				shown = r.field.Default
			}
			r.check.SetChecked(shown == "true")
			r.stored = shown
		case SettingChoice:
			shown := stored
			if shown == "" {
				shown = r.field.Default
			}
			if !oneOf(shown, r.field.Choices) && len(r.field.Choices) > 0 {
				shown = r.field.Choices[0]
			}
			r.pick.SetSelected(shown)
			r.stored = shown
		case SettingSecret:
			// Never prefilled, and not even held: the caller hands over a length,
			// so no path through this package can print, log or post the value.
			// Whether one is set -- and how long it is -- is all a reader needs in
			// order to decide to replace it or clear it.
			r.text.SetText("")
			r.hadValue = stored != ""
			r.stored = ""
			if r.hadValue {
				r.text.SetPlaceHolder("already set (" + stored + " characters) - type to replace")
			} else {
				r.text.SetPlaceHolder("not set")
			}
		default:
			r.text.SetText(stored)
		}
		// Revert is offered only where there is something to revert. A button that
		// is present for a key nobody set invites a press that means nothing.
		r.canRevert = stored != "" || r.hadValue
		if r.canRevert {
			r.revert.Enable()
		} else {
			r.revert.Disable()
		}
	}
	p.say(scopeLabel(project) + ": " + countSet(values) + " remembered at this scope")
}

func countSet(values map[string]string) string {
	if len(values) == 1 {
		return "1 setting"
	}
	return fmt.Sprintf("%d settings", len(values))
}

func (p *settingsPane) onRevert(key string) {
	r := p.rows[key]
	if r == nil {
		return
	}
	r.reverted = true
	switch r.field.Kind {
	case SettingBool:
		r.check.SetChecked(false)
	case SettingChoice:
		if len(r.field.Choices) > 0 {
			r.pick.SetSelected(r.field.Choices[0])
		}
	default:
		r.text.SetText("")
	}
	r.revert.Disable()
	r.canRevert = false
	p.say("will forget " + key + " on Save")
}

// changes is what Save would write: the keys whose widget differs from what was
// loaded, and the keys the human cleared or reverted. It is separated from onSave
// because it is the whole risk of the pane -- an "unset" inferred from a blank box
// wipes a credential, and a "changed" inferred wrongly saves a value nobody typed --
// and because it can be tested without a canvas, a goroutine or a store.
//
// Four rules do the work. A reverted row is an unset, always. A row emptied by hand is
// an unset too: blank means "not set here", the one meaning a field can have that
// survives being read off a screenshot. A secret's blank box means nothing at all,
// because it is blank by construction -- see the note in the loop. And a row whose text
// is unchanged is not sent, so saving a form nobody touched costs the store nothing and
// does not restamp a row that still says what it said.
func (p *settingsPane) changes() (set map[string]string, unset []string, problem string) {
	set = map[string]string{}
	for key, r := range p.rows {
		now := r.current()
		if now != "" && r.field.Kind == SettingNumber && !isNumeric(now) {
			// Rejected here, where a human is looking, rather than stored and then
			// ignored at resolution: a row that will not parse falls back to the
			// shipped default, which reads exactly like the value having taken
			// effect. A pane that accepted "12k" would be a pane that lied.
			return nil, nil, now + " is not a number, so " + key + " was not saved"
		}
		if r.reverted {
			unset = append(unset, key)
			continue
		}
		// A cleared field means "not set here" -- except for a secret, whose field is
		// ALWAYS cleared because it is never prefilled. Blank therefore carries no
		// information there, and reading it as an instruction would mean that simply
		// opening the pane and pressing Save deletes every credential on the
		// machine. Forgetting a credential is what its Revert button is for, and
		// nothing else.
		if now == "" && r.stored != "" && r.field.Kind != SettingSecret {
			unset = append(unset, key)
			continue
		}
		if now == "" || now == r.stored {
			continue
		}
		set[key] = now
	}
	return set, unset, ""
}

func (p *settingsPane) onSave() {
	p.mu.Lock()
	if p.busy {
		p.mu.Unlock()
		return
	}
	project := p.project
	p.busy = true
	p.mu.Unlock()

	set, unset, problem := p.changes()
	if problem != "" {
		p.releaseBusy()
		p.say(problem)
		return
	}
	if len(set) == 0 && len(unset) == 0 {
		p.releaseBusy()
		p.say("nothing changed")
		return
	}

	go func() {
		err := p.store.SaveSettings(project, set, unset)
		p.sh.post(func() {
			p.releaseBusy()
			if p.releasedNow() {
				return
			}
			if err != nil {
				p.say("could not save: " + err.Error())
				return
			}
			p.reload()
		})
	}()
}

func (p *settingsPane) releaseBusy() {
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()
}

func (p *settingsPane) say(text string) { p.status.SetText(text) }

// release retires the pane. Any in-flight read is then refused by paint's token
// check, so a scope that was closed cannot be repopulated underneath a new one.
func (p *settingsPane) release() {
	p.mu.Lock()
	p.released = true
	p.token++
	p.mu.Unlock()
}

// releasedNow reports whether the pane has been closed, for callers that were handed a
// pane and are about to paint into it from another goroutine.
func (p *settingsPane) releasedNow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.released
}

// addProjects extends the scope picker without disturbing what is already selected,
// and without dropping a path the human typed just because the store has never seen
// it. Global keeps its place at the head: it is the scope that exists on every
// machine, and a list whose first entry moves between opens is a list that cannot be
// reached by muscle memory.
func (p *settingsPane) addProjects(projects []string) {
	known := map[string]bool{}
	for _, have := range p.scopes {
		known[have] = true
	}
	changed := false
	for _, project := range projects {
		if known[project] {
			continue
		}
		p.scopes = append(p.scopes, project)
		changed = true
	}
	if !changed {
		return
	}
	sort.Strings(p.scopes[1:])
	labels := make([]string, 0, len(p.scopes))
	for _, scope := range p.scopes {
		labels = append(labels, scopeLabel(scope))
	}
	selected := p.scope.Selected
	p.scope.SetOptions(labels)
	if selected != "" {
		p.scope.SetSelected(selected)
	}
}

// isNumeric is the pane's own check, because fmt.Sscanf is content to read a prefix
// and report success: "12k tokens" would be stored as a setting that parses as nothing
// at read time, which is the failure this pane exists to make visible.
// oneOf reports whether a value is among the choices a picker offers. A default that
// is not in the list would be displayed as the first option and saved as the default,
// which is two different answers to the same question -- so the display wins, and the
// mismatch is visible rather than stored.
func oneOf(value string, choices []string) bool {
	for _, c := range choices {
		if c == value {
			return true
		}
	}
	return false
}

func isNumeric(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// ListProjects sorted, so the picker's order is stable between opens.
func sortedProjects(in []string) []string {
	out := make([]string, 0, len(in))
	for _, p := range in {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}
