package main

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/help"
)

// runHelpCommand is `mini help [topic]`.
//
// The prose lives in package help so the window can show the same text; what is
// assembled here are the two topics that cannot be prose anywhere, because their
// content is a table the code already owns — the flags, and the environment variables
// the config layer reads. Generating them means `mini help` cannot go stale by being
// forgotten in an edit, which is the usual way a help command becomes the least
// trustworthy file in the repository.
func runHelpCommand(args []string, stdout io.Writer, stderr io.Writer) error {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	if len(args) > 1 {
		return fmt.Errorf("help takes one topic; got %q", strings.Join(args, " "))
	}
	body, err := help.Render(topics(), name, subcommandIndex())
	if err != nil {
		fmt.Fprintln(stderr, "mini: "+err.Error())
		return err
	}
	fmt.Fprintln(stdout, body)
	return nil
}

// topics returns the written guide plus the generated sections.
func topics() []help.Topic {
	return append(help.Sections(),
		// First of the generated ones, so it reads next to the config topic it
		// expands on.
		help.Topic{
			Name:    "settings",
			Summary: "every shipped setting, its default, and the note beside it",
			Body:    config.SettingsGuide(),
		},
		help.Topic{
			Name:    "flags",
			Summary: "every command-line flag, with its default",
			Body: "Command-line flags\n\n" +
				"Printed from the same list -h shows, so the two cannot disagree. Long and\n" +
				"short forms are separate entries below because that is how the flag package\n" +
				"renders them; they set the same value.\n\n" + flagDefaults(),
		},
		help.Topic{
			Name:    "environment",
			Summary: "the MINI_ variables mini reads, and where they sit",
			Body:    environmentBody(),
		},
	)
}

// subcommandIndex is the top of the index: the commands that take arguments of their
// own. It is written here rather than in package help because the subcommands live in
// this binary and the help prose does not describe their flags.
func subcommandIndex() string {
	return `  mini [flags]                 start the agent (window, or -p for headless)
  mini help [topic]            this guide; one topic goes into detail
  mini config <command>        what mini remembers: setup, list, get, set, unset, path
  mini sessions [command]      stored conversations: list, rm, export, gc

` + "`mini config -h` and `mini sessions -h` print the same text as `mini help config`" + `
and ` + "`mini help sessions`" + ` — one description per command, not two.`
}

// environmentBody renders the env tier from the table that implements it.
func environmentBody() string {
	var b strings.Builder
	b.WriteString(`Environment

These variables are a configuration tier: set one and it outranks every stored
setting and every shipped default, and loses only to the command line. An empty value
means unset rather than zero — clearing a credential exports MINI_API_KEY="", and
reading that as a value would pin "no key" over one that was remembered.

Settings, in the order mini reads them:

`)
	names := make([]string, 0, len(envSettingLayer))
	byName := map[string]string{}
	for _, e := range envSettingLayer {
		names = append(names, e.name)
		byName[e.name] = e.path
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(&b, "  %-36s sets %s\n", n, byName[n])
	}
	b.WriteString(`
Locations, read before any tier exists — they decide where the other tiers live, so
they cannot themselves be a tier:

  MINI_STATE_DIR              where ~/.mini would be: the database, the result files
  MINI_GLOBAL_CONFIG_DIR      the directory of the retired global .env
  MINI_CONFIG_DIR             a configs/ directory to resolve names from
  MINI_CONFIG_PATH            a config file to layer over the built-in defaults

Behaviour, not configuration:

  MINI_SILENT_STARTUP         do not print the startup banner
  MINI_CONFIGURED             the old first-run answer, kept so a machine that set it
                              stops being asked (whether to ask is now answered by the
                              settings themselves, not by a flag)
  MINI_DEBUG_LAYOUT           draw card outlines in the window, for layout work

No MINI_ variable reaches a tool call. Every command the model runs gets the
environment with this prefix stripped, so a credential set for the process is not
leaked into a shell the model authored, whatever its value.`)
	_ = config.StateDir()
	return b.String()
}
