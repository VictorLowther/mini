package main

import (
	"fmt"
	"strings"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/session"
	"github.com/VictorLowther/mini/ui"
)

// The settings pane's half of the wiring: what the window is allowed to show, and the
// adapter that lets it ask for it without importing the store.
//
// Two rules shape this file. The first is that the shipped defaults own the list of
// settings and their types -- the pane's labels name a key that exists in mini.yaml,
// and its default text is read from there rather than repeated here, so a change to a
// default shows up in the pane with no third copy to remember. The second is that a
// credential does not cross into ui at all: LoadSettings redacts it to its length,
// because a pane that receives the key can print it, log it, or paint it into a field
// that ends up in a screenshot, and the whole point of moving it out of the
// environment was to stop handing it to everything downstream.

// settingsScope is the adapter. ui.SettingsStore is deliberately three methods and no
// notion of a table: the pane asks for "the settings for this project, or for the
// install", and which file that came out of is nobody else's business.
type settingsScope struct {
	store *session.Store
	// afterSave re-resolves the process configuration after a global edit. The
	// window's open tabs share the merged map, so a pane that writes only the
	// table would leave every session opened after it running on the old values.
	afterSave func() error
}

func (s settingsScope) LoadSettings(project string) (map[string]string, error) {
	values, err := s.store.AllSettings()
	if project != "" {
		values, err = s.store.ProjectSettings(project)
	}
	if err != nil {
		return nil, err
	}
	// Redact in place: the pane needs to know a credential is set, and the number of
	// characters is enough to tell "empty" from "set and hidden" -- which is the same
	// distinction `mini config list` makes.
	for key, value := range values {
		if session.IsSecretSetting(key) {
			values[key] = fmt.Sprintf("%d", len(value))
		}
	}
	return values, nil
}

func (s settingsScope) SaveSettings(project string, set map[string]string, unset []string) error {
	if set == nil {
		set = map[string]string{}
	}
	change := session.SettingsChange{Set: set, Unset: unset}
	var err error
	if project == "" {
		err = s.store.SaveSettings(change)
	} else {
		err = s.store.SaveProjectSettings(project, change)
	}
	if err != nil {
		return err
	}
	if s.afterSave != nil {
		return s.afterSave()
	}
	return nil
}

func (s settingsScope) ListProjects() ([]string, error) { return s.store.Projects() }

// settingsFieldSpec is one row of the form as this file declares it: the key, how it
// reads, and which kind of widget it earns. The kind is only used here for choices --
// everything else is derived from the shipped value's type, so a key that becomes a
// bool in mini.yaml becomes a checkbox in the pane without anyone editing this list.
type settingsFieldSpec struct {
	key     string
	label   string
	hint    string
	choices []string
	// section names where the row lands, rather than being inferred from the key's
	// prefix: "agent.confirm_exit" and "agent.compact_keep_tokens" share four
	// characters and belong in different sections, and a router that reads prefixes
	// files a setting under a heading nobody would think to look at.
	section int
}

// The pane's headings, in the order a human would want them.
const (
	sectionProvider = iota
	sectionBehaviour
	sectionCompaction
	sectionEnvironment
)

// settingsForm is the editable surface, in the order a human would want it: what to
// talk to, how to behave, when to compact, how long to wait, what to show. It is a
// deliberate subset. Absent, and not accidentally:
//
//   - model.temperature and model.parallel_tool_calls, which are presence-gated --
//     sending them at all changes the request, so a field that could be blank or set
//     would be a control whose "off" and "default" are different things (survey 11.3).
//   - model.model_name's absence has a job: it is what opens the setup pane. Editing
//     it here is fine; blanking it is not, so it is offered as text and left out of
//     nothing -- see the guard below on the field's own required-ness.
//   - model.pricing.*, which is a property of an endpoint and belongs keyed by one,
//     not on a form about this machine.
//   - ui.window_width/height, which are geometry the human gets by dragging.
var settingsForm = []settingsFieldSpec{
	{section: sectionProvider, key: "model.model_name", label: "Model", hint: "named as the server names it"},
	{section: sectionProvider, key: "model.base_url", label: "Endpoint", hint: "an OpenAI-compatible /v1/chat/completions server"},
	{section: sectionProvider, key: "model.api_key", label: "Credential", hint: "left blank to keep the one already stored"},
	{section: sectionProvider, key: "model.reasoning_effort", label: "Thinking depth", hint: "blank asks the server nothing"},
	{section: sectionProvider, key: "model.max_tokens", label: "Max tokens per reply", hint: "0 lets the server decide"},
	{section: sectionProvider, key: "model.retry_stop_after_attempt", label: "Retries per request"},
	{section: sectionProvider, key: "model.max_concurrent_requests", label: "Concurrent requests",
		hint: "a measured optimum: concurrent decodes divide one memory bandwidth, they do not add it; applies from the next session, since the bound is shared by the process"},
	{section: sectionBehaviour, key: "agent.mode", label: "Confirmation", hint: "yolo runs commands without asking",
		choices: []string{"confirm", "yolo", "human"}},
	{section: sectionBehaviour, key: "agent.max_parallel_calls", label: "Parallel tool calls",
		hint: "0 means the built-in bound, negative starts the whole batch at once"},
	{section: sectionBehaviour, key: "agent.max_consecutive_format_errors", label: "Format errors before handing over"},
	{section: sectionBehaviour, key: "agent.confirm_exit", label: "Ask before quitting"},
	{section: sectionCompaction, key: "agent.compact_enabled", label: "Compact automatically",
		hint: "off still allows manual compaction"},
	{section: sectionCompaction, key: "agent.context_window", label: "Context window", hint: "the server's own answer wins when it reports one"},
	{section: sectionCompaction, key: "agent.compact_threshold_ratio", label: "Compact at fraction of window"},
	{section: sectionCompaction, key: "agent.compact_keep_tokens", label: "Keep verbatim"},
	{section: sectionCompaction, key: "agent.compact_summary_max_tokens", label: "Summary budget"},
	{section: sectionEnvironment, key: "environment.timeout", label: "Command timeout (seconds)"},
	{section: sectionEnvironment, key: "thinking_shown", label: "Show thinking", hint: "shared with the View menu"},
}

// settingsSections builds the pane's form, reading each default out of the shipped file
// so this list carries names and prose only.
func settingsSections() []ui.SettingsSection {
	defaults, err := config.Embedded(shippedConfigName)
	if err != nil {
		// No defaults means no honest labels for the fallbacks; the pane would show
		// blank placeholders and invite guesses, so the window gets no form and the
		// menu entry says it has nothing to edit.
		return nil
	}
	out := []ui.SettingsSection{
		{Title: "Provider"}, {Title: "Behaviour"}, {Title: "Compaction"},
		{Title: "Environment & interface"},
	}
	for _, spec := range settingsForm {
		value, ok := lookupConfigPath(defaults, spec.key)
		field := ui.SettingsField{
			Key: spec.key, Label: spec.label, Hint: spec.hint, Choices: spec.choices,
		}
		switch {
		case !ok:
			// Deliberately absent from the file -- model_name, api_key -- or a
			// front-end key that is not a config path at all. Text unless it is
			// obviously a toggle, and the default line says so rather than lying
			// about a value nobody shipped.
			field.Default = "none"
			field.Kind = ui.SettingText
			if spec.key == "model.api_key" {
				field.Kind = ui.SettingSecret
			}
			if spec.key == "thinking_shown" {
				field.Kind = ui.SettingBool
				field.Default = "false"
			}
		case len(spec.choices) > 0:
			field.Kind = ui.SettingChoice
			field.Default = fmt.Sprintf("%v", value)
		default:
			switch v := value.(type) {
			case bool:
				field.Kind = ui.SettingBool
				field.Default = fmt.Sprintf("%t", v)
			case int:
				field.Kind = ui.SettingNumber
				field.Default = fmt.Sprintf("%d", v)
			case float64:
				field.Kind = ui.SettingNumber
				field.Default = fmt.Sprintf("%g", v)
			case string:
				field.Kind = ui.SettingText
				field.Default = v
			default:
				field.Kind = ui.SettingText
				field.Default = fmt.Sprintf("%v", v)
			}
		}
		// The credential is a secret whatever the file says, and the file must not
		// say anything about it.
		if session.IsSecretSetting(spec.key) {
			field.Kind = ui.SettingSecret
			field.Default = ""
		}
		out[spec.section].Fields = append(out[spec.section].Fields, field)
	}
	var kept []ui.SettingsSection
	for _, sec := range out {
		if len(sec.Fields) > 0 {
			kept = append(kept, sec)
		}
	}
	return kept
}

// resolveProjectFor is the pane's path box: the same rule sessions use, so a typed
// directory lands on the key the store already records rather than on a near-miss no
// session will ever ask about.
func resolveProjectFor(path string) string {
	if strings.TrimSpace(path) == "" {
		// projectOf resolves an empty path to the process's own directory, which
		// would let a blank path box silently configure whichever checkout mini was
		// launched in. The pane checks this too; the seam checks it because a
		// function that invents a scope from whitespace cannot be trusted by its
		// callers to mean what it was given.
		return ""
	}
	_, project := projectOf(path)
	return project
}
