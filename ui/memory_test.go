package ui

// §7.7 step 7 from the human's side. Two claims hold this feature up, and both are about
// what a person *reads* after a write rather than about what landed on disk:
//
//   - The reply is LessonWrite.Message(), whole. §9.4's "count, don't drop" is a rule about
//     reporting; oh-my-pi replies "Lesson saved to learned.md." on the same turn it splices
//     the oldest bullets out (§9.2 item 1), so a front end that printed "saved" would be
//     reproducing the defect even with correct files. The cap test below is the one that
//     would go red, and it is the reason this file exists.
//   - Every write says it takes effect next session. The prompt is the cache prefix and is
//     not edited mid-conversation, so without that line the observable behaviour of a
//     successful /remember is "nothing happened".

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"uuid"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/job"
	"github.com/VictorLowther/mini/memory"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
)

// memoryLoop is a loop whose session has a project memory rooted at a temp dir holding the
// given learned.md and summary.md contents ("" writes neither file).
func memoryLoop(t *testing.T, learned, summary string) (*agent.Loop, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "memory")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if learned != "" {
		if err := os.WriteFile(filepath.Join(root, memory.LearnedFile), []byte(learned), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if summary != "" {
		if err := os.WriteFile(filepath.Join(root, memory.SummaryFile), []byte(summary), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := &agent.Loop{Cfg: newConfig("confirm"), Model: &model.Deterministic{}, Env: &env.Local{}}
	l.Memory = memory.Load(root)
	return l, root
}

func learnedOnDisk(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, memory.LearnedFile))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSlashRememberWritesAndSaysWhatItDid drives the real headless command line.
func TestSlashRememberWritesAndSaysWhatItDid(t *testing.T) {
	l, root := memoryLoop(t, "- the existing lesson\n", "")
	var out bytes.Buffer
	text, reprompt := slash(context.Background(), l.Cfg, l, "/remember run make vet before make build", &out, nil)
	if !reprompt || text != "" {
		t.Errorf("remember answered the prompt: text=%q reprompt=%v", text, reprompt)
	}
	got := out.String()
	// The stored line, quoted back: Message opens with "remembered: " and the content.
	for _, want := range []string{"remembered: run make vet before make build", nextSessionLine} {
		if !strings.Contains(got, want) {
			t.Errorf("the reply omits %q:\n%s", want, got)
		}
	}
	if onDisk := learnedOnDisk(t, root); !strings.Contains(onDisk, "- run make vet before make build") {
		t.Errorf("learned.md = %q, want the new bullet", onDisk)
	}
	// Newest first, and the human's earlier line still there: /remember must not reorder or
	// rewrite anything but the lesson lines.
	if onDisk := learnedOnDisk(t, root); strings.Index(onDisk, "run make vet") > strings.Index(onDisk, "the existing lesson") {
		t.Errorf("the new lesson did not land above the old one:\n%s", onDisk)
	}
}

// TestSlashRememberAnnouncesACapEviction is the §9.4 test.
//
// The production change that turns it red is printing "saved" instead of Message(), which is
// the whole difference between mini and the port it is based on: at the cap the oldest
// lesson is gone, and the number is the only thing that says a memory existed.
func TestSlashRememberAnnouncesACapEviction(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= memory.MaxLessons; i++ {
		fmt.Fprintf(&b, "- lesson %d\n", i)
	}
	l, root := memoryLoop(t, b.String(), "")
	var out bytes.Buffer
	slash(context.Background(), l.Cfg, l, "/remember the one that fills the file", &out, nil)

	got := out.String()
	// Derived, not pasted: a newest-first file of exactly MaxLessons lines, plus one, evicts
	// the bottom-most single bullet, which is lesson 100 - so the count is 1 and the verb is
	// singular.
	for _, want := range []string{"evicted", "1 was", fmt.Sprintf("%d-lesson cap", memory.MaxLessons), "lesson 100"} {
		if !strings.Contains(got, want) {
			t.Errorf("the reply hides the cap eviction (missing %q):\n%s", want, got)
		}
	}
	if strings.Contains(got, "lesson 99") {
		t.Error("more than one lesson was evicted and reported")
	}
	if n := bullets(learnedOnDisk(t, root)); n > memory.MaxLessons {
		t.Errorf("the file holds %d bullets, over the cap it just reported", n)
	}
}

// TestSlashRememberRefusesALineThatScrubsToNothing: the text was all delimiters, so nothing
// was stored, and the reply has to say that rather than imply a capture.
func TestSlashRememberRefusesALineThatScrubsToNothing(t *testing.T) {
	l, root := memoryLoop(t, "", "")
	var out bytes.Buffer
	slash(context.Background(), l.Cfg, l, "/remember <<<>><>", &out, nil)
	if !strings.Contains(out.String(), "could not remember that") {
		t.Errorf("output = %q, want the refusal to be visible", out.String())
	}
	if got := learnedOnDisk(t, root); got != "" {
		t.Errorf("a rejected remember wrote %q", got)
	}
}

// TestSlashRememberWithoutAMemoryRoot is the hand-built-Loop case: a clear line, not a panic.
func TestSlashRememberWithoutAMemoryRoot(t *testing.T) {
	var out bytes.Buffer
	slash(context.Background(), newConfig("confirm"), &agent.Loop{Cfg: newConfig("confirm")}, "/remember anything", &out, nil)
	if !strings.Contains(out.String(), errNoMemoryRoot.Error()) {
		t.Errorf("output = %q", out.String())
	}
}

// TestSlashMemoryListsBothFilesAndARouteToThem is /memory with no subcommand.
//
// The sizes are checked as derived from the fixtures rather than read back out of a run, and
// the editor line is the point of the command: §7.8's answer to omp having no per-entry
// forget is that a human edits the file, so a report that never named a way to open it would
// describe the design instead of offering it.
func TestSlashMemoryListsBothFilesAndARouteToThem(t *testing.T) {
	l, root := memoryLoop(t, "- one\n- two\n", "a summary\n")
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "ed")
	var out bytes.Buffer
	slash(context.Background(), l.Cfg, l, "/memory", &out, nil)

	got := out.String()
	for _, want := range []string{
		root,
		filepath.Join(root, memory.LearnedFile),
		filepath.Join(root, memory.SummaryFile),
		// "- one\n- two\n" is 12 bytes; "a summary\n" is 10. Counted, not captured.
		fmt.Sprintf("%d bytes", len("- one\n- two\n")),
		fmt.Sprintf("%d bytes", len("a summary\n")),
		"ed " + filepath.Join(root, memory.LearnedFile),
		"2 lessons",
		fmt.Sprintf("cap is %d", memory.MaxLessons),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("/memory omits %q:\n%s", want, got)
		}
	}
}

// bullets counts what the memory package counts: any line starting with "- " (§9.2 item 1).
func bullets(text string) int {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "- ") {
			n++
		}
	}
	return n
}

// TestSlashMemoryHasNoClearCommand pins an absence, which needs saying because the absence
// is the design. §7.8: omp's only forget lever is one that rm's the whole project memory
// root, and mini's answer is to not offer that as a keystroke. A future contributor adding
// `/memory clear` for symmetry should have to delete this test on purpose.
func TestSlashMemoryHasNoClearCommand(t *testing.T) {
	l, root := memoryLoop(t, "- keep me\n", "")
	var out bytes.Buffer
	slash(context.Background(), l.Cfg, l, "/memory clear", &out, nil)
	got := out.String()
	if !strings.Contains(got, "not a command") || !strings.Contains(got, memory.LearnedFile) {
		t.Errorf("output = %q, want a refusal that points at the file to edit", got)
	}
	if !strings.Contains(learnedOnDisk(t, root), "keep me") {
		t.Errorf("/memory clear destroyed the corpus: %q", learnedOnDisk(t, root))
	}
}

// TestSlashMemoryWithoutAMemoryRoot: same as above, no panic and a real answer.
func TestSlashMemoryWithoutAMemoryRoot(t *testing.T) {
	var out bytes.Buffer
	slash(context.Background(), newConfig("confirm"), &agent.Loop{Cfg: newConfig("confirm")}, "/memory", &out, nil)
	if !strings.Contains(out.String(), errNoMemoryRoot.Error()) {
		t.Errorf("output = %q", out.String())
	}
}

// TestEditorCommandPrecedence pins qwen's order as §7.8 quotes it: VISUAL, then EDITOR,
// then vi. It is the only part of the editor decision a headless test can observe, so the
// precedence has to be observable somewhere.
func TestEditorCommandPrecedence(t *testing.T) {
	t.Setenv("VISUAL", "code -w")
	t.Setenv("EDITOR", "nano")
	if got := editorCommand(); got != "code -w" {
		t.Errorf("VISUAL should win, got %q", got)
	}
	t.Setenv("VISUAL", "   ")
	if got := editorCommand(); got != "nano" {
		t.Errorf("a blank VISUAL should fall through to EDITOR, got %q", got)
	}
	t.Setenv("EDITOR", "")
	if got := editorCommand(); got != "vi" {
		t.Errorf("with neither set the answer is vi, got %q", got)
	}
}

// TestRevealArgsIsPerPlatform checks the desktop half of the editor decision as a table, so
// the answer does not depend on the machine running the test.
//
// Windows is asserted *absent* deliberately: revealArgs's comment says `explorer` exits
// non-zero on success, so shipping it would mean shipping a status check that is a guess. If
// someone adds it without solving that, this is the test that makes them think about it.
func TestRevealArgsIsPerPlatform(t *testing.T) {
	for _, tc := range []struct {
		goos string
		name string
		ok   bool
	}{
		{"darwin", "open", true},
		{"linux", "xdg-open", true},
		{"freebsd", "xdg-open", true},
		{"windows", "", false},
		{"js", "", false},
	} {
		name, args, ok := revealArgs(tc.goos, "/tmp/x/learned.md")
		if ok != tc.ok || name != tc.name {
			t.Errorf("%s: got (%q,%v) want (%q,%v)", tc.goos, name, ok, tc.name, tc.ok)
		}
		if ok && len(args) != 1 || ok && args[0] != "/tmp/x/learned.md" {
			t.Errorf("%s: the path must be the only argument, got %v", tc.goos, args)
		}
	}
}

// TestRevealOnUnsupportedPlatformTellsTheHumanWhatToDo is the fallback that keeps the
// property true on a system with no handler: the answer names copying the path, so the
// human is not left with a dead button.
func TestRevealOnUnsupportedPlatformTellsTheHumanWhatToDo(t *testing.T) {
	err := revealOn("plan9", "/tmp/learned.md")
	if err == nil {
		t.Fatal("an unsupported platform reported success")
	}
	if !strings.Contains(err.Error(), "copy the path") {
		t.Errorf("error = %v, want it to say what to do instead", err)
	}
}

// TestHelpTextListsTheMemoryCommands: a command nobody can discover is a command nobody
// has. helpText is the terminal's only documentation of its own vocabulary.
func TestHelpTextListsTheMemoryCommands(t *testing.T) {
	l, _ := memoryLoop(t, "- x\n", "")
	var out bytes.Buffer
	slash(context.Background(), l.Cfg, l, "/h", &out, nil)
	for _, want := range []string{"/remember", "/memory consolidate"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("/h does not list %q:\n%s", want, out.String())
		}
	}
}

// --- the window ---

// TestMemoryIsOnTheSessionMenu pins placement, not existence, in the shape the goal command
// established: an item built but never appended is a compile error, so the test that matters
// is the one that catches it landing on the wrong menu, and the one that catches it being in
// the menu but missing from the generated shortcut sheet.
func TestMemoryIsOnTheSessionMenu(t *testing.T) {
	l, _ := memoryLoop(t, "- one\n", "")
	p := newGUIForTest(t, l.Cfg, l)
	var session *fyne.Menu
	for _, top := range p.sh.menus().Items {
		if top.Label == "Session" {
			session = top
		}
	}
	if session == nil {
		t.Fatal("no Session menu")
	}
	item := findMenuItem(session.Items, "Memory")
	if item == nil {
		var got []string
		for _, it := range session.Items {
			got = append(got, it.Label)
		}
		t.Fatalf("Session ▸ Memory is missing; the menu holds %v", got)
	}
	if item.ChildMenu == nil || len(item.ChildMenu.Items) == 0 {
		t.Fatal("Session ▸ Memory has no submenu, so it is a dead item")
	}
	for _, label := range []string{"Remember something\u2026", "Memory files\u2026", "Consolidate the summary now"} {
		if findMenuItem(item.ChildMenu.Items, label) == nil {
			t.Errorf("Session ▸ Memory ▸ %s is missing", label)
		}
	}
	// The sheet is generated from these items, so a command that is placed correctly but
	// unreachable from the keyboard still appears there. Both halves are needed.
	if sheet := shortcutsSheet(p.sh.menus()); !strings.Contains(sheet, "Remember something") {
		t.Errorf("Memory ▸ Remember something… is in the menu but not in the shortcut sheet:\n%s", sheet)
	}
}

// TestMemoryMenuNamesTheStateItIsIn is the three-state split. A menu that answers "no
// session is open" while a session sits in front of the human sends them looking for a tab
// that is already there; the skillItems comment records the same mistake being made once
// already. This asserts the two are distinguishable, which is all the split buys.
func TestMemoryMenuNamesTheStateItIsIn(t *testing.T) {
	// A conversation with no project memory resolved: say that.
	l := &agent.Loop{Cfg: newConfig("confirm"), Model: &model.Deterministic{}, Env: &env.Local{}}
	withLoop := newGUIForTest(t, l.Cfg, l)
	items := withLoop.sh.memoryItems()
	if findMenuItem(items, "This session has no project memory") == nil {
		t.Errorf("a session with no memory did not say so: %v", menuLabels(items))
	}
	for _, wrong := range []string{"No session is open", "No session is showing"} {
		if findMenuItem(items, wrong) != nil {
			t.Errorf("the menu claims %q while a session is in front of it", wrong)
		}
	}
	// A window with no conversation at all: say the other thing. Built the way production
	// builds one, because a zero-value shell has no tab strip to ask, and neither the menu
	// builder nor skillItems is ever reached without a window.
	empty := NewWindow(GUIOptions{App: test.NewApp(), Post: newTestQueue(t).add}).sh
	if got := empty.memoryItems(); len(got) == 0 || got[0].Label != "No session is open" {
		t.Errorf("no-session window said %v, want the plain truth", menuLabels(got))
	}
}

func menuLabels(items []*fyne.MenuItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Label)
	}
	return out
}

// TestRememberPaneWritesTheLesson drives the pane the way a human does: open it, type, press
// the button, read what the window says. A pane whose button is wired to nothing passes an
// existence check and fails this one.
func TestRememberPaneWritesTheLesson(t *testing.T) {
	l, root := memoryLoop(t, "- what was already there\n", "")
	p := newGUIForTest(t, l.Cfg, l)
	p.do(func() { p.sh.rememberPane(false) })

	pn := p.sh.pane(rememberKind)
	if pn == nil {
		t.Fatal("no remember pane opened")
	}
	entry := findEntry(t, pn.item.Content)
	if entry == nil {
		t.Fatal("the remember pane has no entry")
	}
	button := findButton(t, pn.item.Content, "Remember")
	if button == nil {
		t.Fatal("the remember pane has no Remember button")
	}
	entry.SetText("the build needs go 1.24")
	p.do(func() { test.Tap(button) })

	// The commit runs off the canvas, like applyGoal's.
	settle()
	if got := learnedOnDisk(t, root); !strings.Contains(got, "- the build needs go 1.24") {
		t.Errorf("learned.md = %q, want the typed lesson", got)
	}
	if got := p.transcript(); !strings.Contains(got, "remembered: the build needs go 1.24") {
		t.Errorf("the transcript never repeated memory's own message:\n%s", got)
	}
	if got := p.transcript(); !strings.Contains(got, "next session") {
		t.Error("the window did not say the lesson takes effect next session")
	}
}

// TestRememberPaneWithoutAMemoryRootSaysSo is the "no session has a memory" path in the
// window: a note, not a pane that cannot possibly commit.
func TestRememberPaneWithoutAMemoryRootSaysSo(t *testing.T) {
	l := &agent.Loop{Cfg: newConfig("confirm"), Model: &model.Deterministic{}, Env: &env.Local{}}
	p := newGUIForTest(t, l.Cfg, l)
	p.do(func() { p.sh.rememberPane(false) })
	if pn := p.sh.pane(rememberKind); pn != nil {
		t.Error("a pane opened for a session with no memory root")
	}
	settle()
	if got := p.transcript(); !strings.Contains(got, errNoMemoryRoot.Error()) {
		t.Errorf("the window opened a dead pane instead of saying why: %q", got)
	}
}

// TestMemoryMenuCountsWhatThisSessionIsReading distinguishes the one number in the submenu
// from the file's size: it comes from the loop's loaded Memory, because the question the line
// answers is what the model was shown, not what is on disk now.
func TestMemoryMenuCountsWhatThisSessionIsReading(t *testing.T) {
	l, _ := memoryLoop(t, "- one\n- two\n- three\n", "")
	p := newGUIForTest(t, l.Cfg, l)
	items := p.sh.memoryItems()
	want := fmt.Sprintf("%d lessons in this session's prompt (cap %d)", 3, memory.MaxLessons)
	if findMenuItem(items, want) == nil {
		var got []string
		for _, it := range items {
			got = append(got, it.Label)
		}
		t.Errorf("the header line is wrong; menu holds %v", got)
	}
	// A lesson added to the file after the session loaded must not move this number, or the
	// line would be describing the disk while claiming to describe the prompt.
	if _, err := memory.Load(l.Memory.Root()).Remember("four", ""); err != nil {
		t.Fatal(err)
	}
	if findMenuItem(p.sh.memoryItems(), want) == nil {
		t.Error("the header started reporting the file instead of the session")
	}
}

// TestMemoryPaneOffersCopyAndOpenOnEachFile is the desktop's answer to the editor command:
// the paths, and a way to use each one. The Copy button has to be findable by its label on
// both rows, because a pane that only handles learned.md leaves the generated half
// unreachable.
func TestMemoryPaneOffersCopyAndOpenOnEachFile(t *testing.T) {
	l, root := memoryLoop(t, "- one\n", "a summary\n")
	p := newGUIForTest(t, l.Cfg, l)
	p.do(func() { p.sh.memoryPane(false) })
	pn := p.sh.pane(memoryKind)
	if pn == nil {
		t.Fatal("no memory pane opened")
	}
	content := pn.item.Content
	text := transcriptText(content)
	for _, want := range []string{
		filepath.Join(root, memory.LearnedFile),
		filepath.Join(root, memory.SummaryFile),
		"never regenerated",
		"consolidate",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the memory pane omits %q:\n%s", want, text)
		}
	}
	if findButton(t, content, "Copy") == nil || findButton(t, content, "Open") == nil {
		t.Error("the memory pane has no Copy/Open affordance")
	}
	// Copying is the observable half of the button: Fyne's test clipboard discards what it
	// is given (see shell.copySelection's comment), so the note is what proves the press was
	// wired to something rather than to nil.
	test.Tap(findButton(t, content, "Copy"))
	settle()
	if got := p.transcript(); !strings.Contains(got, filepath.Join(root, memory.LearnedFile)) {
		t.Errorf("pressing Copy said nothing about what it copied:\n%s", got)
	}
}

// TestRememberFromTheKeyboard drives the real Print front end with canned stdin, which is
// the only thing that proves the command is reachable from a line a human typed rather than
// merely correct when called directly. The production change that turns it red is dispatching
// /remember in slash() but never calling slash() from the prompt loop - a command that exists
// and cannot be invoked, which is the failure the harness in interactive_test.go exists for.
func TestRememberFromTheKeyboard(t *testing.T) {
	c := newConfig("confirm")
	l, h := pair(t, c, []any{"echo hi", submit("done")}, &env.Local{},
		"/remember gofmt is not enough, run make lint\n\n/quit\n", true)
	root := filepath.Join(t.TempDir(), "memory")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	l.Memory = memory.Load(root)

	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	out := h.output()
	if !strings.Contains(out, "remembered: gofmt is not enough, run make lint") {
		t.Errorf("the terminal never reported what it stored:\n%s", out)
	}
	if !strings.Contains(out, "next session") {
		t.Error("the terminal did not say when the lesson takes effect")
	}
	if got := learnedOnDisk(t, root); !strings.Contains(got, "- gofmt is not enough, run make lint") {
		t.Errorf("learned.md = %q", got)
	}
	// The command consumed a line and asked again; it did not answer the confirmation that
	// was on screen. Had it fallen through, the lesson would have been sent to the model as
	// a confirmation rejection and the run would have taken a different turn.
	if kinds(h) != "confirm,new-task" {
		t.Errorf("questions = %s, want /remember to have re-prompted", kinds(h))
	}
}

// TestMemoryFromTheKeyboard is the same reachability check for bare /memory - the form with
// no argument, which is the one that was broken when this was first written.
func TestMemoryFromTheKeyboard(t *testing.T) {
	c := newConfig("confirm")
	l, h := pair(t, c, []any{"echo hi", submit("done")}, &env.Local{}, "/memory\n\n/quit\n", true)
	root := filepath.Join(t.TempDir(), "memory")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, memory.LearnedFile), []byte("- a lesson\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.Memory = memory.Load(root)

	if _, err := l.Run(context.Background(), "T"); err != nil {
		t.Fatal(err)
	}
	out := h.output()
	if !strings.Contains(out, filepath.Join(root, memory.LearnedFile)) {
		t.Errorf("bare /memory did not name the file it is supposed to let you edit:\n%s", out)
	}
	if strings.Contains(out, "a lesson") && !strings.Contains(out, "1 lesson") {
		t.Error("/memory echoed lesson text without counting it")
	}
	if kinds(h) != "confirm,new-task" {
		t.Errorf("questions = %s, want /memory to have re-prompted", kinds(h))
	}
}

// findButtons collects every button with this label, which is the only way to assert that
// the memory pane built one row per file rather than one row plus a decoration.
func findButtons(o fyne.CanvasObject, label string) []*widget.Button {
	var out []*widget.Button
	if b, ok := o.(*widget.Button); ok && b.Text == label {
		out = append(out, b)
	}
	if c, ok := o.(*fyne.Container); ok {
		for _, ch := range c.Objects {
			out = append(out, findButtons(ch, label)...)
		}
	}
	if sc, ok := o.(*container.Scroll); ok {
		out = append(out, findButtons(sc.Content, label)...)
	}
	if v, ok := o.(interface{ CreateRenderer() fyne.WidgetRenderer }); ok {
		for _, ch := range v.CreateRenderer().Objects() {
			out = append(out, findButtons(ch, label)...)
		}
	}
	return out
}

// TestMemoryPaneOpenAsksForThatFile is the reason `reveal` is a seam at all.
//
// Without it the only way to test the Open button is to launch the desktop application on
// the machine running the tests, so the button is the kind of code that never gets a test -
// and the reverse probe confirmed it: replacing the reveal call with nothing left the whole
// suite green, meaning an Open button wired to thin air was passing as done. The seam turns
// an unobservable side effect into an argument.
func TestMemoryPaneOpenAsksForThatFile(t *testing.T) {
	l, root := memoryLoop(t, "- one\n", "a summary\n")
	p := newGUIForTest(t, l.Cfg, l)
	var opened []string
	p.sh.reveal = func(path string) error { opened = append(opened, path); return nil }

	p.do(func() { p.sh.memoryPane(false) })
	content := p.sh.pane(memoryKind).item.Content

	opens := findButtons(content, "Open")
	if len(opens) != 2 {
		t.Fatalf("%d Open buttons, want one per memory file", len(opens))
	}
	p.do(func() { test.Tap(opens[0]) })
	p.do(func() { test.Tap(opens[1]) })
	want := []string{filepath.Join(root, memory.LearnedFile), filepath.Join(root, memory.SummaryFile)}
	if len(opened) != 2 || opened[0] != want[0] || opened[1] != want[1] {
		t.Errorf("Open revealed %v, want %v", opened, want)
	}
}

// TestMemoryPaneOpenReportsAFailureWithThePath is the fallback that keeps the property
// §7.8 cares about true on a platform with no handler: the human still gets the path.
func TestMemoryPaneOpenReportsAFailureWithThePath(t *testing.T) {
	l, root := memoryLoop(t, "- one\n", "")
	p := newGUIForTest(t, l.Cfg, l)
	p.sh.reveal = func(string) error { return fmt.Errorf("no desktop open command") }
	p.do(func() { p.sh.memoryPane(false) })
	content := p.sh.pane(memoryKind).item.Content
	p.do(func() { test.Tap(findButtons(content, "Open")[0]) })
	settle()

	path := filepath.Join(root, memory.LearnedFile)
	got := p.transcript()
	if !strings.Contains(got, "no desktop open command") || !strings.Contains(got, path) {
		t.Errorf("a failed reveal neither said why nor named the file:\n%s", got)
	}
}

// TestMemoryReportSurfacesAnUnreadableFile is §7.8's soft-failure rule reaching a person.
//
// The memory package collects warnings for exactly one reason - memory that silently
// stopped loading is indistinguishable from a project with nothing to remember - and this
// front end is where they become visible. A file that is a directory fails to read without
// being absent, which is the case the package distinguishes.
func TestMemoryReportSurfacesAnUnreadableFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "memory")
	if err := os.MkdirAll(filepath.Join(root, memory.LearnedFile), 0o755); err != nil {
		t.Fatal(err) // a directory where a lesson file belongs
	}
	got, err := memoryReport(root, "memory")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "warning:") {
		t.Errorf("an unreadable learned.md was reported as if it were an empty one:\n%s", got)
	}
}

// --- the window's consolidate door ---

// uiSpawner answers Spawn with a real job that writes a canned report, so the window's
// consolidation path runs against a real registry and the real Loop.ConsolidateMemory.
type uiSpawner struct {
	jm     *job.Manager
	report string
	result job.Result
}

func (f *uiSpawner) Spawn(_ context.Context, req agent.SpawnRequest) (agent.SpawnReply, error) {
	report, res := f.report, f.result
	if res.ExitCode == nil && res.Reason == "" {
		code := 0
		res.ExitCode = &code
	}
	run, err := f.jm.Start(job.Spec{
		Kind: session.KindSubagent, Label: req.Name, Command: "subagent " + req.Name,
		Run: func(_ context.Context, out io.Writer) job.Result {
			fmt.Fprint(out, report)
			return res
		},
	})
	if err != nil {
		return agent.SpawnReply{}, err
	}
	return agent.SpawnReply{JobID: run.ID(), OutputPath: run.OutputPath(), Name: req.Name}, nil
}

func (f *uiSpawner) Send(context.Context, string, string) error {
	return errors.New("uiSpawner.Send: not used here")
}

// consolidateGUI wires a session that can actually consolidate: real store, real job
// registry, real Memory, per the pattern wake_test.go establishes.
func consolidateGUI(t *testing.T, report string) (*guiPane, string) {
	t.Helper()
	l, root := memoryLoop(t, "- a lesson the corpus holds\n", "the summary that was there\n")
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.Create(session.Row{ID: uuid.NewV7(), Workdir: dir, Project: dir, ModelName: "test"})
	if err != nil {
		t.Fatal(err)
	}
	jm := &job.Manager{Session: sess, Local: &env.Local{Timeout: 10 * time.Second},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	l.Jobs = jm
	l.Spawner = &uiSpawner{jm: jm, report: report}
	t.Cleanup(func() { jm.KillAll(); st.Close() })
	return newGUIForTest(t, l.Cfg, l), root
}

// pressConsolidate reaches the command the only way a window user can: through the menu
// item the shell builds. Asserting on `consolidateMemory` being callable would not catch
// the item never being wired to it, which is the failure this test exists for.
func pressConsolidate(t *testing.T, p *guiPane) {
	t.Helper()
	var session2 *fyne.Menu
	for _, top := range p.sh.menus().Items {
		if top.Label == "Session" {
			session2 = top
		}
	}
	if session2 == nil {
		t.Fatal("no Session menu")
	}
	mem := findMenuItem(session2.Items, "Memory")
	if mem == nil || mem.ChildMenu == nil {
		t.Fatal("no Session ▸ Memory submenu")
	}
	item := findMenuItem(mem.ChildMenu.Items, "Consolidate the summary now")
	if item == nil {
		t.Fatal("Session ▸ Memory ▸ Consolidate the summary now is missing")
	}
	if item.Action == nil {
		t.Fatal("the consolidate item has no action")
	}
	p.do(func() { item.Action() })
}

// waitForNote reads the transcript until a line appears, or fails.
func waitForNote(t *testing.T, p *guiPane, want string) string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		got := p.transcript() // drains the post queue, which is what delivers the note
		if strings.Contains(got, want) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q in the transcript after 20s:\n%s", want, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestWindowConsolidateAdoptsThroughTheWriter is the desktop half of the consolidate claim.
//
// It asserts the file's bytes, because the window's promise is a write: the new summary is
// on disk, learned.md is not, and the transcript says it lands next session. Nothing here
// mocked the adoption - Loop.ConsolidateMemory, memory.WriteSummary and job.Manager are the
// production ones.
func TestWindowConsolidateAdoptsThroughTheWriter(t *testing.T) {
	p, root := consolidateGUI(t, "the summary as consolidated\n")
	pressConsolidate(t, p)
	// "rewritten", not "written": the fixture has a previous summary, which is the
	// branch adoptedVerb picks, and the verb is the only thing in the note saying
	// what happened to the document that was already there.
	waitForNote(t, p, memory.SummaryFile+" rewritten")

	b, err := os.ReadFile(filepath.Join(root, memory.SummaryFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "the summary as consolidated") {
		t.Errorf("summary.md = %q, want the adopted report", b)
	}
	if got := learnedOnDisk(t, root); !strings.Contains(got, "a lesson the corpus holds") {
		t.Errorf("learned.md was disturbed by a consolidation: %q", got)
	}
}

// TestWindowConsolidateReportsNothingHappening is §9.4's rule at the desktop door: a pass
// that produced nothing must be reported as producing nothing, and the old summary must
// survive. This is the test the first probe round did NOT run - its anchor matched an
// earlier, different line, so it reported the remember path as covering this one.
func TestWindowConsolidateReportsNothingHappening(t *testing.T) {
	p, root := consolidateGUI(t, "")
	pressConsolidate(t, p)
	waitForNote(t, p, "consolidation wrote nothing")

	b, err := os.ReadFile(filepath.Join(root, memory.SummaryFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "the summary that was there") {
		t.Errorf("an empty pass changed summary.md: %q", b)
	}
}

// The common margin is a different file and a different sentence in the report.
// A scope flag that silently wrote the project's learned.md would be worse than no
// flag: the lesson would look captured and would never reach another checkout.
func TestScopedMemoryCommandsAddressTheCommonMargin(t *testing.T) {
	state := t.TempDir()
	globalRoot := memory.GlobalRoot(state)
	if err := os.MkdirAll(globalRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	l, projectRoot := memoryLoop(t, "- a project fact\n", "")
	l.GlobalMemory = memory.LoadGlobal(state)

	msg := rememberLine(l, "global the human prefers plain prose")
	if strings.Contains(msg, "could not remember") {
		t.Fatalf("global remember failed: %s", msg)
	}
	if got := learnedOnDisk(t, globalRoot); !strings.Contains(got, "plain prose") {
		t.Errorf("the lesson missed the common margin: %q", got)
	}
	if got := learnedOnDisk(t, projectRoot); strings.Contains(got, "plain prose") {
		t.Errorf("a global lesson landed in the project margin: %q", got)
	}

	var out bytes.Buffer
	report := memoryLine(context.Background(), l, "global", &out)
	if !strings.Contains(report, "global memory root: "+globalRoot) {
		t.Errorf("the global report named the wrong root:\n%s", report)
	}
	if got := rememberLine(l, "global"); !strings.Contains(got, "usage: /remember global") {
		t.Errorf("missing text did not say which margin it wanted: %q", got)
	}
}
