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
	OriginLearned = "learned" // written by the agent (§7.10)
	OriginBuiltin = "builtin" // shipped in the binary, re-extracted at startup (§7.11)
)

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
	Origin      string // one of the Origin* constants
	Root        string // the root this skill was found under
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
		out = append(out, Root{Dir: filepath.Join(d, agentsDir, "skills"), Origin: OriginProject})
	}
	if homeDir != "" {
		// The cross-agent user collection. This is where skills installed by other
		// compliant agents land, and where the user's own collection lives.
		out = append(out, Root{Dir: filepath.Join(homeDir, agentsDir, "skills"), Origin: OriginUser})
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
		// Agent-authored content, keyed by project but stored outside the checkout.
		if project != "" {
			out = append(out, Root{Dir: filepath.Join(stateDir, "projects", ProjectSlug(project), "skills"), Origin: OriginLearned})
		}
		out = append(out,
			Root{Dir: filepath.Join(stateDir, "skills-learned"), Origin: OriginLearned},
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
func Discover(roots []Root) *Set {
	s := &Set{roots: roots}
	byName := map[string]*Skill{}
	for _, r := range roots {
		for _, sk := range s.scanRoot(r) {
			if prev, seen := byName[sk.Name]; seen {
				// prev is the winner because roots are scanned in precedence
				// order, so sk is the one being shadowed. Getting this
				// backwards sends a user hunting for a override that does
				// not exist — which is exactly the confusion the warning
				// exists to prevent.
				s.warnings = append(s.warnings, fmt.Sprintf(
					"skill %q in %s is shadowed by %s", sk.Name, dirLabel(sk), dirLabel(prev)))
				continue
			}
			byName[sk.Name] = sk
			s.all = append(s.all, sk)
		}
	}
	return s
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
type frontmatter struct {
	Name          string            `yaml:"name"`
	Description   string            `yaml:"description"`
	License       string            `yaml:"license"`
	Compatibility string            `yaml:"compatibility"`
	Metadata      map[string]string `yaml:"metadata"`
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

	return &Skill{
		Name: name, Description: desc, Body: strings.TrimSpace(body),
		Dir: filepath.Dir(path), Path: path, Origin: r.Origin, Root: r.Dir,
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
		fmt.Fprintf(&b, "<origin>%s</origin>\n", esc(sk.Origin))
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

// Snapshot is the compact form of a catalog: name to description. It is what the loop
// remembers it has already told the model, so a change can be reported once instead of
// re-advertised every turn (the same reason the catalog itself is not re-sent).
func (s *Set) Snapshot() map[string]string {
	out := map[string]string{}
	if s == nil {
		return out
	}
	for _, sk := range s.all {
		out[sk.Name] = sk.Description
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
func Diff(prev map[string]string, cur *Set) Delta {
	var d Delta
	seen := map[string]bool{}
	if cur != nil {
		for _, sk := range cur.all {
			seen[sk.Name] = true
			old, had := prev[sk.Name]
			switch {
			case !had:
				d.Added = append(d.Added, sk)
			case old != sk.Description:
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
			fmt.Fprintf(&b, "- %s: %s (%s, %s)\n", esc(sk.Name), esc(sk.Description), esc(sk.Path), esc(sk.Origin))
		}
	}
	if len(d.Updated) > 0 {
		b.WriteString("\nChanged description (this replaces the earlier one):\n")
		for _, sk := range d.Updated {
			fmt.Fprintf(&b, "- %s: %s\n", esc(sk.Name), esc(sk.Description))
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
			// The file, or the directory treated as a directory — cd, ls, a
			// bundled script. Matching the file alone would leave a skill showing
			// as unread while its own script is executing.
			if containsPath(cmd, sk.Path) || containsPath(cmd, sk.Dir) {
				out[sk.Name] = true
				break
			}
		}
	}
	return out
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
