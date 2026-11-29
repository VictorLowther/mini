package memory

// The write side of §7.8.
//
// §7.8 puts protection at the *render* boundary and not the write boundary, and that is the
// load-bearing decision of this package: the model writes these files with `bash`, so
// nothing about the bytes in them is guaranteed and only the read path can be trusted to
// scrub them. Everything here is still scrubbed before it is written, for the one reason
// §7.8 gives - /remember is the only place mini holds the pen, and a writer that
// deliberately put `<system>` into learned.md would be storing something the reader spends
// three stages undoing. It is not a security boundary and must not be read as one:
// neutralise is not invertible, so a lesson that legitimately compared two spellings of a
// tag is silently narrowed. That loss is why scrubbing is *reported* on the result rather
// than done quietly (§9.4, count don't drop), and why the read path remains the thing that
// keeps the prompt safe - agent/memory_test.go pins that from the other end.
//
// What is deliberately absent: an id, a timestamp, a lease, a revision counter, a
// frontmatter block. §7.8's whole argument for needing no new tool is that /memory in an
// editor is a per-entry delete and that the model can remove a stale line with `bash` like
// any other line - "memory is not a privilege boundary" - and both stop being true the
// moment a line carries state only this package can reconstruct. docs/polya-rewrite.md §11
// records the same refusal for the job ledger for the same reason.
//
// §9.3 records omp losing a lesson to two whole-file reads with no lock between them.
// withRootLock closes that hole here: both writers hold one lock per root from the read
// through the rename, across processes as well as goroutines. The atomic replacement below
// is still for crash safety - a half-written file a human owns is worse than a stale one -
// and is not a substitute for the lock.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// LessonWrite is what one Remember did, in the terms §9.4 insists be spoken rather than
// hidden: omp replies "Lesson saved to learned.md." whether or not the cap just evicted
// something, so a project can lose memories with nothing on screen saying they existed.
// The caller's job is to print Message().
type LessonWrite struct {
	// Path is the file written, so a reply can name it.
	Path string
	// Lesson is the entry as stored. Reading the file back yields exactly this, which is
	// why the result carries the scrubbed form and not the argument.
	Lesson Lesson
	// Scrubbed reports that neutralise or redact changed the text on the way in: the only
	// notice a user gets that what was typed is not quite what was stored.
	Scrubbed bool
	// Cut reports the per-entry bound fired (§9.2 item 2), which the stored line already
	// carries as Marker. Distinct from Scrubbed so a reply can say "shortened" rather than
	// the vaguer "scrubbed".
	Cut bool
	// Moved reports an identical bullet already existed and was moved to the top rather
	// than duplicated (§9.2 item 3: dedupe is exact-string, and two identical lines spend
	// two slots at the cap).
	Moved bool
	// Evicted holds the bullets the cap removed, oldest first. §9.2 item 1 splices these
	// out in silence; here they come back as data, so a reply can say what a cap bite cost.
	Evicted []Lesson
	// Count is the bullets in the file now - the number the cap is measured against. Total
	// is the non-blank lines. Both, because a reply that says "100 lessons" about a file of
	// 140 lines is the kind of number that gets a human to delete the wrong thing.
	Count int
	Total int
}

// Message is the sentence for a tool reply or a slash command: what was stored, plus every
// reason the file is not simply one line longer than it was.
func (w *LessonWrite) Message() string {
	if w == nil {
		return ""
	}
	quoted := w.Lesson.Content
	if w.Lesson.Context != "" {
		quoted += " _(context: " + w.Lesson.Context + ")_"
	}
	s := "remembered: " + quoted
	switch {
	case w.Cut:
		s += " (shortened to the per-lesson limit)"
	case w.Scrubbed:
		s += " (delimiters or credential-shaped text were scrubbed from what was written)"
	}
	if w.Moved {
		s += "; an identical lesson was already there and moved to the top instead of being duplicated"
	}
	if len(w.Evicted) > 0 {
		var gone []string
		for _, l := range w.Evicted {
			gone = append(gone, l.render())
		}
		were := "were"
		if len(w.Evicted) == 1 {
			were = "was"
		}
		s += fmt.Sprintf("; the file passed the %d-lesson cap, so the oldest %d %s evicted: %s",
			MaxLessons, len(w.Evicted), were, strings.Join(gone, " | "))
	}
	return s
}

// Remember scrubs one lesson and writes it into learned.md, newest-first, touching nothing
// else in the file.
//
// It is a method on a loaded Memory rather than a bare path so the budget and the paths
// come from the same value that rendered the block, and so "/remember" and the block cannot
// end up pointing at different files. It is a line-level edit, not a regeneration: the only
// lines added or removed are lesson lines. Everything a human put in the file - headings,
// notes, a paragraph explaining a section - keeps its exact position and bytes, which is
// what lets §7.8's per-entry delete in an editor stay true after mini has written.
func (m *Memory) Remember(content, context string) (*LessonWrite, error) {
	if m == nil || m.root == "" {
		return nil, errors.New("memory: no memory root to write to")
	}
	lesson, err := scrubLesson(content, context)
	if err != nil {
		return nil, err
	}

	var out *LessonWrite
	err = withRootLock(m.root, func() error {
		path := m.LearnedPath()
		old, err := readOrEmpty(path)
		if err != nil {
			return err
		}
		newText, count, evicted, moved := insertLesson(old, lesson)
		if err := writeFileAtomic(path, []byte(newText)); err != nil {
			return fmt.Errorf("memory: writing %s: %w", path, err)
		}
		out = &LessonWrite{
			Path:     path,
			Lesson:   lesson,
			Scrubbed: lesson.Content != strings.TrimSpace(content) || lesson.Context != strings.TrimSpace(context),
			Cut:      lesson.Truncated,
			Moved:    moved,
			Evicted:  evicted,
			Count:    count,
			Total:    nonBlankLines(newText),
		}
		return nil
	})
	return out, err
}

// printableText accepts only characters a human can see: unicode.IsPrint excludes
// controls, format characters (U+202E, U+200B) and unassigned code points. Newlines and
// tabs are allowed where the field is a document rather than a single bullet line.
func printableText(s string, multiline bool) bool {
	for _, r := range s {
		if r == '\n' || r == '\t' {
			if multiline {
				continue
			}
			return false
		}
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// scrubLesson is the write-time half of §7.8's "doing the same scrub". The two parts are
// bounded by the same limits the read path uses, so what lands in the file is exactly what
// the block will render: a lesson cannot get one character shorter every time it is read.
func scrubLesson(content, context string) (Lesson, error) {
	// The read path must still neutralise what a human wrote with `bash` into a legacy
	// file, but mini itself must not store bidi controls or zero-width characters: they
	// reorder a lesson in the prompt without changing a single visible byte. A context
	// may be multiline; a lesson's one-line content may not.
	if !printableText(content, false) || !printableText(context, true) {
		return Lesson{}, errors.New("memory: content and context must contain only printable characters")
	}
	c, cc := scrub(strings.TrimSpace(content), MaxLineChars)
	x, xc := scrub(strings.TrimSpace(context), MaxContextChars)
	if c == "" {
		// The whole text was delimiters or control characters. Refusing is the honest
		// answer; writing "- " would store nothing and report that something was remembered.
		return Lesson{}, errors.New("memory: nothing left to remember once the line was scrubbed")
	}
	return Lesson{Content: c, Context: x, Truncated: cc || xc}, nil
}

// insertLesson puts one lesson at the head of the bullets in text and returns the new file,
// the resulting bullet count, the bullets the cap removed and whether a duplicate moved.
//
// Newest-first is where the ordering comes from (§9.1 lists it as one of the three things
// that make the right memory available without a query), so the new line goes at the first
// bullet in the file, not at the top of the file: a human's leading heading stays above the
// list, which is the only reason it was written there.
//
// Lines are handled as lines rather than as a joined blob so that nothing but the lesson
// lines can move. The trailing newline the file already had is preserved, because a
// read-modify-write that normalises it is a diff in the human's file that this call did not
// ask for.
func insertLesson(text string, lesson Lesson) (out string, count int, evicted []Lesson, moved bool) {
	lines := strings.Split(text, "\n")
	if text == "" {
		lines = nil
	}
	isLesson := make([]bool, len(lines))
	var firstLesson, bullets int
	for i, l := range lines {
		if strings.HasPrefix(l, "- ") {
			isLesson[i] = true
			if firstLesson == 0 {
				firstLesson = i + 1 // 1-based "seen one", since 0 means "not yet"
			}
			bullets++
		}
	}
	// Where a new bullet goes: before the first existing one, or at the end of the content
	// when there is none. The end-of-content index stops short of the empty element a
	// trailing newline produces, so appending cannot push the file's own final newline.
	at := len(lines)
	if firstLesson > 0 {
		at = firstLesson - 1
	} else if n := len(lines); n > 0 && lines[n-1] == "" {
		at = n - 1
	}

	// Exact-string dedupe: every earlier copy goes, so re-remembering a lesson leaves one
	// line at the head rather than spending two cap slots on one sentence. Removing only the
	// last match would leave the earlier ones in place and make the operation a no-op with
	// extra steps on a file that already had a duplicate.
	want := lesson.render()
	for i := len(lines) - 1; i >= 0; i-- {
		if !isLesson[i] || parseLessonLine(lines[i]).render() != want {
			continue
		}
		lines = append(lines[:i], lines[i+1:]...)
		isLesson = append(isLesson[:i], isLesson[i+1:]...)
		if at > i {
			at--
		}
		bullets--
		moved = true
	}

	lines = append(lines[:at], append([]string{lesson.render()}, lines[at:]...)...)
	isLesson = append(isLesson[:at], append([]bool{true}, isLesson[at:]...)...)
	bullets++

	// The cap, counted (§9.2 item 1). Eviction takes the bottom-most bullets, which in a
	// newest-first file are the oldest, and hands them back rather than dropping them.
	//
	// The scan is bounded by the scan itself, not by the outer condition: bullets >
	// MaxLessons implies a lesson exists, but if that invariant were ever broken by a change
	// here the loop above would spin forever with the process holding a half-built file, and
	// a hang in the path that writes a human's memory is a worse failure than a wrong one.
	for i := len(lines) - 1; i >= 0 && bullets > MaxLessons; i-- {
		if !isLesson[i] {
			continue
		}
		evicted = append(evicted, parseLessonLine(lines[i]))
		lines = append(lines[:i], lines[i+1:]...)
		isLesson = append(isLesson[:i], isLesson[i+1:]...)
		bullets--
	}
	out = strings.Join(lines, "\n")
	// A text file ends with a newline. The one case where this adds a byte the file did not
	// have is the file that had none, which is a malformed text file rather than a choice a
	// human made; every other case already carries its own final newline through the split.
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, bullets, evicted, moved
}

// parseLessonLine reads one bullet back through the same pipeline that wrote it, so an
// evicted line can be quoted in the same terms the block would have used.
func parseLessonLine(line string) Lesson {
	body := strings.TrimSpace(strings.TrimPrefix(line, "- "))
	content, context := splitContext(body)
	content, cc := scrub(content, MaxLineChars)
	context, xc := scrub(context, MaxContextChars)
	return Lesson{Content: content, Context: context, Truncated: cc || xc}
}

// nonBlankLines counts the lines a human reading the file would see.
func nonBlankLines(text string) int {
	n := 0
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	return n
}

// readOrEmpty is the write path's read: absent is normal, any other failure is fatal to the
// call. Load treats every failure as soft because a preference layer must not refuse a
// start; a write has no such excuse, because continuing here means replacing a file this
// call could not read with one containing a single lesson.
func readOrEmpty(path string) (string, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: reading %s: %w", path, err)
	}
	return string(b), nil
}

// SummaryWrite reports a summary replacement.
type SummaryWrite struct {
	Path string
	// Was is what the file held before, so a reply can say what was replaced rather than
	// just that something was written.
	Was string
	// Runes is the length actually stored, which is the number the budget guard measured.
	Runes int
}

// ErrNothingToConsolidate is the fail-closed answer: the result handed to WriteSummary was
// empty, or scrubbed to nothing, and so summary.md was left exactly as it was.
var ErrNothingToConsolidate = errors.New("memory: consolidation produced nothing to write")

// WriteSummary replaces summary.md, and is the only way to write it.
//
// summary.md is the generated half of the split: §7.8's table marks it disposable, while
// learned.md is never regenerated. That is also what makes whole-file replacement the right
// shape here and the wrong shape for lessons - a consolidation run is supposed to rewrite
// the document, and the thing it must never be able to reach is the corpus it was asked to
// compress.
//
// It fails closed. §9.4 records oh-my-pi doing the opposite twice over: a zero-input Phase 2
// wipes MEMORY.md, memory_summary.md and the memory skill dirs, and a Stage-1 result of
// empty strings *deletes* the stored extraction, so one bad model response destroys a
// session's memory. A consolidating subagent that timed out, answered in prose, or said "I
// found nothing to consolidate" would otherwise take the summary with it. So an empty
// result, or one that the scrub reduces to nothing, writes nothing and says so.
//
// "Malformed" is given a concrete, testable meaning here rather than a nod: nothing left
// after scrubbing, or more than this memory's own budget of limit*4 characters (§9.1). The
// second rule is a refusal rather than a truncation on purpose. Block already bounds the
// summary for display with both ends kept, so a long document on disk is not a prompt bug -
// but writing one anyway would be a consolidation that quietly ate the budget, and the
// operator needs to see that it happened rather than discover it as an empty lesson list.
// There is no attempt to judge whether the text is a good summary: nothing in this package
// can, and §9.4's warning that strict exact-key JSON validation fails a whole pass over one
// extra field is the reason not to try to be clever about the shape.
func (m *Memory) WriteSummary(text string) (*SummaryWrite, error) {
	if m == nil || m.root == "" {
		return nil, errors.New("memory: no memory root to write to")
	}
	if strings.TrimSpace(text) == "" {
		return nil, ErrNothingToConsolidate
	}
	if !printableText(text, true) {
		return nil, errors.New("memory: consolidation contained non-printable characters; " + SummaryFile + " left unchanged")
	}
	// Scrubbed line by line through the read path's own pipeline, so the bytes on disk are
	// the bytes the block will render and the file cannot drift from what it displays.
	// The cut count is deliberately dropped. It describes lines of the document being
	// written, not of the document this value loaded, and m.cutLines feeds the notice
	// the model sees about what is in the block right now - folding a write's counts
	// into it made Block() report shortened lines for a summary it had not rendered,
	// accumulating one per consolidation. Nothing here mutates the receiver: Memory is
	// a snapshot taken by Load, and the next session's Load recounts from the file.
	scrubbed, _ := scrubLines(text, MaxLineChars)
	if strings.TrimSpace(scrubbed) == "" {
		return nil, ErrNothingToConsolidate
	}
	var out *SummaryWrite
	err := withRootLock(m.root, func() error {
		path := m.SummaryPath()
		old, err := readOrEmpty(path)
		if err != nil {
			return err
		}
		if n := len([]rune(scrubbed)); m.limitTokens > 0 && n > m.limitTokens*CharsPerToken {
			return fmt.Errorf("memory: consolidation returned %d characters, over this memory's budget of %d; %s left unchanged",
				n, m.limitTokens*CharsPerToken, SummaryFile)
		}
		if err := writeFileAtomic(path, []byte(scrubbed)); err != nil {
			return fmt.Errorf("memory: writing %s: %w", path, err)
		}
		out = &SummaryWrite{Path: path, Was: old, Runes: len([]rune(scrubbed))}
		return nil
	})
	return out, err
}

// writeFileAtomic replaces path with data by writing a sibling and renaming over it, so a
// crash mid-write leaves the previous contents intact rather than half a file.
//
// The repo already does exactly this in two places, agent.Loop.Save and
// session.ExportTrajectory, both `tmp := path + ".tmp"` then rename, and both are justified
// in-place ("a half-written trajectory is worse than none"). This follows that shape, with
// two differences worth the extra lines. The temp name is unique: the fixed ".tmp" is fine
// for a trajectory, which one process owns, but learned.md is a per-project file that two
// mini sessions in the same repo can both be writing, and one's temp file would be the
// other's. And the temp file is fsynced before the rename: without that, a power loss can
// leave a zero-length learned.md *renamed over* the real one, which is the corruption this
// function exists to prevent, arriving by a different route.
//
// The caller holds the root lock; this only makes each individual replacement safe
// against a crash, not against another writer.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// The target's own permissions are kept when it has them. mini did not create this file
	// in general - a human may have - and a write that silently widens or narrows who can
	// read the project's memory is a change to something the call was not asked about.
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename below succeeds
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
