package ui

// setup.go is the first-run wizard, in the window. It exists because `mini` opened
// with no conversation can now genuinely arrive with no provider configured, and a
// program whose first screen is a directory prompt behind a terminal wizard nobody
// was looking at is not a GUI-first program.
//
// The wizard asks three questions in an order that matters, and validates each one
// before letting the next be answered: the endpoint, because everything else is a
// claim about it; the model, because a name typed at a server that has never heard of
// it is a run that fails an hour later; and the reply, because the only proof that
// this endpoint and this key and this name produce tokens is asking them. Nothing is
// written until all three have passed - which is the whole difference between a
// wizard and a form.
//
// It does not import config and it does not write anything itself. Saving belongs to
// the caller (the Setup seam), for the same reason the store never reaches in here:
// the pane is the asking, not the having.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/VictorLowther/mini/model"
)

// SetupProvider is what the wizard has learned by the time it saves: the endpoint,
// the optional credential, and the model the human chose AND PROVED. It is the
// argument to GUIOptions.Setup, and the fields are the three things the caller has to
// write out - the env names and their file syntax are the caller's business.
type SetupProvider struct {
	BaseURL string
	APIKey  string
	Model   string
	// ContextWindow is what the server said about the chosen model, 0 when it said
	// nothing. It travels because the pane shows it as part of the proof, and a
	// caller that saves it saves the next session from asking again.
	ContextWindow int
}

// The two deadlines a wizard needs, and why they differ.
//
// Listing models is a metadata request against a server that is either there or not,
// so it gets a short leash - and model.Sushi's own info timeout is 3s, which is right
// for a session that has other work to do and wrong for a human staring at a pane
// while a server cold-starts.
//
// The test prompt is a generation. A model that has not been used for a while has to
// be paged in first, which on a laptop GPU is tens of seconds of perfectly healthy
// silence; timing that out at three seconds would tell the human their working
// configuration is broken. So it gets minutes, and the status line says what is
// happening while it waits.
const (
	setupListTimeout = 15 * time.Second
	setupTestTimeout = 2 * time.Minute
)

// providerProbe is the wizard's validation, held apart from the widgets so the three
// questions can be answered - and tested - without a canvas. It asks about an
// endpoint the human has typed, never about the one mini was configured with, so it
// builds its own client per question rather than borrowing a session's.
type providerProbe struct {
	baseURL, apiKey string
}

// client is a candidate model client for `name`. Nothing about it is shared with a
// running session: it has no loop, no tools and no trajectory, and it is thrown away
// after one question.
func (p providerProbe) client(name string) *model.Sushi {
	return model.NewSushi(map[string]any{
		"base_url":   p.baseURL,
		"api_key":    p.apiKey,
		"model_name": name,
	})
}

// reachable asks the first question - is this endpoint there, and does it accept this
// credential - and answers it with the server's own model list, because that is both
// halves of the question at once.
//
// GET /v1/models is the only reachability signal mini has. There is no /health on an
// OpenAI-compatible server to ask, and inventing one would mean a check that passes on
// a server mini could never actually run against. So the three outcomes a caller has
// to tell apart are: an error (unreachable, refused, or the key was wrong), no error
// and no models (it answered, and is not telling), and no error with a list.
//
// The second is not a failure and must not be reported as one: a server that answers
// the listing with nothing is still a server that will answer a completion, so the
// human moves on to typing a name they know. It IS worth saying out loud, because
// "no models" reads as a problem until you explain that it is the server being quiet.
func (p providerProbe) reachable(ctx context.Context) ([]model.ModelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, setupListTimeout)
	defer cancel()
	return p.client("").ListModels(ctx)
}

// availability is the second question's answer: whether this name is the one the
// server is expecting.
type availability struct {
	// Matched is the entry the list agreed is this name, when it agreed.
	Matched model.ModelInfo
	Found   bool
	// Listed is how many models the server offered. It is what tells "this name is
	// not among the forty it listed" apart from "this server lists nothing", and
	// those two deserve very different sentences.
	Listed int
}

// decide reports what the list says about `name`.
//
// It deliberately does not use Sushi.matchModel, which is the context-window lookup's
// fuzzy matcher and answers "how big is the window" rather than "does this exist": a
// prefix match that returns a window is exactly the wrong authority for a tick box.
// model.MatchModel answers the presence question with the same name forms, and here a
// miss is information rather than a stop - see the pane's note for why the test
// prompt, not the list, is the gate.
func (p providerProbe) decide(models []model.ModelInfo, name string) availability {
	a := availability{Listed: len(models)}
	a.Matched, a.Found = model.MatchModel(models, name)
	return a
}

// works is the third question, and the one that decides whether anything gets saved:
// does this endpoint, with this key, produce a reply from this model? It returns the
// reply text so the pane can echo the model's own words back - a tick the human can
// read is worth more than a tick they have to trust.
//
// ONE request, no retry: model.Sushi.TestModel explains why a wizard must not sit in
// an exponential backoff while it decides whether a typo is a typo.
func (p providerProbe) works(ctx context.Context, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, setupTestTimeout)
	defer cancel()
	return p.client(name).TestModel(ctx, name)
}

// setupPane is the wizard's view.
//
// It is a pane in the tab strip rather than a dialog for the two reasons the repo
// already has for the pickers: Fyne's dialog package drags in a virtual-filesystem
// dependency, and a modal that covers the window is the wrong shape for something the
// human may need to leave half-answered while they go and start the server it is
// asking about. As a tab it has a ×, it cannot trap the window, and its answers stay
// on screen while a step is running.
type setupPane struct {
	sh   *shell
	pane *pickerPane
	// probe is the endpoint under test, rebuilt from the entries on every press.
	probe providerProbe

	heading, note   *widget.Label
	endpoint, key   *widget.Entry
	models          *widget.RadioGroup
	modelList       *container.Scroll
	typed           *widget.Entry
	status, reply   *widget.Label
	save, cancel    *widget.Button
	check, testPass *widget.Button
	root            *fyne.Container

	// answers is what the last successful step proved, and the only thing the save
	// is allowed to write out.
	answers SetupProvider
	// verified is the trio the test prompt actually answered - endpoint, credential
	// and model together - and Save refuses when the entries no longer match it.
	// Without this, the pane would read the fields at press time and happily write a
	// URL that had been retyped after the check, or a model name that had been
	// retyped after the reply: three green ticks for a combination nothing ever
	// asked about. That is the one thing a validating wizard must not do.
	verified   *SetupProvider
	probed     []model.ModelInfo
	chosenName string

	// released is set when the pane's tab closes; see release.
	released bool
	// gen is the probe counter. A slow check whose answer arrives after the human
	// typed a different endpoint, or after the pane closed, must not be allowed to
	// advance the wizard to a conclusion about a server nobody is asking about any
	// more - and it must not overwrite the status line that has since said
	// something truer.
	gen int
}

// newSetupPane builds the wizard's view. The endpoint arrives prefilled with whatever
// mini would have used, because the common case is "yes, that one" and the second
// most common is "no, it is on port 8080".
func (sh *shell) newSetupPane(current SetupProvider) *setupPane {
	p := &setupPane{sh: sh}
	p.heading = widget.NewLabel("Set up the model server mini will use")
	p.heading.Wrapping = fyne.TextWrapWord
	p.note = widget.NewLabel("mini talks to an OpenAI-compatible /v1/chat/completions server. Start one, then check it here: nothing is saved until the model answers.")
	p.note.Wrapping = fyne.TextWrapWord
	p.note.Importance = widget.LowImportance

	p.endpoint = widget.NewEntry()
	p.endpoint.SetPlaceHolder(model.DefaultBaseURL)
	p.endpoint.SetText(strings.TrimSpace(current.BaseURL))
	p.key = widget.NewPasswordEntry()
	p.key.SetPlaceHolder("only if your server needs one")
	p.key.SetText(current.APIKey)

	p.models = widget.NewRadioGroup(nil, func(name string) {
		if name == "" {
			return
		}
		p.typed.SetText(name)
		p.choose(name)
	})
	p.modelList = container.NewScroll(p.models)
	p.modelList.SetMinSize(fyne.NewSize(0, 0))

	p.typed = widget.NewEntry()
	p.typed.SetPlaceHolder("or type a model name")
	p.typed.SetText(strings.TrimSpace(current.Model))
	p.typed.OnSubmitted = func(name string) { p.choose(name) }

	p.status = widget.NewLabel("enter the endpoint, then check it")
	p.status.Wrapping = fyne.TextWrapWord
	p.reply = widget.NewLabel("")
	p.reply.Wrapping = fyne.TextWrapWord
	p.reply.Importance = widget.LowImportance

	p.check = widget.NewButtonWithIcon("Check endpoint", theme.ConfirmIcon(), p.onCheck)
	p.testPass = widget.NewButtonWithIcon("Test model", theme.MediaPlayIcon(), p.onTest)
	p.save = widget.NewButtonWithIcon("Save", theme.DocumentSaveIcon(), p.onSave)
	p.cancel = widget.NewButtonWithIcon("Cancel", theme.CancelIcon(), func() { sh.closePicker() })
	// Both of the buttons that end the wizard are unavailable until the wizard has
	// earned them: Save because nothing may be written before the model has
	// answered, and the test because there is nothing to test until the endpoint
	// has been reached. A button that can be pressed early is a button that can be
	// pressed wrong.
	p.testPass.Disable()
	p.save.Disable()

	// The endpoint row and its button are the gate for everything below, and the
	// model list is the gate for the test. Revealing progressively is what makes the
	// order of validation visible rather than merely enforced: the human can see
	// there is a next step and why it is not open yet.
	p.root = container.NewBorder(
		container.NewVBox(p.heading, p.note,
			widget.NewLabel("API endpoint"),
			container.NewBorder(nil, nil, nil, p.check, p.endpoint),
			labelWithHint("API key (optional)", p.key),
		),
		container.NewVBox(
			container.NewBorder(nil, nil, nil, p.testPass, p.typed),
			p.reply,
			container.NewBorder(nil, nil, nil,
				container.NewHBox(p.save, p.cancel), p.status),
		),
		nil, nil,
		container.NewVBox(widget.NewLabel("Models this server offered"), p.modelList))
	// The list of models is inside the pane's own layout, and the pane is inside the
	// picker's scroll-free tab: a server can offer a lot of names, and a wizard whose
	// model list decided the window's height would be the picker's bug all over
	// again.
	p.modelList.Hide()
	return p
}

// labelWithHint is a field and its name in the one shape this pane uses everywhere:
// label above, control below.
func labelWithHint(text string, below fyne.CanvasObject) *fyne.Container {
	l := widget.NewLabel(text)
	l.Importance = widget.LowImportance
	return container.NewVBox(l, below)
}

// onCheck is step one: ask the endpoint what it has.
func (p *setupPane) onCheck() {
	p.probe = providerProbe{
		baseURL: strings.TrimSpace(p.endpoint.Text),
		apiKey:  strings.TrimSpace(p.key.Text),
	}
	if p.probe.baseURL == "" {
		p.status.SetText("mini would use " + model.DefaultBaseURL + " - type it in to check it")
		return
	}
	// Everything this step asks is fixed here, on the canvas thread, before the
	// goroutine starts. A person
	// waiting on a wrong URL is fixing the URL, and a pane that will not accept the
	// correction until the old attempt times out turns a 15-second mistake into a
	// 15-second lockout. `gen` is what makes the older answer harmless instead.
	p.gen++
	gen := p.gen
	p.say("checking " + p.probe.baseURL + " …")

	// Off the canvas: this is a network request with a 15s leash, and a window that
	// stops painting while it waits looks like a window that stopped.
	//
	// `probe` is taken by value for the same reason the answers are: the pane's own
	// state belongs to the canvas thread - that is what lets `sh.sessions` and every
	// widget go unlocked - and a goroutine that reads a field the human can edit
	// with the next keystroke is a data race wearing a network error.
	ctx := context.Background()
	probe := p.probe
	go func() {
		models, err := probe.reachable(ctx)
		p.sh.post(func() {
			if p.released {
				return
			}
			if p.gen != gen {
				return // a newer press, or a pane the human has left
			}
			if err != nil {
				p.modelList.Hide()
				p.testPass.Disable()
				p.save.Disable()
				p.say("no luck: " + err.Error())
				return
			}
			p.probed = models
			p.showModels(models)
		})
	}()
}

// showModels opens step two with whatever the server named, and says plainly when it
// named nothing. The list is optional input, not a constraint: the entry below it
// takes a typed name, because a server that hides its models is still a server that
// will answer a completion, and because the human may want a different one than the
// four loaded right now.
func (p *setupPane) showModels(models []model.ModelInfo) {
	names := make([]string, 0, len(models))
	for _, m := range models {
		names = append(names, m.ID)
	}
	p.models.Options = names
	p.models.Refresh()
	// The test is available as soon as the endpoint has been reached, whether or not
	// it listed anything: the entry below the list is a first-class answer, and
	// making a human press Enter in it before the button wakes up is a rule nobody
	// would choose. What still gates it is step one - there is nothing to test
	// against an endpoint that has not been reached - and what gates Save is the
	// reply itself.
	p.testPass.Enable()
	if len(names) > 0 {
		p.modelList.Show()
		// Enough room to read a handful of names without the pane deciding how tall
		// the window has to be, and it scrolls the rest: the same rule the session
		// list learned the hard way.
		row := p.models.MinSize().Height / float32(len(names))
		p.modelList.SetMinSize(fyne.NewSize(0, row*float32(min(len(names), setupVisibleModels))))
		p.say(fmt.Sprintf("%s answers. %d model%s it lists - pick one or type a name.",
			p.probe.baseURL, len(names), plural(len(names))))
		return
	}
	p.modelList.Hide()
	p.say(p.probe.baseURL + " answered but listed no models. Type the name you want and test it.")
}

// setupVisibleRows is how many model names the wizard shows before scrolling.
const setupVisibleModels = 6

// choose is step two's answer, whatever its source: the name, plus what the list said
// about it if the list said anything.
func (p *setupPane) choose(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	p.chosenName = name
	a := p.probe.decide(p.probed, name)
	p.answers = SetupProvider{
		BaseURL: p.probe.baseURL, APIKey: p.probe.apiKey, Model: name,
	}
	switch {
	case a.Found:
		p.answers.ContextWindow = a.Matched.ContextWindow
		p.say(fmt.Sprintf("%s is on that server%s. Now test that it answers.",
			name, contextNote(a.Matched.ContextWindow)))
	case a.Listed > 0:
		// A miss against a server that IS listing is worth saying, because the
		// likeliest cause is a typo and the second likeliest is a model that is not
		// loaded yet. It does not stop the wizard: the list is the server's opinion
		// about its catalogue, and the test prompt is the truth about this request.
		p.say(fmt.Sprintf("%s is not among the %d models it listed. Test it anyway - if it answers, it works.",
			name, a.Listed))
	default:
		p.say("testing " + name + " will tell us whether that is a model it knows.")
	}
	p.testPass.Enable()
	p.save.Disable()
	p.reply.SetText("")
}

// contextNote is the parenthetical the availability line ends with, empty when the
// server did not say.
func contextNote(window int) string {
	if window <= 0 {
		return ""
	}
	return fmt.Sprintf(", with a %d-token context window", window)
}

// onTest is step three, the one that decides whether Save becomes possible.
func (p *setupPane) onTest() {
	name := strings.TrimSpace(p.typed.Text)
	if name == "" {
		p.say("name the model to test first.")
		return
	}
	p.choose(name)
	p.gen++
	gen := p.gen
	p.say(fmt.Sprintf("asking %s for one word. A model that has to be paged in can take a while…", name))

	ctx := context.Background()
	probe := p.probe
	go func() {
		reply, err := probe.works(ctx, name)
		p.sh.post(func() {
			if p.released {
				return
			}
			if p.gen != gen {
				return
			}
			if err != nil {
				// The endpoint was reachable and this model did not answer, so the
				// human has to know which of the two they are fixing. Saving stays
				// locked: a configuration that cannot produce a completion is not a
				// configuration, and mini would hand the failure to a session an
				// hour from now with a green tick in front of it.
				p.save.Disable()
				p.say("the endpoint is there, but " + name + " did not answer: " + err.Error())
				return
			}
			p.reply.SetText("it said: " + firstLine(reply))
			proved := p.answers
			proved.BaseURL = p.probe.baseURL
			proved.APIKey = p.probe.apiKey
			proved.Model = name
			p.verified = &proved
			p.say("verified. Save writes this to your config.")
			p.save.Enable()
		})
	}()
}

// onSave hands the answers to the caller that owns the config file, and closes the
// wizard around whatever it says. It does not open a session: the window's next pane
// does that, so that choosing a provider and choosing what to do with it stay two
// decisions the human made separately.
func (p *setupPane) onSave() {
	if p.sh.setup == nil {
		p.say("this window has nowhere to save a provider config")
		return
	}
	if p.verified == nil {
		p.save.Disable()
		p.say("nothing has answered yet, so there is nothing to save.")
		return
	}
	// The entries are compared against what was proved rather than trusted, in the
	// direction that matters: a change means the pane can no longer say it tested
	// what is about to be written.
	if what := p.changedSinceVerified(); what != "" {
		p.verified = nil
		p.save.Disable()
		p.say("the " + what + " changed since the test, so nothing was saved. Check it again.")
		return
	}
	answers := *p.verified
	p.save.Disable()
	p.say("saving…")
	go func() {
		err := p.sh.setup(answers)
		p.sh.post(func() {
			if p.released {
				return
			}
			if err != nil {
				// The tick was earned and the write failed, which is the one
				// failure the pane cannot interpret: say what the file said and
				// leave the answers on screen so the human can try again without
				// re-running the whole wizard.
				p.save.Enable()
				p.say("could not save: " + err.Error())
				return
			}
			p.say("saved.")
			// What the window would run with has changed, and the human may well
			// open this pane again from the menu - to point at a second model, say.
			// Pre-filling it with the values from before they configured anything
			// would present the wizard as disagreeing with itself.
			p.sh.setupCurrent = answers
			p.sh.closePicker()
			// The provider now exists, so the window's ordinary arrival pane - the
			// one that starts a conversation - is what the human should land on
			// next, rather than a wizard that has nothing left to ask.
			p.sh.post(p.sh.newSessionPane)
		})
	}()
}

// changedSinceVerified names the first field the human has edited since the model
// answered, or "" when the entries still describe the tested combination. It is a
// name rather than a bool because the message has to say WHICH one to go and check.
func (p *setupPane) changedSinceVerified() string {
	v := p.verified
	if strings.TrimSpace(p.endpoint.Text) != v.BaseURL {
		return "endpoint"
	}
	if strings.TrimSpace(p.key.Text) != v.APIKey {
		return "API key"
	}
	if strings.TrimSpace(p.typed.Text) != v.Model {
		return "model name"
	}
	return ""
}

// say writes the status line. It is the pane's only channel of feedback, deliberately:
// three places for a step result to appear is three places to look.
func (p *setupPane) say(text string) {
	if p.released {
		return
	}
	p.status.SetText(text)
}

// release ends the pane. Every in-flight probe reports through sh.post, and a reply
// about a server the human has stopped asking about must not be allowed to advance
// the wizard, change the status line, or unlock Save - so the generation moves, the
// buttons go deaf, and the posted callbacks find nothing to do.
func (p *setupPane) release() {
	if p.released {
		return
	}
	p.released = true
	p.gen++
}
