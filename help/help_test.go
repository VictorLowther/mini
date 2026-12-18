package help

import (
	"runtime"
	"strings"
	"testing"
)

func TestEveryTopicIsComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, tpc := range written {
		if tpc.Name == "" || strings.TrimSpace(tpc.Name) != tpc.Name {
			t.Errorf("topic name %q is not usable on a command line", tpc.Name)
		}
		if seen[tpc.Name] {
			t.Errorf("duplicate topic %q", tpc.Name)
		}
		seen[tpc.Name] = true
		if tpc.Summary == "" || len(tpc.Summary) > 90 {
			t.Errorf("%s: summary should be one short index line, got %q", tpc.Name, tpc.Summary)
		}
		if len(tpc.Body) < 200 {
			t.Errorf("%s: body is %d bytes, which is a stub, not help", tpc.Name, len(tpc.Body))
		}
		if !strings.Contains(tpc.Body, "\n") {
			t.Errorf("%s: body is one line", tpc.Name)
		}
	}
}

// TestNewlineHelpNamesOnlyThePlatformChord: Fyne's shortcut modifier is ⌘ on
// macOS and Ctrl elsewhere. Naming both tells a reader to try a chord the window
// will never accept, so the written help must follow the platform.
func TestNewlineHelpNamesOnlyThePlatformChord(t *testing.T) {
	body, ok := Lookup(written, "gui")
	if !ok {
		t.Fatal("the gui topic is missing")
	}
	line := ""
	for _, l := range strings.Split(body.Body, "\n") {
		if strings.Contains(l, "enter adds a newline") {
			line = l
			break
		}
	}
	if line == "" {
		t.Fatal("the gui topic does not name the newline chord")
	}
	want := ShortcutModifier()
	if runtime.GOOS == "darwin" && want != "⌘" {
		t.Errorf("shortcut modifier on macOS = %q, want ⌘", want)
	}
	if runtime.GOOS != "darwin" && want != "Ctrl" {
		t.Errorf("shortcut modifier off macOS = %q, want Ctrl", want)
	}
	if !strings.Contains(line, want+"+enter") {
		t.Errorf("newline help = %q, want the platform chord %q", line, want)
	}
	other := "Ctrl"
	if want == "Ctrl" {
		other = "⌘"
	}
	if strings.Contains(line, other+"+enter") || strings.Contains(line, other+"/"+want) {
		t.Errorf("newline help = %q, which also advertises a chord this platform does not accept", line)
	}
}

// TestIndexListsEveryTopic is the anti-drift rule for the overview: a topic that
// exists but is not listed is documentation nobody can find, and the way that
// happens is always someone adding a section and forgetting the index.
func TestIndexListsEveryTopic(t *testing.T) {
	got := Index(written, "mini [flags]")
	for _, tpc := range written {
		if !strings.Contains(got, tpc.Name) || !strings.Contains(got, tpc.Summary) {
			t.Errorf("the index omits %q", tpc.Name)
		}
	}
	if !strings.Contains(got, "mini [flags]") {
		t.Error("the index omits the subcommand block it was given")
	}
}

func TestRenderAndLookup(t *testing.T) {
	if _, err := Render(written, "", "x"); err != nil {
		t.Fatalf("bare help must render the index: %v", err)
	}
	body, err := Render(written, "modes", "x")
	if err != nil || !strings.Contains(body, "Confirmation modes") {
		t.Fatalf("modes: %v %q", err, body[:min(40, len(body))])
	}
	// Forgiving on the things a human types from memory, and only those.
	for _, alias := range []string{"Modes", " modes ", "flags"} {
		if _, ok := Lookup(written, strings.TrimSuffix(alias, "s")); !ok && alias != "flags" {
			t.Errorf("%q did not resolve", alias)
		}
	}
	// An unknown name says what does exist rather than guessing at a prefix.
	_, err = Render(written, "sess", "x")
	if err == nil {
		t.Fatal("a prefix must not silently match 'sessions'")
	}
	if !strings.Contains(err.Error(), "sessions") || !strings.Contains(err.Error(), "no help topic") {
		t.Errorf("unknown topic should list the real ones: %v", err)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
