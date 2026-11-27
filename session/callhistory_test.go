package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"uuid"

	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/skills"
)

// The ledger read side (callhistory.go), for docs/skills-memory-survey.md §7.10
// Rule 3: aging learned skills by disuse, where the disuse signal is "no session
// ever ran a command naming this skill", derived from tool_calls rather than from a
// curator's state file.
//
// These tests deliberately stop at the store's own contract - which rows come back,
// scoped how, in what order, for how long - because the path boundary that decides
// whether a row *mentions* a skill belongs to skills.Set.Loaded and is tested there
// (TestLoadedDoesNotMarkASiblingByPrefix). The one exception is
// TestWalkToolCallsFeedsTheSkillsMatcher at the bottom, which crosses the boundary on
// purpose, and says what has to happen to it when the sweep lands.
//
// The production change that turns these red: any of
//   - RecordMessage / commandArg (turns.go:241) stop putting the path in
//     tool_calls.command for a `read` - it becomes the raw arguments JSON, or "", and
//     no stored text names the skill any more;
//   - the ledger row stops being written at record time (turns.go:225), so a call that
//     never opened a result file leaves nothing behind to age on;
//   - sessions.project stops being the git-root key the sweep asks about;
//   - the cascade from sessions to tool_calls (store.go:202) is dropped, so a deleted
//     session's reads keep counting forever.

// newProjectSession makes a session in one project, which is the axis the aging query
// is scoped by.
func newProjectSession(t *testing.T, s *Store, project string) *Session {
	t.Helper()
	sess, err := s.Create(Row{ID: uuid.NewV7(), Workdir: "/w", Project: project, ModelName: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

// seedCall records one call the way the loop does - an assistant turn naming it, which
// recordCallTurn turns into a ledger row whose command column comes out of commandArg -
// and then moves only the clock. Every column production writes is written by
// production; a hand-written INSERT would keep passing whatever the row shape turns
// into, and the shape is half of what is being asserted.
//
// The clock has to move because RecordMessage stamps time.Now(). Ordering these calls
// by sleeping instead is the test that fails one run in four, which is a bug this repo
// has already paid for once (8c93ebf).
func seedCall(t *testing.T, st *Store, sess *Session, tool, arg string, at int64) int {
	t.Helper()
	var key string
	switch tool {
	case "read":
		key = "path"
	case "bash":
		key = "command"
	default:
		key = "id"
	}
	args, err := json.Marshal(map[string]string{key: arg})
	if err != nil {
		t.Fatal(err)
	}
	seq := record(t, sess, model.Message{
		"role": "assistant",
		"tool_calls": []any{map[string]any{"id": fmt.Sprintf("call_%d", at),
			"function": map[string]any{"name": tool, "arguments": string(args)}}},
	})
	var tcno int
	if err := st.db.QueryRow(`SELECT tcno FROM tool_calls WHERE session_id = ? AND turn = ? AND idx = 0`,
		sess.ID.String(), seq).Scan(&tcno); err != nil {
		t.Fatalf("no ledger row was written for the %s call: %v", tool, err)
	}
	if _, err := st.db.Exec(`UPDATE tool_calls SET created_at = ? WHERE session_id = ? AND tcno = ?`,
		at, sess.ID.String(), tcno); err != nil {
		t.Fatal(err)
	}
	return tcno
}

// collect walks and returns what the walk handed back, in the order it was handed.
func collect(t *testing.T, st *Store, project string, since int64) []ToolCallRef {
	t.Helper()
	var got []ToolCallRef
	err := st.WalkToolCalls(project, since, func(r ToolCallRef) error {
		got = append(got, r)
		return nil
	})
	if err != nil {
		t.Fatalf("WalkToolCalls(%q, %d): %v", project, since, err)
	}
	return got
}

// A project with no ledger rows is answered with no rows and no error, and an empty
// project means every project.
//
// The empty answer is the common one - a fresh checkout, or a skill nobody has opened -
// and the sweep has to read it as "no evidence", not as a store failure: a walk that
// returned an error when nothing matched would make the first run on a new project look
// broken.
func TestWalkToolCallsScopesToTheProject(t *testing.T) {
	st, _ := openStore(t)
	mini := newProjectSession(t, st, "/repo/mini")
	sushi := newProjectSession(t, st, "/repo/sushi")
	now := time.Now().UnixMilli()

	seedCall(t, st, mini, "bash", "cat /skills/go/SKILL.md", now)
	seedCall(t, st, mini, "read", "/skills/go/SKILL.md", now)
	seedCall(t, st, sushi, "bash", "cat /skills/go/SKILL.md", now-1000)

	if got := collect(t, st, "/repo/mini", 0); len(got) != 2 {
		t.Errorf("mini sees %d rows, want its own 2", len(got))
	}
	if got := collect(t, st, "/repo/other", 0); len(got) != 0 {
		t.Errorf("a project with no sessions saw %d rows, want none", len(got))
	}
	// Another checkout's read is not evidence for this project's project-scoped skill:
	// that would keep a dead skill alive because someone, somewhere, read its name.
	if got := collect(t, st, "/repo/sushi", 0); len(got) != 1 {
		t.Errorf("sushi sees %d rows, want its own one row only", len(got))
	}

	// All projects, which is what a learned skill under ~/.mini/skills-learned ages on.
	all := collect(t, st, "", 0)
	if len(all) != 3 {
		t.Fatalf("the global walk sees %d rows, want 3", len(all))
	}
	if all[0].CreatedAt != now {
		t.Errorf("the global walk starts at %d, want the newest row %d", all[0].CreatedAt, now)
	}

	// The floor is what makes a TTL walk cheap and correct at once: rows older than the
	// TTL cannot make a skill look young, so there is no reason to read them.
	if got := collect(t, st, "", now); len(got) != 2 {
		t.Errorf("since=%d walked %d rows, want the 2 at or after it", now, len(got))
	}

	// The tool name rides along with the text, because what a command proves depends on
	// which tool it was: a `read` names a path it opened, a `job_kill` names a job.
	var readSeen, bashSeen bool
	for _, r := range collect(t, st, "/repo/mini", 0) {
		switch r.Name {
		case "read":
			readSeen = r.Command == "/skills/go/SKILL.md"
		case "bash":
			bashSeen = r.Command == "cat /skills/go/SKILL.md"
		}
	}
	if !readSeen || !bashSeen {
		t.Errorf("name and command came through wrong: read=%v bash=%v", readSeen, bashSeen)
	}
}

// Commands come back newest first, including across sessions.
//
// Seeded oldest first, so the table's own order - (session_id, turn, idx) - matches the
// order the rows were written, which is time order ascending: a walk that skipped the
// ORDER BY would hand a caller the oldest hit and still look entirely plausible. A
// caller that stops at the first hit per skill directory, which is the whole point of
// the walk, would then age a skill out on the strength of its oldest read while it was
// being opened daily.
func TestWalkToolCallsVisitsNewestFirst(t *testing.T) {
	st, _ := openStore(t)
	mini := newProjectSession(t, st, "/repo/mini")
	other := newProjectSession(t, st, "/repo/mini")
	now := time.Now().UnixMilli()
	const day = int64(24 * time.Hour / time.Millisecond)

	seedCall(t, st, mini, "bash", "cat /skills/go/SKILL.md two days ago", now-2*day)
	seedCall(t, st, mini, "bash", "cat /skills/go/SKILL.md yesterday", now-day)
	seedCall(t, st, other, "bash", "cat /skills/go/SKILL.md today", now)

	var seen []int64
	for _, r := range collect(t, st, "/repo/mini", 0) {
		seen = append(seen, r.CreatedAt)
	}
	if len(seen) != 3 {
		t.Fatalf("walked %d rows, want 3", len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i-1] < seen[i] {
			t.Fatalf("walk order is not newest first: %v", seen)
		}
	}
	if seen[0] != now {
		t.Errorf("the first row walked is %d, want the newest %d (two sessions, so this also proves the order is global, not per session)", seen[0], now)
	}
}

// Deleting a session deletes its evidence, and the query follows the cascade.
//
// This is the price of "a query, not a state file", and it is not hypothetical: the gc
// sweep (gc.go) removes every session tree that is neither among the 3 most recently
// used nor used within 15 idle days, while §7.10's aging TTL defaults to 90 days. A
// skill read in a project that then went quiet loses its proof of life before its TTL
// is anywhere near due, and the walk sees the next-newest hit or nothing at all.
// Asserting the fall-back here keeps that visible instead of discovered during a sweep
// that archived the wrong skill.
func TestWalkToolCallsLosesTheDeletedSessionsRows(t *testing.T) {
	st, _ := openStore(t)
	keeper := newProjectSession(t, st, "/repo/mini")
	goner := newProjectSession(t, st, "/repo/mini")
	now := time.Now().UnixMilli()
	const day = int64(24 * time.Hour / time.Millisecond)

	seedCall(t, st, keeper, "bash", "cat /skills/go/SKILL.md thirty days ago", now-30*day)
	seedCall(t, st, goner, "bash", "cat /skills/go/SKILL.md yesterday", now-day)

	if got := collect(t, st, "/repo/mini", 0); len(got) != 2 {
		t.Fatalf("before the delete: %d rows, want 2", len(got))
	}
	if err := st.Delete(goner.ID); err != nil {
		t.Fatal(err)
	}
	got := collect(t, st, "/repo/mini", 0)
	if len(got) != 1 {
		t.Fatalf("after the delete: %d rows, want the surviving one only", len(got))
	}
	if got[0].CreatedAt != now-30*day {
		t.Errorf("the surviving row is %d, want the older hit %d", got[0].CreatedAt, now-30*day)
	}
	// And a floor at the TTL now matches nothing, which is the answer that archives.
	// A floor past the surviving row's date answers "nothing", which is the answer that
	// ages the skill out: after the delete, this project has read the file 30 days ago
	// and not since.
	if got := collect(t, st, "/repo/mini", now-7*day); len(got) != 0 {
		t.Errorf("a floor 7 days back walked %d rows, want none", len(got))
	}
}

// A callback error is the caller's own and comes back unchanged; a stop is not an
// error. Both need pinning because the walk's whole saving is the early stop, and a
// walk that reported the stop as a failure would make every healthy sweep log one.
func TestWalkToolCallsStopsOnRequest(t *testing.T) {
	st, _ := openStore(t)
	sess := newProjectSession(t, st, "/repo/mini")
	now := time.Now().UnixMilli()
	seedCall(t, st, sess, "bash", "one", now)
	seedCall(t, st, sess, "bash", "two", now)

	n := 0
	stop := errors.New("boom")
	err := st.WalkToolCalls("/repo/mini", 0, func(ToolCallRef) error {
		n++
		return stop
	})
	if !errors.Is(err, stop) {
		t.Errorf("a caller error came back as %v, want it passed through", err)
	}
	if n != 1 {
		t.Errorf("the walk kept going after an error: %d calls, want 1", n)
	}

	visited := 0
	if err := st.WalkToolCalls("/repo/mini", 0, func(ToolCallRef) error {
		visited++
		return ErrStopWalk
	}); err != nil {
		t.Errorf("ErrStopWalk came back as an error: %v", err)
	}
	if visited != 1 {
		t.Errorf("the walk kept going after ErrStopWalk: %d rows, want 1", visited)
	}
}

// The one test that crosses into skills, and the reason it is a single function.
//
// Everything above asserts the store's own contract; this asserts the thing §7.10
// Rule 3 actually depends on - that a set of skill directories folded over this walk
// gives the same answer the harness already gives about whether a skill was read. That
// has to be checked against skills.Set.Loaded, not against a copy of the matcher
// written here: a copy would keep passing while the two definitions drifted apart, and
// the drift is the failure mode this unit can have. It is also the only case that would
// survive someone "simplifying" WalkToolCalls into a SQL LIKE, which is where the
// sibling false positive comes from.
//
// The cost: this is an in-package test importing skills, so it becomes an import cycle
// the moment skills imports session - which is what the archive sweep will do. When
// that lands, move this one function and its two helpers into skills/skills_test.go
// (they need no unexported store access except `st.db`, which skills can replace by
// inserting through RecordMessage as here); nothing else in this file has to change.
// Doing it now would mean package session_test, which no test in this repo uses.

// learnedSet makes a skills root holding one directory per name, each with the
// SKILL.md that makes it a skill, and discovers it the way the harness does.
//
// It fails if the set does not hold every name, because an undiscovered skill makes the
// fold below find nothing - and that looks exactly like a broken query, sending the
// reader into callhistory.go to fix code that was fine.
func learnedSet(t *testing.T, names ...string) (string, *skills.Set) {
	t.Helper()
	root := t.TempDir()
	for _, n := range names {
		dir := filepath.Join(root, n)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := "---\nname: " + n + "\ndescription: the " + n + " skill\n---\nbody\n"
		if err := os.WriteFile(filepath.Join(dir, skills.FileName), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set := skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginUser}})
	if len(set.All()) != len(names) {
		t.Fatalf("discovered %d skills of %d written (%v): %v",
			len(set.All()), len(names), names, set.Warnings())
	}
	return root, set
}

// lastReadByDir is the fold the sweep does: for each skill directory, the newest command
// that names it, stopping the walk once every directory has one.
//
// It lives here as the worked example of how to call WalkToolCalls, and it is the code
// the skills-side sweep should grow into. A directory missing from the result has no
// hit at all - which the walk cannot tell apart from "not looked for", and should not
// try to.
func lastReadByDir(t *testing.T, st *Store, set *skills.Set, project string, since int64) map[string]int64 {
	t.Helper()
	want := map[string]*skills.Skill{}
	for _, sk := range set.All() {
		want[sk.Dir] = sk
	}
	last := map[string]int64{}
	if err := st.WalkToolCalls(project, since, func(r ToolCallRef) error {
		for dir, sk := range want {
			if _, hit := last[dir]; hit {
				continue
			}
			// Per command, because Loaded is the existing matcher and it already
			// knows both forms that count: the SKILL.md itself, and anything
			// inside the directory.
			if set.Loaded([]string{r.Command})[sk.Name] {
				last[dir] = r.CreatedAt
			}
		}
		if len(last) == len(want) {
			return ErrStopWalk
		}
		return nil
	}); err != nil {
		t.Fatalf("walk: %v", err)
	}
	return last
}

// A command naming one skill leaves its sibling unclaimed, a command naming something
// inside a skill credits it, and the newest such command is the one that counts.
//
// Siblings are the shape a learned root is full of - go and golang, debugging and
// debugging-advanced - and `/root/go` is a literal substring of `/root/golang`, so only
// the boundary test in skills.containsPath (skills.go:630) tells them apart. The
// direction of the error decides what the sweep does: a false hit keeps a dead skill
// advertised forever, a false miss renames a live one out of the catalog.
func TestWalkToolCallsFeedsTheSkillsMatcher(t *testing.T) {
	st, _ := openStore(t)
	root, set := learnedSet(t, "go", "golang")
	sess := newProjectSession(t, st, "/repo/mini")
	now := time.Now().UnixMilli()
	const day = int64(24 * time.Hour / time.Millisecond)

	goDir := filepath.Join(root, "go")
	golangMD := filepath.Join(root, "golang", skills.FileName)

	// The sibling read, and an older read inside `go` that must credit `go` but not
	// golang, and one command that names nothing to do with either.
	seedCall(t, st, sess, "read", golangMD, now)
	seedCall(t, st, sess, "bash", "ls "+filepath.Join(goDir, "references"), now-3*day)
	seedCall(t, st, sess, "bash", "cat "+filepath.Join(goDir, skills.FileName)+" yesterday", now-day)
	seedCall(t, st, sess, "bash", "go test ./...", now-2*day)

	last := lastReadByDir(t, st, set, "/repo/mini", 0)
	if got := last[filepath.Join(root, "golang")]; got != now {
		t.Errorf("golang last read %d, want %d", got, now)
	}
	if got := last[goDir]; got != now-day {
		t.Errorf("go last read %d, want its own newest read %d, not the sibling's %d", got, now-day, now)
	}
	if len(last) != 2 {
		t.Errorf("fold credited %d directories, want 2: %v", len(last), last)
	}
	// And the store's own agreement with the matcher, checked at the row level rather
	// than in principle: the text the walk handed back is the text Loaded was written
	// against.
	if loaded := set.Loaded([]string{"read " + golangMD}); !loaded["golang"] || loaded["go"] {
		t.Fatalf("skills.Set.Loaded disagrees about the sibling: %v", loaded)
	}

	// The floor is what makes the TTL decision: two days back, `go`'s references read
	// is out of the window and only the recent reads remain.
	if got := lastReadByDir(t, st, set, "/repo/mini", now-2*day); got[goDir] != now-day {
		t.Errorf("with a floor, go last read %d, want %d", got[goDir], now-day)
	}
	// A project that never read anything is answered with nothing, not with the
	// other project's evidence.
	if got := lastReadByDir(t, st, set, "/repo/other", 0); len(got) != 0 {
		t.Errorf("an unrelated project credited skills: %v", got)
	}
}
