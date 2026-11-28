// Package context loads the instruction files that arrive with the checkout: the
// human-owned markdown that tells the agent how this repository, or this operator,
// wants work done.
//
// mini had none of it. docs/skills-memory-survey.md §1.6 found no persistent-instruction
// mechanism of any kind while §4.1 found one in every peer surveyed, so this is the gap
// with the most evidence behind it and the least design freedom: the roots, the order,
// the caps and the precedence sentence are all settled by what already works elsewhere
// (§7.5). What is mini-specific is the shape of the seam. This package reads and
// renders; it does not know about the prompt, the template, the config ladder or when
// it is called. That keeps §7.1 constraint 1 honest - a preference layer is not a tool,
// so it costs nothing per turn beyond the text it produces - and it keeps the one
// writer of agent/ and config/ free to wire it in without touching anything here.
//
// Two deliberate non-goals, both from §7.5's explicit out-list. There is no `@import`:
// two harnesses spent 300-500 lines each on reference parsing, cycle detection and a
// ReDoS guard at 128 KiB, for a convenience a reader with a shell tool can approximate.
// And there is no directory-walked context path: crush walks a context directory
// recursively with no size cap and no extension filter, which is the failure mode §2.1
// exists to record. Both candidate names are read as files, at one path per directory,
// or not at all.
package context

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// The file names tried in every directory of the walk, general to specific. Both are
// read when both exist (§4.1: concatenation is unanimous; oh-my-pi's stop at the
// first non-empty file is the one dissenting rule and it is not followed).
//
// AGENTS.md first because every agent except Claude has standardised on it, and it is
// the one likely to carry prose written for every tool rather than for one of them;
// CLAUDE.md second because it is the other name a real repository actually ships, and
// a repository that wrote instructions for Claude should have them read here too.
//
// There is deliberately no MINI.md. A third name would be a mini-only convention asking
// a repository to maintain a file for one tool, which is the cost AGENTS.md exists to
// avoid, and it would compete with the two that already exist for the same job. Repos
// that want to say "and here is how to drive mini" say it in AGENTS.md.
var FileNames = []string{"AGENTS.md", "CLAUDE.md"}

// MaxFileBytes bounds how much of one file is ever read. It is not a prompt budget and
// is deliberately three orders of magnitude above anything a repository checks in,
// which is the same distinction skills.maxBodyRead draws: a bound that stops a symlink
// at a multi-gigabyte log from being slurped at startup, and nothing more.
//
// There is no longer a per-file or total token cap, and this is a departure from §7.5
// rather than a correction to it. The 8 KiB / 32 KiB figures are zero's, and zero's
// design goal is packing the most functionality into the smallest context it can get
// away with - for which a hard cap on uncontrolled prose is exactly the right answer,
// which is why §7.8 kept per-item caps deliberately after deleting the aggregate
// budget ("mini does not ration the static prefix, so each block gets its own per-item
// validity cap and nothing else"). What does not transfer is the premise. mini runs
// local models on windows that are not the scarce resource: even the pessimistic
// DefaultContextWindow of 262144 makes this repository's 18 KB README 0.8% of the
// context, and the operators here run at half a million or more. A cap tuned to a
// 32k-class budget spends the same 0.8% to discard 56% of a file.
//
// The memory block keeps a token budget and this package deliberately does not, which
// is an asymmetry rather than an oversight: a budget on content that accretes forces
// someone to re-prioritise it, while a budget on instructions someone authored only
// withholds the tail of them. The argument is on the constants in memory/memory.go.
//
// And what it discards is the expensive part. The cut falls at the end, and an
// AGENTS.md is conventionally front matter, then prose, then the rules - so the cap
// kept the introduction and dropped the instructions. That is worse than reading
// nothing, because the block still asserts that it delivered the file.
//
// If mini ever ships a small-context target, this is the place it comes back, and it
// should come back as a per-block cap on the *narrative* parts rather than a blunt
// tail cut.
//
// What replaces the caps is reporting: the harness does not ration, it says what a file
// cost, so the number is available to whoever wrote it (§7.3.4 - the author measures,
// the harness reports).
const (
	MaxFileBytes = 1 << 20
	// SizeNoticeBytes is the threshold above which a fully-read file is named in the
	// log. Below it the number is noise; above it somebody should know, because
	// nothing stops it any more.
	SizeNoticeBytes = 64 << 10
)

// FallbackNames are the top-level documentation files read when a repository has no
// agent-specific instructions. Bounded by the list itself rather than a count: the
// prefixes below are chosen to be things that explain how to build or change the code,
// so a repo that maintains all of them has that much to say, and CHANGELOG, LICENSE,
// CODE_OF_CONDUCT and SECURITY.md - which are the files a busy root actually has and
// the ones that say nothing about either - are simply not on the list.
// userDirName is mini's own state directory name. The user file is found under
// $HOME/.mini rather than under config.StateDir() on purpose: MINI_STATE_DIR is a
// development and test redirect, and an operator's standing instructions should not
// evaporate because one is set. §7.1 constraint 7 is about where mini *writes*, and
// this file is one mini only reads.
const userDirName = ".mini"

// Origins say who wrote a file, which is what makes the precedence sentence
// checkable by the model rather than a matter of luck. §7.3.3: an injected
// instruction is at least attributable.
const (
	OriginUser    = "user"    // ~/.mini/AGENTS.md, the operator's own
	OriginProject = "project" // found by walking the checkout
	// OriginDocs is not an author of instructions, it is a different kind of
	// content: repository documentation read as a fallback. It exists so the
	// renderer can say so, because "the README says run make" is a description of
	// what humans do and "always run make" is an instruction, and collapsing the
	// two is how a documentation file quietly becomes policy.
	OriginDocs = "docs"
)

// fallbackPrefixes are the top-level documentation names read only when the
// repository has no agent-specific instructions at all. Narrow on purpose: a repo
// with an AGENTS.md has told us how to work in it and needs nothing else, and the
// files below are prose written for humans skimming a project page.
//
// Only the top level is examined - no docs/ crawl, no recursion. This repository's
// own docs/ directory is 1.2 MB across 15 files, which is the entire argument for
// stopping at the root: the interesting thing is usually one README, and everything
// past it is reachable from there by a reader who needs it.
var fallbackPrefixes = []string{
	"README", "CONTRIBUTING", "BUILDING", "DEVELOPMENT", "HACKING", "INSTALL", "USAGE",
}

// Candidate is one path that might hold instructions, in the order it would be
// rendered. Separating the candidate list from reading it is what makes the ordering
// rule testable without a filesystem, and what lets a later `/instructions` command
// print where mini looked without looking.
type Candidate struct {
	Path   string
	Origin string
}

// File is one instruction file that was read. Body is the normalised content with the
// per-file cap already applied, and Truncated says whether bytes were dropped - the
// marker itself belongs to the rendering, so a caller printing Body sees content and
// not markup.
type File struct {
	Path      string
	Origin    string
	Body      string
	Truncated bool
}

// Set is one discovery: the files to inject, in render order, plus what went wrong.
//
// It is a plain value and not a watcher. Render once per Run(), like the catalog
// (§7.5's cadence, §7.1 constraint 2): the system prompt is rendered once at Run and a
// resumed session replays the stored prompt verbatim, so an edit to an AGENTS.md
// mid-session changes nothing until the next Run. That is the documented behaviour of
// crush too, and it is the price of the property that matters more - nothing in the
// system prompt can invalidate a prompt cache mid-session, because nothing in it
// changes mid-session. The alternative, goose's per-turn re-read, would make a 32 KiB
// block of somebody else's prose a per-turn cache miss.
type Set struct {
	files    []File
	warnings []string
	// fallback records that the block contains repository documentation rather than
	// instruction files, which the renderer has to say out loud.
	fallback bool
}

// Fallback reports whether the block was filled from repository documentation
// because no agent-specific instruction file existed.
func (s *Set) Fallback() bool { return s != nil && s.fallback }

// Discover finds and reads the instruction files for one session.
//
// workdir is the session's directory, project its git root (empty when there is not
// one), and homeDir the user's home, which the caller resolves rather than reading
// here: the same reason skills.Roots takes them, so a test can aim at a sandbox
// instead of at whoever runs the suite.
func Discover(workdir, project, homeDir string) *Set {
	s := Load(Candidates(workdir, project, homeDir))
	if s.hasProjectFile() {
		return s
	}
	// Nothing in the checkout claims to be instructions for an agent. The operator's
	// own file, if any, is kept: it says how they like to work, which is true of this
	// repository but was not written for it. What is missing is repository-specific
	// context, and the only honest source for that is the documentation the
	// repository maintains for humans.
	//
	// The trigger is repository scope rather than "the block is empty", because a
	// ~/.mini/AGENTS.md that exists while the repo says nothing would otherwise
	// suppress the only description of what this project is.
	before := len(s.files)
	s.load(DocumentationCandidates(project, workdir))
	// Only say "this is documentation, not instructions" if there is documentation to
	// say it about. Setting the flag before the load made the block open by telling the
	// model that what follows is repository prose it should not trust, in the common
	// case of an operator file and a repo that ships neither an agent file nor any
	// top-level documentation at all - where the only thing in the block is the
	// operator's own standing instructions. That is the harness actively degrading the
	// one instruction source it does control.
	s.fallback = len(s.files) > before
	return s
}

// hasProjectFile reports whether any project-scoped file was actually read. Not
// whether one was a candidate: Candidates keeps missing files in the list because
// three misses per directory is normal, so asking the list would make the fallback
// dead code on every repository.
func (s *Set) hasProjectFile() bool {
	for _, f := range s.files {
		if f.Origin == OriginProject {
			return true
		}
	}
	return false
}

// DocumentationCandidates lists the top-level documentation of one repository, in the
// order a reader would want it: the entry point first, then how to build it, then how
// to contribute. Extensions are matched rather than full names because README sits
// equally often as .md, .rst, .txt or nothing at all, and matching the bare stem is
// what makes the list survive a repo that chose reStructuredText.
func DocumentationCandidates(project, workdir string) []Candidate {
	dir := project
	if dir == "" {
		dir = workdir
	}
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		// No readable root is not a finding: there is nothing to fall back to
		// either, and a warning here would fire on every session started from a
		// deleted directory.
		return nil
	}
	var out []Candidate
	for _, prefix := range fallbackPrefixes {
		for _, e := range entries {
			if e.IsDir() || !documentationNamed(prefix, e.Name()) {
				continue
			}
			out = append(out, Candidate{filepath.Join(dir, e.Name()), OriginDocs})
		}
	}
	return out
}

// documentationNamed matches a directory entry against one prefix, ignoring case and
// requiring a recognised documentation extension or none. The extension test is why
// this is not a simple HasPrefix: "README.md" and "readme" both count, and a source
// file called readme.go does not.
func documentationNamed(prefix, name string) bool {
	stem := name
	switch ext := strings.ToLower(filepath.Ext(name)); ext {
	case ".md", ".rst", ".txt", ".adoc", ".markdown", "":
		stem = strings.TrimSuffix(name, filepath.Ext(name))
	default:
		return false
	}
	if !strings.EqualFold(stem, prefix) && !strings.HasPrefix(strings.ToUpper(stem), prefix+"-") &&
		!strings.HasPrefix(strings.ToUpper(stem), prefix+"_") {
		return false
	}
	// CHANGELOG, CODE_OF_CONDUCT and friends are excluded by the prefix list, but
	// README.dev.md-style variants should not sneak past on the stem alone.
	return true
}

// Candidates lists the paths to read, user file first and then the walk from the
// project root down to workdir, general to specific.
//
// Missing files stay in the list - Load skips them silently, because three misses per
// directory is the normal case and warning on it would be noise. A missing or unrelated
// project root degrades to workdir alone rather than walking upward forever: the stop
// condition is the root marker, exactly as codex refuses to read past `.git`, and with
// no marker there is nothing that says where the project ends.
func Candidates(workdir, project, homeDir string) []Candidate {
	var out []Candidate
	if homeDir != "" {
		out = append(out, Candidate{filepath.Join(homeDir, userDirName, FileNames[0]), OriginUser})
	}
	for _, dir := range rootFirst(workdir, project) {
		for _, name := range FileNames {
			out = append(out, Candidate{filepath.Join(dir, name), OriginProject})
		}
	}
	return dedupe(out)
}

// rootFirst returns dir and each parent up to and including root, furthest first -
// the order the block is rendered in, since "general → specific" is the unanimous
// rule and the more specific file is the one the reader should weigh last.
func rootFirst(dir, root string) []string {
	if dir == "" {
		return nil
	}
	dir = filepath.Clean(dir)
	// Only a root that contains dir can end the walk. A caller that hands over an
	// unrelated root - a submodule, a symlink resolved twice - gets one directory
	// rather than a walk that never stops.
	if root == "" || !contains(root, dir) {
		return []string{dir}
	}
	root = filepath.Clean(root)
	var nearToFurthest []string
	for cur := dir; ; {
		nearToFurthest = append(nearToFurthest, cur)
		if cur == root {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			// The filesystem root. contains() above already guarantees root is
			// an ancestor of dir, so the break at cur == root should always
			// fire first; this one is here so a mistake in that predicate costs
			// a missed directory at startup rather than an infinite loop.
			break
		}
		cur = parent
	}
	out := make([]string, 0, len(nearToFurthest))
	for i := len(nearToFurthest) - 1; i >= 0; i-- {
		out = append(out, nearToFurthest[i])
	}
	return out
}

// contains reports whether dir is root or lives beneath it. Compared on cleaned,
// separator-terminated prefixes so that /repo-old never counts as inside /repo.
func contains(root, dir string) bool {
	root, dir = filepath.Clean(root), filepath.Clean(dir)
	if root == dir {
		return true
	}
	return strings.HasPrefix(dir, root+string(filepath.Separator))
}

// dedupe drops a repeated file, keeping the first occurrence. It matters in one real
// case: working inside ~/.mini itself, where the user file is also the cwd file, and
// reading it twice would double its weight against the total.
//
// Compared on resolved paths, not on the strings handed in, because the caller does not
// pass one spelling: host resolves the working directory with EvalSymlinks on the way to
// projectOf (cmd/mini/main.go:1535-1543) and takes os.UserHomeDir() as it comes, so on a
// machine where either is a symlink the same file arrives as /var/.../.mini/AGENTS.md and
// /private/var/.../.mini/AGENTS.md. A literal comparison reads it twice; §7.1 constraint
// 7 is right that paths have to be symlink-safe, and this is the place it bites.
func dedupe(in []Candidate) []Candidate {
	seen := make(map[string]bool, len(in))
	out := make([]Candidate, 0, len(in))
	for _, c := range in {
		key := c.Path
		// EvalSymlinks fails on a path with an absent final component, which is the
		// overwhelmingly common case here. Two spellings of a file that does not
		// exist cost nothing, so falling back to the literal is the right answer.
		if real, err := filepath.EvalSymlinks(c.Path); err == nil {
			key = real
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	return out
}

// Load reads candidates in order under the two caps.
func Load(candidates []Candidate) *Set {
	s := &Set{}
	s.load(candidates)
	return s
}

// load appends candidates to an existing Set. Split out of Load because Discover may
// read twice - instruction files, then documentation if there were none - and the two
// passes are one discovery, sharing warnings and render order rather than starting a
// fresh block. There is no total cap any more for them to double: MaxFileBytes bounds
// each file, and the second pass is counted by the first only in the sense that both
// append to the same Set.
func (s *Set) load(candidates []Candidate) {
	for _, c := range candidates {
		body, truncated, ok := s.read(c.Path, MaxFileBytes)
		if !ok {
			continue
		}
		s.files = append(s.files, File{Path: c.Path, Origin: c.Origin, Body: body, Truncated: truncated})
	}
}

// read takes at most budget bytes of one candidate, after normalising line
// endings. budget is always MaxFileBytes at the call sites; it is a parameter so the
// marker-width arithmetic below reads as bound-minus-marker.
//
// The read is bounded rather than read-then-refuse: a file is not looked at beyond the
// budget plus the one byte that proves it is longer, so an AGENTS.md symlinked at a
// multi-gigabyte log costs 8 KiB of memory instead of the machine. ok is false when the
// file contributes nothing, which is the common case (it does not exist) and is
// therefore not worth a warning; every other rejection warns.
func (s *Set) read(path string, budget int) (body string, truncated, ok bool) {
	st, err := os.Stat(path)
	if err != nil {
		return "", false, false // absent: normal, and the overwhelmingly common case
	}
	if !st.Mode().IsRegular() {
		// A directory called AGENTS.md is a mistake or a trap; either way it is
		// not instructions, and it must not be read the way a file is.
		kind := "not a regular file"
		if st.IsDir() {
			kind = "a directory"
		}
		s.warnf("skipped %s: it is %s", path, kind)
		return "", false, false
	}
	if st.Size() == 0 {
		// Empty is not missing. Someone made this file to say something and it
		// says nothing; that is worth one line to a human, and not worth a
		// heading in the prompt.
		s.warnf("skipped %s: it is empty", path)
		return "", false, false
	}
	raw, more, err := readPrefix(path, budget)
	if err != nil {
		s.warnf("skipped %s: %v", path, err)
		return "", false, false
	}
	text := normalize(raw)
	if !more {
		if st.Size() >= SizeNoticeBytes {
			// Nothing truncates it, so nothing is lost - but this many bytes now
			// sit in every prompt this project builds, subagents included, and
			// the only way anyone finds out is if something says so.
			s.warnf("%s contributed %d bytes of instruction text in full", path, st.Size())
		}
		return text, false, true
	}
	// Truncated - which now only happens past MaxFileBytes. The marker is paid for
	// out of the bound rather than added to it, so the bound is a ceiling on the
	// bytes that actually leave this package: a limit a marker can push past is not
	// a limit.
	cut := budget - len(TruncationMarker)
	// The caller never offers a budget smaller than the marker, so cut cannot go
	// negative; it can still sit past the text, because normalising CRLF and
	// stripping a BOM shrink what was read - a 34-byte budget can hold 17 bytes of
	// newline-terminated prose. Keep everything there is in that case.
	if cut > len(text) {
		cut = len(text)
	}
	// Cut on a rune boundary. The budget is a byte count, and a UTF-8 rune
	// straddling it would otherwise be split - invalid bytes in front of the
	// model, in a block it is being asked to obey. Back off to the start of the
	// rune the cut landed inside; that loses at most three bytes and zero
	// characters.
	for cut > 0 && cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut--
	}
	// The only way to arrive here is a file over MaxFileBytes, which is not a size
	// anyone writes on purpose. Say so plainly, because content really is being lost
	// and there is no longer any other cap that could have caused it.
	s.warnf("%s is %d bytes, over the %d-byte limit on reading one file; %d were read",
		path, st.Size(), MaxFileBytes, cut)
	return text[:cut], true, true
}

// readPrefix reads up to n+1 bytes, reporting whether more existed. The extra byte is
// the whole test for "over the cap"; reading the rest of the file to find out is what
// the bounded read is there to avoid.
func readPrefix(path string, n int) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	buf := make([]byte, n+1)
	n2, err := io.ReadFull(f, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = nil
	}
	if err != nil {
		return nil, false, err
	}
	return buf[:n2], n2 > n, nil
}

// normalize is what skills.parse does to a body before reading it: no BOM, no CRLF,
// so the block is the same bytes whichever editor saved the file.
func normalize(raw []byte) string {
	text := strings.TrimPrefix(string(raw), "\ufeff")
	return strings.ReplaceAll(text, "\r\n", "\n")
}

func (s *Set) warnf(format string, args ...any) {
	s.warnings = append(s.warnings, fmt.Sprintf(format, args...))
}

// Files are the files that will be rendered, in render order.
func (s *Set) Files() []File {
	if s == nil {
		return nil
	}
	return s.files
}

// Empty reports whether there is nothing to inject, which is the case that should cost
// the session nothing.
func (s *Set) Empty() bool { return s == nil || len(s.files) == 0 }

// Warnings are the diagnostics: files that were skipped, and files that were cut.
// They go to the log and to a human, never into the prompt - the model has the marker
// inline and needs no second account of it.
func (s *Set) Warnings() []string {
	if s == nil {
		return nil
	}
	return s.warnings
}
