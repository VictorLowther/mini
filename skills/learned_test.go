package skills

// §7.10, step 9: the marker, and the one precedence rule the harness enforces instead of
// asking about.
//
// These sit apart from skills_test.go because they pin a product rule rather than the
// scanner: which skill a name resolves to, and which files the harness will let an agent
// rewrite. Both have to hold whatever the model does, which is the only reason either is
// in code. §7.10's own caveat is the reason it is phrased that way - write-confinement is
// "conventional in mini today, not enforced", so precedence is the half that cannot be
// talked out of, and it is the half that protects the other half.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mark drops a skill carrying the learned marker into root, under dirName but claiming
// `name` - the dir/name split matters, because the identity the model acts on is the
// frontmatter field and that is the one §10.2 shows unguarded elsewhere.
func mark(t *testing.T, root, dirName, name string) string {
	t.Helper()
	return write(t, root, dirName,
		"name: "+name+"\ndescription: the agent's own "+name+"\nmetadata: {origin: mini-learned}\n", "learned body")
}

// plain drops a human-authored skill - no marker, whatever root it lands in - so that
// every test about the disagreement between a file and its directory has both kinds.
func plain(t *testing.T, root, dirName, name, desc string) string {
	t.Helper()
	return write(t, root, dirName, "name: "+name+"\ndescription: "+desc+"\n", "human body")
}

// TestMarkerIsParsedAndBecomesTheCatalogLabel is the marker's third use, and the only one
// the model can see: with no write tool there is nothing to enforce against, so the label
// in the catalog is what "this one is yours to update" can mean to it.
//
// Red on: parse() stopping at name/description, or Label() returning Origin.
func TestMarkerIsParsedAndBecomesTheCatalogLabel(t *testing.T) {
	learned := t.TempDir()
	mark(t, learned, "own", "own")
	set := Discover([]Root{{Dir: learned, Origin: OriginLearned}})
	if len(set.All()) != 1 {
		t.Fatalf("a marked skill was not loaded: %v", set.Warnings())
	}
	sk := set.All()[0]
	if sk.Marker != LearnedMarker {
		t.Errorf("marker = %q, want %q", sk.Marker, LearnedMarker)
	}
	if !sk.AgentAuthored() {
		t.Error("a marker in a learned root is not recognised as the agent's own")
	}
	if sk.Origin != OriginLearned {
		t.Errorf("origin = %q: the label changed where precedence lives", sk.Origin)
	}
	if got := set.Catalog(); !strings.Contains(got, "<origin>mini-learned</origin>") {
		t.Errorf("catalog does not label the marked skill:\n%s", got)
	}
}

// TestMarkerSpellingToleratesTheWaysAModelWritesIt: the block form and the inline flow
// form are both valid YAML and both appear in real frontmatter, and a model capitalising
// its own marker is a spelling slip, not a different claim.
//
// Red on: comparing Marker with == instead of EqualFold, or reading only the block form.
func TestMarkerSpellingToleratesTheWaysAModelWritesIt(t *testing.T) {
	for _, fm := range []string{
		"metadata: {origin: mini-learned}\n",
		"metadata:\n  origin: mini-learned\n",
		"metadata:\n  origin: Mini-Learned\n",
		"metadata:\n  owner: someone\n  origin: \"mini-learned\"\n",
	} {
		root := t.TempDir()
		write(t, root, "s", "name: s\ndescription: d\n"+fm, "b")
		sk := Discover([]Root{{Dir: root, Origin: OriginLearned}}).All()
		if len(sk) != 1 {
			t.Fatalf("frontmatter %q did not load: skipped", fm)
		}
		if !sk[0].AgentAuthored() {
			t.Errorf("frontmatter %q not recognised as the marker", fm)
		}
	}
}

// TestAForeignMarkerIsNotOurs: `metadata.origin` is a public field other agents write to,
// and a value we did not write is a fact about someone else's tool, not a licence for
// this agent to edit the file.
//
// Red on: treating any non-empty metadata.origin as the agent's own.
func TestAForeignMarkerIsNotOurs(t *testing.T) {
	root := t.TempDir()
	write(t, root, "theirs", "name: theirs\ndescription: d\nmetadata: {origin: claude-code}\n", "b")
	sk := Discover([]Root{{Dir: root, Origin: OriginLearned}}).All()
	if len(sk) != 1 {
		t.Fatalf("a foreign marker lost the skill: %v", sk)
	}
	if sk[0].Marker != "claude-code" {
		t.Errorf("Marker = %q, want the raw claim so /skills can print it", sk[0].Marker)
	}
	if sk[0].AgentAuthored() {
		t.Error("another harness's marker claimed the skill as this agent's own")
	}
	if got := Discover([]Root{{Dir: root, Origin: OriginLearned}}).Catalog(); !strings.Contains(got, "<origin>learned</origin>") {
		t.Errorf("a foreign marker should leave the root's label alone:\n%s", got)
	}
}

// TestMetadataOfAnyShapeNeverLosesASkill is the leniency rule applied to the one map the
// parser looks inside. metadata is where every vendor puts its extensions, so a nested
// value or a non-string origin has to cost a warning at most - losing the skill is
// dropping a file the human can see on disk, which is the failure this package exists to
// avoid.
//
// Red on: Metadata back to map[string]string, which fails the whole document.
func TestMetadataOfAnyShapeNeverLosesASkill(t *testing.T) {
	for _, fm := range []string{
		"metadata:\n  origin: mini-learned\n  when:\n    user: victor\n",
		"metadata:\n  origin: 7\n",
		"metadata: [not, a, map]\n",
	} {
		root := t.TempDir()
		write(t, root, "s", "name: s\ndescription: d\n"+fm, "b")
		got := Discover([]Root{{Dir: root, Origin: OriginLearned}})
		if len(got.All()) != 1 {
			t.Errorf("frontmatter %q lost the skill: %v", fm, got.Warnings())
		}
	}
}

// TestHumanRootWinsTheNameInEitherRootOrder is Rule 1. The order of the roots slice is
// exactly what Roots() is free to change for rendering, and §10.2's failure is the one
// where "who wins" fell out of a scanning order: a project-scope agent skill whose
// directory is auto-deploy but whose frontmatter says deploy takes a human's name.
//
// Red on: folding the two passes in Discover back into one, which makes the learned root
// win whenever it is scanned first.
func TestHumanRootWinsTheNameInEitherRootOrder(t *testing.T) {
	user, learned := t.TempDir(), t.TempDir()
	humanDir := plain(t, user, "deploy", "deploy", "the human's own deploy procedure")
	agentDir := mark(t, learned, "auto-deploy", "deploy")

	for _, order := range [][]Root{
		{{Dir: user, Origin: OriginUser}, {Dir: learned, Origin: OriginLearned}},
		{{Dir: learned, Origin: OriginLearned}, {Dir: user, Origin: OriginUser}},
	} {
		set := Discover(order)
		if len(set.All()) != 1 {
			t.Fatalf("one name produced %d advertised skills: %v", len(set.All()), set.Warnings())
		}
		if got := set.All()[0]; got.Origin != OriginUser || got.Dir != humanDir {
			t.Errorf("a learned skill took a human name: %+v", got)
		}
		shadow := set.Shadowed()
		if len(shadow) != 1 {
			t.Fatalf("the loser was dropped rather than kept and marked: %v", shadow)
		}
		if shadow[0].Dir != agentDir || !shadow[0].Shadowed() {
			t.Errorf("shadowed entry is the wrong skill: %+v", shadow[0])
		}
		if shadow[0].ShadowedBy != set.All()[0] {
			t.Error("the shadowed skill does not name its winner, so the menu cannot say what to fix")
		}
		if shadow[0].Marker != LearnedMarker {
			t.Error("the hidden skill lost its marker, so /skills cannot tell the human it was the agent's")
		}
		var said bool
		for _, w := range set.Warnings() {
			if strings.Contains(w, "shadowed") && strings.Contains(w, "Rule 1") {
				said = true
			}
		}
		if !said {
			t.Errorf("the collision must say which rule decided it: %v", set.Warnings())
		}
	}
}

// TestShadowedSkillReachesNothingTheModelSees: the whole argument for hiding rather than
// listing-and-blocking is §8.4's rule for disabled skills and §10.2's for ambiguous ones.
// A second entry under a name the model cannot address is a routing bug, and a hot-reload
// notice that says "now available: deploy" beside an unchanged deploy is worse than
// silence.
//
// Red on: appending the shadowed skills to Set.all.
func TestShadowedSkillReachesNothingTheModelSees(t *testing.T) {
	user, learned := t.TempDir(), t.TempDir()
	plain(t, user, "deploy", "deploy", "the human's own deploy procedure")
	agentPath := filepath.Join(mark(t, learned, "auto-deploy", "deploy"), FileName)

	set := Discover([]Root{{Dir: user, Origin: OriginUser}, {Dir: learned, Origin: OriginLearned}})
	if got := strings.Count(set.Catalog(), "<name>deploy</name>"); got != 1 {
		t.Errorf("catalog lists %d skills named deploy:\n%s", got, set.Catalog())
	}
	if snap := set.Snapshot(); len(snap) != 1 || snap["deploy"].Description != "the human's own deploy procedure" {
		t.Errorf("snapshot advertises the shadowed description: %v", snap)
	}
	// A later scan that keeps the same winner must not read as a change, which is
	// what a mid-session notice for the hidden file would otherwise be.
	if d := Diff(set.Snapshot(), set.Rescan()); !d.Empty() {
		t.Errorf("rescanning the same tree moved the catalog: %+v", d)
	}
	if n := Notice(Diff(map[string]AdvertisedSkill{}, set)); !strings.Contains(n, "the human's own") || strings.Contains(n, "auto-deploy") {
		t.Errorf("notice should announce the winner only:\n%s", n)
	}
	if set.All()[0].Path == agentPath {
		t.Error("the catalog hands the model the hidden skill's file")
	}
}

// TestLearnedSkillNeverTakesAShippedName is Rule 1 read across to builtins: they are
// human text, versioned with the program, and §7.11's installer already refuses to
// clobber a human's file here. It is also the one place this test file disagrees with the
// survey, which puts the learned roots "above builtins" in the ladder - see the report.
// Render order is unaffected: shipped skills still list last.
//
// Red on: making the first pass skip OriginBuiltin, so a builtin loses its name.
func TestLearnedSkillNeverTakesAShippedName(t *testing.T) {
	learned, builtin, user := t.TempDir(), t.TempDir(), t.TempDir()
	mark(t, learned, "debugging", "debugging")
	ship := plain(t, builtin, "debugging", "debugging", "shipped methodology")
	plain(t, user, "go", "go", "user go skill")

	set := Discover([]Root{
		{Dir: user, Origin: OriginUser},
		{Dir: learned, Origin: OriginLearned},
		{Dir: builtin, Origin: OriginBuiltin},
	})
	if len(set.All()) != 2 {
		t.Fatalf("want go + shipped debugging, got %v", set.All())
	}
	if set.All()[1].Origin != OriginBuiltin || set.All()[1].Dir != ship {
		t.Errorf("the shipped skill lost its name to the agent's, or moved in the listing: %+v", set.All()[1])
	}
	if len(set.Shadowed()) != 1 || set.Shadowed()[0].Origin != OriginLearned {
		t.Errorf("the agent's debugging skill should be kept and marked: %v", set.Shadowed())
	}
}

// TestLearnedRootsStillBeatEachOtherByScope keeps the ladder inside the class: a
// procedure learned while working in this repo belongs to it, and §7.10 puts the
// per-project root above the global one. The message must not claim Rule 1 here, because
// the advice differs - one case means "move your file", the other "your project copy wins
// over your home copy", and a human given the wrong one of those hunts for the wrong bug.
//
// Red on: claiming the learned pass in arbitrary order, or reusing the Rule 1 clause for
// every shadow.
func TestLearnedRootsStillBeatEachOtherByScope(t *testing.T) {
	proj, global := t.TempDir(), t.TempDir()
	mine := mark(t, proj, "deploy", "deploy")
	mark(t, global, "deploy", "deploy")

	set := Discover([]Root{{Dir: proj, Origin: OriginLearned}, {Dir: global, Origin: OriginLearned}})
	if len(set.All()) != 1 || set.All()[0].Root != proj {
		t.Fatalf("the project-scoped learned root should win: %v", set.All())
	}
	if len(set.Shadowed()) != 1 || set.Shadowed()[0].Root != global {
		t.Fatalf("the global copy should be shadowed, got %v", set.Shadowed())
	}
	for _, w := range set.Warnings() {
		if strings.Contains(w, "Rule 1") {
			t.Errorf("scope precedence inside the learned class is not Rule 1: %q", w)
		}
	}
	if set.All()[0].Dir != mine || set.All()[0].Shadowed() {
		t.Errorf("the winner is %+v, want the project-scoped copy and unshadowed", set.All()[0])
	}
}

// TestRescanRecomputesShadowing is the sequence that actually happens: the agent wrote
// its skill weeks ago, and the human authors theirs today. Nothing is remembered between
// scans, so the second Discover is where the agent's copy becomes invisible - and the
// first one is the control that proves the test is about the human's file arriving, not
// about a name that never resolved.
//
// Red on: carrying owner or ShadowedBy across scans, which is what a cache would do.
func TestRescanRecomputesShadowing(t *testing.T) {
	user, learned := t.TempDir(), t.TempDir()
	mark(t, learned, "deploy", "deploy")
	first := Discover([]Root{{Dir: user, Origin: OriginUser}, {Dir: learned, Origin: OriginLearned}})
	if len(first.All()) != 1 || first.All()[0].Origin != OriginLearned || len(first.Shadowed()) != 0 {
		t.Fatalf("with no human skill the agent's own should be visible: %+v %v", first.All(), first.Shadowed())
	}

	plain(t, user, "deploy", "deploy", "the human's own deploy procedure")
	next := first.Rescan()
	if len(next.All()) != 1 || next.All()[0].Origin != OriginUser {
		t.Errorf("a human skill arriving later did not take its name: %+v", next.All())
	}
	if len(next.Shadowed()) != 1 {
		t.Errorf("the agent's copy should now be listed as shadowed: %v", next.Shadowed())
	}
}

// TestMarkerInAHumanRootClaimsNothing is the disagreement case §7.10 says must not be
// smoothed over: a model with bash can write the marker into ~/.agents/skills. Authorship
// is not write access, so the skill is neither updatable nor archivable there - and it is
// said out loud, because it means something wrote outside its roots.
//
// Red on: dropping the Origin == OriginLearned half of AgentAuthored.
func TestMarkerInAHumanRootClaimsNothing(t *testing.T) {
	home := t.TempDir()
	mark(t, home, "deploy", "deploy")
	set := Discover([]Root{{Dir: home, Origin: OriginUser}})
	if len(set.All()) != 1 {
		t.Fatalf("the skill was dropped for carrying a marker: %v", set.Warnings())
	}
	sk := set.All()[0]
	if sk.Marker != LearnedMarker {
		t.Errorf("the claim should still be readable: %q", sk.Marker)
	}
	if sk.AgentAuthored() || sk.Label() != OriginUser {
		t.Errorf("a marker in a user root made it writable or relabelled it: %q", sk.Label())
	}
	var said bool
	for _, w := range set.Warnings() {
		if strings.Contains(w, LearnedMarker) && strings.Contains(w, OriginUser) {
			said = true
		}
	}
	if !said {
		t.Errorf("the disagreement between marker and root must be reported: %v", set.Warnings())
	}
}

// TestUnmarkedSkillInALearnedRootIsNotTheAgentsToArchive covers Rule 3's boundary before
// the sweep exists (step 10): the sweep renames a directory with nobody watching, and a
// file a human dropped in ~/.mini/skills-learned is not its to move. The label stays
// `learned`, which is the root's honest answer about the directory.
//
// Red on: AgentAuthored dropping the marker requirement.
func TestUnmarkedSkillInALearnedRootIsNotTheAgentsToArchive(t *testing.T) {
	learned := t.TempDir()
	plain(t, learned, "helpers", "helpers", "a human's file in an agent directory")
	sk := Discover([]Root{{Dir: learned, Origin: OriginLearned}}).All()[0]
	if sk.AgentAuthored() {
		t.Error("a file that claims nothing was treated as the agent's own")
	}
	if sk.Label() != OriginLearned {
		t.Errorf("label = %q, want the root's class", sk.Label())
	}
}

// TestRootsRenderOrderIsHumanFirstAndShippedLast pins the order the survey asks for
// (§7.10: "list human roots first and builtins last") separately from who wins a name,
// because the two are now decided by different code and only the first is a rendering
// choice. It also keeps the learned roots between the two, which is what makes a
// same-scope collision resolve to the more specific one.
//
// Red on: reordering Roots(), including the tempting "fix" of moving builtin ahead of
// learned to get Rule 1 by ordering.
func TestRootsRenderOrderIsHumanFirstAndShippedLast(t *testing.T) {
	base := t.TempDir()
	state, repo := filepath.Join(base, "state"), filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "pkgs"), 0o755); err != nil {
		t.Fatal(err)
	}
	roots := Roots(filepath.Join(repo, "pkgs"), repo, state, "/home/v", []string{"/opt/skills"})
	var class []string
	for _, r := range roots {
		if len(class) == 0 || class[len(class)-1] != r.Origin {
			class = append(class, r.Origin)
		}
	}
	want := []string{OriginProject, OriginUser, OriginLearned, OriginBuiltin}
	if strings.Join(class, ",") != strings.Join(want, ",") {
		t.Errorf("root classes = %v, want %v", class, want)
	}
	last := roots[len(roots)-1]
	if last.Origin != OriginBuiltin || last.Dir != BuiltinRoot(state) {
		t.Errorf("the shipped root must be scanned last: %+v", last)
	}
	// The project-scoped learned root before the general one: a procedure learned in
	// this checkout belongs to it.
	if roots[len(roots)-2].Dir != filepath.Join(state, "skills-learned") {
		t.Errorf("the general learned root should be second-to-last: %+v", roots[len(roots)-2])
	}
	if got, want := roots[len(roots)-3].Dir, filepath.Join(state, "projects", ProjectSlug(repo), "skills"); got != want {
		t.Errorf("project-scoped learned root = %s, want %s", got, want)
	}
}

// TestEndToEndOverRealRootLayout is the whole of step 9 through the door host actually
// uses: Roots() building the real state layout - two project ancestors, the user's
// .agents/skills, both learned roots, the extracted builtin root - and Discover deciding
// over it. The unit tests hand it a []Root; this one proves the two halves agree, because
// a Rule 1 that only holds for a hand-built slice is not a rule at all. The learned skill
// here is the §10.2 shape exactly: directory auto-deploy, frontmatter name: deploy,
// written by the agent in its own project-scoped root, against a human's user-level
// deploy.
//
// Red on: the single-pass dedupe (the agent takes deploy), on Roots() dropping the
// learned roots, and on Label() or the emit order moving.
func TestEndToEndOverRealRootLayout(t *testing.T) {
	base := t.TempDir()
	state := filepath.Join(base, "state")
	home := filepath.Join(base, "home")
	repo := filepath.Join(base, "repo")
	roots := Roots(filepath.Join(repo, "pkgs"), repo, state, home, nil)

	pkgs := filepath.Join(repo, "pkgs", agentsDir, "skills")
	slug := filepath.Join(state, "projects", ProjectSlug(repo), "skills")
	for _, d := range []string{pkgs,
		filepath.Join(repo, agentsDir, "skills"),
		filepath.Join(home, agentsDir, "skills"),
		slug,
		filepath.Join(state, "skills-learned"),
		BuiltinRoot(state),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	plain(t, pkgs, "hatch", "hatch", "project skill")
	plain(t, filepath.Join(home, agentsDir, "skills"), "deploy", "deploy", "the human's deploy")
	mark(t, slug, "auto-deploy", "deploy") // the agent's, same name, its own root
	mark(t, filepath.Join(state, "skills-learned"), "own", "own")
	mark(t, filepath.Join(state, "skills-learned"), "learned-debugging", "debugging")
	plain(t, BuiltinRoot(state), "debugging", "debugging", "shipped methodology")

	set := Discover(roots)

	var order []string
	for _, sk := range set.All() {
		order = append(order, sk.Name+":"+sk.Origin)
	}
	want := "hatch:project,deploy:user,own:learned,debugging:builtin"
	if got := strings.Join(order, ","); got != want {
		t.Errorf("advertised = %q, want %q", got, want)
	}

	cat := set.Catalog()
	if n := strings.Count(cat, "<name>deploy</name>"); n != 1 {
		t.Errorf("catalog lists deploy %d times:\n%s", n, cat)
	}
	if !strings.Contains(cat, "<name>own</name>") || !strings.Contains(cat, "<origin>"+LearnedMarker+"</origin>") {
		t.Errorf("the agent's own surviving skill is not labelled %s:\n%s", LearnedMarker, cat)
	}
	if strings.Contains(cat, "auto-deploy") || strings.Contains(cat, "learned-debugging") {
		t.Errorf("a hidden skill leaked into the catalog:\n%s", cat)
	}
	for _, sk := range set.All() {
		if sk.Origin == OriginBuiltin && sk.Name != "debugging" {
			t.Errorf("unexpected builtin %+v", sk)
		}
	}
	// Last visible skill is the shipped one: the listing promise in §7.10 holds over
	// the real layout, not just over Roots().
	if last := set.All()[len(set.All())-1]; last.Origin != OriginBuiltin {
		t.Errorf("the catalog ends with %s, want the shipped skill last", last.Origin)
	}

	shadow := set.Shadowed()
	if len(shadow) != 2 {
		t.Fatalf("want the project-learned deploy and the learned debugging hidden, got %v", shadow)
	}
	if shadow[0].Dir != filepath.Join(slug, "auto-deploy") || shadow[0].ShadowedBy.Name != "deploy" ||
		shadow[0].ShadowedBy.Origin != OriginUser {
		t.Errorf("the agent's deploy lost to the wrong thing: %+v", shadow[0])
	}
	if shadow[1].ShadowedBy.Origin != OriginBuiltin {
		t.Errorf("the agent's debugging lost to %+v, want the shipped one", shadow[1].ShadowedBy)
	}
	// Label is about authorship, not visibility: the hidden file is still the agent's
	// own text and stays updatable, it just does not win the name. The label never
	// reaches the catalog - it is not advertised - so this is the menu's line: "this
	// one is yours, and it is hidden behind theirs".
	if !shadow[0].AgentAuthored() || !shadow[0].Shadowed() || shadow[0].Label() != LearnedMarker {
		t.Errorf("a hidden authored skill must still report itself and its authorship: %q %v",
			shadow[0].Label(), shadow[0].Shadowed())
	}
	// The two collisions need different sentences, because they have different
	// remedies and the old single message sent the second one to the wrong place.
	// Losing to a human's skill is precedence working: §7.10 Rule 1, nothing to fix.
	// Losing to a skill shipped with mini is a naming mistake, since a shipped name is
	// never going to move and the loser can no longer be archived out of sight. Saying
	// "human roots always win" over a builtin winner tells the reader to go look for a
	// precedence bug in a table that is behaving exactly as designed.
	var precedence, rename int
	for _, w := range set.Warnings() {
		switch {
		case strings.Contains(w, "Rename it"):
			rename++
			if !strings.Contains(w, "shipped with mini") {
				t.Errorf("the naming warning does not say what it collides with: %q", w)
			}
		case strings.Contains(w, "Rule 1"):
			if strings.Contains(w, "shipped") {
				t.Errorf("a builtin must not be reported as a human root: %q", w)
			}
			precedence++
		}
	}
	if precedence != 1 || rename != 1 {
		t.Errorf("want 1 precedence warning and 1 naming warning, got %d and %d of %v",
			precedence, rename, set.Warnings())
	}
}

// TestVisibleOrderIsScanOrderBuiltinsLast pins §7.10's render rule on the *advertised*
// list rather than on Roots(): "list human roots first and builtins last". Roots() has
// always held it; the two-pass dedupe is what could break it, because claiming names by
// class and then emitting by class would float a shipped skill above the agent's own
// ones, reordering the catalog every time a learned skill appears.
//
// Red on: building Set.all from the class passes instead of the scan order.
func TestVisibleOrderIsScanOrderBuiltinsLast(t *testing.T) {
	user, learned, builtin := t.TempDir(), t.TempDir(), t.TempDir()
	plain(t, user, "go", "go", "the user's Go skill")
	mark(t, learned, "own", "own")
	plain(t, builtin, "debugging", "debugging", "shipped methodology")
	roots := []Root{
		{Dir: user, Origin: OriginUser},
		{Dir: learned, Origin: OriginLearned},
		{Dir: builtin, Origin: OriginBuiltin},
	}

	var origins []string
	for _, sk := range Discover(roots).All() {
		origins = append(origins, sk.Origin)
	}
	if got := strings.Join(origins, ","); got != "user,learned,builtin" {
		t.Errorf("clean tree lists %q, want the root order with shipped last", got)
	}

	// Now the same tree with the agent's skill losing a name: the survivor keeps the
	// shipped skill's position at the end, and nothing else shifts forward into a
	// different slot than the one its root gives it.
	mark(t, learned, "own-debugging", "debugging")
	var after []string
	for _, sk := range Discover(roots).All() {
		after = append(after, sk.Name)
	}
	if got := strings.Join(after, ","); got != "go,own,debugging" {
		t.Errorf("after a shadow the catalog reads %q, want go,own,debugging", got)
	}
}

// TestAccessorsSurviveADisabledSession: host leaves Loop.Skills nil when
// has no store, and the menu will ask both questions of whatever it is
// holding. A nil check in the UI is a crash waiting for the next caller.
//
// Red on: any of the new accessors dereferencing a nil receiver.
func TestAccessorsSurviveADisabledSession(t *testing.T) {
	var set *Set
	if len(set.Shadowed()) != 0 || !set.Empty() || set.Catalog() != "" || len(set.Roots()) != 0 {
		t.Error("a nil set should answer nothing")
	}
	var sk *Skill
	if sk.Shadowed() || sk.AgentAuthored() || sk.Label() != "" {
		t.Error("a nil skill should answer nothing")
	}
}
