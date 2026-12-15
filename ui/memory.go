package ui

// The human-facing memory commands (§7.7 steps 7-8): /remember, /memory, /memory
// consolidate. Both front ends reach the same helpers so the words a terminal user reads
// and the words a window user reads cannot drift apart, and so the one thing that must
// not drift - what a write actually did - comes from memory's own result rather than from
// a string this package invented.
//
// Why the write is reported at all, rather than just done: LessonWrite.Message is where
// dedupe, shortening and cap eviction are announced. §9.4's "count, don't drop" rule is
// only honest if the count reaches a person, and a bare "saved" is oh-my-pi's "Lesson
// saved to learned.md." printed over the top of the bullets the cap just spliced out
// (§9.2 item 1). So nothing here paraphrases that message; both front ends print it whole.

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/memory"
)

// nextSessionLine is the consequence of §7.1 constraint 2 stated where the write happens.
// The memory block was rendered into the system prompt when the session opened, and that
// prompt is the cache prefix for every request in the conversation: editing it mid-run
// would invalidate the prefix to no purpose, and mini's availability contract for memory,
// skills and instruction files is one load per session. So the lesson is durable
// immediately and visible to the model from the next session - and a human who typed
// /remember and then saw this conversation behave identically would otherwise conclude the
// command had done nothing.
const nextSessionLine = "learned.md is on disk now; it reaches the model from the next session, not this one."

// errNoMemoryRoot is the answer when the loop has no project memory at all. It should be
// unreachable for a session host.New assembled - l.Memory is always loaded there - but a
// hand-built Loop has no memory root, and "which file did I just write to?" must not be
// answered with a nil dereference.
var errNoMemoryRoot = errors.New("this session has no project memory to write to")

// errNoGlobalMemory is the same answer for the common margin. A hand-built Loop can
// lack either root; the two messages have to say which one the human asked for.
var errNoGlobalMemory = errors.New("this session has no global memory to write to")

// rememberLesson writes one lesson and returns the sentence to show the human.
//
// context is empty because /remember captures one line of what the human typed. The
// _(context: ...)_ half is for writes that have a separate reason to carry, and those come
// from the model through bash - there is no remember tool (§7.8, "Writing: no new tool"),
// so a two-argument form here would be a field with no producer.
func rememberLesson(l *agent.Loop, text string, global bool) (string, error) {
	if l == nil {
		return "", errNoMemoryRoot
	}
	m := l.Memory
	if global {
		m = l.GlobalMemory
	}
	if m == nil || m.Root() == "" {
		if global {
			return "", errNoGlobalMemory
		}
		return "", errNoMemoryRoot
	}
	w, err := m.Remember(text, "")
	if err != nil {
		return "", err
	}
	return w.Message() + "\n" + nextSessionLine, nil
}

// memoryFile is one of the two memory documents, as the /memory report and the window's
// pane both want to say it.
type memoryFile struct {
	Path, What string
	// Size is the file's length in bytes, or -1 when it has not been written yet.
	Size int64
}

// memoryFiles describes the two documents of an already-loaded Memory: where each is,
// what deleting it would cost, and how big it is right now.
//
// Callers Load fresh rather than passing the loop's Memory. l.Memory is the session-start
// snapshot, and the question a human asks this command is "what is in the file" - the
// model can edit both documents with bash at any point in a session, and a report showing
// the session-start counts would describe a state the files may have left.
func memoryFiles(m *memory.Memory) []memoryFile {
	if m == nil {
		return nil
	}
	what := map[string]string{
		memory.LearnedFile: "yours and the model's, newest first, never regenerated",
		memory.SummaryFile: "generated and disposable; `/memory consolidate` rewrites it",
	}
	return []memoryFile{
		{Path: m.LearnedPath(), What: what[memory.LearnedFile], Size: sizeOf(m.LearnedPath())},
		{Path: m.SummaryPath(), What: what[memory.SummaryFile], Size: sizeOf(m.SummaryPath())},
	}
}

// sizeOf is one stat, with "not written yet" as -1 rather than an error: a project whose
// memory has not been used yet is the normal case, not a failure (§7.8's soft-failure
// rule is the memory package's, and this front end reports the same way).
func sizeOf(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return fi.Size()
}

// memoryReport is the /memory text for both front ends: where the files are, what each is,
// and how to delete exactly one lesson.
//
// The edit line is the reason the command exists. §7.8 names `/memory` in an editor as
// mini's whole answer to oh-my-pi having no per-entry forget (§9.2: the user's only lever
// there is a command that rm's the entire root), so a report that named neither the file
// nor a way to open it would answer the question nobody asked.
func memoryReport(root, label string) (string, error) {
	if root == "" {
		return "", errNoMemoryRoot
	}
	m := memory.Load(root)
	files := memoryFiles(m)
	var b strings.Builder
	fmt.Fprintf(&b, "%s root: %s\n", label, root)
	for _, f := range files {
		fmt.Fprintf(&b, "  %s - %s\n", f.Path, f.What)
		if f.Size < 0 {
			fmt.Fprintf(&b, "      not written yet\n")
		} else {
			fmt.Fprintf(&b, "      %d bytes\n", f.Size)
		}
	}
	// Counted from the fresh load, and worded for what it is: this is the file as it stands
	// on disk, *not* what the running conversation was shown, which is the loop's own
	// snapshot and can be several lessons behind. Those two numbers differ by design (the
	// prompt is the cache prefix), so a report that conflated them would make /remember look
	// like it had not taken effect. The cap is printed alongside because a human deciding
	// what to delete needs to know 100 is a wall and not a coincidence (§9.2 item 1).
	if lessons := len(m.Lessons()); lessons > 0 {
		fmt.Fprintf(&b, "%d lessons in %s right now; the cap is %d.\n", lessons, memory.LearnedFile, memory.MaxLessons)
	}
	// Both files are plain markdown bullets with no id, no timestamp and no frontmatter,
	// which is what makes a hand edit safe. memory/write.go refuses to add those fields at
	// the top of that file, for exactly this reason.
	fmt.Fprintf(&b, "\nTo forget one lesson, open %s in any editor and delete its line:\n  %s %s\n",
		memory.LearnedFile, editorCommand(), m.LearnedPath())
	fmt.Fprintf(&b, "mini does not open the editor from here; the note on editorCommand says why.")
	for _, w := range m.Warnings() {
		fmt.Fprintf(&b, "\nwarning: %s", w)
	}
	return b.String(), nil
}

// editorCommand is the editor mini would use if it launched one: $VISUAL, then $EDITOR,
// then vi. That is qwen's precedence, quoted by §7.8, and it is resolved here rather than
// printed as "your $EDITOR" because the human should see the program that will run.
//
// It is a *string to run*, and that is the deliberate half of the editor decision. §7.8's
// "costs about ten lines" was written for a terminal program that owns its own stdin.
// mini's --print front end reads stdin on one long-lived goroutine (print.go's
// startReader), so a child inheriting fd 0 would race it for every keystroke and the
// harness would wake up holding lines the editor meant for itself. There is no job
// control in this process to hand the terminal over: env/local.go runs commands with
// interp.Interactive(false) and stdin on /dev/null, so mini has never put an interactive
// program on this tty, and doing it properly is a terminal job-control change rather than
// ten lines. The property §7.8 actually wants - delete one remembered line without
// deleting the file - holds anyway, because the file is markdown and the path is printed.
func editorCommand() string {
	for _, key := range []string{"VISUAL", "EDITOR"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return "vi"
}

// revealFile is revealOn for the platform this process is actually running on.
func revealFile(path string) error { return revealOn(runtime.GOOS, path) }

// revealOn is the desktop's own "open this file": the OS handler, in a detached child.
//
// The window takes this instead of $EDITOR because a desktop process has no terminal to
// put an editor in. Spawning vim from a Fyne app starts a process attached to nothing a
// human can see, which is a worse failure than printing a path.
//
// The parameter is the GOOS string rather than runtime.GOOS so the platform choice is
// testable from one build, and so a test can ask what would happen on a system this one
// is not.
func revealOn(goos, path string) error {
	name, args, ok := revealArgs(goos, path)
	if !ok {
		return fmt.Errorf("%s has no desktop open command mini knows; copy the path instead", goos)
	}
	cmd := exec.Command(name, args...)
	// Start, not Run: the caller is a menu callback on the canvas thread, and a handler
	// that stays alive while the human edits - which is the entire point - would hold it.
	// Start returns as soon as the child exists, and the goroutine below only reaps it so
	// the desktop does not accumulate zombies.
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%s could not be started for %s: %w", name, path, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// revealArgs is the platform half of revealOn, with no process and no filesystem in it.
//
// darwin and linux are covered because mini runs a desktop on both. The BSDs are included
// because they use the same xdg-open and cost nothing. Anything else reports not-known and
// the caller says so. Windows is left out on purpose rather than by omission:
// `explorer` exits non-zero even when it worked, so any status check there is a guess, and
// a wrong guess reads as "the file did not open" about a file that did.
func revealArgs(goos, path string) (name string, args []string, ok bool) {
	switch goos {
	case "darwin":
		return "open", []string{path}, true
	case "linux", "freebsd", "openbsd":
		return "xdg-open", []string{path}, true
	}
	return "", nil, false
}

// The window's half. Everything here is a menu callback, so the rule the rest of the
// shell follows applies: no blocking work on the canvas thread, and the result posted
// back before it touches a widget.

// memoryItems is Session ▸ Memory: the three things a human can do with this project's
// remembered context, and a header line saying how much of it the session is carrying.
//
// There is no per-entry forget command here, and that is the design rather than a gap
// (§7.8, "fix the hole rather than copy it"). A delete-by-text command would need an
// address for a lesson, and an address is either an id in the file - which is the state
// only memory/ could reconstruct, and which memory/write.go refuses at the top of that
// file precisely so a hand edit stays legal - or a line number, which changes under the
// model's own edits between the time you looked and the time you asked. So the window
// gets an editor-shaped answer: name the file, copy the path, and delete the line.
func (sh *shell) memoryItems() []*fyne.MenuItem {
	// Three states, three answers, because the menu is the only place a human learns which
	// one they are in. Collapsing "a conversation is open and has no memory" into "no
	// session is open" sends them looking for a tab that is already there, which is the same
	// mistake skillItems records in its own comment.
	g := sh.selected()
	switch {
	case g == nil || g.loop == nil:
		if len(sh.sessions) > 0 {
			return []*fyne.MenuItem{
				disabledItem("No session is showing"),
				disabledItem("The tab in front is not a conversation."),
			}
		}
		return []*fyne.MenuItem{disabledItem("No session is open")}
	case g.loop.Memory == nil || g.loop.Memory.Root() == "":
		return []*fyne.MenuItem{
			disabledItem("This session has no project memory"),
			disabledItem("It is keyed to the project, and this one resolved to none."),
		}
	}
	// Counted from the loop's own Memory, which is what this session's prompt was built
	// from - deliberately not a fresh load, because the question this line answers is
	// "what is the model reading", and that is the session-start snapshot.
	lessons := len(g.loop.Memory.Lessons())
	return []*fyne.MenuItem{
		disabledItem(fmt.Sprintf("%d lessons in this session's prompt (cap %d)", lessons, memory.MaxLessons)),
		fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem("Remember something\u2026", func() { sh.rememberPane(false) }),
		fyne.NewMenuItem("Memory files\u2026", func() { sh.memoryPane(false) }),
		fyne.NewMenuItem("Consolidate the summary now", func() { sh.consolidateMemory(false) }),
		fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem("Remember something in every project\u2026", func() { sh.rememberPane(true) }),
		fyne.NewMenuItem("Common margin files\u2026", func() { sh.memoryPane(true) }),
		fyne.NewMenuItem("Consolidate the common margin now", func() { sh.consolidateMemory(true) }),
	}
}

// memoryRoot is the selected session's memory directory, or "" when there is nothing to
// offer. Both the menu and the panes ask it, so the three doors cannot disagree about
// whether this session has a memory at all.
func (sh *shell) memoryRoot(global bool) string {
	g := sh.selected()
	if g == nil || g.loop == nil {
		return ""
	}
	m := g.loop.Memory
	if global {
		m = g.loop.GlobalMemory
	}
	if m == nil {
		return ""
	}
	return m.Root()
}

// rememberPane is Session ▸ Memory ▸ Remember something…, the window's capture door.
//
// A pane like setGoalPane rather than a dialog, for the reason given there: the human
// needs a Cancel that is not "press escape and hope". One line rather than a paragraph
// because the storage format is one bullet - neutralise drops control characters, so a
// multi-line box would silently join its lines and the entry has to look like what it
// becomes.
func (sh *shell) rememberPane(global bool) {
	g := sh.selected()
	if g == nil || g.loop == nil {
		if g != nil {
			g.v.noteLocal("no session is showing, so there is nothing to remember")
		}
		return
	}
	if sh.memoryRoot(global) == "" {
		if global {
			g.v.noteLocal(errNoGlobalMemory.Error())
		} else {
			g.v.noteLocal(errNoMemoryRoot.Error())
		}
		return
	}
	if open := sh.pane(rememberKind); open != nil {
		sh.raisePane(open)
		return
	}
	sh.showPane(newPane(rememberKind, sh.rememberForm(g, global)))
}

// rememberForm is the one-field capture form.
func (sh *shell) rememberForm(g *GUI, global bool) fyne.CanvasObject {
	entry := widget.NewEntry()
	place := "one line: what should the next session know about this project?"
	margin := "this project"
	if global {
		place = "one line: what should the next session know in every project?"
		margin = "the common margin"
	}
	entry.SetPlaceHolder(place)
	commit := func(text string) { go sh.applyRemember(g, text, global) }
	set := func() { commit(entry.Text) }
	entry.OnSubmitted = func(string) { set() }
	buttons := container.NewHBox(
		widget.NewButtonWithIcon("Remember", theme.ConfirmIcon(), set),
		widget.NewButtonWithIcon("Cancel", theme.CancelIcon(), sh.closePicker),
	)
	return container.NewBorder(nil, buttons, nil, nil, container.NewVBox(
		widget.NewLabel("Appended to learned.md in "+margin+" as one bullet, newest first. Nothing in this "+
			"conversation changes: the current prompt already went out with the old memory in it."),
		entry))
}

// applyRemember writes the lesson off the canvas thread and reports what memory said,
// verbatim. The message is the whole point of the reply: it is where a dedupe, a
// shortening or a cap eviction is announced (§9.4), and a pane that answered "saved"
// would hide exactly the case the human needs to see.
func (sh *shell) applyRemember(g *GUI, text string, global bool) {
	msg, err := rememberLesson(g.loop, text, global)
	sh.post(func() {
		sh.restoreFocus()
		if err != nil {
			g.v.noteLocal("could not remember that: " + err.Error())
			return
		}
		sh.closePicker()
		g.v.noteLocal(msg)
		// No menu refresh here, deliberately. The submenu's header counts the lessons
		// *this session's prompt was built from*, and Remember does not touch the loaded
		// Memory - the write lands in the file, for the next session. So the number cannot
		// change as a result of this call, and a refresh that rebuilt the menu to print the
		// same words was indistinguishable from one that had found something new.
	})
}

// memoryPane is Session ▸ Memory ▸ Memory files…, the affordance §7.8's editor is in a
// desktop: the two paths, their sizes, and a Copy and an Open on each.
//
// The copy is not decoration. A Fyne label's text is not selectable here, and a path a
// human has to retype is a path they will not use, so the button puts it on the clipboard
// and says so in the transcript - which is also what makes the press observable, since
// Fyne's test clipboard discards what it is given.
func (sh *shell) memoryPane(global bool) {
	g := sh.selected()
	if g == nil || g.loop == nil {
		if g != nil {
			g.v.noteLocal("no session is showing, so there are no memory files")
		}
		return
	}
	root := sh.memoryRoot(global)
	if root == "" {
		if global {
			g.v.noteLocal(errNoGlobalMemory.Error())
		} else {
			g.v.noteLocal(errNoMemoryRoot.Error())
		}
		return
	}
	if open := sh.pane(memoryKind); open != nil {
		sh.raisePane(open)
		return
	}
	sh.showPane(newPane(memoryKind, sh.memoryForm(g, memoryFiles(memory.Load(root)))))
}

// memoryForm renders the two files as rows.
func (sh *shell) memoryForm(g *GUI, files []memoryFile) fyne.CanvasObject {
	rows := container.NewVBox(widget.NewLabel("Both files are plain markdown. Deleting one line in " +
		"learned.md forgets one lesson and nothing else; there is no format here that only mini can read."))
	for _, f := range files {
		file := f
		size := "not written yet"
		if file.Size >= 0 {
			size = fmt.Sprintf("%d bytes", file.Size)
		}
		head := container.NewBorder(nil, nil, nil, container.NewHBox(
			widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() { sh.copyMemoryPath(g, file.Path) }),
			widget.NewButtonWithIcon("Open", theme.FolderOpenIcon(), func() { sh.openMemoryFile(g, file.Path) }),
		), widget.NewLabel(fmt.Sprintf("%s  (%s) - %s", filepath.Base(file.Path), size, file.What)))
		path := widget.NewLabel("    " + file.Path)
		rows.Add(container.NewVBox(head, path))
	}
	return container.NewBorder(nil,
		container.NewHBox(widget.NewButtonWithIcon("Close", theme.CancelIcon(), sh.closePicker)),
		nil, nil, rows)
}

func (sh *shell) copyMemoryPath(g *GUI, path string) {
	sh.app.Clipboard().SetContent(path)
	g.v.noteLocal("copied to the clipboard: " + path)
}

// openMemoryFile hands one file to the desktop's default handler.
func (sh *shell) openMemoryFile(g *GUI, path string) {
	reveal := sh.reveal
	if reveal == nil {
		reveal = revealFile
	}
	if err := reveal(path); err != nil {
		// The path is the fallback, not an apology: if the platform has no handler, the
		// human still has the file named and can open it wherever they like.
		g.v.noteLocal(err.Error() + "\n" + path)
		return
	}
	g.v.noteLocal("opened " + path + " in the desktop's default application. mini does not watch the file: the edit lands for the next session.")
}

// consolidateMemory runs §7.8's consolidation on the loop and reports the outcome where
// the window reports everything else.
//
// Off the canvas, and it says so first: the child session is a model run, which takes
// tens of seconds, and a window that gives no sign of work during that has taught the
// human to press the item twice. Pressing it twice is also the reason this does not
// protect itself with a flag - the spawn refuses a second child of the same name while
// the first is working (host.nameAvailable), so the second press gets that refusal as a
// note instead of a second consolidator.
func (sh *shell) consolidateMemory(global bool) {
	g := sh.selected()
	if g == nil || g.loop == nil {
		if g != nil {
			g.v.noteLocal("no session is showing, so there is nothing to consolidate")
		}
		return
	}
	g.v.noteLocal("consolidating: a subagent is reading both memory files and rewriting " + memory.SummaryFile + ". This takes a model run.")
	go sh.applyConsolidate(g, global)
}

func (sh *shell) applyConsolidate(g *GUI, global bool) {
	var msg string
	var err error
	if global {
		msg, err = g.loop.ConsolidateGlobalMemory(context.Background())
	} else {
		msg, err = g.loop.ConsolidateMemory(context.Background())
	}
	sh.post(func() {
		if err != nil {
			g.v.noteLocal("consolidation wrote nothing: " + err.Error())
			return
		}
		g.v.noteLocal(msg)
	})
}
