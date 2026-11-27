package skills

// §7.10's promotion: a learned skill moving from one project's root to the general one.
// Step 12 of §7.7.
//
// Same class as the aging tests - a rename the harness performs on the agent's own
// directory - with one addition: promotion is asked for by name, so a test has to pin
// that the name resolved to the directory the human meant, and that a refusal changes
// nothing on disk. The interesting failures are the ones where something moved anyway.
//
// The tree and the mtime helpers are in lifecycle_test.go.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPromoteMovesTheDirectoryAndNothingElse is the happy path through the real layout:
// the whole skill directory lands in the general root, its bundled files with it, the
// source is gone, and the rescan advertises the same skill from the new place with the
// same label.
//
// Red on: copying instead of renaming (the source assert fails), moving only SKILL.md
// (the references/ assert fails), or rewriting the frontmatter to say "global" (the
// label assert fails) - the marker claims authorship, not scope, so there is nothing for
// a promotion to change in the file.
func TestPromoteMovesTheDirectoryAndNothingElse(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.projectRoot, "paperclip", "paperclip")
	note := filepath.Join(dir, "references", "notes.md")
	if err := os.MkdirAll(filepath.Dir(note), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(note, []byte("the notes"), 0o644); err != nil {
		t.Fatal(err)
	}

	p, err := l.scan().Promote(l.learned, "paperclip")
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	to := filepath.Join(l.state, learnedDirName, "paperclip")
	if p.To != to || p.From != dir || p.Name != "paperclip" {
		t.Errorf("promoted %+v, want %s -> %s", p, dir, to)
	}
	if got := mustRead(t, filepath.Join(to, "references", "notes.md")); got != "the notes" {
		t.Errorf("a bundled file did not come along: %q", got)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the project root still holds %s (%v)", dir, err)
	}
	sk := advertised(l.scan(), "paperclip")
	if sk == nil || sk.Dir != to || sk.Origin != OriginLearned || sk.Label() != LearnedMarker {
		t.Errorf("the rescan advertises %+v, want the learned, marked skill at %s", sk, to)
	}
	if p.ShadowedBy != nil || p.Warning != "" {
		t.Errorf("a clean promotion reported %+v", p)
	}
	// The line a caller prints has to contain both paths, since the only thing a human
	// can do next is find the file or move it back.
	for _, want := range []string{"paperclip", dir, to} {
		if !strings.Contains(p.Notice(), want) {
			t.Errorf("notice %q does not name %q", p.Notice(), want)
		}
	}
}

// TestPromoteRefusesToOverwriteTheGlobalCopy is the data-preservation half: a promote that
// overwrites is a delete with an extra step, and the destination copy may be the newer
// one. The error names the destination so the human can see what is in the way.
//
// Red on: removing the Lstat check - os.Rename would then fail on a non-empty directory
// with a message about "directory not empty" rather than one naming the collision, and
// would succeed outright when the destination is empty or a file.
func TestPromoteRefusesToOverwriteTheGlobalCopy(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.projectRoot, "deploy", "deploy")
	existing := mark(t, l.generalRoot, "deploy", "deploy")

	_, err := l.scan().Promote(l.learned, "deploy")
	if err == nil {
		t.Fatal("a colliding promotion reported success")
	}
	for _, want := range []string{"deploy", existing, "already exists", "Nothing was overwritten"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
	if got := mustRead(t, filepath.Join(existing, FileName)); !strings.Contains(got, "learned body") {
		t.Errorf("the destination copy changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("the refused skill lost its source: %v", err)
	}
}

// TestPromoteRefusesASecondSkillWithTheSameNameInTheGeneralRoot is the collision that is
// not a path collision, and the reason a promotion cannot be "mv into the other directory"
// said literally. The general root already holds a skill claiming the name from a
// differently-named directory; inside one root Discover takes the first directory
// alphabetically, so the move would silently change which SKILL.md the model reads today.
// That is a precedence decision, and precedence is not a side effect of a rename.
//
// Red on: comparing only directory names when looking for a collision, or consulting
// Set.All() instead of the shadowed entries too (the loser of a name is hidden, not
// dropped, so a listing-only check misses it).
func TestPromoteRefusesASecondSkillWithTheSameNameInTheGeneralRoot(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.projectRoot, "auto-deploy", "deploy")
	mark(t, l.generalRoot, "deploy-old", "deploy")

	_, err := l.scan().Promote(l.learned, "deploy")
	if err == nil {
		t.Fatal("a promotion that would flip which file wins the name reported success")
	}
	if !strings.Contains(err.Error(), "first directory") || !strings.Contains(err.Error(), "deploy-old") {
		t.Errorf("error should name the colliding directory and say why: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("the refused skill moved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.generalRoot, "auto-deploy")); err == nil {
		t.Error("the directory arrived in the general root anyway")
	}
}

// TestPromoteRefusesAFileItDidNotWrite is §7.11's lesson at the command surface: an
// unmarked SKILL.md in the agent's own root is a human using the directory mini writes
// into, and a command that "helpfully" moves it is how a hand-written collection ends up
// scattered between two roots.
//
// Red on: gating on the root alone (Origin == OriginLearned), which is the root's answer
// and not the file's.
func TestPromoteRefusesAFileItDidNotWrite(t *testing.T) {
	l := newLayout(t)
	dir := plain(t, l.projectRoot, "helpers", "helpers", "a human's file in an agent directory")

	if _, err := l.scan().Promote(l.learned, "helpers"); err == nil {
		t.Fatal("an unmarked skill in an agent root was promotable")
	} else if !strings.Contains(err.Error(), LearnedMarker) {
		t.Errorf("the refusal should name the marker: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("the refused file moved: %v", err)
	}
	if got := advertised(l.scan(), "helpers"); got == nil || got.Dir != dir {
		t.Errorf("a refused promotion changed the catalog: %+v", got)
	}
}

// TestPromoteRefusesAFileInAHumanRoot: a model with bash can write the marker into
// ~/.agents/skills, and §7.10 says that disagreement is the interesting part. Promoting
// it would move a human root's file on the strength of a text claim - Rule 4's isolation
// line is about the directory, so the claim grants nothing here.
//
// Red on: honouring the file's claim without the root's, or resolving a name against the
// whole scan instead of against the project's learned root.
func TestPromoteRefusesAFileInAHumanRoot(t *testing.T) {
	l := newLayout(t)
	dir := write(t, l.userRoot, "own", "name: own\ndescription: d\nmetadata: {origin: mini-learned}\n", "the human's own file")

	_, err := l.scan().Promote(l.learned, "own")
	if err == nil {
		t.Fatal("a skill in a human root was promotable")
	}
	if !strings.Contains(err.Error(), l.userRoot) || !strings.Contains(err.Error(), "human") {
		t.Errorf("the refusal should say where the file actually lives and that it is not the agent's: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("the refused file moved: %v", err)
	}
}

// TestPromoteOfAShadowedSkillSaysItStaysHidden is what happens to a promotion that cannot
// fix the shadow: it is performed and reported. Rule 1 is a property of roots, so
// promoting a learned skill hidden behind a human one leaves it hidden behind the same
// human one - and moving it is still worth doing, since the file leaves its project's
// archive and its project's deletable subtree. What is not acceptable is a caller that
// prints "promoted" and nothing else: the human looks for the skill in the list, does not
// find it, and concludes the command lied.
//
// Red on: refusing this case (the move is legitimate), or leaving ShadowedBy nil so the
// notice reads as an unqualified success.
func TestPromoteOfAShadowedSkillSaysItStaysHidden(t *testing.T) {
	l := newLayout(t)
	human := plain(t, l.userRoot, "deploy", "deploy", "the human's own deploy procedure")
	dir := mark(t, l.projectRoot, "auto-deploy", "deploy")
	if sk := advertised(l.scan(), "deploy"); sk == nil || sk.Dir != human {
		t.Fatalf("the setup is wrong: the agent's copy should be the hidden one, got %+v", sk)
	}

	p, err := l.scan().Promote(l.learned, "auto-deploy")
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if p.ShadowedBy == nil || p.ShadowedBy.Dir != human {
		t.Errorf("ShadowedBy = %+v, want the human's skill at %s", p.ShadowedBy, human)
	}
	if !strings.Contains(p.Notice(), "hidden behind "+human) {
		t.Errorf("the notice must say the skill stays hidden: %q", p.Notice())
	}
	// And Rule 1 still holds after the move: the promoted copy is the hidden one.
	if sk := advertised(l.scan(), "deploy"); sk == nil || sk.Dir != human {
		t.Errorf("the promotion changed who wins the name: %+v", sk)
	}
	if len(l.scan().Shadowed()) != 1 || l.scan().Shadowed()[0].Root != l.generalRoot {
		t.Errorf("the promoted copy should be hidden in its new root: %v", l.scan().Shadowed())
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
		t.Errorf("the project copy is still in place: %v", err)
	}
}

// TestPromoteRestartsTheDisuseClock is the two features meeting: the common reason to
// promote a learned skill is that someone wants it kept, and a skill learned 200 days ago
// would otherwise be archived by the very next sweep, which makes the promotion a no-op
// with extra steps. Nothing in the ledger says it was read; the human's action is the
// signal.
//
// Red on: dropping the Chtimes from Promote, or letting the sweep's TTL run off the file
// times rather than the directory's.
func TestPromoteRestartsTheDisuseClock(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.projectRoot, "own", "own")
	aged(t, dir, 200*day)

	if _, err := l.scan().Promote(l.learned, "own"); err != nil {
		t.Fatalf("promote: %v", err)
	}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !res.Empty() {
		t.Fatalf("a skill promoted today was archived by today's sweep: %+v", res)
	}
	if advertised(l.scan(), "own") == nil {
		t.Error("the promoted skill is not advertised")
	}
	// Which stamp moved matters, because the sweep reads the max: the directory is the
	// promotion's own fact, and the prose's date is not its to fake.
	to := filepath.Join(l.generalRoot, "own")
	if st, err := os.Stat(to); err != nil || time.Since(st.ModTime()) > time.Minute {
		t.Errorf("the promoted directory's own mtime was not reset: %v (%v)", st, err)
	}
	if st, err := os.Stat(filepath.Join(to, FileName)); err == nil && time.Since(st.ModTime()) < 100*day {
		t.Errorf("the SKILL.md's own mtime was rewritten to now: %v", st.ModTime())
	}
}

// TestPromoteResetsNothingWhenThereIsNothingToPromote covers the refusals that change no
// path at all: no state directory, no project, and a name that is not a learned skill of
// this checkout - including one that is already in the general root, which is the answer a
// human running the command twice needs to see rather than "not found".
//
// Red on: any of the three guards falling through to a rename of a path built from "".
func TestPromoteRefusesWithoutARootOrAName(t *testing.T) {
	l := newLayout(t)
	already := mark(t, l.generalRoot, "own", "own")

	for _, tc := range []struct{ what, stateDir, project, name, want string }{
		{"no state dir", "", l.repo, "own", "no state directory"},
		{"no project", l.state, "", "own", "no project"},
		{"nothing of that name", l.state, l.repo, "nope", "no learned skill of that name"},
		{"already general", l.state, l.repo, "own", "already"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			_, err := l.scan().Promote(Learned{StateDir: tc.stateDir, Project: tc.project}, tc.name)
			if err == nil {
				t.Fatalf("%s: promote reported success", tc.what)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: error %q does not say %q", tc.what, err, tc.want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(already, FileName)); err != nil {
		t.Errorf("a refused promote moved the general root's skill: %v", err)
	}
}

// TestPromoteFindsTheSkillByTheNameTheModelKnows: the frontmatter name is the identity the
// model and the human act on, and the directory is the object on disk - §7.10's own
// example is a directory called auto-deploy claiming deploy. Either spelling has to
// resolve, and parse's warning says they will disagree in practice.
//
// Red on: matching the directory only, or the frontmatter name only.
func TestPromoteFindsTheSkillByEitherName(t *testing.T) {
	for _, name := range []string{"deploy", "auto-deploy"} {
		t.Run(name, func(t *testing.T) {
			l := newLayout(t)
			dir := mark(t, l.projectRoot, "auto-deploy", "deploy")
			p, err := l.scan().Promote(l.learned, name)
			if err != nil {
				t.Fatalf("promote(%q): %v", name, err)
			}
			if p.Name != "deploy" || p.From != dir {
				t.Errorf("promoted %+v, want the skill in %s reported by its catalog name", p, dir)
			}
			if _, err := os.Stat(filepath.Join(l.generalRoot, "auto-deploy", FileName)); err != nil {
				t.Errorf("the directory did not arrive by its own name: %v", err)
			}
		})
	}
}

// TestPromoteRefusesAnAmbiguousName: two directories in one learned root claiming one
// name is legal (Discover hides the loser and warns), so a bare name does not identify a
// file. Guessing would move the wrong skill, and "first one wins" is the accident
// §2.1 prices in crush.
//
// Red on: returning the first match from the lookup instead of counting matches.
func TestPromoteRefusesAnAmbiguousName(t *testing.T) {
	l := newLayout(t)
	first := mark(t, l.projectRoot, "a-deploy", "deploy")
	mark(t, l.projectRoot, "b-deploy", "deploy")

	_, err := l.scan().Promote(l.learned, "deploy")
	if err == nil {
		t.Fatal("an ambiguous name promoted something")
	}
	if !strings.Contains(err.Error(), "more than one") || !strings.Contains(err.Error(), "directory name") {
		t.Errorf("error should say the name is ambiguous and what to type instead: %v", err)
	}
	for _, d := range []string{first, filepath.Join(l.projectRoot, "b-deploy")} {
		if _, err := os.Stat(filepath.Join(d, FileName)); err != nil {
			t.Errorf("%s moved anyway: %v", d, err)
		}
	}
	// The unambiguous spelling still works, which is the advice the error gave.
	if _, err := l.scan().Promote(l.learned, "a-deploy"); err != nil {
		t.Errorf("promoting by directory name after the ambiguous refusal: %v", err)
	}
}

// TestPromoteMovesASymlinkAndNotWhatItPointsAt: isDir uses Stat, so a skill directory may
// be a symlink, and a learned root of links into a human's notes tree is a layout skills.go
// calls deliberate. The rename moves the link, so promotion never picks up files that were
// not in the agent's root.
//
// Red on: copying the tree, or resolving the link before moving.
func TestPromoteMovesASymlinkAndNotWhatItPointsAt(t *testing.T) {
	l := newLayout(t)
	target := filepath.Join(l.home, "notes", "shared")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	const body = "---\nname: shared\ndescription: d\nmetadata: {origin: mini-learned}\n---\n\nthe human's file\n"
	if err := os.WriteFile(filepath.Join(target, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(l.projectRoot, "shared")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	p, err := l.scan().Promote(l.learned, "shared")
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if p.To != filepath.Join(l.generalRoot, "shared") {
		t.Errorf("moved to %s, want the same link name in the general root", p.To)
	}
	if st, err := os.Lstat(p.To); err != nil {
		t.Fatalf("the link did not arrive: %v", err)
	} else if st.Mode()&os.ModeSymlink == 0 {
		t.Errorf("%s is %v, want a symlink", p.To, st.Mode())
	}
	if b, err := os.ReadFile(filepath.Join(target, FileName)); err != nil || string(b) != body {
		t.Errorf("the target outside the agent's roots changed (%q, %v)", b, err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("the project root still holds the link: %v", err)
	}
}

// TestPromotableAgreesWithPromote is the listing contract. The Skills menu offers from
// this list and the slash command refuses with an error message, so a skill in the one and
// not the other is either a dead menu item or an unlisted file - and neither shows up as a
// failure anywhere except here.
//
// Red on: the two growing separate eligibility tests (the destination check, the name
// check, the marker, the root, the shadow).
func TestPromotableAgreesWithPromote(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, l layout)
		expect []string // directories Promotable must list, by their base name
	}{
		{"nothing learned yet", func(t *testing.T, l layout) {}, nil},
		{"one authored project skill", func(t *testing.T, l layout) {
			mark(t, l.projectRoot, "own", "own")
		}, []string{"own"}},
		{"a general-root skill is not promotable", func(t *testing.T, l layout) {
			mark(t, l.generalRoot, "own", "own")
		}, nil},
		{"an unmarked project skill is not", func(t *testing.T, l layout) {
			plain(t, l.projectRoot, "helpers", "helpers", "a human's file")
		}, nil},
		{"a taken destination is not", func(t *testing.T, l layout) {
			mark(t, l.projectRoot, "deploy", "deploy")
			mark(t, l.generalRoot, "deploy", "deploy")
		}, nil},
		{"a name the destination holds is not", func(t *testing.T, l layout) {
			mark(t, l.projectRoot, "auto-deploy", "deploy")
			mark(t, l.generalRoot, "deploy-old", "deploy")
		}, nil},
		// The path collision on its own: distinct frontmatter names, so only the
		// directory test can see it. Without this case the path and name tests are one
		// assertion wearing two hats, and dropping either test from Promotable goes
		// unnoticed.
		{"a directory the destination holds is not", func(t *testing.T, l layout) {
			mark(t, l.projectRoot, "auto-deploy", "learned-deploy")
			mark(t, l.generalRoot, "auto-deploy", "general-deploy")
		}, nil},
		{"a human root's skill is not", func(t *testing.T, l layout) {
			write(t, l.userRoot, "own", "name: own\ndescription: d\nmetadata: {origin: mini-learned}\n", "b")
		}, nil},
		{"two of one's own, one of them blocked", func(t *testing.T, l layout) {
			mark(t, l.projectRoot, "a", "a")
			mark(t, l.projectRoot, "deploy", "deploy")
			mark(t, l.generalRoot, "deploy", "deploy")
		}, []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newLayout(t)
			tc.setup(t, l)
			set := l.scan()
			var got []string
			for _, sk := range set.Promotable(l.learned) {
				got = append(got, filepath.Base(sk.Dir))
			}
			if strings.Join(got, ",") != strings.Join(tc.expect, ",") {
				t.Fatalf("Promotable = %v, want %v", got, tc.expect)
			}
			// Everything listed must actually promote, and everything unlisted must
			// fail. This is the assertion that keeps the two from drifting.
			for _, name := range got {
				if _, err := l.scan().Promote(l.learned, name); err != nil {
					t.Errorf("Promote refused %s, which Promotable listed: %v", name, err)
				}
			}
			for _, sk := range set.All() {
				if sk.Root != l.projectRoot || contains(got, filepath.Base(sk.Dir)) {
					continue
				}
				if _, err := l.scan().Promote(l.learned, filepath.Base(sk.Dir)); err == nil {
					t.Errorf("Promote accepted %s, which Promotable did not list", sk.Dir)
				}
			}
		})
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// TestPromoteAndArchiveAreNotTheSameMove is the two halves of §7.10's lifecycle kept
// distinct: promoting a skill that is already past its TTL into the general root must not
// look like archiving it, and archiving is not reversible by promoting. The failure mode
// this pins is a shared "move a skill somewhere else" helper that gets the destination
// rule wrong for one of them.
//
// Red on: routing both through one move function with a flag.
func TestPromoteAndArchiveAreNotTheSameMove(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.projectRoot, "own", "own")
	aged(t, dir, 200*day)
	if _, err := l.scan().Promote(l.learned, "own"); err != nil {
		t.Fatalf("promote: %v", err)
	}
	promoted := filepath.Join(l.generalRoot, "own")
	if strings.Contains(promoted, ArchivedDirName) {
		t.Fatalf("a promotion landed in an archive: %s", promoted)
	}
	// Age it again by hand, and this time it does go to the archive beside the general
	// root - the general root's own sibling, not the project's.
	aged(t, promoted, 200*day)
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != 1 || res.Archived[0].To != filepath.Join(l.state, ArchivedDirName, "own") {
		t.Fatalf("a promoted skill did not age into the general root's sibling: %+v", res)
	}
	// And promoting an archived skill is not a thing: nothing advertises it, so there is
	// no name to promote. The undo stays mv.
	if _, err := l.scan().Promote(l.learned, "own"); err == nil {
		t.Error("an archived skill was promotable")
	}
}
