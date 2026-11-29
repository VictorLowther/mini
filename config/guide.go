package config

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SettingsGuide renders a reference of every shipped setting: its dotted key, the
// default the binary carries, and the comment the file says about it.
//
// The prose is not written twice. mini.yaml is the single source of defaults (§11.3),
// and each key already carries its own explanation as a comment above it — written
// there because that is where someone deciding whether to change the value is
// standing. So this walks the same file with a yaml.Node tree, whose comments survive
// parsing, and lifts them out. A separate settings document would be a second place to
// update, and the copy that is not the source goes stale first.
//
// What it shows is the shipped default, not the live value: a stored setting, an
// exported variable or a -c override can all have moved it, and `mini config list`
// prints the rows that are remembered, not the values a run actually uses.
func SettingsGuide() string {
	data, err := embedded.ReadFile("configs/mini.yaml")
	if err != nil {
		// The file is embedded, so this cannot happen in a built binary. Saying so
		// in the output is better than an empty topic that looks like a settings
		// file with no settings.
		return "Settings\n\n  (the shipped configuration could not be read: " + err.Error() + ")"
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) == 0 {
		return "Settings\n\n  (the shipped configuration could not be parsed)"
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return "Settings\n\n  (the shipped configuration is not a mapping)"
	}

	var b strings.Builder
	b.WriteString(settingsHeader)
	for i := 0; i+1 < len(root.Content); i += 2 {
		section, body := root.Content[i], root.Content[i+1]
		if body.Kind != yaml.MappingNode {
			continue
		}
		fmt.Fprintf(&b, "\n%s\n", section.Value)
		// The file's own order is kept, not sorted: it runs from the settings a
		// newcomer edits to the ones nobody touches, and alphabetising it would
		// trade that for a list where `mode` sits under `max_parallel_calls`.
		for j := 0; j+1 < len(body.Content); j += 2 {
			key, val := body.Content[j], body.Content[j+1]
			fmt.Fprintf(&b, "  %s.%s = %s\n", section.Value, key.Value, renderNode(val))
			for _, line := range commentLines(key) {
				fmt.Fprintf(&b, "        %s\n", line)
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

const settingsHeader = `Settings

Every key mini ships a default for, with that default and the note the source file
carries beside it. Keys are the same strings everywhere: in this file, in the settings
database, in ` + "`mini config get`" + ` and ` + "`set`" + `, and in ` + "`-c`" + `.

To change one:
  mini config set KEY VALUE     remember it globally (per-project values are edited in the window's settings pane)
  mini -c KEY=VALUE             for this run only, over everything stored
  MINI_-style variables         a tier of their own; see ` + "`mini help environment`" + `

Precedence, highest first: command line, environment, per-project settings, global
settings, and this file. So ` + "`unset`" + ` is the route back to a shipped default, and
` + "`mini config list`" + ` shows what is remembered, not what is in force after the
higher tiers have spoken.

`

// renderNode formats a value the way it is written in the file, close enough to read
// and deliberately not YAML round-tripped: a nested map is named by its keys, because
// the two that exist (environment.env, model.model_kwargs) are containers whose
// contents belong to the user's model server rather than to this reference.
func renderNode(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		keys := make([]string, 0, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			keys = append(keys, n.Content[i].Value)
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			return "{}"
		}
		return "{" + strings.Join(keys, ", ") + "}"
	case yaml.SequenceNode:
		if len(n.Content) == 0 {
			return "[]"
		}
		parts := make([]string, 0, len(n.Content))
		for _, e := range n.Content {
			parts = append(parts, renderScalar(e))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return renderScalar(n)
	}
}

func renderScalar(n *yaml.Node) string {
	switch n.Tag {
	case "!!str":
		return fmt.Sprintf("%q", n.Value)
	case "!!null":
		return "unset"
	default:
		if n.Value == "" {
			return "''"
		}
		return n.Value
	}
}

// maxCommentLines caps how much of a key's note is quoted. One comment in the file runs
// to twenty lines because the setting it guards is a security control, and that one is
// worth showing in full; a cap exists so a future wall of prose cannot turn the whole
// reference into one setting's essay.
const maxCommentLines = 24

func commentLines(n *yaml.Node) []string {
	if n.HeadComment == "" {
		return nil
	}
	var out []string
	for _, raw := range strings.Split(n.HeadComment, "\n") {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "#"))
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	if len(out) > maxCommentLines {
		out = append(out[:maxCommentLines], "… (the rest is in config/configs/mini.yaml)")
	}
	return out
}
