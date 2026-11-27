package skills

import (
	"path/filepath"
	"strings"
)

// The two roots the agent writes into, and the archive beside each of them.
//
// docs/skills-memory-survey.md §7.10 gives the agent exactly two homes, both under the
// state directory and neither in a checkout: `~/.mini/projects/<slug>/skills` for a
// procedure learned while working in one repository, and `~/.mini/skills-learned` for
// one that belongs to the human's work in general. §7.1 constraint 7 is why they are
// outside the checkout rather than beside it - qwen writes generated skills into
// `<projectRoot>/.qwen/skills`, claims an `auto-skill-` prefix keeps them out of
// version control, and verifies neither, so accepted skills get committed in a typical
// repo. Putting the directory one level up in the state tree buys that property with no
// ignore rule and no dirty `git status`.
//
// The names live here, and Roots() builds its agent roots from them, because three
// operations have to agree on one path each: the scan, the promotion from project scope
// to global, and the archive sibling each learned root renames into. `BuiltinRoot` set
// the precedent in embed.go - two spellings of the join is how they drift apart, and
// unlike the builtin case nothing here is repaired by a re-extract at the next build.

const (
	// learnedDirName is the general agent root's directory name under the state dir.
	learnedDirName = "skills-learned"
	// projectLearnedDirName is a per-checkout agent root's directory name, and
	// projectsDirName the directory holding every checkout's slug directory. Both
	// spellings the sweep's archive sibling and the promotion's source have to share.
	projectLearnedDirName = "skills"
	projectsDirName       = "projects"

	// ArchivedDirName is the sibling of a learned root that holds its aged-out skills
	// (§7.10 Rule 3): ~/.mini/skills-archived for the general root, and
	// ~/.mini/projects/<slug>/skills-archived for a project's. Nothing scans it - the
	// whole of the archive's cost is that a skill leaves the catalog when its
	// directory leaves a root, and comes back when it moves.
	ArchivedDirName = "skills-archived"
)

// LearnedRoot is the agent's general learned root, the one every project sees. One
// spelling, because Roots() scans it, Promote renames into it, and a human told "your
// learned skills are in there" has to be pointed at the directory that claim describes.
func LearnedRoot(stateDir string) string { return filepath.Join(stateDir, learnedDirName) }

// ProjectLearnedRoot is the agent's learned root for one checkout, keyed by the same
// ProjectSlug sessions and project_settings key on. It returns "" without a project,
// which is what Roots() already assumes: an anonymous run has no per-project home for a
// learned skill, so the general root is the only one it has.
func ProjectLearnedRoot(stateDir, project string) string {
	if project == "" {
		return ""
	}
	return filepath.Join(stateDir, projectsDirName, ProjectSlug(project), projectLearnedDirName)
}

// Learned names the agent's two roots from the two values Roots() was already given,
// so that the operations *between* them - promoting one into the other, and aging each
// into its own archive - carry one pair instead of repeating a state directory and a
// project path into every signature.
//
// It is a value and not a method on *Set because a session's roots are resolved before
// anything is scanned (host does it, since §7.1's constraint 7 makes the answer a
// checkout-and-state-dir question), and because the promote command and the Skills menu
// both hold the pair already: the menu builds the same Roots() call to list what is
// there, and the command needs the destination path to print it.
type Learned struct {
	// StateDir is config.StateDir(), the parent of both learned roots.
	StateDir string
	// Project is the same git root that sessions.project and project_settings key on.
	// Empty means the scan has no per-project root, which is what Roots() already
	// assumes for a session with no project: there is nothing to promote from.
	Project string
}

// Root returns the general learned root, the one every project sees and the destination
// of a promotion. "" for a stateDir-less run, which is the same answer Roots() gives by
// omitting the root entirely.
func (l Learned) Root() string { return LearnedRoot(l.StateDir) }

// ProjectRoot returns this project's learned root, or "" when the run has no project and
// so has nowhere project-scoped for a skill to have come from.
func (l Learned) ProjectRoot() string { return ProjectLearnedRoot(l.StateDir, l.Project) }

// ArchivedRoot returns the archive directory belonging to a learned root: its sibling
// named skills-archived (§7.10 Rule 3 names both destinations, and they are the same
// operation - the general root's parent is the state dir, a project root's parent is
// that project's state directory).
//
// It is derived from the root rather than passed in, because a skill carries the root it
// was found under: an archive path computed from stateDir instead would put every
// project's aged-out skills in the general archive, where nothing can tell whose they
// were or move one back without guessing.
//
// Nothing here creates the directory. The sweep makes it on the way to its first rename,
// so a machine that has never aged anything out does not acquire an empty
// skills-archived/ that looks like a place something is being hidden.
func ArchivedRoot(learnedRoot string) string {
	if learnedRoot == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(filepath.Clean(learnedRoot)), ArchivedDirName)
}

// isLearnedRoot reports whether dir is one of the agent's own roots, by asking which
// roots this set was scanned from and what class Discover gave them. Shape is not the
// test: a learned root is a learned root because Roots() said so, which is what keeps a
// hand-built []Root in a test working exactly like the real layout.
func (s *Set) isLearnedRoot(dir string) bool {
	if s == nil || dir == "" {
		return false
	}
	for _, r := range s.roots {
		if r.Dir == dir && r.Origin == OriginLearned {
			return true
		}
	}
	return false
}

// GeneralLearnedRoot returns this set's general learned root - the one a promotion moves
// a skill into - or "" when the scan has none, which is the case for a stateDir-less
// configuration. It is the last learned root in the scan list because that is where
// Roots() puts it: a learned skill's own checkout is scanned first so the more specific
// scope wins the name, and the general root is the one thing every scan has in common.
//
// A hand-built scan with two general-looking learned roots is answered with the last one
// rather than refused: the ordering is the only signal a Set has, and a caller that
// invented a second global root gets told which one was used by the path in the
// promotion it gets back.
func (s *Set) GeneralLearnedRoot() string {
	if s == nil {
		return ""
	}
	out := ""
	for _, r := range s.roots {
		if r.Origin == OriginLearned {
			out = r.Dir
		}
	}
	return out
}

// agentWrote is the marker test on its own, without AgentAuthored's root half.
//
// AgentAuthored is the gate both features use, so this should not need to exist, and the
// case it is for is worth naming: a skill whose SKILL.md carries the marker while sitting
// in a root the scan does not class as learned. AgentAuthored refuses it - correctly,
// since Rule 4's writable set is a property of the root - and a caller refusing the move
// still has to say which half failed. "It is not in an agent root" and "its file does not
// claim to be ours" are different problems for the human, and the second is the one
// parse() already warns about in skills.go.
func agentWrote(sk *Skill) bool {
	// Folded compare for the same reason AgentAuthored does: the model writes this
	// line by hand and the claim is the fact, not its spelling.
	return sk != nil && strings.EqualFold(sk.Marker, LearnedMarker)
}
