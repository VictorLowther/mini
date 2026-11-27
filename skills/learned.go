package skills

import "path/filepath"

// The two roots the agent writes into, and the archive beside each of them.
//
// docs/skills-memory-survey.md §7.10 gives the agent exactly two homes, both under the
// state directory and neither in a checkout: `~/.mini/projects/<slug>/skills` for a
// procedure learned while working in one repository, and `~/.mini/skills-learned` for one
// that belongs to the human's work in general. §7.1 constraint 7 is why they are outside
// the checkout rather than beside it - qwen writes generated skills into
// `<projectRoot>/.qwen/skills`, claims an `auto-skill-` prefix keeps them out of version
// control, and verifies neither, so accepted skills get committed in a typical repo.
// Putting them one level up in the state tree buys that property with no ignore rule and
// no dirty `git status`, and it is what makes the two operations in this package possible
// at all: a skill can leave its project without anything in the project changing.
//
// The names live here, and Roots() builds its agent roots from them, because three
// operations have to agree on one path each: the scan, the promotion from project scope to
// general, and the archive sibling each learned root ages into. `BuiltinRoot` set the
// precedent in embed.go - two spellings of the join is how they drift apart - and unlike
// the builtin case, nothing here is repaired by a re-extract at the next build.

const (
	// learnedDirName is the general agent root's directory name under the state dir.
	learnedDirName = "skills-learned"
	// projectLearnedDirName is a per-checkout agent root's directory name, and
	// projectsDirName the directory holding every checkout's slug directory. The archive
	// sibling and the promotion's source are both computed from this shape, so it is
	// written down once.
	projectLearnedDirName = "skills"
	projectsDirName       = "projects"

	// ArchivedDirName is the sibling of a learned root that holds its aged-out skills
	// (§7.10 Rule 3): ~/.mini/skills-archived for the general root, and
	// ~/.mini/projects/<slug>/skills-archived for a project's.
	//
	// Nothing scans it, which is the whole of the archive's cost model - a skill leaves
	// the catalog when its directory leaves a scanned root, and comes back when it moves.
	// It is also where the naming has to be careful: the shipped root is <state>/skills
	// and the general archive is <state>/skills-archived, one hyphen apart, so only
	// IsSkillPath's separator-bounded prefix test (skills.go) keeps an archived skill from
	// reading as a shipped one. TestArchivedSkillIsInertAfterTheMove is that assertion,
	// and loosening that boundary would put an archived skill back inside the generous
	// read window a live skill gets.
	ArchivedDirName = "skills-archived"
)

// LearnedRoot is the agent's general learned root, the one every project sees. One
// spelling, because Roots() scans it, Promote renames into it, and a human told "your
// learned skills are in there" has to be pointed at the directory the claim describes.
func LearnedRoot(stateDir string) string { return filepath.Join(stateDir, learnedDirName) }

// Learned names the agent's two roots from the two values Roots() was already given, so
// that the operations *between* them - promoting one into the other, and aging each into
// its own archive sibling - carry one pair instead of repeating a state directory and a
// project path through every signature.
//
// It is a value rather than a method on *Set because the roots are resolved before
// anything is scanned (host does it, since §7.1's constraint 7 makes the answer a
// checkout-and-state-dir question), and because both of Promote's callers hold it already:
// the menu builds the same Roots() call to list what is there, and the command needs the
// destination path to print it.
type Learned struct {
	// StateDir is config.StateDir(), the parent of both learned roots.
	StateDir string
	// Project is the same git root that sessions.project and project_settings key on.
	// Empty means the scan has no per-project root, which is what Roots() already assumes
	// for a session with no project: there is nothing project-scoped to promote, and the
	// general root is then aged against every project's history.
	Project string
}

// Root returns the general learned root: every project sees it, and it is where a
// promotion ends up. "" for a stateDir-less run, which is the same answer Roots() gives
// by omitting the root entirely.
func (l Learned) Root() string { return LearnedRoot(l.StateDir) }

// ProjectRoot returns this project's learned root, keyed by the same ProjectSlug that
// sessions and project_settings key on, or "" when the run has no project and so has
// nowhere project-scoped for a skill to have come from.
func (l Learned) ProjectRoot() string {
	if l.Project == "" {
		return ""
	}
	return filepath.Join(l.StateDir, projectsDirName, ProjectSlug(l.Project), projectLearnedDirName)
}

// ArchivedRoot returns the archive directory belonging to a learned root: its sibling
// named skills-archived. §7.10 names both destinations and they are one operation - the
// general root's parent is the state dir, a project root's parent is that project's state
// directory.
//
// It is derived from the root rather than passed in, because a skill carries the root it
// was found under: an archive path computed from the state dir instead would put every
// project's aged-out skills in the general archive, where nothing can tell whose they were
// or move one back without guessing.
//
// Nothing here creates the directory. The sweep makes it on the way to its first rename,
// so a machine that has never aged anything out does not acquire an empty skills-archived/
// that looks like a place something is being hidden.
func ArchivedRoot(learnedRoot string) string {
	if learnedRoot == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(filepath.Clean(learnedRoot)), ArchivedDirName)
}
