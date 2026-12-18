// Package help holds mini's user documentation, and holds it here rather than in
// cmd/mini for one reason: the window has to show the same text the command line
// prints. package main cannot be imported, so prose written beside the flags would be
// reachable from the CLI only, and the second copy the GUI needed would drift on the
// first edit.
//
// A Topic is three strings: a name to ask for, one line to list it by, and the body.
// That is all the structure this needs. The same values answer `mini help <name>`,
// `mini <command> -h`, and the Help menu, so a fact appears once — the discipline
// model/tools.go applies to the tool list, and the same failure it prevents is the one
// to avoid here: documentation that says one thing while the code does another.
//
// Two topics cannot live here, because their content is not prose but a table the code
// already owns: the flags (flag.FlagSet) and the environment variables
// (cmd/mini/envlayer.go). Those are generated where the table is and handed to Render
// as extra topics, so `mini help` prints what the binary actually accepts. The window
// leaves them out, which is right: a GUI user has menus, not argv.
package help

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
)

// ShortcutModifier is the glyph for the platform's primary shortcut modifier:
// ⌘ on macOS, Ctrl elsewhere. It follows fyne.KeyModifierShortcutDefault, so the
// help names the chord the window actually accepts instead of listing a key that
// only works on another platform.
func ShortcutModifier() string {
	if runtime.GOOS == "darwin" {
		return "⌘"
	}
	return "Ctrl"
}

// Topic is one entry of the guide.
type Topic struct {
	Name    string
	Summary string
	Body    string
}

// indexName is the topic that answers a bare `mini help`. It is not in Sections
// because it is generated from them — an index that was itself an entry could be
// missing an entry.
const indexName = "overview"

// Sections returns the written topics, in reading order: what to do first, then the
// machinery in the order a run meets it, then the things that outlive a run.
func Sections() []Topic { return append([]Topic(nil), written...) }

// OverviewName is the topic that answers a bare request for help. It is a name
// rather than a Topic because its body is generated from every other topic, and an
// index that was itself an entry could be missing an entry.
const OverviewName = "overview"

// Overview is the intro text, shared by the index and the window's reader.
func Overview() string { return overview }

// Lookup finds a topic by name. Names are matched exactly and then, to be forgiving of
// the plural and the underscore a human types from memory, by a light normalisation —
// but never by prefix, because `mini help s` silently answering with sessions or store
// is a guess about what was wanted.
func Lookup(sections []Topic, name string) (Topic, bool) {
	want := normalize(name)
	for _, t := range sections {
		if normalize(t.Name) == want {
			return t, true
		}
	}
	return Topic{}, false
}

func normalize(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.TrimRight(s, "s")
}

// Names lists the topic names, sorted, for error messages.
func Names(sections []Topic) []string {
	out := make([]string, 0, len(sections))
	for _, t := range sections {
		out = append(out, t.Name)
	}
	sort.Strings(out)
	return out
}

// Index renders the overview: what mini is, how it is started, and everything else
// that can be asked for. It is generated from the sections so a new topic appears in
// the list the day it is written, and cannot be forgotten there.
func Index(sections []Topic, commandNames string) string {
	var b strings.Builder
	b.WriteString(overview + "\n\n")
	// The command block arrives already indented: it is written where the
	// subcommands live, and re-indenting it here would move the text that was
	// meant to line up and leave the trailing note hanging two columns right.
	b.WriteString("Subcommands:\n" + commandNames + "\n")
	b.WriteString("Topics — run `mini help <topic>` for one of these:\n")
	for _, t := range sections {
		fmt.Fprintf(&b, "  %-12s %s\n", t.Name, t.Summary)
	}
	fmt.Fprintf(&b, "\n`mini -h` lists every command-line flag; `mini help flags` repeats\n"+
		"that list with the defaults it read from the binary, so the two cannot disagree.\n"+
		"In the window, Help ▸ Using mini… shows these topics and\n"+
		"Help ▸ Menus and keyboard shortcuts… shows what is bound.")
	return strings.TrimRight(b.String(), "\n")
}

// Render answers one request. name "" is the index; an unknown name is reported with
// the list of what does exist, which is the version of an error that saves the reader a
// second guess.
func Render(sections []Topic, name, commandNames string) (string, error) {
	if name == "" || normalize(name) == indexName {
		return Index(sections, commandNames), nil
	}
	if t, ok := Lookup(sections, name); ok {
		return strings.TrimRight(t.Body, "\n"), nil
	}
	return "", fmt.Errorf("no help topic %q. Topics: %s (or `mini help` for the list)",
		name, strings.Join(Names(sections), ", "))
}

// Body returns one written topic's text, for a command that wants its own help to
// *be* the guide entry rather than a copy of it.
func Body(name string) string {
	if t, ok := Lookup(written, name); ok {
		return strings.TrimRight(t.Body, "\n")
	}
	return ""
}

// Summary is one topic's index line, for a UI that builds its own list.
func Summary(sections []Topic, name string) string {
	if t, ok := Lookup(sections, name); ok {
		return t.Summary
	}
	return ""
}
