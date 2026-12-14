package eval

// Tests for the detection half of the §12.6 trigger harness (§7.7 step 16).
//
// The expensive half needs a model; this half does not, and it is the half that can be
// wrong silently. A detection query that over-counts reports a builtin as earning its
// catalog when it earns nothing, and the number reads *better* the more broken it is -
// which is why the fixtures here are built from the commands the real sessions.db
// actually contains, including the two that broke a first draft: the heredoc that wrote
// a builtin's own SKILL.md, and another harness's skill with a name mini also uses.
//
// The database is created by session.Open, not by a copy of the DDL, so these tests go
// red if the schema the query assumes changes under it. detect.sql is read from disk and
// executed verbatim, so what is under test is the file run.sh hands to sqlite3.

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/session"
	"github.com/ncruces/go-sqlite3/driver" // registers the "sqlite3" dialect
	"github.com/ncruces/go-sqlite3/ext/fts5"
	"uuid"
)

const (
	trigger = "trigger"
	avoid   = "avoid"
	// state stands in for $MINI_STATE_DIR, the root the catalog hands the model.
	state = "/home/dev/.mini"
)

// dbgPath is where the extracted builtin lives; SkillsRoot mirrors skills.BuiltinRoot,
// which is stateDir/skills and *not* stateDir/skills/builtin - the tree under
// skills/builtin is the source, and a model that follows the catalog never sees it.
func skillPath(name string) string { return filepath.Join(state, "skills", name, "SKILL.md") }

type harness struct {
	t    *testing.T
	st   *session.Store
	conn *sql.Conn
	seq  int
}

// newHarness opens a real store to get the real schema, then talks to the same file with
// its own connection. Temp tables are per-connection, so every statement that matters
// goes through the single conn below.
func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatalf("session.Open: %v", err)
	}
	db, err := driver.Open(filepath.Join(dir, "sessions.db"), fts5.Register)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("db.Conn: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		_ = db.Close()
		_ = st.Close()
	})
	return &harness{t: t, st: st, conn: conn}
}

// newSession creates a top-level session, or a subagent of parent when one is given, so
// the lineage columns are filled by production code rather than by the test guessing
// which of them Create is responsible for.
func (h *harness) newSession(parent string) string {
	h.t.Helper()
	r := session.Row{ID: uuid.New(), Kind: session.KindTop, Project: "/repo/mini"}
	if parent != "" {
		r.Kind = session.KindSubagent
		r.ParentID = parent
	}
	s, err := h.st.Create(r)
	if err != nil {
		h.t.Fatalf("create session: %v", err)
	}
	return s.ID.String()
}

// call records a tool call together with the assistant turn that carried it. The schema
// will not accept a bare call: tool_calls carries a composite foreign key
// (session_id, turn) -> turns (session_id, seq), so a fixture that invents a call without
// a turn is rejected by the real store. Getting that from session.Open rather than from a
// hand-written schema is the reason this file creates the database the production way.
func (h *harness) call(sessionID, name, command string) {
	h.t.Helper()
	h.seq++
	turn := h.seq
	if _, err := h.conn.ExecContext(context.Background(),
		`INSERT INTO turns (session_id, seq, role, content, created_at)
		 VALUES (?, ?, ?, '', ?)`, sessionID, turn, "assistant", 1); err != nil {
		h.t.Fatalf("insert turn: %v", err)
	}
	if _, err := h.conn.ExecContext(context.Background(),
		`INSERT INTO tool_calls (session_id, turn, idx, tcno, id, name, command, created_at)
		 VALUES (?, ?, 0, ?, ?, ?, ?, ?)`, sessionID, turn, turn, "tc", name, command, 1); err != nil {
		h.t.Fatalf("insert tool call: %v", err)
	}
}

func (h *harness) turn(sessionID, role, content string) {
	h.t.Helper()
	h.seq++
	_, err := h.conn.ExecContext(context.Background(),
		`INSERT INTO turns (session_id, seq, role, content, created_at) VALUES (?, ?, ?, ?, ?)`,
		sessionID, h.seq, role, content, 1)
	if err != nil {
		h.t.Fatalf("insert turn: %v", err)
	}
}

type trial struct{ sessionID, skill, kind string }

type outcome struct {
	Kind, Skill string
	Runs, Hits  int
	Rate        float64
	Verdict     string
}

// detect runs the shipped detect.sql over the given needles and trials.
func (h *harness) detect(needles map[string]string, trials ...trial) []outcome {
	h.t.Helper()
	body, err := os.ReadFile("detect.sql")
	if err != nil {
		h.t.Fatalf("read detect.sql: %v", err)
	}
	ctx := context.Background()
	for _, stmt := range []string{
		// Re-runnable so one harness can drive several tables of fixtures.
		`DROP TABLE IF EXISTS runs`, `DROP TABLE IF EXISTS needles`,
		`CREATE TEMP TABLE runs(session_id TEXT, skill TEXT, kind TEXT)`,
		`CREATE TEMP TABLE needles(skill TEXT, pattern TEXT)`,
	} {
		if _, err := h.conn.ExecContext(ctx, stmt); err != nil {
			h.t.Fatalf("setup %q: %v", stmt, err)
		}
	}
	for skill, pat := range needles {
		if _, err := h.conn.ExecContext(ctx, `INSERT INTO needles VALUES(?, ?)`, skill, pat); err != nil {
			h.t.Fatalf("insert needle: %v", err)
		}
	}
	for _, tr := range trials {
		if _, err := h.conn.ExecContext(ctx, `INSERT INTO runs VALUES(?, ?, ?)`,
			tr.sessionID, tr.skill, tr.kind); err != nil {
			h.t.Fatalf("insert run: %v", err)
		}
	}
	rows, err := h.conn.QueryContext(ctx, string(body))
	if err != nil {
		h.t.Fatalf("query detect.sql: %v", err)
	}
	defer rows.Close()
	var out []outcome
	for rows.Next() {
		var o outcome
		if err := rows.Scan(&o.Kind, &o.Skill, &o.Runs, &o.Hits, &o.Rate, &o.Verdict); err != nil {
			h.t.Fatalf("scan: %v", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatalf("rows: %v", err)
	}
	return out
}

// only is the one-row lookup every assertion wants: a missing row is a failure of the
// query's own LEFT JOIN, and saying so beats a nil dereference.
func (h *harness) only(rs []outcome, kind, skill string) outcome {
	h.t.Helper()
	var found *outcome
	for i, r := range rs {
		if r.Kind == kind && r.Skill == skill {
			if found != nil {
				h.t.Fatalf("two %s rows for %s", kind, skill)
			}
			found = &rs[i]
		}
	}
	if found == nil {
		h.t.Fatalf("detect returned no %s row for %s; got %+v", kind, skill, rs)
	}
	return *found
}

func (h *harness) want(o outcome, kind, skill string, runs, hits int, rate float64, verdict string) {
	h.t.Helper()
	got := []any{o.Kind, o.Skill, o.Runs, o.Hits, o.Rate, o.Verdict}
	want := []any{kind, skill, runs, hits, rate, verdict}
	for i := range want {
		if got[i] != want[i] {
			h.t.Errorf("%s/%s: %s = %v, want %v", kind, skill,
				[]string{"kind", "skill", "runs", "hits", "rate", "verdict"}[i], got[i], want[i])
		}
	}
}

// TestDetectCountsAReadOfTheCatalogPath is the positive case the whole harness rests on:
// the model asked for the file the catalog named, in the tool the catalog recommends.
func TestDetectCountsAReadOfTheCatalogPath(t *testing.T) {
	h := newHarness(t)
	p := skillPath("debugging")
	s := h.newSession("")
	h.call(s, "read", p)
	h.want(h.only(h.detect(map[string]string{"debugging": p},
		trial{s, "debugging", trigger}), trigger, "debugging"),
		trigger, "debugging", 1, 1, 1.0, "PASS")
}

// TestDetectIgnoresAWrittenSkill covers the false positive the real database produced.
// The sessions that authored the builtins every command that wrote a SKILL.md, and a
// trigger query that counts those reports a 100% trigger rate for skills nobody opened.
func TestDetectIgnoresAWrittenSkill(t *testing.T) {
	h := newHarness(t)
	p := skillPath("debugging")
	for _, form := range []string{
		"cat > " + p + " <<'EOF'\n---\nname: debugging\nEOF",
		"cat >" + p + " <<'EOF'\n---\nEOF",
		"printf x >> " + p,
	} {
		s := h.newSession("")
		h.call(s, "bash", form)
		h.want(h.only(h.detect(map[string]string{"debugging": p},
			trial{s, "debugging", trigger}), trigger, "debugging"),
			trigger, "debugging", 1, 0, 0.0, "FAIL")
	}
}

// TestDetectDoesNotCreditANearMiss is the §12.6 negative in database form. Two commands
// that name a SKILL.md belonging to someone else - a sibling builtin, and another agent
// harness's skill that happens to share a builtin's name - must both score zero against
// the builtin actually being measured. This is what the fully-qualified needle is for.
func TestDetectDoesNotCreditANearMiss(t *testing.T) {
	h := newHarness(t)
	dbg, pw := skillPath("debugging"), skillPath("parallel-work")

	readOther := h.newSession("")
	h.call(readOther, "read", pw)
	peer := h.newSession("")
	h.call(peer, "bash", "sed -n '60,110p' /Users/dev/src/superpowers/skills/debugging/SKILL.md")

	rs := h.detect(map[string]string{"debugging": dbg, "parallel-work": pw},
		trial{readOther, "debugging", trigger},
		trial{readOther, "parallel-work", avoid},
		trial{peer, "debugging", trigger})
	h.want(h.only(rs, trigger, "debugging"), trigger, "debugging", 2, 0, 0.0, "FAIL")
	// The avoid row counts the run that read it, which is 1 of 1 and therefore a FAIL:
	// scoring negatives is not the same as expecting zeros.
	h.want(h.only(rs, avoid, "parallel-work"), avoid, "parallel-work", 1, 1, 1.0, "FAIL")
}

// TestDetectCoversTheWholeRunTree pins the deliberate reading of §12.6's "for this
// session" as "for this run". A delegated read is still the catalog doing its job, so a
// subagent's tool call counts for the trial that spawned it - but not for another trial.
func TestDetectCoversTheWholeRunTree(t *testing.T) {
	h := newHarness(t)
	p := skillPath("debugging")
	parent, other := h.newSession(""), h.newSession("")
	child := h.newSession(parent)
	h.call(child, "read", p)
	h.call(other, "read", "/home/dev/.mini/skills/writing-tests/SKILL.md")

	rs := h.detect(map[string]string{"debugging": p},
		trial{parent, "debugging", trigger}, trial{other, "debugging", trigger})
	h.want(h.only(rs, trigger, "debugging"), trigger, "debugging", 2, 1, 0.5, "PASS")
}

// TestDetectReadsOnlyToolCalls keeps the query pointed at the one table that records what
// the model did. A prompt quoting the path is a human typing, not a trigger, and the
// query set's own text would score 100% if the query looked there.
func TestDetectReadsOnlyToolCalls(t *testing.T) {
	h := newHarness(t)
	p := skillPath("debugging")
	s := h.newSession("")
	h.turn(s, "user", "start by reading "+p+" and follow it")
	h.want(h.only(h.detect(map[string]string{"debugging": p},
		trial{s, "debugging", trigger}), trigger, "debugging"),
		trigger, "debugging", 1, 0, 0.0, "FAIL")
}

// TestGateIsInclusiveAtHalf fixes the §12.6 threshold at both ends, because ">= 0.5"
// reads like it could mean either side and a harness that disagrees with its own spec is
// worse than one with no gate.
func TestGateIsInclusiveAtHalf(t *testing.T) {
	h := newHarness(t)
	p := skillPath("debugging")
	var trials []trial
	for i := 0; i < 4; i++ {
		s := h.newSession("")
		if i < 2 {
			h.call(s, "read", p)
		}
		trials = append(trials, trial{s, "debugging", trigger})
	}
	var avoids []trial
	for i := 0; i < 2; i++ {
		s := h.newSession("")
		if i < 1 {
			h.call(s, "read", p)
		}
		avoids = append(avoids, trial{s, "debugging", avoid})
	}
	rs := h.detect(map[string]string{"debugging": p}, append(trials, avoids...)...)
	h.want(h.only(rs, trigger, "debugging"), trigger, "debugging", 4, 2, 0.5, "PASS")
	h.want(h.only(rs, avoid, "debugging"), avoid, "debugging", 2, 1, 0.5, "FAIL")
}

// TestTrialThatReadNothingIsAZero pins the LEFT JOIN. A trial whose model answered with
// no tool call at all has to sit in the denominator; if it vanished instead, a builtin
// that triggers on one run in ten would report 1.000 PASS.
func TestTrialThatReadNothingIsAZero(t *testing.T) {
	h := newHarness(t)
	p := skillPath("debugging")
	hit, miss := h.newSession(""), h.newSession("")
	h.call(hit, "read", p)
	h.want(h.only(h.detect(map[string]string{"debugging": p},
		trial{hit, "debugging", trigger}, trial{miss, "debugging", trigger}),
		trigger, "debugging"), trigger, "debugging", 2, 1, 0.5, "PASS")
}

// TestNeedleIsMatchedLiterally is why the query uses instr rather than LIKE. The state
// directory is a path the caller chooses, and `_` and `%` are legal in one and are
// wildcards in a LIKE pattern - under LIKE a needle for deb_gging matches debXgging.
func TestNeedleIsMatchedLiterally(t *testing.T) {
	h := newHarness(t)
	needle := state + "/skills/deb_gging/SKILL.md"
	s := h.newSession("")
	h.call(s, "read", state+"/skills/debXgging/SKILL.md")
	h.want(h.only(h.detect(map[string]string{"deb_gging": needle},
		trial{s, "deb_gging", trigger}), trigger, "deb_gging"),
		trigger, "deb_gging", 1, 0, 0.0, "FAIL")
}

// TestQueriesFixtureIsWellFormed guards the fixture rather than the query, because the
// §12.6 numbers are only as meaningful as the prompt set: 10 should-trigger of 20,
// covering every shipped builtin, with negatives that reference a real sibling.
func TestQueriesFixtureIsWellFormed(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "queries.tsv"))
	if err != nil {
		t.Fatalf("read queries.tsv: %v", err)
	}
	builtins, err := filepath.Glob(filepath.Join("..", "skills", "builtin", "*", "SKILL.md"))
	if err != nil {
		t.Fatalf("glob builtins: %v", err)
	}
	if len(builtins) == 0 {
		t.Fatal("no builtins found; the fixture cannot name them")
	}
	real := map[string]bool{}
	for _, b := range builtins {
		real[filepath.Base(filepath.Dir(b))] = true
	}

	var gotTrigger, gotAvoid int
	perSkill := map[string]int{}
	for i, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			t.Fatalf("queries.tsv line %d: want 4 tab-separated fields, got %d: %q", i+1, len(f), line)
		}
		kind, skill, near, query := f[0], f[1], f[2], f[3]
		if !real[skill] {
			t.Errorf("queries.tsv line %d: %q is not a builtin", i+1, skill)
		}
		if !strings.Contains(query, " ") {
			t.Errorf("queries.tsv line %d: %q is not a sentence", i+1, query)
		}
		// A prompt that names the skill it is testing measures recall of the prompt, not
		// of the description, and every rate in the report would mean nothing.
		for name := range real {
			if strings.Contains(query, name) {
				t.Errorf("queries.tsv line %d: the prompt names %q", i+1, name)
			}
		}
		switch kind {
		case trigger:
			// `-`, not empty: run.sh reads this file with `IFS=$'\t' read`, and bash
			// collapses runs of IFS whitespace, so an empty column 3 shifts every field
			// left and the harness silently sends an empty task. The first live run
			// caught exactly this.
			if near != "-" {
				t.Errorf("queries.tsv line %d: a trigger row's near-miss column must be \"-\", got %q", i+1, near)
			}
			gotTrigger++
			perSkill[skill]++
		case avoid:
			if !real[near] {
				t.Errorf("queries.tsv line %d: near-miss target %q is not a builtin", i+1, near)
			}
			if near == skill {
				t.Errorf("queries.tsv line %d: %q cannot be its own near miss", i+1, skill)
			}
			gotAvoid++
		default:
			t.Errorf("queries.tsv line %d: unknown kind %q", i+1, kind)
		}
	}
	if gotTrigger+gotAvoid != 20 {
		t.Errorf("query set is %d rows, want §12.6's ~20", gotTrigger+gotAvoid)
	}
	if gotTrigger < 8 || gotTrigger > 10 {
		t.Errorf("%d should-trigger queries, want §12.6's 8-10", gotTrigger)
	}
	if gotAvoid == 0 {
		t.Error("no near-miss negatives; §12.6 requires them")
	}
	for name := range real {
		if perSkill[name] == 0 {
			t.Errorf("builtin %q has no should-trigger query, so its rate would never be measured", name)
		}
	}
}

// TestRunScriptPlansWithoutRunning guards the argument handling of run.sh and the number
// the §12.6 cost estimate is quoted from. --dry-run must touch nothing: no build, no
// model, no state directory.
func TestRunScriptPlansWithoutRunning(t *testing.T) {
	if _, err := os.Stat("run.sh"); err != nil {
		t.Fatalf("run.sh: %v", err)
	}
	out, err := exec.Command("bash", "run.sh", "--dry-run").CombinedOutput()
	if err != nil {
		t.Fatalf("run.sh --dry-run: %v\n%s", err, out)
	}
	got := string(out)
	if !strings.Contains(got, "20 queries x 3 runs = 60 headless mini invocations") {
		t.Errorf("dry-run planning:\n%s", got)
	}
	// Existence is not the property; *this run* creating it is. A real sweep leaves
	// .work/state behind on purpose, and the test must not read that as a fault.
	_, before := os.Stat(".work/state")
	if _, err := exec.Command("bash", "run.sh", "--dry-run").CombinedOutput(); err != nil {
		t.Fatalf("second --dry-run: %v", err)
	}
	_, after := os.Stat(".work/state")
	if os.IsNotExist(before) && after == nil {
		t.Error("--dry-run created the state directory; it must touch nothing")
	}
}

// TestAllSessionsGuardFlagsSessionsOlderThanTheCatalog covers the failure that a first
// reading of this harness walked straight into: a table of rates, quoted as evidence about
// ten descriptions, computed entirely from sessions that started before those descriptions
// existed. The guard has to state the eligible count, because "0 hits" over an
// unmeasurable population reads exactly like "the skill never triggers".
//
// The fixture is dated relative to the real bound rather than to a constant, so it keeps
// working as the catalog ages: three sessions before it, two after.
func TestAllSessionsGuardFlagsSessionsOlderThanTheCatalog(t *testing.T) {
	out, err := exec.Command("git", "log", "--reverse", "--format=%ct", "--",
		filepath.Join("..", "skills", "builtin")).Output()
	if err != nil {
		t.Skipf("no git history for skills/builtin here: %v", err)
	}
	lines := strings.Fields(string(out))
	if len(lines) == 0 {
		t.Skip("skills/builtin has no commits to date against")
	}
	ct, err := strconv.ParseInt(lines[0], 10, 64)
	if err != nil {
		t.Fatalf("parse commit time %q: %v", lines[0], err)
	}
	const day = int64(86400)

	dbPath := filepath.Join(t.TempDir(), "sessions.db")
	st, err := session.Open(dbPath, filepath.Join(t.TempDir(), "tcr"))
	if err != nil {
		t.Fatalf("session.Open: %v", err)
	}
	mk := func(age int64) {
		if _, err := st.Create(session.Row{ID: uuid.New(), Kind: session.KindTop,
			Project: "/repo/mini", CreatedAt: (ct + age) * 1000, UpdatedAt: (ct + age) * 1000}); err != nil {
			t.Fatalf("create session: %v", err)
		}
	}
	for range 3 {
		mk(-30 * day)
	}
	for range 2 {
		mk(+1 * day)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	got, err := exec.Command("bash", "run.sh", "--all-sessions", "--state", t.TempDir(),
		"--db", dbPath).CombinedOutput()
	if err != nil {
		t.Fatalf("run.sh --all-sessions: %v\n%s", err, got)
	}
	text := string(got)
	// The counts, in the order the guard earns them: total, eligible, then the warning
	// naming the ineligible majority. 2 of 5 is the assertion that matters - a guard that
	// only ever counted sessions, or only ever warned, would pass a weaker check.
	for _, want := range []string{
		"5 top-level",
		"2 of 5 postdate the catalog",
		"WARNING  3 of these 5 sessions started before any builtin shipped",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("guard output missing %q:\n%s", want, text)
		}
	}
	// Labelling, not suppressing: the table still has to be there.
	if !strings.Contains(text, "adjudicating-findings") {
		t.Errorf("guard suppressed the rates instead of labelling them:\n%s", text)
	}
}

// TestSessionIDParseTracksTheBinariesOwnMessage guards the one way phase 1 can rot with
// the database looking fine. A trial is matched to its rows by scraping the line
// reportEnd() prints to stderr; reword that line and every run silently stops being
// scorable, which --report-only would report as an empty manifest rather than a fault.
// The coupling is across two files and nothing else in the tree connects them.
func TestSessionIDParseTracksTheBinariesOwnMessage(t *testing.T) {
	main, err := os.ReadFile(filepath.Join("..", "cmd", "mini", "main.go"))
	if err != nil {
		t.Fatalf("read cmd/mini/main.go: %v", err)
	}
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatalf("read run.sh: %v", err)
	}
	// The message the binary actually emits, and the anchor the script matches.
	const format = `fmt.Fprintf(stderr, "Session %s `
	if !strings.Contains(string(main), format) {
		t.Errorf("cmd/mini/main.go no longer prints a line starting %q; update run.sh's parser",
			`"Session %s ...`)
	}
	if !strings.Contains(string(script), "s/^Session \\(") {
		t.Error(`run.sh no longer parses a line anchored on "^Session "` +
			`; it cannot recover a session id and the harness measures nothing`)
	}
}

// TestTrialsRunFromANeutralDirectory pins the one property of the run phase that decides
// whether its numbers mean anything, and it is a property of ordering rather than
// contents: the trial loop must already have left the repository by the time it invokes
// the binary.
//
// The cwd of a trial decides which project the session resolves to, and that decides
// what is in the prompt before the question is asked - the AGENTS.md/CLAUDE.md walk, the
// documentation fallback when there are none, and the checkout's own skills. Run from
// the repo root, every trial carries this repository's README.md: 18 KB, larger than the
// prompt under measurement, and written about builtins, the catalog and progressive
// disclosure. The trials would then answer "does this description trigger when the model
// has also been handed the manual for descriptions", and the PASS/FAIL table would not
// transfer to any user's session.
//
// Red if: the cd is dropped, or moves below the loop.
func TestTrialsRunFromANeutralDirectory(t *testing.T) {
	src, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	ci := strings.Index(text, `cd "$trials"`)
	rp := strings.Index(text, `"$bin" -p -y -t`)
	if ci < 0 {
		t.Fatal(`no cd "$trials" in run.sh: trials inherit the invocation cwd`)
	}
	if rp < 0 {
		t.Fatal(`cannot find the trial invocation; this test's anchor has gone stale`)
	}
	if ci > rp {
		t.Errorf("the cd into the neutral directory happens after the first trial runs; every trial would still run in the repo")
	}
	// The directory must be emptied, or a previous sweep's checkout-supplied files
	// (an AGENTS.md someone wrote while iterating) leak into the next measurement.
	if !strings.Contains(text, `rm -rf "$trials"`) {
		t.Error(`the trial directory is not recreated, so one sweep inherits the last one's working files`)
	}
}
