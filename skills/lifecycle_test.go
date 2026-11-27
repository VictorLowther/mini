package skills

// The shared fixture for the §7.10 lifecycle tests: promotion between the two agent
// roots, and the disuse sweep out of them. Both operate on real directories laid out the
// way Roots() lays them out, so the tree is built here once.
//
// layout uses Roots() rather than a hand-assembled []Root for the same reason
// TestEndToEndOverRealRootLayout does: a rule about where files may be moved that only
// holds for a slice invented in a test file is not a rule about the state directory.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// day is the unit every age in these tests is stated in, so a TTL boundary reads as days
// rather than as a duration literal with six zeros.
const day = 24 * time.Hour

type layout struct {
	state, repo, home string
	learned           Learned
	projectRoot       string
	generalRoot       string
	userRoot          string
	builtinRoot       string
}

func newLayout(t *testing.T) layout {
	t.Helper()
	base := t.TempDir()
	l := layout{
		state: filepath.Join(base, "state"),
		repo:  filepath.Join(base, "repo"),
		home:  filepath.Join(base, "home"),
	}
	l.learned = Learned{StateDir: l.state, Project: l.repo}
	l.projectRoot = l.learned.ProjectRoot()
	l.generalRoot = l.learned.Root()
	l.userRoot = filepath.Join(l.home, agentsDir, "skills")
	l.builtinRoot = BuiltinRoot(l.state)
	for _, d := range []string{l.projectRoot, l.generalRoot, l.userRoot, filepath.Join(l.repo, agentsDir, "skills")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(l.builtinRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l layout) roots() []Root { return Roots(l.repo, l.repo, l.state, l.home, nil) }

func (l layout) scan() *Set { return Discover(l.roots()) }

// advertised returns the skill the catalog offers under name, or nil. It is the question
// both features have to answer correctly - an archived skill must not be there, a
// promoted one must be, and a shadowed one must not be - spelled out here rather than
// through a production Lookup the harness has no other use for yet.
func advertised(set *Set, name string) *Skill {
	for _, sk := range set.All() {
		if sk.Name == name {
			return sk
		}
	}
	return nil
}

// aged makes a skill directory into an old one: the directory and its SKILL.md both
// stamped `ago` in the past, which is what a skill learned and last touched then looks
// like to the sweep. Stamping only the directory would leave the file's own mtime at now,
// and lastActivity's max would then keep every "old" entry in these tests alive - which
// is the term agedDirOnly exists to test on its own.
func aged(t *testing.T, dir string, ago time.Duration) {
	t.Helper()
	when := time.Now().Add(-ago)
	if err := os.Chtimes(filepath.Join(dir, FileName), when, when); err != nil {
		t.Fatal(err)
	}
	agedDirOnly(t, dir, ago)
}

// stamp sets both of a skill directory's timestamps to an absolute instant, which is how
// a test hits the TTL boundary exactly. `aged` measures backwards from its own call to
// time.Now() and the sweep measures forwards from the Now it was handed, so the two
// differ by microseconds and a boundary case lands beside the boundary instead of on it.
func stamp(t *testing.T, dir string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(dir, FileName), when, when); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, when, when); err != nil {
		t.Fatal(err)
	}
}

// agedDirOnly stamps the directory and leaves its SKILL.md alone: the shape a skill takes
// when its text was rewritten in place, which is Rule 4's authoring path and the reason
// the sweep reads the file's mtime as well as the directory's.
func agedDirOnly(t *testing.T, dir string, ago time.Duration) {
	t.Helper()
	when := time.Now().Add(-ago)
	if err := os.Chtimes(dir, when, when); err != nil {
		t.Fatal(err)
	}
}

// fakeLedger is the read side of the tool-call ledger: rows in the shape
// session.(*Store).WalkToolCalls hands back (the bare path for a read, the shell line for
// bash), plus a record of what the sweep asked for, because `since` is the only thing
// bounding the cost of the whole feature and a regression there is invisible in the
// report.
//
// The real agreement between these rows and the matcher is session's own test
// (TestWalkToolCallsFeedsTheSkillsMatcher); skills cannot import session, so what is
// faked here is the store and what is reused for real is Skill.credits.
// rowsByProject, when set, is consulted instead of rows: the sweep asks for one scope per
// learned root, and a ledger that answers the same rows whichever scope it is given cannot
// tell those two asks apart.
type fakeLedger struct {
	rows          []ReadCall
	rowsByProject map[string][]ReadCall
	walkErr       error
	asks          []string // the project scope of each walk, in the order they ran
	since         []time.Time
}

func (f *fakeLedger) walk(project string, since time.Time, fn func(ReadCall) error) error {
	f.asks = append(f.asks, project)
	f.since = append(f.since, since)
	if f.walkErr != nil {
		return f.walkErr
	}
	rows := f.rows
	if f.rowsByProject != nil {
		rows = f.rowsByProject[project]
	}
	for _, rc := range rows {
		if err := fn(rc); err != nil {
			return err
		}
	}
	return nil
}

// rowsLedger and failingLedger are the two ledgers a test needs without inspecting what
// the sweep asked for; the struct stays available for the ones that do.
func rowsLedger(rows ...ReadCall) ReadLedger {
	f := &fakeLedger{rows: rows}
	return f.walk
}

// scopedLedger answers each project scope with its own rows, and "" is the every-project
// query §7.10 asks for on the general root.
func scopedLedger(rowsByProject map[string][]ReadCall) ReadLedger {
	f := &fakeLedger{rowsByProject: rowsByProject}
	return f.walk
}

func failingLedger(err error) ReadLedger {
	f := &fakeLedger{walkErr: err}
	return f.walk
}

func emptyLedger() ReadLedger { return (&fakeLedger{}).walk }

func readRow(path string, at time.Time) ReadCall {
	return ReadCall{Tool: "read", Command: path, At: at}
}

func bashRow(line string, at time.Time) ReadCall {
	return ReadCall{Tool: "bash", Command: line, At: time.Now().Add(-2 * day)}
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var _ = strings.Contains
var _ = errors.New
