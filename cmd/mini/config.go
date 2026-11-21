package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/session"
)

const configHelp = `mini config - manage what mini remembers

Usage:
  mini config <command> [args]

Commands:
  setup            run the first-run wizard
  list             every remembered setting, secrets redacted
  get KEY          print one setting
  set KEY VALUE    remember a value
  unset KEY        forget one, which is the only way back to a shipped default


Keys are the dotted paths the shipped configuration uses -- model.base_url,
agent.mode, agent.compact_keep_tokens -- so one string names a setting in the
defaults file, in the database, here, and in the window. A MINI_-style variable
name is accepted and translated, because the last decade of installs wrote those.

Values live in the session database, not in a config file: they are machine state
that must outlive a run, and they can be set while mini is open. The global .env
is retired; its provider keys migrate on the next start and the file is left where
it was, renamed to .env.migrated, so nothing is discarded to make a point.

Forgetting is not a nicety. unset is how a setting returns to whatever the binary
ships, and a remembered value with no route back is a value you cannot correct.`

// runConfigCommand is the `mini config` subcommand. It used to edit the global .env
// and could not reach the database at all, which is how `mini config set
// thinking_shown false` could report success while changing nothing (survey 6.6): the
// key it wrote was a settings key and the file it wrote was a place no code read.
func runConfigCommand(args []string, stdin *os.File, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stdout, configHelp)
		return nil
	}
	// Every one of these commands is about a row, so the store is the subject and
	// not an afterthought -- which also fixes the entry point that could not create
	// it (6.18: `mini sessions` opened a database on a machine that had never run
	// mini and failed with an lstat, because only buildRun called EnsureStateDir).
	store, err := openStore()
	if err != nil {
		return err
	}
	defer store.Close()
	if err := migrateDotEnv(store); err != nil {
		return err
	}

	in := bufio.NewReader(stdin)
	// A key is read from the command line when it is there and asked for when it is
	// not, because `mini config set` with no argument used to prompt for a key and
	// then write an environment variable nobody reads.
	askKey := func(question string) (string, error) {
		if len(args) > 1 {
			return args[1], nil
		}
		return prompt(in, stdout, question, "")
	}

	switch args[0] {
	case "setup":
		return setupWizard(stdin, stdout, true, store)

	case "list":
		rows, err := store.AllSettings()
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			fmt.Fprintln(stdout, "nothing remembered; every setting is at its shipped default")
			return nil
		}
		for _, key := range sortedKeys(rows) {
			value := rows[key]
			if session.IsSecretSetting(key) {
				value = redacted(value)
			}
			fmt.Fprintf(stdout, "%s\t%s\n", key, value)
		}
		return nil

	case "get":
		key, err := askKey("Enter the key to read")
		if err != nil {
			return err
		}
		key, err = settingKey(key)
		if err != nil {
			return err
		}
		value, ok, err := store.Setting(key)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%s is not remembered; it is at its shipped default", key)
		}
		if session.IsSecretSetting(key) {
			value = redacted(value)
		}
		fmt.Fprintln(stdout, value)
		return nil

	case "set":
		key, err := askKey("Enter the key to set")
		if err != nil {
			return err
		}
		key, err = settingKey(key)
		if err != nil {
			return err
		}
		value := ""
		if len(args) > 2 {
			value = args[2]
		} else {
			if value, err = prompt(in, stdout, "Enter the value for "+key, ""); err != nil {
				return err
			}
		}
		// Validation belongs here and not on the read side, because a stored value
		// that will not parse falls back to its default silently -- a pane can
		// reject a keystroke, but a typo written to a row is discovered by nothing.
		if err := validateSettingValue(key, value); err != nil {
			return err
		}
		if err := store.SetSettingValues(map[string]string{key: value}); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Set %s\n", key)
		return nil

	case "unset":
		key, err := askKey("Enter the key to unset")
		if err != nil {
			return err
		}
		key, err = settingKey(key)
		if err != nil {
			return err
		}
		// Say so rather than succeeding quietly. A DELETE that matches nothing is
		// not an error to the database, but it is a lie to the person who typed a
		// key name from memory -- and "reports success while changing nothing" is the
		// exact complaint survey 6.6 filed against the command this one replaced.
		if _, ok, err := store.Setting(key); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%s is not remembered; nothing to unset", key)
		}
		if err := store.DeleteSetting(key); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Unset %s; it is at its shipped default again\n", key)
		return nil

	case "path":
		// The name survives because the question it answers -- where is my state? --
		// is still worth asking, and the answer moved rather than went away.
		fmt.Fprintln(stdout, config.SessionDB())
		return nil
	}
	return fmt.Errorf("unknown config command %q (try: setup, list, get, set, unset, path)", args[0])
}

// `mini config` has no --project flag, deliberately, and no plan for one. Project
// settings are a tier like any other and the store API for them is complete
// (ProjectSettings, SetProjectSettingValues, DeleteProjectSetting) -- what they lack
// is an interface, and that interface is the settings editor, which will already know
// which project it is editing because it opens from a session that recorded one.
// Putting a path-scoped flag on a terminal command to bridge that gap would design
// the pane's vocabulary backwards from a shell, and then keep it after the pane
// arrived. Until then the tier is read-only from the CLI, and `mini config list`
// showing the global scope is honest about that rather than pretending otherwise.
//
// settingKey normalises what a human typed into a settings key. The MINI_ aliases are
// kept on purpose: they are the only spelling a decade of `.env` files, shell
// profiles and blog posts taught people, and refusing them here would mean the
// migration is discoverable only by losing a setting.
func settingKey(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if key, ok := envToSetting[strings.ToUpper(trimmed)]; ok {
		return key, nil
	}
	if strings.Contains(trimmed, ".") {
		return trimmed, nil
	}
	return "", fmt.Errorf("%q is not a setting name; use a dotted path like model.base_url", name)
}

// validateSettingValue type-checks a value against the shipped default for the same
// path, which is why "the file owns the defaults" pays for itself here: the default's
// Go type says what a correct override looks like, with no second schema to maintain.
// A key with no shipped default is accepted untyped -- model.model_name and friends
// are strings by nature, and refusing what cannot be checked would be refusing to
// remember anything new before it has had a chance to be.
func validateSettingValue(key, value string) error {
	base, err := config.Embedded(shippedConfigName)
	if err != nil {
		return nil // cannot check; do not block the write on our own reading
	}
	existing, ok := lookupConfigPath(base, key)
	if !ok {
		return nil
	}
	switch current := existing.(type) {
	case int:
		_ = current
		if _, err := strconv.Atoi(strings.TrimSpace(value)); err != nil {
			return fmt.Errorf("%s wants a whole number, got %q", key, value)
		}
	case float64:
		if _, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err != nil {
			return fmt.Errorf("%s wants a number, got %q", key, value)
		}
	case bool:
		if _, err := strconv.ParseBool(strings.TrimSpace(value)); err != nil {
			return fmt.Errorf("%s wants true or false, got %q", key, value)
		}
	case []any, []string:
		// Lists arrive as YAML sequences; a single item is honoured by
		// config.StringSlice, so one string is a legitimate value here.
	}
	return nil
}

// lookupConfigPath walks a dotted path into a nested map.
func lookupConfigPath(m map[string]any, path string) (any, bool) {
	parts := strings.Split(path, ".")
	var cur any = m
	for _, p := range parts {
		node, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = node[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// redacted keeps the shape of a stored credential -- how many characters, so a user
// can tell "empty" from "set and hidden" -- without printing it into a terminal that
// may be recorded, mirrored, or pasted into an issue.
func redacted(value string) string {
	if value == "" {
		return "(empty)"
	}
	return fmt.Sprintf("(set, %d characters)", len(value))
}
