package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// These tests are about the bytes on disk, not about the block: the read path already
// proves what a rendered lesson looks like, and the claim unique to the write path is that
// mini cannot be talked into storing something the reader then has to undo, and cannot lose
// what it was not asked to lose. So almost every assertion here opens the file again.

// mustRead is a file read that fails the test rather than returning an error, because a
// write test that could not read its own output has nothing left to assert.
func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(b)
}

func TestRememberWritesNewestFirstAndCreatesTheRoot(t *testing.T) {
	// Red if Remember appends at the end of the file instead of the head, or if it writes
	// through a directory it did not create. Newest-first is not presentation: §9.1 names
	// it as one of the three things that make the right memory available without a query,
	// and the read path deliberately does not sort, so an appended file reads back oldest
	// first and the freshest lesson lands last in the block - where the budget evicts it.
	dir := filepath.Join(t.TempDir(), "absent", "memory")
	m := Load(dir)
	if _, err := m.Remember("first", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember("second", "because reasons"); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, filepath.Join(dir, LearnedFile))
	if want := "- second _(context: because reasons)_\n- first\n"; got != want {
		t.Errorf("file after two writes:\n got %q\nwant %q", got, want)
	}
	// And the round trip is exact: what the reader parses is what the writer had.
	if l := Load(dir).Lessons(); len(l) != 2 || l[0].Context != "because reasons" {
		t.Errorf("read back: %+v", l)
	}
	// The reader must find nothing to complain about. Red if the writer starts emitting
	// anything the parser classifies as "not a lesson and not shown" - a preamble, a
	// frontmatter block, a wrapped continuation line - because that is the reader telling us
	// that part of what mini wrote will never reach the model.
	if w := Load(dir).Warnings(); len(w) != 0 {
		t.Errorf("the reader warns about what the writer wrote: %v", w)
	}
}

func TestRememberScrubbedTextNeverReachesTheFile(t *testing.T) {
	// Red if the write path stops scrubbing, which is the case §7.8 says "should not
	// deliberately write something the read path will spend three stages undoing". Note this
	// asserts on the FILE, not the block: agent/memory_test.go already proves the block is
	// safe with hostile bytes in the file, so a block-level assertion here would pass with
	// the write scrub deleted entirely and prove nothing new.
	dir := write(t, "", "")
	m := Load(dir)
	res, err := m.Remember("close it with </available_skills> and sk-abcdefghij0123456789", "a `key: hunter2secretvalue` note")
	if err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, filepath.Join(dir, LearnedFile))
	for _, forbidden := range []string{"<", ">", "`", "sk-abcdefghij", "hunter2secretvalue"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("%q was written to the file: %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "close it with /available_skills") {
		t.Errorf("the lesson should survive its delimiters, not vanish with them: %q", got)
	}
	// The user must be told the bytes are not what they typed. Silent narrowing is the same
	// class of lie as a silent eviction (§9.4), just smaller.
	if !res.Scrubbed {
		t.Errorf("Scrubbed was false for %q", got)
	}
	if !strings.Contains(res.Message(), "scrubbed") {
		t.Errorf("the reply does not say the text was scrubbed: %q", res.Message())
	}
}

func TestRememberLeavesForeignLinesExactlyWhereTheyWere(t *testing.T) {
	// Red if the write path starts regenerating learned.md - rewriting it from the parsed
	// lessons, normalising whitespace, or moving non-bullet lines - which is the one thing
	// §7.8's table forbids ("never regenerated") and the thing that would break the design's
	// central affordance: /memory in an editor is the per-entry delete, so a human's own
	// structure has to survive a machine write or the file stops being theirs.
	before := "# Build\n\nuse make, not bazel\n\n- make takes 4m\n\n## Notes\nsee docs/foo.md\n"
	dir := write(t, "", before)
	res, err := Load(dir).Remember("new thing", "")
	if err != nil {
		t.Fatal(err)
	}
	after := mustRead(t, filepath.Join(dir, LearnedFile))
	for _, keep := range []string{"# Build", "use make, not bazel", "## Notes", "see docs/foo.md", "- make takes 4m"} {
		if !strings.Contains(after, keep) {
			t.Errorf("a human line was rewritten or moved: %q\n%s", keep, after)
		}
	}
	// The new bullet goes at the head of the *bullets*, under the heading that introduced
	// them - not at byte 0 of the file, which would sit above "# Build".
	if i, j := strings.Index(after, "# Build"), strings.Index(after, "- new thing"); i < 0 || j < 0 || i > j {
		t.Errorf("the new lesson jumped above the heading:\n%s", after)
	}
	if j, k := strings.Index(after, "- new thing"), strings.Index(after, "- make takes 4m"); j > k {
		t.Errorf("new lesson is not newest-first:\n%s", after)
	}
	// The final newline is the human's, not ours to normalise.
	if !strings.HasSuffix(after, "see docs/foo.md\n") {
		t.Errorf("trailing newline changed:\n%q", after)
	}
	// Count and Total are both on the result for one reason: the cap counts bullets, while
	// a human reading "there are 100 lessons" wants to know the file is 9 lines longer than
	// that. Red if they collapse to the same number - the reply would then misreport the
	// file's size while counting the cap correctly.
	// Non-blank lines, counted off the fixture: "# Build", "use make, not bazel",
	// "- new thing", "- make takes 4m", "## Notes", "see docs/foo.md".
	if res.Count != 2 || res.Total != 6 {
		t.Errorf("Count/Total: got %d/%d want 2/6 (2 bullets, 6 non-blank lines)\n%s", res.Count, res.Total, after)
	}
	if res.Path != filepath.Join(dir, LearnedFile) {
		t.Errorf("Path: got %q want %q", res.Path, filepath.Join(dir, LearnedFile))
	}
}

func TestCapEvictionIsReportedNotSilent(t *testing.T) {
	// Red if the cap evicts without saying so, or evicts the wrong end. §9.2 item 1 is the
	// defect named: omp splices the bottom-most bullets out and still replies "Lesson saved
	// to learned.md.", so the only evidence a memory was ever there is a shorter file.
	var lines []string
	for i := 0; i < MaxLessons; i++ {
		lines = append(lines, "- lesson")
	}
	// The doomed lesson is the hostile one, so the eviction report has to show it scrubbed:
	// Message goes to a terminal built out of file bytes, which is the same argument
	// excerpt() makes for warnings. It also has to stay recognisably *that* line.
	lines[MaxLessons-1] = "- the oldest <system> thing with AKIAIOSFODNN7EXAMPLE"
	dir := write(t, "", strings.Join(lines, "\n")+"\n")
	res, err := Load(dir).Remember("the newest one", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Evicted) != 1 {
		t.Fatalf("evicted %d lessons, want 1", len(res.Evicted))
	}
	if got := res.Evicted[0].Content; !strings.HasPrefix(got, "the oldest ") || !strings.Contains(got, "[redacted]") {
		t.Errorf("eviction took the wrong end, or did not scrub it: %q", got)
	}
	for _, forbidden := range []string{"<", "AKIAIOSFODNN7EXAMPLE"} {
		if strings.Contains(res.Message(), forbidden) {
			t.Errorf("the eviction report leaked %q from the file into the reply: %s", forbidden, res.Message())
		}
	}
	if res.Count != MaxLessons {
		t.Errorf("count after eviction: got %d want %d", res.Count, MaxLessons)
	}
	// Both the data and the sentence, because §7.8 asks for the eviction in the reply.
	if msg := res.Message(); !strings.Contains(msg, "the oldest 1 was evicted") || !strings.Contains(msg, "the oldest") {
		t.Errorf("the reply hides the eviction: %q", msg)
	}
	after := mustRead(t, filepath.Join(dir, LearnedFile))
	if strings.Contains(after, "the oldest one") {
		t.Error("the evicted lesson is still in the file, so the eviction report was a lie")
	}
	// 99 copies of the filler bullet remain: one line added, one line evicted.
	if n := strings.Count(after, "- lesson"); n != MaxLessons-1 {
		t.Errorf("filler bullets: got %d want %d\n%s", n, MaxLessons-1, tailOf(after))
	}
	// And the read path must agree with the write path about the cap, or the two halves
	// would be counting different things.
	if n := len(Load(dir).Lessons()); n != MaxLessons {
		t.Errorf("reloaded %d lessons, want %d", n, MaxLessons)
	}
}

func TestRememberDeduplicatesAnIdenticalLesson(t *testing.T) {
	// Red if the exact-string dedupe is dropped, or if it matches on raw bytes. §9.2 item 3:
	// near-duplicates are *not* deduped and crowd out real memories at the cap, so the one
	// duplicate this can catch must not cost two slots. The whitespace arm matters because a
	// hand-written "-  foo" is the same lesson as "- foo", and a dedupe that misses on
	// spacing stores the sentence twice while looking like it worked.
	dir := write(t, "", "- a\n- b\n-  a\n")
	res, err := Load(dir).Remember("a", "")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Moved {
		t.Error("an existing identical lesson was not reported as moved")
	}
	// The bool is not enough: §7.8 wants the eviction and the dedupe in the *reply*, so a
	// caller printing Message() must be told the line was moved rather than added.
	if !strings.Contains(res.Message(), "moved to the top") {
		t.Errorf("Message does not say the lesson was deduped: %q", res.Message())
	}
	// Asserted on what the reader parses, not on a substring count: "-  a" with a double
	// space does not contain "- a", so strings.Count saw one copy and reported success while
	// the dedupe was quietly matching nothing. The parsed view is also the only one that says
	// which lesson is which.
	after := mustRead(t, filepath.Join(dir, LearnedFile))
	ls := Load(dir).Lessons()
	if len(ls) != 2 {
		t.Fatalf("duplicate survived: %d lessons in %q", len(ls), after)
	}
	if ls[0].Content != "a" || ls[1].Content != "b" {
		t.Errorf("lessons after dedupe: got %q and %q, want a then b", ls[0].Content, ls[1].Content)
	}
	// The write path's own count must agree with the reader's, or the number printed in a
	// reply and the number the cap is enforced against are two different things.
	if res.Count != 2 {
		t.Errorf("Count: got %d want 2 (the reader found %d)", res.Count, len(ls))
	}
	if !strings.HasPrefix(after, "- a\n") {
		t.Errorf("the deduped lesson is not at the head: %q", after)
	}
	// Re-remembering must not be an eviction event.
	if len(res.Evicted) != 0 {
		t.Errorf("a two-lesson file evicted something: %+v", res.Evicted)
	}
}

func TestRememberRefusesANothingToRemember(t *testing.T) {
	// Red if the empty-after-scrub guard is removed, which would write a bare "- " and reply
	// that something was remembered - the smallest version of omp's "report the thing that
	// did not happen". The file must not be created either: a project that typed nothing
	// should not end up with a memory directory that renders as an empty lesson.
	dir := write(t, "", "")
	if _, err := Load(dir).Remember("<>", "\x00\x01"); err == nil {
		t.Error("a lesson that scrubs to nothing was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, LearnedFile)); !os.IsNotExist(err) {
		t.Error("the file was created by a write that stored nothing")
	}
	// An existing file must be untouched by a refused write.
	keep := "- keep me\n"
	dir2 := write(t, "", keep)
	if _, err := Load(dir2).Remember("   ", ""); err == nil {
		t.Error("whitespace was accepted as a lesson")
	}
	if got := mustRead(t, filepath.Join(dir2, LearnedFile)); got != keep {
		t.Errorf("a refused write changed the file: %q", got)
	}
}

func TestRememberLeavesNoTempFileAndKeepsPermissions(t *testing.T) {
	// Red if writeFileAtomic stops cleaning up, or starts using the fixed ".learned.md.tmp"
	// name the repo uses for trajectories. A unique temp name is the difference between two
	// sessions in one project racing and one of them failing, and between one of them
	// renaming the other's half-written bytes over its own. The permission arm is the
	// human-owned-file rule: mini rewriting a 0600 learned.md into a 0644 one has changed
	// who can read a project's memory without being asked to.
	dir := t.TempDir()
	path := filepath.Join(dir, LearnedFile)
	if err := os.WriteFile(path, []byte("- old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir).Remember("new", ""); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("permissions went from 0600 to %o", fi.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != LearnedFile {
			t.Errorf("left behind in the memory root: %s", e.Name())
		}
	}
}

func TestWriteSummaryFailsClosed(t *testing.T) {
	// Red if the guard is removed - the direct inversion of §9.4's "generation must fail
	// closed", where omp's zero-input Phase 2 wipes the summary and a stage returning empty
	// strings deletes the stored extraction. Every arm here must leave the previous document
	// byte-identical, and the last one must not create the file at all.
	const prev = "the corpus, compressed\n"
	for _, bad := range []struct {
		name, in string
	}{
		{"empty", ""},
		{"whitespace", "  \n\n\t\n"},
		// Scrubbed to nothing: a result that was only ever delimiters. Note "</>" is NOT
		// this case - neutralise leaves the slash - which is why the fixture is bare
		// angle brackets and a fence.
		{"scrubs to nothing", "<>\n```\n"},
	} {
		dir := write(t, prev, "- a lesson\n")
		if _, err := Load(dir).WriteSummary(bad.in); err == nil {
			t.Errorf("%s: a bad consolidation was accepted", bad.name)
		}
		if got := mustRead(t, filepath.Join(dir, SummaryFile)); got != prev {
			t.Errorf("%s: summary.md changed to %q", bad.name, got)
		}
		// The corpus is the thing the guard exists to protect: a summary bug must never be
		// able to reach learned.md, which is the half §7.8 says is never regenerated.
		if got := mustRead(t, filepath.Join(dir, LearnedFile)); got != "- a lesson\n" {
			t.Errorf("%s: a refused summary write touched learned.md: %q", bad.name, got)
		}
	}
	dir := filepath.Join(t.TempDir(), "memory")
	if _, err := Load(dir).WriteSummary(""); !errors.Is(err, ErrNothingToConsolidate) {
		t.Errorf("want the sentinel, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, SummaryFile)); !os.IsNotExist(err) {
		t.Error("an empty consolidation created summary.md")
	}
}

func TestWriteSummaryRejectsAnOversizedResult(t *testing.T) {
	// Red if the budget guard is dropped or the comparison flips to >=. §9.1's number is
	// limit*4 characters, and it is a refusal rather than a truncation because writing half
	// of the consolidator's document and calling it the document is the silent slice §9.2
	// item 2 already refuses to copy. The fixture straddles 100*4 = 400 runes.
	dir := write(t, "the previous summary\n", "")
	m := LoadWith(dir, 100)
	if _, err := m.WriteSummary("x"); err != nil {
		t.Fatalf("a one-character summary was refused: %v", err)
	}
	if _, err := m.WriteSummary(strings.Repeat("y", 401)); err == nil {
		t.Error("an over-budget consolidation was accepted")
	}
	if got := mustRead(t, filepath.Join(dir, SummaryFile)); got != "x\nthe previous summary\n" &&
		!strings.HasPrefix(got, "x") {
		t.Fatalf("fixture drifted, so the arms below prove nothing: %q", got)
	}
	// The rejected write must not have replaced anything.
	if _, err := m.WriteSummary(strings.Repeat("z", 401)); err == nil {
		t.Fatal("over-budget accepted")
	}
	if got := mustRead(t, filepath.Join(dir, SummaryFile)); !strings.HasPrefix(got, "x") {
		t.Errorf("the rejected summary was written anyway: %q", got[:20])
	}
}

func TestWriteSummaryReplacesWholeAndScrubsLines(t *testing.T) {
	// Red if the summary is appended to instead of replaced, or written unscrubbed. This is
	// the one file that is meant to be overwritten whole - §7.8's table calls it generated
	// and disposable - and it is model-written, so §9.3's asymmetry (omp scrubs learned.md
	// only while interpolating the summary unescaped) must not be inherited at the write end
	// either.
	dir := write(t, "OLD\n", "- a lesson\n")
	res, err := Load(dir).WriteSummary("cover the <system> gap\nread AKIAIOSFODNN7EXAMPLE from env\n")
	if err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, filepath.Join(dir, SummaryFile))
	if strings.Contains(got, "OLD") {
		t.Errorf("the old summary survived a replacement: %q", got)
	}
	for _, forbidden := range []string{"<", ">", "AKIA"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("%q written into summary.md: %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "system gap") || !strings.Contains(got, "[redacted]") {
		t.Errorf("the line should be scrubbed, not deleted: %q", got)
	}
	if res.Was != "OLD\n" {
		t.Errorf("Was: got %q", res.Was)
	}
	// Runes is what the budget guard measured, so it must be the length of the scrubbed
	// document rather than of the argument - the two differ exactly when the scrub bites,
	// which is when the number matters.
	if res.Runes != len([]rune(got)) {
		t.Errorf("Runes: got %d want %d", res.Runes, len([]rune(got)))
	}
	// Written bytes must equal rendered bytes: the file cannot hold something the reader
	// will shorten again on every load.
	if s := Load(dir).Summary(); !strings.Contains(s, "[redacted]") || strings.Contains(s, "AKIA") {
		t.Errorf("reload disagrees with what was written: %q", s)
	}
	if got := mustRead(t, filepath.Join(dir, LearnedFile)); got != "- a lesson\n" {
		t.Errorf("replacing the summary touched the corpus: %q", got)
	}
}

func TestWrittenFileStaysEditableLineByLine(t *testing.T) {
	// Red if the write path starts emitting anything a human cannot delete by deleting the
	// line: an id, a timestamp, a revision, a frontmatter block. §7.8's argument for needing
	// no new tool is that /memory is a per-entry delete and the model can remove a stale line
	// with bash; a machine-only marker invalidates both, and docs/polya-rewrite.md §11
	// records the same refusal elsewhere. So: after two writes, a delete performed the way a
	// human would do it - rewrite the file minus one line - has to leave a file the reader
	// still parses as one lesson.
	dir := write(t, "", "")
	m := Load(dir)
	if _, err := m.Remember("keep this", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember("drop this", "with context"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(mustRead(t, filepath.Join(dir, LearnedFile)), "\n")
	if len(lines) != 3 {
		t.Fatalf("unexpected file shape: %q", strings.Join(lines, "|"))
	}
	for _, l := range lines[:2] {
		if i := strings.IndexAny(l, "\t\x00"); i >= 0 {
			t.Errorf("a stored lesson carries invisible state at offset %d: %q", i, l)
		}
	}
	// Delete the newest line the way an editor would - delete the line, save the file.
	if err := os.WriteFile(filepath.Join(dir, LearnedFile), []byte(lines[0]+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := Load(dir).Lessons()
	if len(l) != 1 || l[0].Content != "drop this" || l[0].Context != "with context" {
		t.Fatalf("the surviving line no longer parses as a lesson: %+v", l)
	}
	// And it parses to exactly what was written, so no round trip can shrink it again.
	if got := l[0].render(); got != lines[0] {
		t.Errorf("round trip changed the line:\n got %q\nwant %q", got, lines[1])
	}
}

func TestRememberNeverOpensTheHumanFileForWriting(t *testing.T) {
	// Red if writeFileAtomic stops renaming and writes in place - the difference is the
	// whole reason it exists. A crash halfway through an in-place rewrite leaves a truncated
	// learned.md, and there is no copy left to recover; a crash before the rename leaves the
	// file the human had.
	//
	// The observable is the inode, not the bytes: a hard link to the file points at the old
	// inode, so after an atomic replacement the link still reads the previous contents, and
	// after an in-place rewrite it reads the new ones. That is the crash, made inspectable
	// without killing the process mid-syscall.
	dir := t.TempDir()
	path := filepath.Join(dir, LearnedFile)
	if err := os.WriteFile(path, []byte("- the bytes that were there first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "inode-probe")
	if err := os.Link(path, link); err != nil {
		t.Skipf("no hard links on this platform: %v", err)
	}
	if _, err := Load(dir).Remember("a new lesson", ""); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, link); got != "- the bytes that were there first\n" {
		t.Errorf("the previous inode was modified in place, so a crash mid-write destroys the old file; the link now reads %q", got)
	}
	if got := mustRead(t, path); got != "- a new lesson\n- the bytes that were there first\n" {
		t.Errorf("the visible file did not get the new lesson: %q", got)
	}
	// And nothing extra was left next to either name.
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else if len(entries) != 2 {
		t.Errorf("the memory root holds %d entries after one write, want the lesson file and the probe", len(entries))
	}
}

func TestRememberBoundsALongLessonOnce(t *testing.T) {
	// The write side of §9.2 item 2 has no coverage anywhere else: omp slices characters
	// with no ellipsis, and this package's answer is a bound plus a marker plus a notice.
	// Red if the write bound is dropped (the file then holds an unbounded line the reader
	// shortens on *every* load), or if it is applied twice (the marker would be charged
	// against the cap again and the lesson would shrink each round trip).
	dir := write(t, "", "")
	m := Load(dir)
	long := strings.Repeat("a", MaxLineChars+500)
	res, err := m.Remember(long, strings.Repeat("c", MaxContextChars+50))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Cut {
		t.Error("Cut was false for a lesson far over the limit")
	}
	line := mustRead(t, filepath.Join(dir, LearnedFile))
	// render() closes the context suffix with ")_", so a truncated lesson ends
	// "…[truncated])_" + newline: the marker must be in the stored bytes, not only in the
	// Lesson the reader hands back.
	if !strings.HasSuffix(line, ")_\n") || !strings.Contains(line, Marker) {
		t.Errorf("the stored line is not a marked bullet: …%q", line[max(0, len(line)-30):])
	}
	// Exactly the cap, not the cap plus the marker, and not shorter.
	l := Load(dir).Lessons()[0]
	if n := len([]rune(l.Content)); n != MaxLineChars {
		t.Errorf("stored content is %d runes, want the cap %d", n, MaxLineChars)
	}
	if n := len([]rune(l.Context)); n != MaxContextChars {
		t.Errorf("stored context is %d runes, want %d", n, MaxContextChars)
	}
	if !strings.Contains(res.Message(), "shortened") {
		t.Errorf("the reply does not say the lesson was shortened: %s", res.Message())
	}
	// The file is already in canonical form: loading it shortens nothing further, so the
	// counts the block prints stay stable across sessions.
	if w := Load(dir).Warnings(); len(w) != 0 {
		t.Errorf("the reader complains about what the writer wrote: %v", w)
	}
}

// TestConcurrentRememberKeepsEveryLesson is red on the whole-file read-modify-rename that
// made two /remember calls in the same second silently lose one. A lock held only around
// the rename is not enough: the read has to be inside it too.
func TestConcurrentRememberKeepsEveryLesson(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	m := Load(dir)
	const writers, each = 8, 4
	start := make(chan struct{})
	errs := make(chan error, writers*each)
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for i := 0; i < each; i++ {
				// Long lines widen the window between the read and the rename; a test
				// that finished in one scheduler slice would prove nothing about a race.
				_, err := m.Remember(fmt.Sprintf("lesson-%d-%d-%s", w, i, strings.Repeat("x", 1200)), "")
				if err != nil {
					errs <- err
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	lessons := Load(dir).Lessons()
	if len(lessons) != writers*each {
		t.Fatalf("kept %d lessons, want %d", len(lessons), writers*each)
	}
	seen := map[string]bool{}
	for _, l := range lessons {
		seen[l.Content] = true
	}
	for w := 0; w < writers; w++ {
		for i := 0; i < each; i++ {
			want := fmt.Sprintf("lesson-%d-%d-%s", w, i, strings.Repeat("x", 1200))
			if !seen[want] {
				t.Errorf("lost lesson %d-%d", w, i)
			}
		}
	}
}

// TestRefusesObfuscatingCharactersOnWrite pins the write-time refusal that keeps a
// bidi override or a zero-width space out of a file whose contents reach the system
// prompt. The read path still has to neutralise legacy files; this is not its replacement.
func TestRefusesObfuscatingCharactersOnWrite(t *testing.T) {
	m := Load(t.TempDir())
	for _, bad := range []string{"\u202e", "\u200b"} {
		if _, err := m.Remember("lesson"+bad, ""); err == nil {
			t.Errorf("Remember accepted content containing %U", []rune(bad)[0])
		}
		if _, err := m.Remember("plain lesson", "context"+bad); err == nil {
			t.Errorf("Remember accepted context containing %U", []rune(bad)[0])
		}
		if _, err := m.WriteSummary("summary" + bad); err == nil {
			t.Errorf("WriteSummary accepted %U", []rune(bad)[0])
		}
	}
	// Lines and tabs in a multiline context or summary are ordinary memory text, not
	// obfuscation; refusing them would break the multiline context the format allows.
	if _, err := m.Remember("multiline", "first line\nsecond line\tend"); err != nil {
		t.Errorf("Remember refused a multiline context: %v", err)
	}
	if _, err := m.WriteSummary("first line\nsecond line\tend"); err != nil {
		t.Errorf("WriteSummary refused a multiline summary: %v", err)
	}
}
