// Package skills finds the instruction folders an agent may load on demand.
//
// A skill is a directory holding a SKILL.md: YAML frontmatter for `name` and
// `description`, then markdown instructions. The agent is shown only the names and
// descriptions — never the bodies — and reads a body with the bash tool when it
// decides a skill matches the task. That is progressive disclosure, and it is what
// makes the number of installed skills nearly free: docs/skills-memory-survey.md §1.1
// found every harness that supports skills converged on this shape, and §1.8 explains
// why a *general* method does not survive inside it and so belongs in the system prompt.
//
// Two rules from that survey shape this file. Parsing is lenient on purpose (§8, §12):
// a skill authored for another agent that trips a strict reader is still loaded, with a
// warning, because dropping it silently would hide a skill the user can see on disk.
// And there is no aggregate budget over the catalog (§7.3.4): mini runs against a local
// server with a large context, so how long a description is stays the author's decision.
// What the harness does keep is a per-skill *validity* check that produces warnings, and
// the precedence order, because both are correctness rather than taste.
package skills

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// FileName is the only file that makes a directory a skill. It is compared exactly,
// which is what every other implementation does; a `skill.md` is not a skill.
const FileName = "SKILL.md"

// Origins label where a skill came from, and they are printed into the catalog so a
// model — and a human reading /skills — can tell shipped instructions from the ones it
// wrote itself. §7.3.3 of the survey: an injected instruction is at least attributable.
const (
	OriginProject = "project" // checked in, shared with the team
	OriginUser    = "user"    // ~/.agents/skills and any configured dir
	// OriginLearned is one of mini's two agent-written roots. It is the directory's
	// answer, not the file's: a skill sitting there only becomes AgentAuthored - and
	// only gets labelled `mini-learned` - once its own frontmatter claims it (§7.10).
	OriginLearned = "learned"
	OriginBuiltin = "builtin" // shipped in the binary, re-extracted at startup (§7.11)
)

// LearnedMarker is the frontmatter claim that a skill's text was written by an
// agent rather than by a human:
//
//	metadata:
//	  origin: mini-learned
//
// It goes in `metadata` because that is the spec's extension point, a string map the
// guide tells vendors to use for exactly this (§8.1), whereas an invented top-level
// key is what crush, qwen and oh-my-pi each ended up carrying (§2.2). One marker,
// three uses (§7.10): what the agent may update, what the disuse sweep may archive,
// and what the catalog labels. Precedence is deliberately not a fourth use: the root
// decides that alone, because precedence by path is what makes Rule 1 cheap enough to
// be total and impossible to argue out of.
const LearnedMarker = "mini-learned"

// skipDirs are the directories no skill lives in. crush scans with no ignore rules at
// all, which is how a walk over a real checkout spends its time in a vendor tree; goose
// skips only its VCS dirs. Both are cheap to beat.
var skipDirs = map[string]bool{"node_modules": true, ".git": true, ".hg": true, ".svn": true, "__pycache__": true}

// maxBodyRead bounds what one SKILL.md may cost to look at. It is not a prompt budget:
// a 1 MiB "skill" is a mistake or an attack rather than a large instruction file, and
// reading it into memory during a directory walk is the part worth refusing.
const maxBodyRead = 1 << 20

// Skill is one discovered skill. Body is read at discovery so that listing a skill
// never needs a second stat, and so the notice path can tell "changed" from "unchanged"
// by content rather than by mtime.
type Skill struct {
	Name        string
	Description string
	Body        string
	Dir         string // the skill's own directory; relative paths inside it resolve here
	Path        string // .../SKILL.md, which is what the catalog hands the model to read
	Origin      string // one of the Origin* constants, from the root it was found under
	Root        string // the root this skill was found under

	// Marker is the raw `metadata.origin` claim about who wrote the text ("" when
	// the file says nothing), and it is orthogonal to Origin on purpose. Origin is
	// whose directory this is, so it decides who keeps the name; Marker is who wrote
	// the prose, so it decides who may rewrite it. Neither implies the other: a human
	// can drop a file in a learned root, and a model with bash can, disobeying the
	// prompt, write into a human one. Rule 1 is what makes the second case harmless.
	Marker string

	// ShadowedBy is the skill that kept this name. Discover sets it and nothing
	// parses it; it is nil for every skill in All().
	ShadowedBy *Skill
}

// Root is a directory to scan, with the origin its contents carry.
type Root struct {
	Dir    string
	Origin string
}

// Set is one scan's result: the skills the model is offered, plus what went wrong.
//
// It is a plain value, not a live watcher. Re-running Discover on a Set's roots is how
// the loop notices a skill added mid-session (§7.3.6), which is cheap enough to prefer
// over any invalidation logic — goose caches nothing at all for the same reason.
type Set struct {
	roots    []Root
	all      []*Skill
	shadowed []*Skill
	warnings []string
}

// ProjectSlug names a checkout's private state directory. It is a path with a hash
// suffix, so it stays recognisable to a human clearing it out while remaining injective:
// omp folds `/` to `-` and so maps `/a/b-c` and `/a/b/c` to the same directory, which is
// a silent cross-project memory leak (§9.4 of the survey).
func ProjectSlug(project string) string {
	if project == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(project))
	base := filepath.Base(filepath.Clean(project))
	if base == string(filepath.Separator) || base == "." || base == "" {
		base = "root"
	}
	return fmt.Sprintf("%s-%s", base, hex.EncodeToString(sum[:6]))
}

// Roots returns the scan list in precedence order, first wins on a name collision.
//
// This is the order things are *rendered* in, and the tie-break inside one class of
// content. It is not what protects a human's skill: Discover claims names in two
// passes, so a learned root loses a name to any human root wherever it sits here.
// Keeping those two apart is what lets the render order stay a product decision —
// the model reads the human's own skills first and the shipped ones last — while
// Rule 1 stays a property of the dedupe rather than of the order below (§7.10).
//
// The order is human before agent-authored before shipped, and inside each class the
// more specific scope first. Two product rules it encodes: `.agents/skills` is read at
// both scopes because it is the cross-agent convention (the Agent Skills guide calls it
// "the widely-adopted convention"), and nothing here is a directory mini writes into a
// checkout — the learned roots are under stateDir, keyed by project, per §7.1 constraint
// 7. Missing roots are not an error; they contribute no skills.
func Roots(workdir, project, stateDir, homeDir string, extra []string) []Root {
	var out []Root
	// Project scope, nearest directory first: a skill beside the code being worked on is
	// more specific than one at the repository root, and "first wins" only means
	// something once the walk order is stated. Capped so a deep tree cannot make the
	// startup scan unbounded (the guide's own advice, §7.3.1).
	for _, d := range projectAncestors(workdir, project, maxRootAncestors) {
		// Both vendor directories at every level, .agents first so that a skill
		// published under the cross-agent convention wins the name over a copy of
		// the same skill installed for one tool. The order is the only place that
		// claim is made, and the comment on skillDirNames says why it is that way
		// round.
		for _, sub := range skillDirNames {
			out = append(out, Root{Dir: filepath.Join(d, sub, "skills"), Origin: OriginProject})
		}
	}
	if homeDir != "" {
		// The user's own collections, same order and same reason: this is where
		// skills installed by other compliant agents land, and a Claude-scoped
		// collection is the one most of our peer set actually populates today.
		for _, sub := range skillDirNames {
			out = append(out, Root{Dir: filepath.Join(homeDir, sub, "skills"), Origin: OriginUser})
		}
	}
	for _, e := range extra {
		if e == "" {
			continue
		}
		if abs, err := filepath.Abs(expandHome(e, homeDir)); err == nil {
			out = append(out, Root{Dir: abs, Origin: OriginUser})
		}
	}
	if stateDir != "" {
		// Agent-authored content, keyed by project but stored outside the checkout. The
		// paths come from learned.go so that the promotion between them and the archive
		// each of them ages into cannot spell a different join from the one scanned here.
		if l := (Learned{StateDir: stateDir, Project: project}); l.ProjectRoot() != "" {
			out = append(out, Root{Dir: l.ProjectRoot(), Origin: OriginLearned})
		}
		out = append(out,
			Root{Dir: LearnedRoot(stateDir), Origin: OriginLearned},
			// Shipped content. Its precedence is last on purpose: this directory is
			// re-extracted from the binary at startup, so it cannot be the place a
			// user puts an override — the override has to be a file they own.
			Root{Dir: BuiltinRoot(stateDir), Origin: OriginBuiltin})
	}
	return out
}

// agentsDir is the cross-agent directory name. The Agent Skills spec deliberately does
// not mandate where skills live; the guide that does call this the "widely-adopted
// convention for cross-client skill sharing", and scanning it is what makes an installed
// skill visible to every compliant agent rather than only to the one that put it there.
const agentsDir = ".agents"

// claudeDir is the other directory a real checkout ships skills in. It is not a
// convention mini endorses - it is one vendor's private path - but it is by far the
// most populated skills directory on a machine with any agent history on it, and a
// skill someone has already installed and paid for should not be invisible because it
// arrived through a different door. Reading it costs a stat per root that is absent.
const claudeDir = ".claude"

// skillDirNames is the scan order inside one scope: the cross-agent directory wins a
// shared name over the vendor one. Listed once so the project walk and the user scope
// cannot drift into disagreeing about precedence, which is the same failure
// learned.go's roots exist to prevent between promotion and the archive.
var skillDirNames = []string{agentsDir, claudeDir}

// maxRootAncestors bounds the project walk. Four is enough for a monorepo package
// several levels below the root without turning startup into a walk of the filesystem.
const maxRootAncestors = 4

// projectAncestors returns dir and each parent up to and including root, nearest first.
// An empty or unrelated root degrades to the single directory.
func projectAncestors(dir, root string, limit int) []string {
	if dir == "" {
		return nil
	}
	var out []string
	cur := filepath.Clean(dir)
	for {
		out = append(out, cur)
		if len(out) >= limit {
			break
		}
		if root != "" && strings.EqualFold(cur, filepath.Clean(root)) {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return out
}

func expandHome(p, home string) string {
	if home == "" || (p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, "~"+string(filepath.Separator))) {
		return p
	}
	return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), string(filepath.Separator)))
}

// Discover scans roots and returns the skills to advertise, in precedence order.
//
// Names are claimed in two passes, and that is Rule 1 (§7.10) rather than an
// implementation detail: a learned skill may not hold a name any human root also
// holds, so the human roots take the first pass over the names and the learned roots
// claim what is left, whatever order Roots() returns them in. One pass would make
// "the human wins" a consequence of scanning order, and §10.2 prices that: qwen
// guards its directories hard and still lets a project-scope agent skill shadow a
// human user-level skill, because the identity the model acts on is the frontmatter
// `name` and nothing compared it. The loser is kept, marked and reported rather than
// freed, because a file on disk that is doing nothing and says so is a solvable
// problem, and one that says nothing is not (§8.2: warn on every shadow).
//
// Within a pass the older rule stands, since it is the guide's own: project overrides
// user, first root wins. A human shadowing their own skill with a repository's copy is
// a choice they made twice, and not this function's business.
func Discover(roots []Root) *Set {
	s := &Set{roots: roots}
	var found, human, learned []*Skill
	for _, r := range roots {
		for _, sk := range s.scanRoot(r) {
			found = append(found, sk)
			if sk.Origin == OriginLearned {
				learned = append(learned, sk)
			} else {
				human = append(human, sk)
			}
		}
	}
	owner := map[string]*Skill{}
	for _, pass := range [][]*Skill{human, learned} {
		for _, sk := range pass {
			s.claim(owner, sk)
		}
	}
	// Emit in scan order, not claim order. Splitting the roots by class is how the
	// human roots get first refusal on every name; emitting by class instead would
	// float the shipped root above the agent's own and reorder the catalog a prompt
	// cache is keyed on every time a learned skill appeared or lost a name. §7.10's
	// "list human roots first and builtins last" is a property of this loop, and it
	// holds whether or not anything was shadowed.
	for _, sk := range found {
		if sk.ShadowedBy == nil {
			s.all = append(s.all, sk)
		}
	}
	return s
}

// claim gives sk its name when nobody holds it, and records the collision on the loser
// otherwise. Out of Discover so that "who wins a name" has exactly one answer here.
func (s *Set) claim(owner map[string]*Skill, sk *Skill) {
	prev, taken := owner[sk.Name]
	if !taken {
		owner[sk.Name] = sk
		return
	}
	// prev is the winner and sk the loser: the passes run in winning order, so
	// whatever is already in the map claimed the name first. Getting this backwards
	// sends a user hunting for an override that does not exist, which is the exact
	// confusion this warning exists to prevent.
	sk.ShadowedBy = prev
	s.shadowed = append(s.shadowed, sk)
	rule := ""
	if sk.Origin == OriginLearned && prev.Origin == OriginBuiltin {
		// A different failure with a different remedy, and the one line that would
		// otherwise send the author hunting for a precedence bug. §7.10 puts learned
		// above shipped on the ladder; this build ranks shipped first deliberately, so
		// the contract has to be that an agent never takes a shipped methodology name
		// in the first place. Say the remedy, not the rule.
		s.warnings = append(s.warnings, fmt.Sprintf(
			"skill %q in %s is not loaded: a skill shipped with mini already uses that name. "+
				"Rename it - do not reuse a shipped name - or the file will sit in a scanned "+
				"root and never run", sk.Name, dirLabel(sk)))
		return
	} else if sk.Origin == OriginLearned && prev.Origin != OriginLearned {
		// Only when a human root is the winner. Said out loud because a reader
		// of this line will assume the ordinary "project shadows user" reading and
		// go looking for a bug in a precedence table, and the two cases need
		// different advice: one tells the agent to move its file, the other tells
		// a human that their repository's copy beats their home copy on purpose.
		rule = " (human roots always win the name: §7.10 Rule 1)"
	}
	s.warnings = append(s.warnings, fmt.Sprintf(
		"skill %q in %s is shadowed by %s%s", sk.Name, dirLabel(sk), dirLabel(prev), rule))
}

func dirLabel(sk *Skill) string {
	return fmt.Sprintf("%s (%s)", sk.Dir, sk.Origin)
}

// scanRoot lists one root one level deep. The flat layout is the spec's (a skill is a
// subdirectory containing SKILL.md) and it keeps precedence total; goose's unbounded
// recursion leaves the winner unspecified, which is worse than a shallower scan.
func (s *Set) scanRoot(r Root) []*Skill {
	entries, err := os.ReadDir(r.Dir)
	if err != nil {
		return nil // a missing root is "no skills", not a failure
	}
	var out []*Skill
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || skipDirs[name] {
			continue
		}
		dir := filepath.Join(r.Dir, name)
		if !isDir(dir) {
			continue
		}
		path := filepath.Join(dir, FileName)
		if !isRegular(path) {
			continue
		}
		sk, warns, err := parse(path, name, r)
		s.warnings = append(s.warnings, warns...)
		if err != nil {
			s.warnings = append(s.warnings, fmt.Sprintf("skipping %s: %v", path, err))
			continue
		}
		out = append(out, sk)
	}
	// ReadDir is already name-sorted, so within a root the lexicographically first
	// directory wins a duplicate name and the choice is reproducible (§2.1's defect in
	// crush, where path-sorting made precedence an accident).
	return out
}

func isDir(p string) bool {
	st, err := os.Stat(p) // Stat, not Lstat: a symlinked skill dir is a deliberate layout
	return err == nil && st.IsDir()
}

func isRegular(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// frontmatter is the subset of the Agent Skills frontmatter mini reads. Unknown keys are
// ignored rather than rejected — the closed schema that refuses them is why qwen needs
// three parsers kept in sync by comment (§2.2) — and the optional fields are parsed only
// so their length can be validated, not because anything acts on them yet.
//
// Metadata is a node rather than a map even though the spec calls it a string map
// (§8.1), because it is the field every vendor is told to use for its own extensions:
// no shape it holds may cost the skill. See frontmatter.claim for the one thing mini
// takes out of it (§7.10).
type frontmatter struct {
	Name          string    `yaml:"name"`
	Description   string    `yaml:"description"`
	License       string    `yaml:"license"`
	Compatibility string    `yaml:"compatibility"`
	Metadata      yaml.Node `yaml:"metadata"`
}

// claim is a skill's own statement about who wrote its text, read out of
// metadata.origin. Anything that is not a mapping holding a string says nothing, and
// says it silently: the field belongs to other people's tools, and mini has no business
// correcting how they use it.
func (fm *frontmatter) claim() string {
	var m map[string]any
	if err := fm.Metadata.Decode(&m); err != nil {
		return ""
	}
	if v, ok := m["origin"].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

var nameShape = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// parse reads one SKILL.md.
//
// The returned error means "this is not a skill" — no fence, no description, unreadable
// name, broken YAML — and matches the guide's two skip cases: a description is what the
// model selects on, so a skill without one cannot be offered. Everything else is a
// warning and a loaded skill, because dropping a skill the user can see on disk is the
// failure this file exists to avoid.
func parse(path, dirName string, r Root) (*Skill, []string, error) {
	var warns []string
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot read %s", path)
	}
	if len(raw) > maxBodyRead {
		return nil, nil, fmt.Errorf("%s is %d bytes, over the %d-byte limit for one skill", path, len(raw), maxBodyRead)
	}
	text := strings.TrimPrefix(string(raw), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")

	head, body, ok := splitFrontmatter(text)
	if !ok {
		return nil, warns, fmt.Errorf("no YAML frontmatter fence before %s", FileName)
	}

	var fm frontmatter
	if err := yaml.Unmarshal([]byte(head), &fm); err != nil {
		// The common cross-client break is an unquoted value holding a colon
		// ("description: Use when: the user asks about PDFs"), which the guide tells
		// readers to repair rather than reject. Retry once with every bare value
		// quoted before giving up.
		if err2 := yaml.Unmarshal([]byte(repairScalars(head)), &fm); err2 != nil {
			return nil, warns, fmt.Errorf("invalid frontmatter: %v", err)
		}
		warns = append(warns, fmt.Sprintf("skill %s: frontmatter needed quoting to parse (%v)", dirName, err))
	}

	name := strings.TrimSpace(fm.Name)
	if name == "" {
		name = dirName
	} else if !strings.EqualFold(name, dirName) {
		// The spec requires a match; the client guide deliberately relaxes it to
		// warn-and-load so skills written for other agents still arrive.
		warns = append(warns, fmt.Sprintf("skill %q: name does not match its directory %q", name, dirName))
	}
	if strings.ContainsAny(name, `/\`) {
		return nil, warns, fmt.Errorf("skill name %q contains a path separator", name)
	}
	if len(name) > 64 {
		warns = append(warns, fmt.Sprintf("skill %q: name is %d characters, over the 64-character limit", name, len(name)))
	}
	if !nameShape.MatchString(name) {
		warns = append(warns, fmt.Sprintf("skill %q: name is not lowercase letters, digits and single hyphens", name))
	}

	desc := strings.Join(strings.Fields(fm.Description), " ")
	if desc == "" {
		return nil, warns, fmt.Errorf("no description, so it cannot be offered to the model")
	}
	if len(desc) > 1024 {
		warns = append(warns, fmt.Sprintf("skill %q: description is %d characters, over the 1024-character limit", name, len(desc)))
	}
	if len(fm.Compatibility) > 500 {
		warns = append(warns, fmt.Sprintf("skill %q: compatibility is over 500 characters", name))
	}

	// The marker is read, never inferred: a directory says who owns the directory and
	// nothing about who typed the file. Where the two disagree, the disagreement is
	// the interesting part, so it is said out loud — a marker in a human root means
	// something wrote outside its roots, and the file will still behave as a human's
	// (never updated, never archived), which is the safe direction but should not be a
	// surprise (§7.10).
	marker := fm.claim()
	if marker != "" && r.Origin != OriginLearned {
		warns = append(warns, fmt.Sprintf(
			"skill %q: metadata.origin %q claims to be agent-written, but %s is a %s root, so mini will neither update nor archive it",
			name, marker, r.Dir, r.Origin))
	}

	return &Skill{
		Name: name, Description: desc, Body: strings.TrimSpace(body),
		Dir: filepath.Dir(path), Path: path, Origin: r.Origin, Root: r.Dir, Marker: marker,
	}, warns, nil
}

// splitFrontmatter returns the YAML block and the body. The fence must open the file and
// close before any body content, which is what makes a stray `---` in prose harmless.
func splitFrontmatter(text string) (head, body string, ok bool) {
	if !strings.HasPrefix(text, "---\n") {
		return "", "", false
	}
	rest := text[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", "", false
	}
	head = rest[:end]
	tail := rest[end+len("\n---"):]
	if nl := strings.Index(tail, "\n"); nl >= 0 {
		tail = tail[nl+1:]
	} else {
		tail = ""
	}
	return head, tail, true
}

// scalarLine matches a `key: value` line whose value is unquoted and holds another colon,
// which is valid YAML prose but not a valid plain scalar.
var scalarLine = regexp.MustCompile(`^(\s*[A-Za-z_][\w-]*:\s+)([^"'|>\[{].*:.*)$`)

func repairScalars(head string) string {
	lines := strings.Split(head, "\n")
	for i, l := range lines {
		if m := scalarLine.FindStringSubmatch(l); m != nil {
			val := strings.TrimRight(m[2], " ")
			lines[i] = m[1] + `"` + strings.ReplaceAll(val, `"`, `\"`) + `"`
		}
	}
	return strings.Join(lines, "\n")
}

// All returns the advertised skills, in precedence order: human roots first, shipped
// last, each root's skills by name. Order is a prompt-cache concern as much as a
// legibility one — a catalog that shuffles between builds invalidates the prefix for no
// reason — so it is derived from the root list rather than from map iteration.
func (s *Set) All() []*Skill { return s.all }

// Empty reports whether there is nothing to advertise.
func (s *Set) Empty() bool { return s == nil || len(s.all) == 0 }

// Shadowed returns the skills Discover hid because something else kept their name,
// each pointing at its winner. They reach no catalog, no snapshot and no change
// notice, which is the point: the identity the model acts on is the name, and a
// second entry under a name it cannot address is the ambiguous-routing failure §10.2
// credits codex with avoiding.
//
// A listing rather than a fourth copy of Warnings(), because the Skills menu has to
// say one specific sentence — "the skill your agent wrote is not the one that runs;
// this file is" — and it needs both paths and both origins to say it. Reconstructing
// that from prose is how a UI goes wrong in exactly the case the prose was written
// for.
func (s *Set) Shadowed() []*Skill {
	if s == nil {
		return nil
	}
	return s.shadowed
}

// Shadowed reports whether this skill lost its name to another one, and so is on disk
// but not in front of the model.
func (sk *Skill) Shadowed() bool { return sk != nil && sk.ShadowedBy != nil }

// AgentAuthored is the predicate behind two of the marker's three uses (§7.10): the
// skills the agent may rewrite, and the skills the disuse sweep may archive. Both
// halves carry weight, because they answer different questions — the marker says who
// wrote the prose, the root says whose directory it is.
//
// A marker in a human root therefore grants nothing. Rule 4's isolation line is
// "managed skills ONLY writable skills", so the writable set is a property of the
// root, and honouring a text claim to the other effect is how a marker becomes a way
// to escape it. Conversely a learned root without the marker is untouchable by the
// sweep, which renames directories with nobody watching and must never do that to a
// file a human dropped there; it still sits in a writable directory, which is all the
// harness can honestly say about it.
func (sk *Skill) AgentAuthored() bool {
	// Folded compare, not equality: the model writes this line by hand and will
	// capitalise it sometimes, and the claim is the fact, not its spelling.
	return sk != nil && strings.EqualFold(sk.Marker, LearnedMarker) && sk.Origin == OriginLearned
}

// Label is the origin string the catalog and /skills print, which is the marker's
// third use. It has to be in the text the model is shown because there is no write
// tool to enforce anything else: "update only what is labelled mini-learned" is the
// one clause of Rule 4 the harness can make checkable from the prompt alone.
//
// Nothing here reads it back. Precedence consults Origin and Origin alone, so a label
// can never change which skill a name resolves to — it can only tell the truth or lie
// about who wrote it.
func (sk *Skill) Label() string {
	if sk == nil {
		return ""
	}
	if sk.AgentAuthored() {
		return LearnedMarker
	}
	return sk.Origin
}

// IsSkillPath reports whether p lies under one of the roots this set was
// discovered from - the skill repositories themselves, not only a SKILL.md inside
// one. That is the useful boundary: a skill's references/ and scripts/ are named by
// the header and read next, and a window small enough to force paging through them
// has the same cost the relaxation is meant to remove.
//
// Comparison is on cleaned absolute paths with a separator boundary, so a root of
// /skills/go does not claim /skills/golang. Symlinks are not resolved: this gates a
// more generous read window, not a permission, so following one here would only
// widen a bound for a file the caller could already read.
func (s *Set) IsSkillPath(p string) bool {
	if s == nil || p == "" {
		return false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	abs = filepath.Clean(abs)
	for _, r := range s.roots {
		if r.Dir == "" {
			continue
		}
		root := filepath.Clean(r.Dir)
		if abs == root || strings.HasPrefix(abs, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// Warnings are the diagnostics from the last scan: malformed files, shadowed names,
// over-long fields. They are never fatal, and they belong in front of a human (§7.7) —
// a skill that fails to load and says nothing is indistinguishable from a skill the
// agent chose not to use.
func (s *Set) Warnings() []string {
	if s == nil {
		return nil
	}
	return s.warnings
}

// Catalog renders the model-visible listing, or "" when there is nothing to list.
//
// The empty case matters more than it looks: the caller puts this string straight into
// the system prompt, and zero's §3.1 test pins that a skill-less run reproduces the
// previous prompt byte for byte. Every field is escaped because descriptions are prose
// written by other people and the catalog is XML — and because a skill body that says
// `</available_skills>` would otherwise end the block it sits in.
func (s *Set) Catalog() string {
	if s.Empty() {
		return ""
	}
	var b bytes.Buffer
	b.WriteString("<available_skills>\n")
	for _, sk := range s.all {
		b.WriteString("<skill>\n")
		fmt.Fprintf(&b, "<name>%s</name>\n", esc(sk.Name))
		fmt.Fprintf(&b, "<description>%s</description>\n", esc(sk.Description))
		fmt.Fprintf(&b, "<location>%s</location>\n", esc(sk.Path))
		fmt.Fprintf(&b, "<origin>%s</origin>\n", esc(sk.Label()))
		b.WriteString("</skill>\n")
	}
	b.WriteString("</available_skills>")
	return strings.TrimRight(b.String(), "\n")
}

// catalogEsc escapes only what could break the catalog's structure: a description
// containing `</available_skills>` must not be able to end the block it sits in, and a
// bare `&` must not read as the start of an entity.
//
// html.EscapeString also turned every apostrophe and double quote into &#39; and &#34;.
// Element text needs neither, so the old behaviour cost a human-readable apostrophe
// three tokens per occurrence in a string that is re-sent to every session, subagents
// included - mini's own shipped authoring skill rendered "a skill&#39;s name" in the
// model's context for no reason but the wrong helper. Quotes would matter if these
// fields ever landed in an attribute; they do not, and adding one is when this changes.
var catalogEsc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func esc(s string) string { return catalogEsc.Replace(s) }

// AdvertisedSkill is one entry in the compact catalog the loop remembers it has shown
// the model. Path and Label are part of what was shown: the notice tells the model to read
// a skill "at the path shown", so a move with an unchanged description is still a change.
type AdvertisedSkill struct {
	Description string
	Path        string
	Label       string
}

// Snapshot is the compact form of a catalog: name to what the model was told. It is what
// the loop remembers it has already advertised, so a change can be reported once instead
// of re-advertised every turn (the same reason the catalog itself is not re-sent).
func (s *Set) Snapshot() map[string]AdvertisedSkill {
	out := map[string]AdvertisedSkill{}
	if s == nil {
		return out
	}
	for _, sk := range s.all {
		out[sk.Name] = AdvertisedSkill{Description: sk.Description, Path: sk.Path, Label: sk.Label()}
	}
	return out
}

// Delta is what changed between an advertised snapshot and the disk now.
type Delta struct {
	Added   []*Skill
	Updated []*Skill
	Removed []string
}

// Empty reports whether nothing moved, which is the overwhelmingly common case and the
// reason the caller appends nothing most turns.
func (d Delta) Empty() bool { return len(d.Added) == 0 && len(d.Updated) == 0 && len(d.Removed) == 0 }

// Diff compares the current set against what was last advertised.
func Diff(prev map[string]AdvertisedSkill, cur *Set) Delta {
	var d Delta
	seen := map[string]bool{}
	if cur != nil {
		for _, sk := range cur.all {
			seen[sk.Name] = true
			old, had := prev[sk.Name]
			now := AdvertisedSkill{Description: sk.Description, Path: sk.Path, Label: sk.Label()}
			switch {
			case !had:
				d.Added = append(d.Added, sk)
			case old != now:
				d.Updated = append(d.Updated, sk)
			}
		}
	}
	for name := range prev {
		if !seen[name] {
			d.Removed = append(d.Removed, name)
		}
	}
	sort.Strings(d.Removed) // a map range would make the notice text nondeterministic
	return d
}

// Notice is the harness-authored message body announcing a change.
//
// The system prompt is rendered once per session and a resumed session replays the stored
// one, so the catalog the model was given cannot be edited — but history is append-only,
// not immutable, and a boundary append is exactly how a job result arrives. This is the
// same trick oh-my-pi uses for the same constraint: keep the cached prefix byte-stable and
// tell the model what moved instead of rewriting what it already read (§3.6).
func Notice(d Delta) string {
	if d.Empty() {
		return ""
	}
	var b strings.Builder
	b.WriteString("<system-notice id=\"skills\">\n")
	// The notice says "read at the path shown" and names no tool. The system
	// prompt already says which tool reads a file, and a per-change notice that
	// repeated it would be a second place to be right - the reason the tool
	// listing is generated from the advertised set rather than written out
	// (model/tools.go). Naming `bash` here also went stale the moment `read`
	// landed, which is the whole argument for not naming it.
	b.WriteString("The skill list changed since this session started. This names only what changed; every skill not listed here is unaffected. A skill you have not read is read at the path shown, before you act on the task it matches.\n")
	if len(d.Added) > 0 {
		b.WriteString("\nNow available:\n")
		for _, sk := range d.Added {
			fmt.Fprintf(&b, "- %s: %s (%s, %s)\n", esc(sk.Name), esc(sk.Description), esc(sk.Path), esc(sk.Label()))
		}
	}
	if len(d.Updated) > 0 {
		b.WriteString("\nChanged skill (this replaces the earlier entry):\n")
		for _, sk := range d.Updated {
			fmt.Fprintf(&b, "- %s: %s (%s, %s)\n", esc(sk.Name), esc(sk.Description), esc(sk.Path), esc(sk.Label()))
		}
	}
	if len(d.Removed) > 0 {
		b.WriteString("\nNo longer available:\n")
		for _, n := range d.Removed {
			fmt.Fprintf(&b, "- %s\n", esc(n))
		}
	}
	b.WriteString("</system-notice>")
	return b.String()
}

// Rescan re-runs discovery over the same roots and returns a fresh Set.
//
// This is how the loop notices a skill that appeared after the session started. The
// system prompt is rendered once and a resumed session replays the stored one, so the
// advertised catalog cannot be edited — but a scan is a few directory reads, and caching
// nothing is how goose gets correct hot-reload and correct post-compaction behaviour
// without a single invalidation bug. The alternative, rebuilding the prompt, would break
// both the cache prefix and the resume-replays-stored rule, so instead the change is
// reported as an appended notice (§3.6, §7.3.6).
func (s *Set) Rescan() *Set {
	if s == nil {
		return nil
	}
	return Discover(s.roots)
}

// Roots returns the scan list this set was built from, for reporting.
func (s *Set) Roots() []Root {
	if s == nil {
		return nil
	}
	return s.roots
}

// Loaded reports which skills appear in a set of command texts.
//
// There is no skill tool, so there is no call to count: the model engages a skill
// by reading its file with bash, and the record of that is the command itself. This
// is the same reading codex makes — it treats a `cat` of a SKILL.md as an implicit
// invocation and instruments it — and it is derived from the transcript rather than
// tracked in a counter, so it survives a resume and cannot drift out of step with
// what actually happened.
//
// A skill counts as loaded when a command names its SKILL.md, its directory, or
// anything inside that directory. The last case is not padding: a skill that says
// "run scripts/check.sh" or "read references/notes.md" has been engaged, and a
// status list that showed it unread while its script was executing would be wrong
// in the direction that matters.
func (s *Set) Loaded(commands []string) map[string]bool {
	out := map[string]bool{}
	if s == nil {
		return out
	}
	for _, sk := range s.all {
		for _, cmd := range commands {
			if sk.credits(cmd) {
				out[sk.Name] = true
				break
			}
		}
	}
	return out
}

// credits reports whether cmd names this skill: its SKILL.md, its own directory, or
// anything inside that directory.
//
// It is the whole of "this session read that skill", and it has one owner because two
// things ask the question and must not disagree about one path: /skills reports a skill
// as read by this predicate, and the disuse sweep ages by it, so a store-side or
// caller-side approximation means a status line calling a skill read while the sweep
// renames it out of the catalog. session/callhistory.go makes the same argument against
// answering it in SQL.
//
// The sweep asks it per skill and keys its fold by directory rather than by name, because
// unlike the catalog it walks the shadowed entries too, and a shadowed skill shares its
// name with whatever beat it.
func (sk *Skill) credits(cmd string) bool {
	// The file, or the directory treated as a directory — cd, ls, a
	// bundled script. Matching the file alone would leave a skill showing
	// as unread while its own script is executing.
	return containsPath(cmd, sk.Path) || containsPath(cmd, sk.Dir)
}

// containsPath reports whether path appears in cmd as a whole path token: not
// followed by another path character. This is what stops /skills/go lighting up
// because /skills/golang was read, and why the test is a boundary rather than a
// list of quotes and separators — the model may write the path bare, in single or
// double quotes, followed by a flag or a slash, and all of those mean the same
// thing.
func containsPath(cmd, path string) bool {
	if path == "" || cmd == "" {
		return false
	}
	for rest := cmd; ; {
		i := strings.Index(rest, path)
		if i < 0 {
			return false
		}
		next := i + len(path)
		// A separator after the path is not a longer name — it is something
		// *inside* the skill directory, which counts: reading references/notes.md
		// or running scripts/check.sh means the skill was engaged. Only a
		// character that could continue this name disqualifies the match.
		if next == len(rest) || isSeparator(rest[next]) || !isNameByte(rest[next]) {
			return true
		}
		rest = rest[next:]
	}
}

// isSeparator is a path separator in either spelling.
func isSeparator(b byte) bool {
	return b == '/' || b == filepath.Separator
}

// isNameByte is what can legitimately continue a path segment. Continuation bytes
// count, so a name with non-ASCII characters does not end a token mid-rune.
func isNameByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '_' || b == '-' || b == '.':
		return true
	case b >= 0x80:
		return true
	}
	return false
}

// NoSkillsLine is what the catalog renders as when there is nothing to render.
// It exists so the prompt's Skills section can be unconditional: the alternative
// was `{{- if .skill_list}}`, which made the model's knowledge of how to use a
// skill depend on a directory scan at process start - and a session whose skill
// list arrived later had been told nothing about the thing it was being told
// about in its own notice.
const NoSkillsLine = "No skills loaded."

// Listing turns a catalog into the prompt's skill section body, never empty.
func Listing(catalog string) string {
	if strings.TrimSpace(catalog) == "" {
		return NoSkillsLine
	}
	return catalog
}

// SkillForPath resolves a path to the skill it belongs to, or nil. IsSkillPath asks
// only "is this inside a skill repository"; the lifecycle code needs the answer to
// "which skill was just opened", and those differ at the boundary - a references/
// subdirectory is inside a skill without being the SKILL.md.
//
// Longest matching directory wins, so a nested skill inside another skill's directory
// credits the inner one rather than the ancestor. Shadowed entries are searched too:
// a hidden skill is still a directory on disk that a model can open by path, and
// recording nothing for it would leave the sweep unable to tell "never used" from
// "used, but invisible to the catalog".
//
// Comparison is on cleaned absolute paths with a separator boundary, for the same
// reason IsSkillPath has one - /skills/go must not claim /skills/golang. Symlinks are
// not resolved here either, but note the asymmetry that matters: IsSkillPath gates a
// wider read window, where following a link would only be generous; this attributes a
// use record, and a misattributed one is worse than a missing one, so the recorded
// value is the directory as the scan knows it.
func (s *Set) SkillForPath(p string) *Skill {
	if s == nil || p == "" {
		return nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	abs = filepath.Clean(abs)
	var best *Skill
	for _, sk := range append(append([]*Skill{}, s.all...), s.shadowed...) {
		dir := filepath.Clean(sk.Dir)
		if abs != dir && !strings.HasPrefix(abs, dir+string(filepath.Separator)) {
			continue
		}
		if best == nil || len(dir) > len(filepath.Clean(best.Dir)) {
			best = sk
		}
	}
	return best
}
