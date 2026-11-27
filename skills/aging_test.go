package skills

// §7.10 Rule 3: aging learned skills out by disuse. Step 10 of §7.7.
//
// The class these tests are written against is "a rename with nobody watching". Every one
// asserts what is still on disk as much as what the report says, because the operation is
// reversible only while the directory is there: an implementation that deleted instead of
// renamed, that reached outside the agent's own roots, or that archived a skill the model
// read yesterday, would still produce a plausible report.
//
// The tree, the mtime helper and the fake ledger are in lifecycle_test.go.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSweepArchivesAnIdleLearnedSkillIntoItsOwnRootsSibling is the whole of Rule 3 in one
// move: an authored skill with an old directory and no read becomes an entry in the
// skills-archived/ sibling of the root it came from, still on disk, still a skill
// directory, and out of the catalog.
//
// Red on: deleting instead of renaming (the destination assert fails), archiving into one
// shared directory instead of the root's sibling (the path assert fails), or leaving it in
// the catalog after the move (the rescan assert fails).
func TestSweepArchivesAnIdleLearnedSkillIntoItsOwnRootsSibling(t *testing.T) {
	l := newLayout(t)
	from := mark(t, l.projectRoot, "paperclip", "paperclip")
	body := mustRead(t, filepath.Join(from, FileName))
	aged(t, from, 100*day)

	// §7.10 names the destination: a skill from ~/.mini/projects/<slug>/skills lands in
	// ~/.mini/projects/<slug>/skills-archived, spelled out from the survey's sentence
	// rather than from ArchivedRoot, so a change to the helper has to break this too.
	want := filepath.Join(l.state, "projects", ProjectSlug(l.repo), ArchivedDirName, "paperclip")

	now := time.Now()
	led := &fakeLedger{}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: now, Ledger: led.walk})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != 1 || res.Archived[0].Name != "paperclip" {
		t.Fatalf("archived = %+v, want paperclip", res.Archived)
	}
	if res.Archived[0].To != want {
		t.Errorf("archived to %s, want the root's own sibling %s", res.Archived[0].To, want)
	}
	// Never delete: the file is the reason the operation is allowed at all.
	if got := mustRead(t, filepath.Join(want, FileName)); got != body {
		t.Errorf("the archived copy differs from what was moved: %q", got)
	}
	if _, err := os.Stat(from); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the learned root still holds %s (stat err %v)", from, err)
	}
	if sk := advertised(l.scan(), "paperclip"); sk != nil {
		t.Errorf("an archived skill is still advertised from %s", sk.Dir)
	}
	if len(res.Refused) != 0 {
		t.Errorf("nothing should have been refused: %v", res.Refused)
	}
	// One line, and the line has to name the destination: an archived skill with no path
	// attached is a disappeared skill as far as a human is concerned.
	n := res.Notice()
	if n == "" || strings.Contains(n, "\n") {
		t.Fatalf("notice is not one line: %q", n)
	}
	for _, want := range []string{"1 learned skill", "90d", ArchivedDirName, "paperclip", "nothing was deleted"} {
		if !strings.Contains(n, want) {
			t.Errorf("notice %q does not say %q", n, want)
		}
	}
	// The walk is bounded by the TTL, which session/callhistory.go says is the only knob
	// there is for its cost.
	if len(led.since) != 1 || !led.since[0].Equal(now.Add(-90*day)) {
		t.Errorf("ledger asked for rows since %v; want the TTL cutoff %v, which is the only thing bounding the walk", led.since, now.Add(-90*day))
	}
}

// TestSweepNeverTouchesAHandWrittenSkillInTheLearnedRoot is §7.11's lesson, one root
// over: ~/.mini/skills-learned reads like the natural home for a hand-written skill
// collection, and someone will put one there. The obvious implementation is a rename over
// a directory full of old markdown.
//
// It also pins the silence: the report and the notice do not mention the file at all. The
// marker exists to let mini manage its own files, not to report on who wrote someone
// else's, and a startup line saying "left X alone, it is not mine" tells the model that a
// human keeps files in there, which is a fact the sweep has no business publishing.
//
// Red on: gating on Origin alone - the root's answer without the file's - or on listing
// untouched entries in the report.
func TestSweepNeverTouchesAHandWrittenSkillInTheLearnedRoot(t *testing.T) {
	l := newLayout(t)
	hand := plain(t, l.generalRoot, "helpers", "helpers", "a human's collection, dropped here by hand")
	foreign := write(t, l.generalRoot, "theirs", "name: theirs\ndescription: d\nmetadata: {origin: claude-code}\n", "theirs body")
	mine := mark(t, l.generalRoot, "own", "own")
	for _, d := range []string{hand, foreign, mine} {
		aged(t, d, 400*day)
	}
	handBody, foreignBody := mustRead(t, filepath.Join(hand, FileName)), mustRead(t, filepath.Join(foreign, FileName))

	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	for _, d := range []string{hand, foreign} {
		if _, err := os.Stat(filepath.Join(d, FileName)); err != nil {
			t.Errorf("%s was moved or removed: %v", d, err)
		}
	}
	if got := mustRead(t, filepath.Join(hand, FileName)); got != handBody {
		t.Errorf("the human's file changed: %q", got)
	}
	if got := mustRead(t, filepath.Join(foreign, FileName)); got != foreignBody {
		t.Errorf("a foreign-marked file changed: %q", got)
	}
	if len(res.Archived) != 1 || res.Archived[0].Name != "own" {
		t.Errorf("the sweep moved %+v, want only the marked one", res.Archived)
	}
	if _, err := os.Stat(filepath.Join(ArchivedRoot(l.generalRoot), "own")); err != nil {
		t.Errorf("the authored skill did not reach %s: %v", ArchivedRoot(l.generalRoot), err)
	}
	for _, text := range []string{strings.Join(res.Refused, "\n"), res.Notice()} {
		for _, named := range []string{"helpers", "theirs"} {
			if strings.Contains(text, named) {
				t.Errorf("a skill the sweep may not touch is reported (%q contains %q)", text, named)
			}
		}
	}
}

// TestSweepNeverReachesOutsideTheAgentRoots covers the other half of AgentAuthored: the
// root, not just the marker. A marker in a human root is a file something wrote outside
// its roots, and Rule 1's answer is that it behaves as a human's - never updated, never
// archived. The shipped root is the worst case to get wrong, since §7.11's installer
// already refuses to clobber a human's file there.
//
// Red on: testing the marker alone instead of AgentAuthored, or sweeping every root the
// scan was given.
func TestSweepNeverReachesOutsideTheAgentRoots(t *testing.T) {
	l := newLayout(t)
	userMarked := write(t, l.userRoot, "user-own", "name: user-own\ndescription: d\nmetadata: {origin: mini-learned}\n", "user body")
	builtin := plain(t, l.builtinRoot, "debugging", "debugging", "shipped methodology")
	projectCheckedIn := plain(t, filepath.Join(l.repo, agentsDir, "skills"), "build", "build", "checked into the repo")
	for _, d := range []string{userMarked, builtin, projectCheckedIn} {
		aged(t, d, 400*day)
	}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !res.Empty() {
		t.Errorf("a sweep over human roots did something: %+v", res)
	}
	for _, d := range []string{userMarked, builtin, projectCheckedIn} {
		if _, err := os.Stat(filepath.Join(d, FileName)); err != nil {
			t.Errorf("%s was moved out of a root the agent does not own: %v", d, err)
		}
		if _, err := os.Stat(filepath.Join(ArchivedRoot(d))); err == nil {
			t.Errorf("an archive appeared beside %s", d)
		}
	}
	if n := res.Notice(); n != "" {
		t.Errorf("a sweep that did nothing printed %q", n)
	}
}

// TestSweepKeepsASkillTheLedgerSaysWasRead is the sentence Rule 3 exists for: qwen ages
// on mtime and so punishes the skill mini learned on day one and has used every day since.
// A 200-day-old directory with a read yesterday is a live skill.
//
// Red on: dropping the read half of the signal, or keying the fold by anything other than
// the directory the row has to name.
func TestSweepKeepsASkillTheLedgerSaysWasRead(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.generalRoot, "pdf-forms", "pdf-forms")
	aged(t, dir, 200*day)
	now := time.Now()

	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: now,
		Ledger: rowsLedger(readRow(filepath.Join(dir, FileName), now.Add(-1*day)))})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !res.Empty() {
		t.Errorf("a skill read yesterday was archived: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("a read skill no longer exists: %v", err)
	}
	if advertised(l.scan(), "pdf-forms") == nil {
		t.Error("a read skill left the catalog")
	}
}

// TestSweepCreditsAReadInsideTheSkillDirectoryButNotASiblings is the boundary rule
// arriving through the seam. A skill that says "read references/notes.md" has been
// engaged, so the directory match has to cover what is inside it; and `/root/go` is a
// literal substring of `/root/golang`, so a sibling's read must not keep a dead skill
// alive forever, which is the direction of error that refills the catalog.
//
// Red on: matching with strings.Contains, or crediting by name (both skills here claim
// distinct names, so only the path boundary distinguishes them).
func TestSweepCreditsAReadInsideTheSkillDirectoryButNotASiblings(t *testing.T) {
	l := newLayout(t)
	goDir := mark(t, l.generalRoot, "go", "go")
	golang := mark(t, l.generalRoot, "golang", "golang")
	aged(t, goDir, 200*day)
	aged(t, golang, 200*day)
	now := time.Now()

	led := &fakeLedger{rows: []ReadCall{
		readRow(golang, now.Add(-2*day)),                                          // the sibling's directory
		bashRow("sed -n 1,20p "+filepath.Join(golang, FileName), now.Add(-2*day)), // ...and its file
	}}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: now, Ledger: led.walk})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != 1 || res.Archived[0].Name != "go" {
		t.Fatalf("archived %+v, want only go", res.Archived)
	}
	if _, err := os.Stat(filepath.Join(golang, FileName)); err != nil {
		t.Errorf("a sibling's read moved a live skill: %v", err)
	}

	// And the inside-the-directory case, which is the half that must credit.
	l2 := newLayout(t)
	own := mark(t, l2.generalRoot, "go", "go")
	note := filepath.Join(own, "references", "notes.md")
	if err := os.MkdirAll(filepath.Dir(note), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(note, []byte("notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	aged(t, own, 200*day) // Chtimes last: writing above bumped the directory
	res2, err := l2.scan().SweepAged(Aging{Learned: l2.learned, TTL: 90 * day, Now: now,
		Ledger: rowsLedger(bashRow("cat "+note, now.Add(-5*day)))})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !res2.Empty() {
		t.Errorf("reading a skill's own reference file did not count as reading it: %+v", res2)
	}
}

// TestSweepKeepsASkillWhoseFileWasEditedInPlace is the term §7.10's formula is missing.
// Rule 4's authoring path is the agent updating an existing skill, which rewrites
// SKILL.md and leaves the directory's mtime where it was - renaming nothing into a
// directory is not a change to the directory. On the survey's formula alone, the skill
// polished every week for a month is archived on the strength of the day it was created.
//
// Red on: dropping sk.Path from lastActivity, which is the one place this file
// deliberately contradicts §7.10.
func TestSweepKeepsASkillWhoseFileWasEditedInPlace(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.generalRoot, "deploy", "deploy")
	aged(t, dir, 200*day)
	// Rule 4's authoring path: the agent rewrites the existing skill, so the file is
	// yesterday's and the directory is still the day it was created.
	if err := os.WriteFile(filepath.Join(dir, FileName),
		[]byte("---\nname: deploy\ndescription: d\nmetadata: {origin: mini-learned}\n---\n\nrewritten yesterday"), 0o644); err != nil {
		t.Fatal(err)
	}
	agedDirOnly(t, dir, 200*day) // the write bumped the directory; put it back
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !res.Empty() {
		t.Errorf("a skill whose SKILL.md was rewritten yesterday was archived: %+v", res)
	}
}

// TestSweepStopsAtTheTTLBoundary keeps the two age comparisons in their places. An entry
// is aged when it is *older* than the TTL, so evidence landing exactly on the cutoff stays
// advertised and one nanosecond older does not. Both need their own case because the
// candidate gate only ever sees the directory: a skill rescued or condemned by its newest
// read is decided by the second comparison, and flipping either one ages everything the
// config default describes - which for a 90d TTL means anything not touched this quarter.
//
// Red on: flipping the interval in either comparison (both call olderThan, so a flip there
// lands on all four cases at once).
func TestSweepStopsAtTheTTLBoundary(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name     string
		dirAge   time.Duration
		readAge  time.Duration // negative means no read row at all
		archived bool
	}{
		{"directory exactly the TTL old", 90 * day, -1, false},
		{"directory one nanosecond older", 90*day + time.Nanosecond, -1, true},
		{"read exactly at the cutoff", 200 * day, 90 * day, false},
		{"read one nanosecond past it", 200 * day, 90*day + time.Nanosecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLayout(t)
			dir := mark(t, l.generalRoot, "own", "own")
			stamp(t, dir, now.Add(-tc.dirAge))
			led := emptyLedger()
			if tc.readAge >= 0 {
				led = rowsLedger(readRow(filepath.Join(dir, FileName), now.Add(-tc.readAge)))
			}
			res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: now, Ledger: led})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if got := len(res.Archived) == 1; got != tc.archived {
				t.Fatalf("archived = %v, want %v (%+v)", got, tc.archived, res)
			}
		})
	}
}

// TestNoticeStaysOneLineWhenTheWholeDirectoryAges is that first-sweep case: a TTL that has
// not run in a year finds every skill in the root at once.
//
// Red on: listing r.Archived unconditionally in Notice.
func TestNoticeStaysOneLineWhenTheWholeDirectoryAges(t *testing.T) {
	l := newLayout(t)
	const n = 40
	var names []string
	for i := range n {
		name := fmt.Sprintf("skill-%02d", i)
		dir := mark(t, l.generalRoot, name, name)
		aged(t, dir, 200*day)
		names = append(names, name)
	}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != n {
		t.Fatalf("archived %d of %d", len(res.Archived), n)
	}
	line := res.Notice()
	if strings.Contains(line, "\n") {
		t.Errorf("the notice ran to %d lines", strings.Count(line, "\n")+1)
	}
	if !strings.HasPrefix(line, "aged 40 learned skills") {
		t.Errorf("the notice should lead with the count: %q", line)
	}
	if !strings.Contains(line, "and 36 more") || strings.Contains(line, "skill-20") {
		t.Errorf("the notice lists forty names instead of counting them: %q", line)
	}
	// Every one of them is still in the report, which is where the paths belong.
	for i, a := range res.Archived {
		if a.Name != names[i] {
			t.Errorf("report entry %d = %s, want %s", i, a.Name, names[i])
		}
	}
}

// TestSweepOpensTheLedgerOnlyWhenSomethingIsIdle is the cost property. The walk is the
// expensive half (~0.3 s per 17,692 rows in session/callhistory.go, per store and per
// scope), and this feature is proposed for every process start, so a machine with nothing
// old in its learned roots must not pay it at all. Since activity is a max, a fresh
// directory cannot be aged by any amount of ledger evidence, which is what makes the gate
// free rather than lucky.
//
// Red on: walking the ledger before filtering by mtime.
func TestSweepOpensTheLedgerOnlyWhenSomethingIsIdle(t *testing.T) {
	l := newLayout(t)
	mark(t, l.generalRoot, "fresh", "fresh")
	mark(t, l.projectRoot, "fresher", "fresher")

	led := &fakeLedger{}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: led.walk})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(led.asks) != 0 {
		t.Errorf("a fresh tree cost %d ledger walks (%v)", len(led.asks), led.asks)
	}
	if !res.Empty() {
		t.Errorf("fresh skills were archived: %+v", res)
	}

	// One idle entry in each root costs two walks, not one per skill: the store's own
	// note is that a pass answers every directory in a root, and N passes over the same
	// table is the shape a caller reaches for if the sweep is written per skill.
	mark(t, l.generalRoot, "old-one", "old-one")
	two := mark(t, l.generalRoot, "old-two", "old-two")
	mark(t, l.projectRoot, "old-three", "old-three")
	aged(t, two, 100*day)
	// The third one needs its own directory to age, so re-list what the mark calls made.
	for _, d := range []string{filepath.Join(l.generalRoot, "old-one"), filepath.Join(l.projectRoot, "old-three")} {
		aged(t, d, 100*day)
	}
	led2 := &fakeLedger{}
	if _, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: led2.walk}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(led2.asks) != 2 {
		t.Errorf("%d ledger walks for two roots, want one per root and not one per skill: %v", len(led2.asks), led2.asks)
	}
}

// TestSweepMovesASymlinkAndNotWhatItPointsAt covers the layout skills.go calls deliberate:
// isDir uses Stat, so a skill directory may be a symlink to somewhere else, and a learned
// root full of links into a human's own notes tree looks exactly like a learned root full
// of skills. os.Rename moves the link and leaves the target, so nothing the human wrote
// outside the agent's roots is destroyed or relocated by a sweep - which is the property
// this file's whole marker rule is protecting, arriving by a different route than the one
// the marker guards.
//
// Red on: walking into sk.Dir and moving its contents, or deleting the target.
func TestSweepMovesASymlinkAndNotWhatItPointsAt(t *testing.T) {
	l := newLayout(t)
	target := filepath.Join(l.home, "my-notes", "shared-skill")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	const body = "---\nname: shared\ndescription: d\nmetadata: {origin: mini-learned}\n---\n\nthe human's file\n"
	if err := os.WriteFile(filepath.Join(target, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(l.generalRoot, "shared")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-200 * day)
	for _, p := range []string{target, filepath.Join(target, FileName), link} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != 1 {
		t.Fatalf("archived %+v, want the link", res.Archived)
	}
	if b, err := os.ReadFile(filepath.Join(target, FileName)); err != nil || string(b) != body {
		t.Errorf("the human's file outside the agent's roots changed (%q, %v)", b, err)
	}
	to := res.Archived[0].To
	if st, err := os.Lstat(to); err != nil {
		t.Fatalf("the link did not arrive in the archive: %v", err)
	} else if st.Mode()&os.ModeSymlink == 0 {
		t.Errorf("%s is %v, want the symlink that was moved", to, st.Mode())
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the learned root still holds the link: %v", err)
	}
}

// TestSweepRefusesWhenTheArchiveIsAFile is the same refusal the promotion makes, on the
// other half of the operation: a plain file named skills-archived where the sibling should
// be is not something the sweep may resolve by deleting it. The skill stays advertised and
// the refusal is reported, because a sweep that failed on one root still reports the other.
//
// Red on: treating a MkdirAll or rename failure as fatal, or as silence.
func TestSweepRefusesWhenTheArchiveIsAFile(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.generalRoot, "own", "own")
	aged(t, dir, 200*day)
	if err := os.WriteFile(ArchivedRoot(l.generalRoot), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("a sweep that cannot write its archive should report, not fail: %v", err)
	}
	if len(res.Archived) != 0 || len(res.Refused) != 1 {
		t.Fatalf("archived %+v refused %v", res.Archived, res.Refused)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("the skill was moved or removed anyway: %v", err)
	}
	if !strings.Contains(res.Notice(), "not archived") {
		t.Errorf("the notice hides the failure: %q", res.Notice())
	}
}

// TestSweepAgesEachRootAgainstItsOwnLedgerScope is the one behavioural difference between
// the two agent roots. A project's learned root is only in that project's catalog, so its
// reads are only ever in that project's rows; the general root is in every catalog, and
// §7.10 says per-project aging there "would archive a skill that another project reads
// daily". So the sweep must ask narrowly for one root and widely for the other, and a
// scope that came out the same for both is a skill in the general root aging on one
// checkout's history.
//
// Red on: Aging.scope returning one constant for both roots.
func TestSweepAgesEachRootAgainstItsOwnLedgerScope(t *testing.T) {
	l := newLayout(t)
	general := mark(t, l.generalRoot, "own", "own")
	project := mark(t, l.projectRoot, "own-project", "own-project")
	for _, d := range []string{general, project} {
		aged(t, d, 200*day)
	}
	now := time.Now()
	// Each skill was read only where its own root's query looks.
	led := &fakeLedger{rowsByProject: map[string][]ReadCall{
		l.repo: {readRow(filepath.Join(project, FileName), now.Add(-1*day))},
		"":     {readRow(filepath.Join(general, FileName), now.Add(-1*day))},
	}}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: now, Ledger: led.walk})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !res.Empty() {
		t.Errorf("both skills were read inside their own scope, yet %+v moved", res.Archived)
	}
	if !sameStrings(led.asks, []string{l.repo, ""}) {
		t.Errorf("scopes asked = %v, want the project for its own root and then every project (%v)",
			led.asks, []string{l.repo, ""})
	}

	// Swap the evidence: a read recorded only in *another* project's rows does not
	// reach the project-scoped query, so that skill ages - while the general root,
	// queried with every project, still finds its read.
	led2 := &fakeLedger{rowsByProject: map[string][]ReadCall{
		"": {readRow(filepath.Join(general, FileName), now.Add(-1*day))},
	}}
	res2, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: now, Ledger: led2.walk})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res2.Archived) != 1 || res2.Archived[0].From != project {
		t.Fatalf("archived %+v, want only the project-scoped skill", res2.Archived)
	}

	// And a run with no project - which Roots() answers with no project root at all -
	// must not narrow the general root's query to nothing.
	l2 := newLayout(t)
	only := mark(t, l2.generalRoot, "own", "own")
	aged(t, only, 200*day)
	noProject := l2.scan()
	res3, err := noProject.SweepAged(Aging{
		Learned: Learned{StateDir: l2.state}, TTL: 90 * day, Now: now,
		Ledger: scopedLedger(map[string][]ReadCall{"": {readRow(filepath.Join(only, FileName), now.Add(-1*day))}}),
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !res3.Empty() {
		t.Errorf("a project-less run narrowed the general root's query and archived a read skill: %+v", res3.Archived)
	}
}

// TestSweepDoesNotOpenTheLedgerForABoundaryEntry makes the gate in front of the walk
// observable. An entry whose own files are exactly the TTL old cannot be archived - the
// decision after the walk needs evidence strictly older than the cutoff, and the entry's
// activity is at least its directory - so opening the ledger for it is pure cost. A gate
// one nanosecond looser than the decision pays that cost on every start for a skill that
// is about to be archived anyway, and no behavioural assertion can see it: the decision
// re-checks the same instant and keeps the entry either way. Only the walk count can.
//
// Red on: comparing the gate with <= instead of <, which every age assertion survives.
func TestSweepDoesNotOpenTheLedgerForABoundaryEntry(t *testing.T) {
	now := time.Now()
	l := newLayout(t)
	dir := mark(t, l.generalRoot, "own", "own")
	stamp(t, dir, now.Add(-90*day))
	led := &fakeLedger{}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: now, Ledger: led.walk})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if !res.Empty() {
		t.Errorf("an entry exactly at the cutoff was archived: %+v", res.Archived)
	}
	if len(led.asks) != 0 {
		t.Errorf("a boundary entry cost %d ledger walks (%v): the gate is looser than the decision",
			len(led.asks), led.asks)
	}
}

// TestSweepSaysNothingAboutADirectoryThatVanished covers the race the sweep has with
// anything else touching the state directory: the scan saw a skill, and by the time the
// sweep reached it the directory was gone. The entry is neither moved nor mentioned - "I
// could not find it" is not a fact about anyone's skill, and putting it in the report
// would tell the human only that mini is confused about a file that is not there - and the
// sweep still returns no error, because a startup pass that failed over a vanished
// directory would be able to refuse a session on nothing. The next scan drops it from the
// catalog by itself, which is where that news belongs.
//
// Red on: turning a stat failure into a Refused entry, or into an error return.
func TestSweepSaysNothingAboutADirectoryThatVanished(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.generalRoot, "own", "own")
	aged(t, dir, 200*day)
	scan := l.scan()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	res, err := scan.SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("a vanished skill failed the sweep: %v", err)
	}
	if !res.Empty() {
		t.Errorf("a vanished skill was reported: archived=%+v refused=%v", res.Archived, res.Refused)
	}
	if n := res.Notice(); n != "" {
		t.Errorf("a vanished skill produced a notice: %q", n)
	}
	if advertised(l.scan(), "own") != nil {
		t.Error("the vanished skill is still advertised by a fresh scan")
	}
}

// TestSweepMovesNothingWhenTheLedgerFails is the direction-of-error rule. Partial evidence
// is the false-miss direction, and a false miss renames a live skill out of the catalog;
// an extra pass with no evidence keeps a dead skill advertised, which is merely untidy.
//
// Red on: ignoring the walk's error and ageing on the mtime half alone.
func TestSweepMovesNothingWhenTheLedgerFails(t *testing.T) {
	l := newLayout(t)
	a := mark(t, l.generalRoot, "own", "own")
	b := mark(t, l.projectRoot, "own-project", "own-project")
	for _, d := range []string{a, b} {
		aged(t, d, 200*day)
	}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(),
		Ledger: failingLedger(errors.New("database is locked"))})
	if err == nil {
		t.Fatal("a failed ledger walk reported success")
	}
	if !strings.Contains(err.Error(), "locked") || !strings.Contains(err.Error(), "nothing was archived") {
		t.Errorf("error should say the walk failed and nothing moved: %v", err)
	}
	if len(res.Archived) != 0 {
		t.Errorf("skills moved despite the evidence being incomplete: %+v", res)
	}
	for _, d := range []string{a, b} {
		if _, err := os.Stat(filepath.Join(d, FileName)); err != nil {
			t.Errorf("%s moved anyway: %v", d, err)
		}
	}
}

// TestSweepRefusesWithoutALedger: aging on mtime alone is the curator §7.10 cites qwen
// for having, so a caller that cannot supply the read signal has to be told rather than
// quietly given a different feature. TTL <= 0 stays a silent no-op, because that is how a
// caller says it is not configured.
//
// Red on: treating a nil ledger as "no reads" instead of "no signal".
func TestSweepRefusesWithoutALedger(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.generalRoot, "own", "own")
	aged(t, dir, 400*day)
	if _, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day}); err == nil {
		t.Fatal("a sweep with no ledger ran")
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Fatalf("the refused sweep moved something: %v", err)
	}
	for _, ttl := range []time.Duration{0, -1 * day} {
		res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: ttl})
		if err != nil {
			t.Errorf("TTL %v should be off rather than an error: %v", ttl, err)
		}
		if !res.Empty() {
			t.Errorf("TTL %v moved %+v", ttl, res.Archived)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("a disabled sweep moved something: %v", err)
	}
}

// TestSweepNeverMergesAnExistingArchiveName is the collision case: the agent re-learned a
// name it had already archived once, so the destination holds a different file. Two
// directories of one name cannot both be mv'd back, so the second one stays where it is
// and the human is told, which is the same argument embed.go makes about a squatter in
// the builtin root.
//
// Red on: renaming over the existing entry, or dropping the refusal from the report so
// the notice overstates the cleanup.
func TestSweepNeverMergesAnExistingArchiveName(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.generalRoot, "own", "own")
	aged(t, dir, 200*day)
	arch := ArchivedRoot(l.generalRoot)
	if err := os.MkdirAll(filepath.Join(arch, "own"), 0o755); err != nil {
		t.Fatal(err)
	}
	const kept = "---\nname: own\ndescription: d\nmetadata: {origin: mini-learned}\n---\n\nthe one already archived"
	if err := os.WriteFile(filepath.Join(arch, "own", FileName), []byte(kept), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != 0 {
		t.Errorf("the archived name was overwritten: %+v", res.Archived)
	}
	if len(res.Refused) != 1 || !strings.Contains(res.Refused[0], "own") {
		t.Fatalf("refused = %v, want one entry naming own", res.Refused)
	}
	if got := mustRead(t, filepath.Join(arch, "own", FileName)); got != kept {
		t.Errorf("the archive's own copy changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("the refused skill lost its file: %v", err)
	}
	// A notice that only counts what moved would say the sweep cleaned up. It did not.
	if n := res.Notice(); !strings.Contains(n, "not archived") {
		t.Errorf("notice hides the refusal: %q", n)
	}
}

// TestSweepArchivesEachRootIntoItsOwnSibling is why the destination is derived from the
// root and not from the state directory: with one shared archive nothing can tell whose a
// skill was, and the per-project subtree stops being deletable in one command.
//
// Red on: computing the destination from stateDir.
func TestSweepArchivesEachRootIntoItsOwnSibling(t *testing.T) {
	l := newLayout(t)
	general := mark(t, l.generalRoot, "general", "general")
	project := mark(t, l.projectRoot, "project", "project")
	for _, d := range []string{general, project} {
		aged(t, d, 100*day)
	}
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != 2 {
		t.Fatalf("archived %+v, want both", res.Archived)
	}
	want := map[string]string{
		filepath.Join(l.state, ArchivedDirName, "general"):                                  general,
		filepath.Join(l.state, "projects", ProjectSlug(l.repo), ArchivedDirName, "project"): project,
	}
	for to, from := range want {
		if _, err := os.Stat(filepath.Join(to, FileName)); err != nil {
			t.Errorf("%s did not reach %s: %v", from, to, err)
		}
	}
	for _, a := range res.Archived {
		if got, ok := want[a.To]; !ok || got != a.From {
			t.Errorf("reported %s -> %s, which is not the sibling of the root it came from", a.From, a.To)
		}
	}
	if n := res.Notice(); !strings.Contains(n, l.state) || strings.Count(n, ArchivedDirName) != 2 {
		t.Errorf("a two-root notice must name both destinations: %q", n)
	}
}

// TestSweepDoesNotCreateAnEmptyArchive is the difference between a sweep that ran and one
// that had nothing to do: an empty skills-archived/ appears in the state directory and
// looks like a place something is being hidden.
//
// Red on: MkdirAll before the candidate gate.
func TestSweepDoesNotCreateAnEmptyArchive(t *testing.T) {
	l := newLayout(t)
	mark(t, l.generalRoot, "own", "own")
	if _, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Ledger: emptyLedger()}); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{l.generalRoot, l.projectRoot} {
		if _, err := os.Stat(ArchivedRoot(root)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after a sweep that moved nothing", ArchivedRoot(root))
		}
	}
}

// TestArchivedSkillIsInertAfterTheMove is the property the archive relies on for costing
// nothing: nothing scans skills-archived, so leaving a whole directory there does not
// advertise it, does not make it a skill path, and does not keep it alive in someone
// else's listing. The near-miss is the builtin root, which is ~/.mini/skills and one
// hyphen away from ~/.mini/skills-archived - only the separator boundary in IsSkillPath
// keeps an archived skill from reading as a shipped one.
//
// Red on: adding the archive directory to Roots(), or loosening IsSkillPath's boundary
// test to a bare string prefix.
func TestArchivedSkillIsInertAfterTheMove(t *testing.T) {
	l := newLayout(t)
	dir := mark(t, l.generalRoot, "own", "own")
	aged(t, dir, 100*day)
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	archived := filepath.Join(res.Archived[0].To, FileName)
	set := l.scan()
	if sk := advertised(set, "own"); sk != nil {
		t.Errorf("the archive is being scanned: %s is advertised", sk.Dir)
	}
	if set.IsSkillPath(archived) {
		t.Errorf("%s is inside a scanned root, so the archive is not inert", archived)
	}
	// And the archived file is a skill again the moment it moves back, which is the
	// whole of "never delete": the undo is mv, not a rebuild.
	if err := os.Rename(res.Archived[0].To, dir); err != nil {
		t.Fatal(err)
	}
	if sk := advertised(l.scan(), "own"); sk == nil || sk.Dir != dir {
		t.Errorf("moving it back did not restore it: %+v", sk)
	}
}

// TestSweepIncludesAShadowedLearnedSkill: a learned skill that lost its name is advertised
// nowhere, so the model is never handed its path and it can never accrue a read. Aging it
// on mtime is honest in a way that keeping it forever is not - it is the dead weight
// Rule 3 names - and Rule 1's promise is about a scan, which reports it right up until the
// sweep files it.
//
// The winner has to be a human skill. Two learned copies of one name resolve by scope, so a
// project copy learned against a general one *wins* and is advertised; writing that setup
// leaves the test sweeping an ordinary visible skill and saying it swept a hidden one,
// which is how this file was wrong the first time.
//
// Red on: sweeping Set.All() only.
func TestSweepIncludesAShadowedLearnedSkill(t *testing.T) {
	l := newLayout(t)
	plain(t, l.userRoot, "deploy", "deploy", "the human's own deploy procedure")
	hidden := mark(t, l.projectRoot, "auto-deploy", "deploy") // §7.10's own shape, hidden
	if sk := advertised(l.scan(), "deploy"); sk == nil || sk.Origin != OriginUser {
		t.Fatalf("the setup is wrong: the human's copy should win the name, got %+v", sk)
	}
	if len(l.scan().Shadowed()) != 1 {
		t.Fatalf("the agent's copy should be the hidden one: %v", l.scan().Shadowed())
	}
	aged(t, hidden, 200*day)
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: time.Now(), Ledger: emptyLedger()})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != 1 || res.Archived[0].From != hidden {
		t.Fatalf("archived %+v, want the hidden project copy", res.Archived)
	}
	if sk := advertised(l.scan(), "deploy"); sk == nil || sk.Origin != OriginUser {
		t.Errorf("the human's skill moved with the agent's: %+v", sk)
	}
	if _, err := os.Stat(filepath.Join(l.projectRoot, "auto-deploy", FileName)); !os.IsNotExist(err) {
		t.Errorf("the hidden skill is still in the learned root: %v", err)
	}
}

// TestSweepKeysReadsByDirectoryNotName is the reason the fold cannot key by catalog name:
// a shadowed learned skill shares its name with whatever beat it, so a read of the
// winner's file would otherwise keep the loser advertised forever - the accumulation
// Rule 3 was written to stop.
//
// Red on: into[name] in lastReads, or a fold that credits every candidate with the name
// the row matched.
func TestSweepKeysReadsByDirectoryNotName(t *testing.T) {
	l := newLayout(t)
	// Both are the agent's own, so both are candidates; only the project one wins the
	// name, and the read below is of the skill the model was actually handed.
	read := mark(t, l.projectRoot, "deploy", "deploy")
	hidden := mark(t, l.generalRoot, "other-deploy", "deploy")
	if len(l.scan().Shadowed()) != 1 {
		t.Fatalf("the general copy should be the hidden one: %v", l.scan().Shadowed())
	}
	for _, d := range []string{read, hidden} {
		aged(t, d, 200*day)
	}
	now := time.Now()
	res, err := l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Now: now,
		Ledger: rowsLedger(readRow(filepath.Join(read, FileName), now.Add(-1*day)))})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(res.Archived) != 1 || res.Archived[0].From != hidden {
		t.Fatalf("archived %+v, want the hidden copy and not the skill that was read", res.Archived)
	}
	if _, err := os.Stat(filepath.Join(read, FileName)); err != nil {
		t.Errorf("the read skill moved: %v", err)
	}
}

// TestSweepSurvivesAnEmptyAndANilSet, because host leaves Loop.Skills nil when
// agent.skills_enabled is false and the startup pass will call this whatever it is
// holding.
//
// Red on: dereferencing the receiver before the TTL check.
func TestSweepSurvivesAnEmptyAndANilSet(t *testing.T) {
	var set *Set
	res, err := set.SweepAged(Aging{Learned: Learned{StateDir: "/state", Project: "/repo"}, TTL: 90 * day, Ledger: emptyLedger()})
	if err != nil || !res.Empty() {
		t.Errorf("a nil set answered %+v, %v", res, err)
	}
	l := newLayout(t)
	res, err = l.scan().SweepAged(Aging{Learned: l.learned, TTL: 90 * day, Ledger: emptyLedger()})
	if err != nil || !res.Empty() {
		t.Errorf("an empty tree answered %+v, %v", res, err)
	}
}
