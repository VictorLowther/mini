package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"uuid"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/host"
	"github.com/VictorLowther/mini/session"
	"github.com/VictorLowther/mini/ui"
)

// miniEnv is the hygiene every test in this file needs before it can call
// buildRun, saveSetup or open a store: mini's two writable homes - the global
// .env and the session database - both move to a temp dir, so the suite can
// never read a developer's real provider or write a row into their real
// history.
//
// The four MINI_* keys are registered empty rather than left alone because
// saveSetup writes them with a bare os.Setenv (the terminal wizard defers one
// too), and only t.Setenv makes testing restore the process afterwards. A
// provider saved by one test would otherwise become the default endpoint of
// every test that runs after it, and a suite that passes only in file order is
// worse than no suite at all.
func miniEnv(t *testing.T) (cfgDir, stateDir string) {
	t.Helper()
	cfgDir, stateDir = t.TempDir(), t.TempDir()
	t.Setenv("MINI_GLOBAL_CONFIG_DIR", cfgDir)
	t.Setenv("MINI_STATE_DIR", stateDir)
	t.Setenv("MINI_CONFIGURED", "")
	t.Setenv("MINI_MODEL_NAME", "")
	t.Setenv("MINI_BASE_URL", "")
	t.Setenv("MINI_API_KEY", "")
	t.Setenv("MINI_SILENT_STARTUP", "1")
	return cfgDir, stateDir
}

// devNullStdin hands buildRun a stdin that is a character device but holds no
// answers. runFirstTimeSetup's test is `Mode()&os.ModeCharDevice == 0`, so
// /dev/null counts as "a human is reading this" and setupWizard runs - and its
// first prompt hits EOF immediately, which makes the whole call fail.
//
// That failure is the point: a test that asked for no session must fail loudly
// if the `openPrimary &&` guard on the setup gate is ever removed, instead of
// passing quietly because the wizard decided nobody was home.
func devNullStdin(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("opening %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// nobodyHomeStdin is a regular file, which is NOT a character device: the
// terminal wizard declines to prompt into it, prints the `mini config setup`
// hint on stderr, and lets the run go on to the model client. It is how a test
// separates "the gate fired" from "the gate fired and then failed to ask".
func nobodyHomeStdin(t *testing.T) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("creating a non-terminal stdin: %v", err)
	}
	f.Close()
	r, err := os.Open(path)
	if err != nil {
		t.Fatalf("reopening the non-terminal stdin: %v", err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// rememberedNow reads the settings table the way the next start will, so an
// assertion about a row is an assertion about what the next `mini` process
// inherits. It replaces envFile, which read the global .env -- and the swap is the
// point of those three assertions in the first place: "a start that asked no
// questions wrote nothing down" is a claim about what mini remembers, which used to
// live in a file and now lives here.
func rememberedNow(t *testing.T) map[string]string {
	t.Helper()
	store, err := session.Open(config.SessionDB(), config.ToolCallResultsDir())
	if err != nil {
		t.Fatalf("opening %s: %v", config.SessionDB(), err)
	}
	defer store.Close()
	rows, err := store.AllSettings()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// mustMerge resolves an options the way buildRun does, so a test can state that
// the configuration it is about to run with genuinely needs the wizard.
func mustMerge(t *testing.T, o *options) map[string]any {
	t.Helper()
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatalf("buildConfig: %v", err)
	}
	return merged
}

// TestBuildRunWithoutAPrimaryNamesNoSession is feature A's whole claim: `mini`
// on a desktop, with no -t and no -r, assembles the process (config, store,
// host, GC) and opens NO conversation. It writes no row, claims nothing and
// fetches no context window, because "I typed mini" did not ask for a
// conversation - and the row it used to write was the bug: a GUI start that
// left an empty conversation in the collection pane, one per window, forever.
//
// The gate is deliberately left ARMED here (no MINI_CONFIGURED, no model name)
// and the stdin is /dev/null, so this call also fails if the setup wizard is
// ever put back on the empty-window path.
func TestBuildRunWithoutAPrimaryNamesNoSession(t *testing.T) {
	_, stateDir := miniEnv(t)

	o, err := parseFlags(nil)
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if o.task != "" || o.resume.present || o.printMode {
		t.Fatalf("these options already name a conversation: %+v", o)
	}
	if openPrimary := o.printMode || o.task != "" || o.resume.present; openPrimary {
		t.Fatalf("openPrimary computed true for %+v", o)
	}

	r, err := buildRun(o, devNullStdin(t), io.Discard, ui.NewLogTarget(io.Discard), false)
	if err != nil {
		t.Fatalf("buildRun: %v", err)
	}
	defer r.closeStore()

	// Everything that belongs to a conversation is nil. Named one by one rather
	// than by reflection: each field is a different thing the old code did to
	// the human's history, and a dropped one deserves its own line of output.
	if r.HS != nil {
		t.Errorf("r.HS = %v, want nil: no session may be opened", r.HS.ID)
	}
	if r.Sess != nil {
		t.Errorf("r.Sess = %v, want nil", r.Sess.ID)
	}
	if r.Model != nil {
		t.Errorf("r.Model = %v, want nil: a window with no conversation has no model to name", r.Model)
	}
	if r.Loop != nil {
		t.Errorf("r.Loop != nil, want nil")
	}
	if r.Jobs != nil {
		t.Errorf("r.Jobs != nil, want nil: opening a job registry means opening a session")
	}
	if r.AgentCfg != nil {
		t.Errorf("r.AgentCfg != nil, want nil")
	}

	// Everything the window needs to open the FIRST conversation itself.
	if r.Proc == nil {
		t.Errorf("r.Proc = nil, want the process the window opens sessions through")
	}
	if r.Store == nil {
		t.Errorf("r.Store = nil, want the store the panes read")
	}
	if r.configs() == nil {
		t.Errorf("r.configs() = nil, want the merged config: with no HS there is nothing else to ask")
	}

	// The claim this feature exists for, counted from the file rather than from
	// the handle that wrote it: the session database is empty.
	rows, err := r.Store.List("", true, 10)
	if err != nil {
		t.Fatalf("listing sessions: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("the store holds %d sessions (%v); a GUI start created a conversation", len(rows), rows)
	}
	if n := countRows(t, stateDir); n != 0 {
		t.Errorf("countRows on %s/sessions.db = %d, want 0", stateDir, n)
	}
	// List only answers top-level rows, so it cannot see a subagent even if one
	// had been spawned; the grouped tree read counts every row in the database.
	if trees, err := r.Store.TreeActivity(); err != nil {
		t.Fatalf("reading the trees: %v", err)
	} else if len(trees) != 0 {
		t.Errorf("the database holds %d session trees: %v", len(trees), trees)
	}

	// StartDir is what an empty window offers as the home for the first
	// conversation, since it has no session's workdir to ask. It documents the
	// launch directory, verbatim - not host's symlink-resolved projectOf
	// workdir - so it is compared against os.Getwd exactly.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	if configured := config.String(config.Sub(r.configs(), "environment"), "cwd", ""); configured != "" {
		t.Fatalf("the shipped config now sets environment.cwd=%q; this test's premise moved", configured)
	}
	if r.StartDir != cwd {
		t.Errorf("StartDir = %q, want the launch directory %q", r.StartDir, cwd)
	}
}

// TestBuildRunWithATaskStillOpensItsSession is the other half of feature A, and
// the half that must not regress: name a conversation - here with -t, which is
// what makes run() compute openPrimary=true - and buildRun opens it exactly as
// it always did, with a row in the store behind it. An "empty window" change
// that also stopped `mini -t ...` from running anything would be a worse bug
// than the one it fixed.
func TestBuildRunWithATaskStillOpensItsSession(t *testing.T) {
	_, stateDir := miniEnv(t)
	srv := fixtureServer(t, "submit.sse") // 404s /v1/models, which is fine here
	defer srv.Close()

	o, err := parseFlags([]string{"-t", "say hello and submit", "-m", "test-model", "--url", srv.URL})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if openPrimary := o.printMode || o.task != "" || o.resume.present; !openPrimary {
		t.Fatalf("openPrimary computed false for a run with a task: %+v", o)
	}

	r, err := buildRun(o, devNullStdin(t), io.Discard, ui.NewLogTarget(io.Discard), true)
	if err != nil {
		t.Fatalf("buildRun: %v", err)
	}
	defer r.closeStore()

	if r.HS == nil {
		t.Fatalf("r.HS = nil, want the session this invocation named")
	}
	if r.Model == nil {
		t.Errorf("r.Model = nil, want the sushi client the banner and the pane name")
	} else if r.Model.Model != "test-model" {
		t.Errorf("model = %q, want test-model", r.Model.Model)
	}
	if r.Sess == nil || r.Sess.ID.String() == "" {
		t.Errorf("r.Sess = %v, want the opened session", r.Sess)
	}
	if r.Loop == nil || r.Jobs == nil || r.AgentCfg == nil || r.Env == nil {
		t.Errorf("the conversation's own parts are missing: loop=%v jobs=%v cfg=%v env=%v",
			r.Loop != nil, r.Jobs != nil, r.AgentCfg != nil, r.Env != nil)
	}

	rows, err := r.Store.List("", true, 10)
	if err != nil {
		t.Fatalf("listing sessions: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the store holds %d sessions, want the one this run opened", len(rows))
	}
	if rows[0].ID != r.Sess.ID {
		t.Errorf("the row is %v, want the session this run holds (%v)", rows[0].ID, r.Sess.ID)
	}
	if n := countRows(t, stateDir); n != 1 {
		t.Errorf("countRows on %s/sessions.db = %d, want 1", stateDir, n)
	}
	// The row is claimed by this process, which is what makes the tab's × and
	// the collection pane's Delete agree about who is driving it.
	if pid, err := r.Store.Owner(r.Sess.ID.String()); err != nil {
		t.Fatalf("reading the owner: %v", err)
	} else if pid != os.Getpid() {
		t.Errorf("owner pid = %d, want this process %d: an unclaimed session is one any other window may resume", pid, os.Getpid())
	}
}

// TestSetupGateDoesNotFireForAnEmptyWindow pins where the first-run question
// moved. The wizard used to be a step every buildRun performed, so `mini` on a
// desktop - which now opens with no conversation and no model client - blocked
// on a terminal prompt behind a window nobody was looking at, and wrote
// MINI_CONFIGURED before the human had chosen anything. The same question is
// asked in the window's own setup pane; the terminal one belongs to the run
// that is about to build a session from the answer.
//
// The contrast halves exist so the guard cannot be deleted wholesale: a
// primary that needs a model and has none still fails, in the wizard or in the
// model client, depending on whether anyone is at the terminal.
func TestSetupGateDoesNotFireForAnEmptyWindow(t *testing.T) {
	// The config every case shares: nothing names a model, and the sentinel that
	// means "somebody already answered" is absent, so needsFirstTimeSetup(merged)
	// is TRUE for all three. If the gate were unguarded, all three would run the
	// wizard.
	armed := func(t *testing.T) *options {
		t.Helper()
		o, err := parseFlags(nil)
		if err != nil {
			t.Fatalf("parseFlags: %v", err)
		}
		if !needsFirstTimeSetup(mustMerge(t, o)) {
			t.Fatalf("this config does not arm the setup gate, so the case proves nothing")
		}
		return o
	}

	t.Run("an empty window asks nothing", func(t *testing.T) {
		_, stateDir := miniEnv(t)
		o := armed(t)
		r, err := buildRun(o, devNullStdin(t), io.Discard, ui.NewLogTarget(io.Discard), false)
		if err != nil {
			t.Fatalf("buildRun failed, which is what a run through the wizard on /dev/null does: %v", err)
		}
		defer r.closeStore()
		if !needsFirstTimeSetup(r.configs()) {
			t.Errorf("the gate is not armed by this config, so the run proved nothing")
		}
		if n := countRows(t, stateDir); n != 0 {
			t.Errorf("%d sessions exist after a window that opened none", n)
		}
		// No sentinel any more -- needsFirstTimeSetup asks the config -- so the
		// question is whether any setting was remembered, and the answer must be no.
		for _, key := range []string{"model.model_name", "model.base_url", "model.api_key"} {
			if v, ok := rememberedNow(t)[key]; ok {
				t.Errorf("%s=%q was remembered by a start that asks no questions", key, v)
			}
		}
	})

	t.Run("a named primary still reaches the wizard", func(t *testing.T) {
		miniEnv(t)
		o := armed(t)
		// /dev/null is a character device, so the wizard does run - and dies on
		// the first prompt's EOF, which is the observable proof. The message
		// naming `mini config setup` is not printed on this path, which is the
		// bug reported alongside this test.
		_, err := buildRun(o, devNullStdin(t), io.Discard, ui.NewLogTarget(io.Discard), true)
		if err == nil {
			t.Fatalf("buildRun succeeded: the wizard was skipped even though openPrimary is true")
		}
		if rows := rememberedNow(t); len(rows) > 0 {
			t.Errorf("a wizard that never got an answer remembered %v", rows)
		}
	})

	t.Run("a named primary with nobody at the terminal", func(t *testing.T) {
		miniEnv(t)
		o := armed(t)
		// A regular file is not a terminal, so runFirstTimeSetup declines to
		// prompt and the run proceeds to the model client, which refuses to
		// invent a model: this is the "no model set" path the CLI's error names.
		_, err := buildRun(o, nobodyHomeStdin(t), io.Discard, ui.NewLogTarget(io.Discard), true)
		if err == nil {
			t.Fatalf("buildRun opened a session with no model configured")
		}
		if !strings.Contains(err.Error(), "no model set") {
			t.Errorf("err = %v, want the model client's \"no model set\" refusal", err)
		}
		if rows := rememberedNow(t); len(rows) > 0 {
			t.Errorf("a run that never asked anyone anything remembered %v", rows)
		}
	})
}

// TestDeleteSessionsAnswersEveryId is the collection pane's Delete. The pane
// cannot report a failure it was never given, so the contract is that every id
// handed in comes back with an answer - nil meaning "gone" - including the ids
// that are not sessions at all. Half of the contract is the map's size, keyed by
// the string handed in; the other is that a refusal carries a reason, which is
// why a malformed id and an unknown one ride along with the deletable pairs
// instead of being tested alone - a map entry the pane cannot print is as
// useless as no entry at all.
//
// The cascade is the part the GUI silently relies on: Store.Delete walks the
// subtree by parent_id and removes each row's result directory, so a child
// helper and the command output it left behind must vanish with its parent
// without the pane ever naming them.
//
// And the check that runs before the cascade - Process.Deletable - is pinned
// too, because a window that refuses to delete its own open tab is the
// difference between a collection pane and a way to corrupt a running
// conversation.
func TestDeleteSessionsAnswersEveryId(t *testing.T) {
	// The store lives where buildRun puts it - the state dir's sessions.db
	// beside a tcr/ - so the fixture is the real layout rather than a shape this
	// test invented.
	_, dir := miniEnv(t)
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	defer st.Close()
	// The process is built before the rows, as buildRun builds it: host.New
	// sweeps at construction, and a test that planted rows first would be
	// sweeping its own fixtures.
	proc := host.New(st, context.Background())
	defer proc.Close()

	// One result directory per session, the way tcr puts command output there:
	// the point is that the files go with the rows, since nothing can name them
	// again once the row is gone.
	withResults := func(id uuid.UUID) {
		sub := filepath.Join(dir, "tcr", id.String())
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatalf("creating %s: %v", sub, err)
		}
		if err := os.WriteFile(filepath.Join(sub, "1.log"), []byte("echo hi\n"), 0o600); err != nil {
			t.Fatalf("writing a result: %v", err)
		}
	}
	mk := func(title string, parent *session.Session, kind string) *session.Session {
		t.Helper()
		row := session.Row{ID: uuid.NewV7(), Title: title, Workdir: "/w", Project: "/p",
			ModelName: "test", Kind: kind}
		if parent != nil {
			row.ParentID = parent.ID.String()
		}
		sess, err := st.Create(row)
		if err != nil {
			t.Fatalf("creating %q: %v", title, err)
		}
		withResults(sess.ID)
		return sess
	}
	parent := mk("the conversation", nil, session.KindTop)
	child := mk("the helper it spawned", parent, session.KindSubagent)
	other := mk("a second conversation", nil, session.KindTop)
	absent := uuid.NewV7()

	r := &miniRun{Store: st, Proc: proc}
	// The parent's id is padded to prove the answer is keyed by the string handed
	// in, verbatim, which is what lets the pane line a failure up with the row
	// that caused it rather than by a normalised copy of it.
	const pad = "  "
	got := r.deleteSessions([]string{
		pad + parent.ID.String() + pad, other.ID.String(), "not-a-uuid", absent.String(),
	})

	if len(got) != 4 {
		t.Errorf("the answer covers %d of the 4 ids handed in: %v", len(got), got)
	}
	for _, id := range []string{pad + parent.ID.String() + pad, other.ID.String()} {
		if err, ok := got[id]; !ok {
			t.Errorf("no entry for %q; a silent success reads as a deletion", id)
		} else if err != nil {
			t.Errorf("deleting %q: %v", id, err)
		}
	}
	// Malformed and unknown ids are refused, and refused with a reason: the pane
	// prints whatever comes back.
	if err := got["not-a-uuid"]; err == nil || !strings.Contains(err.Error(), "not a session id") {
		t.Errorf("a malformed id got %v, want a parse refusal", err)
	}
	if err := got[absent.String()]; err == nil {
		t.Errorf("an id that is not a session reported success")
	}

	// Both top-level rows are gone from the list the pane rebuilds from.
	rows, err := st.List("", true, 10)
	if err != nil {
		t.Fatalf("listing after delete: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("%d sessions survived the delete: %v", len(rows), rows)
	}
	// A child is removable only with its parent, and the pane never lists one, so
	// asking for it by name after the fact is a refusal rather than a second
	// success: the row it would have deleted is already gone.
	again := r.deleteSessions([]string{child.ID.String()})
	if err, ok := again[child.ID.String()]; !ok {
		t.Errorf("no entry for the orphaned child id: %v", again)
	} else if err == nil {
		t.Errorf("deleting a subagent on its own reported success; a child is not an endpoint")
	}

	// The cascade: the helper's row vanished with a parent whose id was never
	// handed to Children, and so did its files.
	if kids, err := st.Children(parent.ID.String()); err != nil {
		t.Fatalf("reading children: %v", err)
	} else if len(kids) != 0 {
		t.Errorf("the subagent survived its parent: %v", kids)
	}
	for _, sess := range []*session.Session{parent, child, other} {
		if _, err := os.Stat(filepath.Join(dir, "tcr", sess.ID.String())); !os.IsNotExist(err) {
			t.Errorf("the result directory of %s survived (%v)", sess.Title, err)
		}
		if _, err := st.Get(sess.ID); err == nil {
			t.Errorf("%s is still in the database", sess.Title)
		}
	}

	// The other half of the ordering: Process.Deletable runs BEFORE Store.Delete,
	// so a conversation this very window is driving cannot be collected out from
	// under it. Between the pane listing the rows and the human pressing Delete a
	// tab can open, and a cascade that took this session's subtree would leave a
	// tab that cannot save its next turn and jobs whose rows vanish mid-flight.
	srv := fixtureServer(t, "submit.sse")
	defer srv.Close()
	o, err := parseFlags([]string{"-m", "test-model", "--url", srv.URL})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	merged, _, err := buildConfig(o, nil)
	if err != nil {
		t.Fatalf("buildConfig: %v", err)
	}
	live, err := proc.OpenTop(merged, dir, "/p/still-open")
	if err != nil {
		t.Fatalf("opening a session to hold: %v", err)
	}
	held := r.deleteSessions([]string{live.ID.String()})
	err, ok := held[live.ID.String()]
	if !ok {
		t.Fatalf("no entry for the session this process is driving: %v", held)
	}
	if err == nil || !strings.Contains(err.Error(), "open in this window") {
		t.Errorf("deleting a session this window holds got %v, want a refusal naming the tab", err)
	}
	// And the refusal means the row is untouched: a check that reports but does
	// not prevent would be the same bug with a log line.
	if _, err := st.Get(live.ID); err != nil {
		t.Errorf("the held session's row was removed anyway: %v", err)
	}
}
