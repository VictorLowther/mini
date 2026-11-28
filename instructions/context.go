// Package instructions finds the instruction files that arrive with the checkout: the
// human-owned markdown that tells an agent how this repository, or this operator, wants
// work done.
//
// mini had none of it. docs/skills-memory-survey.md §1.6 found no persistent-instruction
// mechanism of any kind while §4.1 found one in every peer surveyed, so this is the gap
// with the most evidence behind it. What is mini-specific is the seam: this package
// *finds* files and names them. It does not read them.
//
// Not reading them is the design, not an omission. Injecting bodies puts prose the model
// never asked for into the fixed prefix of every session and every subagent - paid for
// whether or not it is relevant, stale the moment the file changes, and sitting above the
// harness's own instructions in the one part of the context that outranks everything else.
// A pointer costs a line, is acted on only when the task needs it, and a file opened with
// `read` is current at the moment it is read rather than at the moment the session began.
// See List in render.go for the text this produces.
//
// Two deliberate non-goals, both from §7.5's explicit out-list. There is no `@import`:
// two harnesses spent 300-500 lines each on reference parsing, cycle detection and a ReDoS
// guard at 128 KiB, for a convenience a reader with a shell tool can approximate. And
// there is no directory-walked context path: crush walks a context directory recursively
// with no size cap and no extension filter, which is the failure mode §2.1 exists to
// record. Both candidate names are treated as files at one path per directory, or absent.
package instructions

import (
	"os"
	"path/filepath"
	"strings"
)

// The file names looked for in every directory of the walk, general to specific. Both are
// reported when both exist (§4.1: every peer reads all of them; oh-my-pi's stop at the
// first non-empty file is the one dissenting rule and it is not followed).
//
// AGENTS.md first because every agent except Claude has standardised on it, and it is the
// one likely to carry prose written for every tool rather than for one of them; CLAUDE.md
// second because it is the other name a real repository actually ships.
//
// There is deliberately no MINI.md. A third name would be a mini-only convention asking a
// repository to maintain a file for one tool, which is the cost AGENTS.md exists to avoid.
var FileNames = []string{"AGENTS.md", "CLAUDE.md"}

// fallbackNames are the repository's own human documentation, reported only when the
// walk found no agent-specific instruction file anywhere. They are named, never read:
// the point is to tell the model where this project describes itself so it can decide
// whether that is worth a read, not to spend its context on all of it.
//
// Only the repository root is examined, and only these stems, because "interesting
// top-level documentation" is otherwise unbounded. This repository's own docs/ is 1.2 MB
// across 15 files, which is the argument for stopping at the root: the entry point is one
// README, and everything past it is reachable from there by a reader who needs it.
var fallbackNames = []string{
	"README", "CONTRIBUTING", "BUILDING", "DEVELOPMENT", "HACKING", "INSTALL", "USAGE",
}

// userDirName is mini's own state directory name. The user file is found under
// $HOME/.mini rather than under config.StateDir() on purpose: MINI_STATE_DIR is a
// development and test redirect, and an operator's standing instructions should not
// evaporate because one is set.
const userDirName = ".mini"

// Origins say who wrote a file, which is what makes the precedence sentence checkable by
// the model rather than a matter of luck. §7.3.3: an injected instruction is at least
// attributable.
const (
	OriginUser    = "user"    // ~/.mini/AGENTS.md, the operator's own
	OriginProject = "project" // found by walking the checkout
	// OriginDocs is not another author of instructions. It marks repository
	// documentation offered as a fallback, so the model can tell a file someone wrote
	// for agents from one it did not.
	OriginDocs = "docs"
)

// Found is one instruction file that exists. There is deliberately no content field: this
// package does not read the file, and a caller that wanted the bytes would use `read`.
type Found struct {
	Path   string
	Origin string
}

// Set is one discovery: the files to point at, in the order they should be weighed, plus
// what went wrong.
//
// It is a plain value and not a watcher. Discover runs once per session, so a file created
// or edited mid-session is not seen until the next one - except that the model can always
// go and read it, which is the advantage of pointing rather than pasting.
type Set struct {
	files    []Found
	warnings []string
	// fallback records that the listed files are repository documentation rather than
	// agent instructions, which is a fact the reader has to be told.
	fallback bool
}

// Fallback reports whether the files were found by the documentation fallback rather than
// as agent-specific instructions.
func (s *Set) Fallback() bool { return s != nil && s.fallback }

// Discover finds the instruction files for one session.
func Discover(workdir, project, homeDir string) *Set {
	s := &Set{}
	for _, c := range Candidates(workdir, project, homeDir) {
		if exists(c.Path) {
			s.files = append(s.files, Found{Path: c.Path, Origin: c.Origin})
		}
	}
	if s.hasProjectFile() {
		return s
	}
	// Nothing in the checkout claims to be instructions for an agent. The operator's own
	// file, if any, is kept: it says how they like to work, which is true of this
	// repository but was not written for it. What is missing is repository-specific
	// context, and the only honest pointer to that is the documentation the repository
	// maintains for humans.
	//
	// The trigger is repository scope rather than "the list is empty", because an operator
	// file that exists while the repo says nothing would otherwise hide the only
	// description of what this project is.
	var docs []Found
	for _, c := range DocumentationCandidates(project, workdir) {
		if exists(c.Path) {
			docs = append(docs, Found{Path: c.Path, Origin: OriginDocs})
		}
	}
	// Only say what this is if there is anything to say about. Setting the flag before the
	// search made the block claim the session was being handed repository documentation in
	// the case where there was none, about a list whose only entry was the operator's own
	// deliberately-authored file.
	s.files = append(s.files, docs...)
	s.fallback = len(docs) > 0
	return s
}

// hasProjectFile reports whether any project-scoped instruction file was found.
func (s *Set) hasProjectFile() bool {
	for _, f := range s.files {
		if f.Origin == OriginProject {
			return true
		}
	}
	return false
}

// Candidate is one path worth checking, in report order.
type Candidate struct {
	Path   string
	Origin string
}

// Candidates lists the paths to check: the operator's own file first, then the walk from
// the project root down to workdir, general to specific.
//
// Missing files stay in the list - Discover filters them - because three misses per
// directory is the normal case and warning on one would be noise. A missing or unrelated
// project root degrades to workdir alone rather than walking upward forever: the stop
// condition is the root marker, exactly as codex refuses to read past `.git`, and with no
// marker nothing says where the project ends.
func Candidates(workdir, project, homeDir string) []Candidate {
	var out []Candidate
	if homeDir != "" {
		// Every candidate name at user scope, not just the first: an operator who keeps
		// their standing instructions in CLAUDE.md is not a special case.
		for _, name := range FileNames {
			out = append(out, Candidate{filepath.Join(homeDir, userDirName, name), OriginUser})
		}
	}
	for _, dir := range rootFirst(workdir, project) {
		for _, name := range FileNames {
			out = append(out, Candidate{filepath.Join(dir, name), OriginProject})
		}
	}
	return dedupe(out)
}

// DocumentationCandidates lists the top-level human documentation of one repository, in
// the order a reader would want it: entry point, then how to build it, then how to
// contribute.
//
// Only the repository root is examined and only these stems match, ignoring case and
// requiring a documentation extension or none - `readme.go` is source, not a readme, and
// `README.md.old` is a backup. The list itself is the bound: CHANGELOG, LICENSE and
// CODE_OF_CONDUCT are excluded because they say nothing about building or changing the
// code, and a repo that maintains all seven of these has that much to say.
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
		return nil // no readable root means nothing to fall back to either
	}
	var out []Candidate
	for _, want := range fallbackNames {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if documentationNamed(want, e.Name()) {
				out = append(out, Candidate{filepath.Join(dir, e.Name()), OriginDocs})
			}
		}
	}
	return out
}

// documentationNamed matches a directory entry against one stem, case-insensitively, with
// a documentation extension or none. Extension matching is what makes this a file test
// rather than a substring test: the bare stem is how README appears in C/C++ projects, and
// a source file named readme.go must not qualify.
func documentationNamed(want, name string) bool {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	switch strings.ToLower(filepath.Ext(name)) {
	case ".md", ".rst", ".txt", ".adoc", ".markdown", "":
	default:
		return false
	}
	up := strings.ToUpper(stem)
	w := strings.ToUpper(want)
	// README, README_zh, README-legacy: the stem or a prefixed variant of it. Exact match
	// plus a separator suffix, so SOMETHING_README does not qualify.
	return up == w || strings.HasPrefix(up, w+"-") || strings.HasPrefix(up, w+"_")
}

// exists is a stat for a regular file. Directories named AGENTS.md are a mistake or a
// trap; either way they are not instructions.
func exists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// rootFirst returns dir and each parent up to and including root, furthest first - the
// order the list is reported in, since "general then specific" is the unanimous rule and
// the more specific file is the one the reader should weigh last.
//
// An unrelated or empty root degrades to the starting directory alone. Walking upward
// forever is the failure mode codex refuses by stopping at `.git`, and here the only
// thing that says where the project ends is the root the caller resolved.
func rootFirst(dir, root string) []string {
	if dir == "" {
		return nil
	}
	dir = filepath.Clean(dir)
	var out []string
	reached := false
	for {
		out = append(out, dir)
		if root != "" && strings.EqualFold(dir, filepath.Clean(root)) {
			reached = true
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break // the filesystem root, with no match
		}
		dir = parent
	}
	if !reached && root != "" && !within(out[0], root) {
		// The named root does not contain the working directory: a submodule, a
		// symlink resolved twice, a stale project path. One directory is the honest
		// answer; the whole filesystem is not.
		out = out[:1]
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// within reports whether dir sits under root, comparing symlink-resolved paths so a
// caller that resolved one side and not the other still gets a true answer.
func within(dir, root string) bool {
	d, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return false
	}
	r, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return false
	}
	return d == r || strings.HasPrefix(d, r+string(filepath.Separator))
}

// dedupe collapses candidates that name the same file through different spellings.
//
// Resolution goes through EvalSymlinks because host resolves the cwd that way on the way
// to projectOf and takes os.UserHomeDir() raw, so on any machine where one of them is a
// symlink - every macOS temp dir, any home under a mount point - the operator's file
// arrives as both /var/... and /private/var/.... A literal comparison reports it twice,
// and a file listed twice is a file the model reads twice. Falling back to the literal is
// right for the normal case: an absent final component does not resolve, and two spellings
// of nothing cost nothing to keep.
func dedupe(in []Candidate) []Candidate {
	seen := map[string]bool{}
	out := make([]Candidate, 0, len(in))
	for _, c := range in {
		key := c.Path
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
