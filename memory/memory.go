// Package memory renders what this project has already taught the agent.
//
// It is a port of oh-my-pi's `local` memory backend (§9), minus its queue: no database,
// no extraction pipeline, no rollout summaries, no consolidation job table. What is
// ported is the part the survey found worth having, which turns out to be almost nothing
// but files - two markdown documents under ~/.mini/projects/<slug>/memory/, read once per
// session and rendered into the system prompt as a late section, and the same pair under
// ~/.mini/memory/ for lessons that hold in every project. §7.8 is the design and
// §9 the source behaviour; this file's comments cite both.
//
// The availability contract is deliberately the same one mini already has for skills
// (§7.1 constraint 2): the block is rendered once, at Run(), and a resumed session replays
// the stored prompt, so a memory written mid-session belongs to the next session. That is
// not a limitation to apologise for here, it is the reason no cache invalidation and no
// staleness data model is needed - omp reached the same contract by caching in a WeakMap
// and this harness gets it from how prompts are built at all (§9.1).
//
// Two absences are also deliberate. There is no new tool: memory is read and written with
// `bash` like every other file, so a dedicated reader would add no capability, and the
// block belongs in the rendered prompt, where it is a zero-hop cache resident rather than
// a hop the model must choose to take (§7.8). That is not a per-turn token argument: tool
// schemas are byte-static in the cached prefix (§1.4, §7.1 constraint 1). This comment
// used to cite that constraint for a per-turn cost; the claim was wrong. And there is no
// per-entry forget, because the file *is*
// the interface: /memory in an editor deletes a line, and so can the model (§7.8, "fix the
// hole rather than copy it"). The consequence is stated in the block itself, because
// pretending otherwise would be a fence only the honest model obeys.
package memory

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/VictorLowther/mini/skills"
)

// The two files, and the names are part of the layout contract in §7.8: learned.md is
// owned jointly by the human and the model and is never regenerated, summary.md is
// generated and disposable. A consolidation run that could not delete summary.md without
// touching learned.md is the whole point of the split.
const (
	LearnedFile = "learned.md"
	SummaryFile = "summary.md"
)

// The bounds. The numbers come from oh-my-pi (§9.1, §9.2) so the port is a port, but
// that is provenance and not a reason; the reason is below, and it is why these were
// kept when the instruction files' caps were removed in db6b493.
//
// A memory budget is not a cost measure here. Memory is where facts that must survive
// across sessions - and, for the general root, across projects - accumulate, and what
// matters in it changes as the work changes. An unbounded store never forces anyone to
// decide: it only grows, and the oldest and often least relevant lines sit at the front
// of the read order forever. A bounded one turns the budget into pressure - the block
// runs out, says so, and the only way to get the important thing back in front of the
// model is to consolidate the summary or prune learned.md. Forcing that reevaluation is
// the feature.
//
// So the three bounds do different jobs and only one of them is that pressure:
// MaxLessons is the accumulation ceiling that makes curation necessary, the token
// budget is what the model actually feels when it reads past it, and MaxLineChars stops
// one verbose entry crowding out everything else.
//
// The instruction files are the opposite case and got the opposite answer, which is why
// context.MaxFileBytes is a read guard rather than a budget. An AGENTS.md is authored
// deliberately by someone who decided what belongs in it, so cutting it prioritises
// nothing - it just withholds the tail, and the tail of an instruction file is where
// the rules conventionally live. Memory is not authored once with intent; it accretes,
// and something has to make it be re-read.
const (
	// MaxLessons is the file-wide lesson cap. §9.2 item 1: the counter counts any line
	// starting with "- ", so grouping lessons under headings protects nothing, and this
	// package counts bullets the same way for the same reason.
	MaxLessons = 100
	// MaxLineChars bounds one line of remembered text - a lesson's content, or one line
	// of the summary. omp's per-entry content slice (§9.2 item 2).
	MaxLineChars = 2000
	// MaxContextChars bounds the _(context: …)_ suffix.
	MaxContextChars = 400
	// DefaultLimitTokens is the block's own budget, and the pressure described above.
	// §7.1 constraint 8 deletes the *aggregate* that would ration skills, memory and
	// project files from one shared allowance; this is a single block's limit, which
	// survives that ruling, and the remainder rule that gives the summary first and the
	// lessons the rest depends on it existing.
	//
	// Raising it loses no data - learned.md keeps everything - but it removes the only
	// thing that makes consolidation a need rather than a nicety. Raise it deliberately,
	// not because 5,000 looked small beside a modern window; the cost half is already
	// handled, since eviction here is announced rather than silent.
	DefaultLimitTokens = 5000
	// CharsPerToken is the conversion omp uses everywhere: limit*4 chars, and a /4 when
	// turning a measured length back into tokens.
	CharsPerToken = 4
)

// Root is the memory directory for a project.
//
// Project-*keyed*, project-*external* (§7.1 constraint 7): nothing mini writes lands in a
// working tree, so memory is addressed by project and stored under the state directory.
// The slug is skills.ProjectSlug, deliberately not a second scheme - learned skills live
// at ~/.mini/projects/<slug>/skills/, so a project's entire agent-written state is one
// subtree a human can delete, and a second slug function would be a second answer to
// "which project is this" that could disagree with the first.
//
// The returned path is absolute because Block prints it, and §7.8 requires the real path
// rather than omp's synthetic memory://root: mini has no URI scheme, so a path the model
// can `cat` is the only locator that works. filepath.Abs does not resolve symlinks on
// purpose - the printed path has to be the one that composes from the state directory the
// caller was handed, not a different path the OS happens to prefer.
func Root(stateDir, project string) string {
	if stateDir == "" || project == "" {
		return ""
	}
	return absolute(filepath.Join(stateDir, "projects", skills.ProjectSlug(project), "memory"))
}

// GlobalRoot is the common margin: the memory directory for lessons that hold in
// every project - how the human likes to work, idioms that generalise, corrections
// that were about the reader rather than the checkout. It shares the state dir with
// the project trees but sits outside them, so deleting a project's subtree cannot
// take the common margin with it.
//
// Empty for a state-dir-less run, the same answer Root gives for a project-less one.
// The model's capture prose is nil-safe on that root, so a hand-built Loop with no
// state simply teaches neither write path.
func GlobalRoot(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	return absolute(filepath.Join(stateDir, "memory"))
}

func absolute(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// Lesson is one bullet from learned.md, already scrubbed.
type Lesson struct {
	Content string
	Context string
	// Truncated reports that this entry was cut by the per-line bound, which the render
	// has already marked inline. It is kept so the block can also count them, per §9.4's
	// "count, don't drop".
	Truncated bool
}

// render is the entry as it appears in the block and, later, as it is appended to the
// file: `- <content> _(context: …)_`, the exact bullet format §9.3 records.
//
// The delimiter is emitted in the same shape it is parsed in, so a round trip through read
// and write cannot turn a lesson into an unparsable line. Context is dropped when empty
// rather than rendered as an empty suffix, because `_(context: )_` on every hand-written
// bullet is noise that also becomes the thing the parser looks for.
func (l Lesson) render() string {
	if l.Context == "" {
		return "- " + l.Content
	}
	return "- " + l.Content + " _(context: " + l.Context + ")_"
}

// Memory is one project's memory, read from disk and scrubbed.
//
// It is a plain value like skills.Set, not a watcher: Load reads once and Block renders
// what was read. Re-Load is how anything sees a change, and nothing here caches across it.
type Memory struct {
	root string
	// label is the block's heading and role is the phrase CaptureBlock uses to say
	// where a lesson belongs. They travel with the loaded value instead of being
	// re-derived at render time, so the common margin and a project's margin cannot
	// end up describing themselves with the same words.
	label    string
	role     string
	when     string
	summary  string
	lessons  []Lesson
	warnings []string

	limitTokens int
	overCap     int // bullets past MaxLessons, counted not dropped
	cutLines    int // lines shortened by the per-line bound
}

// Load reads a project's memory.
//
// Every failure is soft and reported, never fatal, for the reason host/host.go already
// gives for skills: a preference layer must never be able to refuse a start. A missing
// directory is the normal case for a new project and produces no warning at all.
func Load(root string) *Memory { return LoadWith(root, DefaultLimitTokens) }

// LoadGlobal reads the common margin. Both scopes use the same scrub, bounds and
// soft-failure rules; only the words that tell the model what the file is change.
func LoadGlobal(stateDir string) *Memory {
	return load(GlobalRoot(stateDir), DefaultLimitTokens, "Global memory", "in every project",
		"when the lesson holds in every project - a working preference, an idiom, or a correction about how you work rather than about this checkout")
}

// LoadWith is Load with an explicit block budget in tokens, for callers that configure it
// and for tests that want to reach the budget without writing 20 KB of summary. A limit of
// zero or less means lessons get nothing, which is a legitimate reading of the remainder
// rule rather than a bug, so it is not clamped.
func LoadWith(root string, limitTokens int) *Memory {
	return load(root, limitTokens, "Memory", "for this project",
		"when a non-obvious fact about this project will matter in a later session")
}

func load(root string, limitTokens int, label, role, when string) *Memory {
	m := &Memory{root: root, label: label, role: role, when: when, limitTokens: limitTokens}
	if root == "" {
		return m
	}
	// `why` is reported whether or not the read succeeded. It means two different
	// things - "could not read this" and "read this, but not all of it" - and the
	// second arrives with ok true, so a branch that only ran on failure would drop the
	// one notice that says a memory file was cut. A truncated memory that reads as a
	// complete memory is the silent version of the bug §9.4 exists to prevent.
	if raw, why, ok := read(filepath.Join(root, SummaryFile)); ok {
		var cut int
		m.summary, cut = scrubLines(raw, MaxLineChars)
		m.cutLines += cut
		if why != "" {
			m.warnings = append(m.warnings, why)
		}
	} else if why != "" {
		m.warnings = append(m.warnings, why)
	}
	if raw, why, ok := read(filepath.Join(root, LearnedFile)); ok {
		m.parseLearned(raw)
		if why != "" {
			m.warnings = append(m.warnings, why)
		}
	} else if why != "" {
		m.warnings = append(m.warnings, why)
	}
	return m
}

// read returns a file's bytes, or a warning-shaped reason it could not. The two empty
// cases are distinguished because a file that is absent is memory working as designed and
// a file that cannot be read is memory silently going quiet.
// MaxFileBytes bounds how much of one memory file is read. Not a prompt budget:
// these files are the ones the block tells the model to edit "the way you would edit any
// file", so the one reader in this change set without a guard was the one sitting over
// content a `cat build.log >> learned.md` can turn into gigabytes. The bound matches
// context.MaxFileBytes and skills.maxBodyRead for the same reason - it stops a
// pathological file from being slurped at startup, and nothing else.
const MaxFileBytes = 1 << 20

func read(path string) (string, string, bool) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", false // absent is the normal case, not a finding
		}
		return "", fmt.Sprintf("%s: %v", path, err), false
	}
	defer f.Close()
	// One byte more than the bound, so "there was more" is distinguishable from
	// "exactly the bound" without a second stat.
	b, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return "", fmt.Sprintf("%s: %v", path, err), false
	}
	if len(b) > MaxFileBytes {
		// Reported rather than silent: content is being dropped from a file the model
		// believes it is reading whole, and the size is the only clue that the memory
		// file has stopped being a memory file.
		return string(b[:MaxFileBytes]), fmt.Sprintf(
			"%s is over the %d-byte bound on one memory file; only the first %d bytes were read - "+
				"if this is a log rather than lessons, truncate the file",
			path, MaxFileBytes, MaxFileBytes), true
	}
	return string(b), "", true
}

// scrubLines neutralises, redacts and bounds every line of a generated document.
//
// Applied to summary.md as well as learned.md, which is where this port parts company
// with oh-my-pi. §9.3 records the asymmetry as a defect, not a design: omp scrubs only
// learned.md, yet interpolates the summary *unescaped* into the system prompt, so
// model-generated summary text can carry `<system>`-style delimiters in. Here the pipeline
// runs over every line of both files. The summary is model-written and the consolidation
// prompt that writes it is fed the repo, so treating it as trusted is treating the
// injection path as trusted.
func scrubLines(raw string, max int) (string, int) {
	lines := strings.Split(raw, "\n")
	cut := 0
	for i, line := range lines {
		// Bounding is per line, so one pathological line cannot cost more than max;
		// Block additionally bounds the whole summary against the budget.
		out, wasCut := scrub(line, max)
		lines[i] = out
		if wasCut {
			cut++
		}
	}
	return strings.Join(lines, "\n"), cut
}

// excerpt is a warning-sized sample of a line that came out of a memory file.
//
// Neutralised and rune-bounded, because this text came out of a memory file and is as
// untrusted as the block is. It goes to a log rather than to the model, but a control
// character there spoils a line someone needs to read, and a 60th *byte* that lands inside
// a multi-byte rune prints mojibake in the one place someone looks when memory seems to
// have gone missing.
func excerpt(s string) string {
	r := []rune(neutralise(strings.TrimSpace(s)))
	if len(r) <= 60 {
		return string(r)
	}
	return string(r[:60]) + "\u2026"
}

// contextDelim is the suffix separator §9.3 records from omp's write path.
const contextDelim = " _(context: "

// parseLearned turns learned.md into lessons.
//
// Newest-first comes from the file, not from a sort: omp's write path inserts at the head
// (§9.2 item 3), the format is documented that way in §7.8, and a read that re-sorted
// would be re-deciding an order it was not given. What the read path does instead is cap
// at the top MaxLessons entries and *count* the rest, which is §9.4's inversion of omp's
// silent splice-out.
func (m *Memory) parseLearned(raw string) {
	kept := 0
	// Counted, then reported once with a couple of examples. §9.4's "count, don't drop"
	// wants the human to know lines were skipped, and a per-line warning satisfies that
	// on a hand-written file while producing 200,000 log lines at every session open
	// after a single `cat build.log >> learned.md`. The count is the fact; the examples
	// are so the first two lines can be found and the pattern recognised.
	const warnExamples = 2
	var skipped []string
	skipCount := 0
	reportSkipped := func() {
		if skipCount == 0 {
			return
		}
		if skipCount > warnExamples {
			m.warnings = append(m.warnings, fmt.Sprintf(
				"%s: %d line(s) were not lessons and are not shown (no leading \"- \"); e.g. %s",
				LearnedFile, skipCount, strings.Join(skipped, ", ")))
			return
		}
		for _, e := range skipped {
			m.warnings = append(m.warnings,
				fmt.Sprintf("%s: not a lesson and not shown (no leading \"- \"): %s", LearnedFile, e))
		}
	}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" || strings.TrimSpace(line) == "" {
			continue
		}
		// A bullet is a lesson. Anything else in this file is prose the model was never
		// shown, so say so rather than dropping it quietly - the human editing the file
		// is the audience for that, hence a warning and not a line in the block.
		if !strings.HasPrefix(line, "- ") {
			skipCount++
			if len(skipped) < warnExamples {
				skipped = append(skipped, excerpt(line))
			}
			continue
		}
		if kept >= MaxLessons {
			m.overCap++
			continue
		}
		kept++
		body := strings.TrimPrefix(line, "- ")
		content, context := splitContext(body)
		content, cc := scrub(content, MaxLineChars)
		context, xc := scrub(context, MaxContextChars)
		m.lessons = append(m.lessons, Lesson{Content: content, Context: context, Truncated: cc || xc})
		if cc || xc {
			m.cutLines++
		}
	}
	reportSkipped()
}

// splitContext peels the trailing _(context: …)_ off a bullet, by the *last* occurrence.
//
// Last rather than first so that a lesson whose own text mentions the delimiter keeps the
// delimiter in its content instead of having its sentence cut in half at a place the
// writer never intended. A line with no delimiter is a normal lesson with no context, not
// a malformed one: the human writes this file too, and the survey's own answer for a file
// a human can edit is to read what is there.
func splitContext(body string) (content, context string) {
	if !strings.HasSuffix(body, ")_") {
		return body, ""
	}
	i := strings.LastIndex(body, contextDelim)
	if i < 0 {
		return body, ""
	}
	return body[:i], body[i+len(contextDelim) : len(body)-len(")_")]
}

// Empty reports whether there is nothing to say.
//
// This is what lets the prompt's Memory section render the empty string, and the empty
// string is worth more than it looks: a session in a project with no memory pays nothing
// for the capability (§7.8, and the same reasoning as skills.Catalog's empty case). Unlike
// skills there is deliberately no "no memory loaded" line: skills need the model to know
// how to use a thing that might appear mid-session, and memory has no such thing - the
// section either carries context or it is not worth three lines of every prompt.
func (m *Memory) Empty() bool {
	return m == nil || (strings.TrimSpace(m.summary) == "" && len(m.lessons) == 0)
}

// Block is the model-visible section, or "" when there is nothing to render.
//
// The shape is omp's read path (§9.1) with two changes the survey asks for: real paths
// instead of the memory://root URI, and the no-privilege-boundary statement, which is the
// honest version of the immutability omp claims and cannot have here. The block names no
// tool, for the reason in the comment on that sentence.
//
// Summary first, lessons under it. §7.8 keeps that ordering after dropping the budget it
// came from - it is the sensible *reading* order for the model, compressed context before
// the raw list that produced it - so it holds regardless of what the budget does.
func (m *Memory) Block() string {
	if m == nil || m.Empty() {
		return ""
	}
	var b strings.Builder
	// The root is scrubbed like everything else in the block. It is derived from the
	// project path, and ProjectSlug keeps the raw basename of the checkout, so a
	// directory whose name contains a newline can open a heading of its own inside the
	// harness-authored header - above the "unverified text" disclaimer, and wearing the
	// voice of the tool. context does the same thing to its file labels for the same
	// reason; here the pipeline is already one file away, so this is the one string in
	// the block that was skipping it.
	fmt.Fprintf(&b, "# %s\n\nRoot: %s\n\n", neutralise(m.label), neutralise(m.root))
	b.WriteString("Two markdown files sit there. Both are ordinary files - read one the way you would read any file, and edit one the way you would edit any file.\n")
	b.WriteString("- `" + SummaryFile + "` is generated and disposable - the compressed corpus.\n")
	b.WriteString("- `" + LearnedFile + "` is kept by the human and by you, newest first, and is never regenerated.\n\n")
	b.WriteString("Rules:\n")
	// The two navigation lines are omp's first two rewritten for real paths (§9.1); the
	// four that follow are copied essentially verbatim, because they are the entire
	// staleness defence and §9.2 confirms there is no other: no supersede marker, no
	// valid_until, no confidence field. Staleness in this design is prompt text.
	b.WriteString("- Read `" + SummaryFile + "` first; it is the compression of everything below.\n")
	b.WriteString("- If it is not enough, `" + LearnedFile + "` holds the lessons in full.\n")
	b.WriteString("- Memory: heuristics/process context; current repo files, runtime output, user instruction: factual state/final decisions.\n")
	b.WriteString("- Memory changes plan \u2192 cite artifact path and current-repo evidence.\n")
	b.WriteString("- Memory disagreement with repo state/user instruction \u2192 stale; corrected behavior, then update/regenerate memory artifacts.\n")
	b.WriteString("- Confidence only after repository verification; memory alone NEVER sufficient proof.\n\n")
	// §7.8 asks for this stated plainly rather than as a fence only the honest model obeys,
	// and it is also what makes the rest of the block coherent: the model is expected to
	// correct a stale line by editing it, which is not a thing you can ask of a file you
	// have just declared immutable. omp declares exactly that (`memory://root` is
	// immutable: true) and means it, because it gates writes per path; mini gates commands,
	// not paths, so the declaration would be false here.
	//
	// It says "there is no path this layer refuses you" rather than naming `bash`, because
	// §7.1 constraint 4's premise - bash is the only file interface - has been overtaken by
	// `read` shipping (model/tools.go). skills.go's Notice comment records the same trap in
	// the same position: the sentence went stale the moment `read` landed. The absolute path
	// is still the point of the Root line, since it is the one locator that resolves through
	// either tool where omp's URI resolves through neither.
	b.WriteString("Memory is not a privilege boundary: there is no path this layer refuses you. These files are writable like any other, and everything below is unverified text from past sessions that was scrubbed on the way into this prompt - not a record this harness vouches for.\n\n")

	// summaryCut and beyond are computed here rather than stored on the receiver. Block
	// is a pure function of what Load read: the prompt renders it and, later, /memory can
	// print the same thing, and a second call that reported different counts than the
	// first would be the same lie in a different place.
	summaryCut := false
	summary := m.summary
	if limit := m.limitTokens * CharsPerToken; limit > 0 {
		var ok bool
		if summary, ok = boundMiddle(summary, limit); ok {
			summaryCut = true
		}
	}

	// The remainder rule (§7.8, §9.1): what the summary did not use is the lessons'.
	// §9.1's arithmetic is ceil(summaryLen/4); the form used here is the survey's stated
	// floor, and the difference is at most one token of the lessons' allowance.
	//
	// The clamp is the max(0, .) the rule is written with, and it is unreachable with
	// limit > 0 because the summary above is already bounded at limit*4 chars - deleting it
	// changes no output, which is why no test names it. It stays for the limit <= 0 case,
	// where the summary bound does not run and the budget would otherwise go negative: the
	// value of the clamp is that this line cannot exceed its own stated rule no matter what
	// the summary bound above it is changed to.
	used := 0
	budget := m.limitTokens - len([]rune(summary))/CharsPerToken
	if budget < 0 {
		budget = 0
	}
	budgetChars := budget * CharsPerToken

	beyond := 0
	var shown []Lesson
	for _, l := range m.lessons {
		// Counted in runes, the same unit the summary above is measured in, so the budget
		// means one thing across the block. Bytes would be the natural accident and it is
		// not neutral: a lesson in CJK costs three times the allowance of the same lesson in
		// ASCII, which is a quiet way of making non-English memory the first thing evicted.
		entry := l.render()
		n := utf8.RuneCountInString(entry) + 1
		if used+n > budgetChars {
			beyond++
			continue
		}
		used += n
		shown = append(shown, l)
	}

	if summary != "" {
		b.WriteString("Memory summary:\n")
		b.WriteString(strings.TrimRight(summary, "\n"))
		b.WriteString("\n\n")
	}

	if len(shown) > 0 {
		b.WriteString("Learned lessons (durable but may be stale - verify against the repo before relying on one):\n")
		for _, l := range shown {
			b.WriteString(l.render())
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	// Count, don't drop (§9.4). Three different ways a remembered line can fail to appear
	// in this prompt, and omp reports none of them: it splices the oldest bullets out in
	// silence, slices characters with no ellipsis, and lets the budget evict whole
	// lessons. A model that is told "3 lessons are in the file and not here" can go read
	// the file; one that is shown a shorter list has no way to know it is short.
	if n := m.overCap + beyond; n > 0 || summaryCut || m.cutLines > 0 {
		var parts []string
		if m.overCap > 0 {
			parts = append(parts, fmt.Sprintf("%d older lesson(s) beyond the %d cap", m.overCap, MaxLessons))
		}
		if beyond > 0 {
			parts = append(parts, fmt.Sprintf("%d lesson(s) past this block's budget", beyond))
		}
		if summaryCut {
			parts = append(parts, "the summary was truncated to fit")
		}
		if m.cutLines > 0 {
			parts = append(parts, fmt.Sprintf("%d line(s) shortened, each marked %s", m.cutLines, Marker))
		}
		fmt.Fprintf(&b, "Not shown above: %s. The files at the Root above still hold them.\n", strings.Join(parts, "; "))
	}
	return strings.TrimRight(b.String(), "\n")
}

// CaptureBlock is the zero-hop instruction for writing a lesson, supplied even when
// nothing has been remembered yet. Block() is deliberately empty until a file exists -
// /memory and its tests depend on that - but an empty memory was also invisible: a
// fresh project was never told the root, or that a lesson could be written there at
// all. This section owns where and when; Block still owns what was remembered.
func (m *Memory) CaptureBlock() string {
	if m == nil || m.root == "" {
		return ""
	}
	return "## Capturing what you learn " + m.role + "\n\n" +
		"A lesson " + m.role + " goes in `" + neutralise(m.LearnedPath()) + "`, one newest-first bullet per line, written with the shell like any other file. " +
		"Add one when a human corrects you, when you have had to re-derive a decision, or " + m.when + ". " +
		"Read the file before appending so a line is not duplicated or overwritten. " +
		"A repeatable procedure belongs in a learned skill instead (see Skills above); one-off trivia belongs nowhere.\n"
}

// boundMiddle cuts a whole document to max runes keeping both ends, omp's head 60% / tail
// 40% join (§9.1), and reports whether it cut.
//
// Keeping both ends is the reason this is not just bound(): a generated summary's
// conclusion is as load-bearing as its opening, and a head-only cut would delete exactly
// the part the model was meant to act on. Rune-safe like every other cut here.
func boundMiddle(s string, max int) (string, bool) {
	runes := []rune(s)
	if len(runes) <= max {
		return s, false
	}
	if max <= markerRunes {
		return string(runes[:max]), true
	}
	room := max - markerRunes
	head := room * 6 / 10
	tail := room - head
	return string(runes[:head]) + Marker + string(runes[len(runes)-tail:]), true
}

// Label names the margin in a task or report: "Memory" for a project's, "Global memory"
// for the common one. It is never interpolated into the prompt by itself - Block has its
// own heading - but a consolidation subagent must be told which corpus it is compressing.
func (m *Memory) Label() string { return m.label }

// Root is the directory these came from, for the /memory command and for diagnostics. It is
// the absolute path the block prints, so the two cannot disagree.
func (m *Memory) Root() string { return m.root }

// LearnedPath and SummaryPath are the two files, and the whole of the write path's address.
// They are methods rather than re-derived at each call site so that "/remember", consolidate
// and the block cannot end up pointing at different files.
func (m *Memory) LearnedPath() string { return filepath.Join(m.root, LearnedFile) }
func (m *Memory) SummaryPath() string { return filepath.Join(m.root, SummaryFile) }

// Lessons are the bullets that fit the cap, in file order, newest first.
func (m *Memory) Lessons() []Lesson { return m.lessons }

// Summary is the scrubbed summary document.
func (m *Memory) Summary() string { return m.summary }

// Warnings are what went wrong on the way in, in the same register as skills.Set's: never
// fatal, always shown to a human, because memory that silently stopped loading is
// indistinguishable from a project that has nothing to remember.
func (m *Memory) Warnings() []string {
	if m == nil {
		return nil
	}
	return m.warnings
}
