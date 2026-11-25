package session

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/VictorLowther/mini/model"
)

// The store's pool holds exactly one connection. Two properties are worth pinning, and
// both are easy to lose by accident. The DSN's _pragma reaches **every** connection the
// driver opens - journal_mode is a property of the file, but foreign_keys and
// synchronous are per-connection, and a connection with FKs off would silently stop the
// cascades Delete relies on and leak result directories forever. And the cap does what it
// is there for: a read cannot overtake a write that has been issued. That is a behaviour
// rather than a requirement - the wake path is ordered by a signal sent only after the
// firing has been written, which is what TestCommittedWriteIsVisibleOnEveryConnection
// shows - so this file is what would have to be re-argued before the pool were widened,
// not what forbids it.

func TestEveryConnectionGetsItsPragmas(t *testing.T) {
	s, _ := openStore(t)
	const reads = 60 // enough that the pool has had to open more than one connection
	seen := map[string]bool{}
	for i := 0; i < reads; i++ {
		var fk, mode string
		var sync int
		if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil {
			t.Fatal(err)
		}
		seen[fk+"/"+mode] = true
		if sync != 1 {
			t.Fatalf("read %d: synchronous = %d, want NORMAL(1)", i, sync)
		}
	}
	if len(seen) != 1 {
		t.Errorf("the pool's connections disagree about their pragmas: %v", seen)
	}
	for k := range seen {
		if k != "1/wal" {
			t.Errorf("a connection reports foreign_keys/journal_mode = %q, want \"1/wal\"", k)
		}
	}
}

// The cascade is the schema's promise, and Delete leans on it for the whole subtree.
// It has to hold when the statement that writes is not the connection that wrote.
func TestCascadeHoldsAcrossThePool(t *testing.T) {
	s, dir := openStore(t)
	parent := newSession(t, s)
	child := newChild(t, s, parent, "kid")
	for _, sess := range []*Session{parent, child} {
		seq := record(t, sess, model.Message{"role": "assistant", "content": "run it"})
		if _, err := sess.OpenToolCall(mustMsg(t, sess, seq), 0, model.Action{
			Command: "echo hi", ToolCallID: "call_1",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Spread reads over the pool first, so the delete below is not necessarily the
	// connection that inserted the rows it cascades through.
	for i := 0; i < 40; i++ {
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM tool_calls`).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Delete(parent.ID); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"sessions", "turns", "tool_calls"} {
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM ` + q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%d rows left in %s after deleting the parent", n, q)
		}
	}
	// The rows cascaded; the files are Delete's own RemoveAll per id in the
	// subtree, and a cascade-only design would leak the largest files mini writes.
	for _, id := range []uuid.UUID{parent.ID, child.ID} {
		if _, err := os.Stat(filepath.Join(dir, "tcr", id.String())); !os.IsNotExist(err) {
			t.Errorf("the result directory for %s survived the delete (%v)", id, err)
		}
	}
}

// What the cap actually does, measured rather than described: a read issued after a
// write has been issued cannot run ahead of it. With several connections the same read
// answers from the pre-write snapshot and returns immediately.
//
// This is behaviour, not something the wake path depends on. That path is ordered by a
// signal sent only after the firing has been written (job/local.go: "say so after the
// write and never before"), and the woken waiter re-reads the store rather than trusting
// the hint, so its read is causally downstream of the write and sees it at any pool size.
// What this does cover is the polls that are *not* downstream of a signal: a boundary
// draining the queue just before a signal lands delivers the wake a turn later, off a row
// that is still there and still owed. Late, not lost.
//
// The cost of the cap is the flip side - reads that could have run concurrently wait for
// the pool - which is why ui/shell.go moved them off the thread that answers the mouse
// rather than widening the pool to spare them.
func TestReadIsSerializedBehindAnIssuedWrite(t *testing.T) {
	s, _ := openStore(t)
	sess := newSession(t, s)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`,
		time.Now().UnixMilli(), sess.ID.String()); err != nil {
		t.Fatal(err)
	}

	const held = 300 * time.Millisecond
	release := make(chan struct{})
	go func() {
		time.Sleep(held)
		_ = tx.Commit()
		close(release)
	}()

	begin := time.Now()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	wait := time.Since(begin)
	<-release

	if wait < held {
		t.Errorf("the read returned in %s, ahead of a write issued before it: the cap is no "+
			"longer serializing the pool", wait.Round(time.Millisecond))
	}
}

// And the guarantee that holds at any pool size, recorded because it is the one the
// wake ordering could be rebuilt on instead: once a write has returned from Exec, no
// read on any connection misses it.
func TestCommittedWriteIsVisibleOnEveryConnection(t *testing.T) {
	s, _ := openStore(t)
	if _, err := s.db.Exec(`CREATE TABLE vis (k INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		if _, err := s.db.Exec(`INSERT INTO vis (k) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM vis`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != i+1 {
			t.Fatalf("read %d saw %d rows after the insert returned", i+1, n)
		}
	}
}

// The other half of why the window's canvas thread must not wait on the store, and
// which half the pool size cannot fix: against a *second process* holding the write
// lock, a read returns immediately - WAL readers never wait for a writer, which is what
// the mode is for - while a write waits the whole busy_timeout (thirty seconds in
// session.Open) and then fails with "database is locked". So the reads the paint path
// used to issue were queueing behind the store's single pooled Go connection, not
// behind SQLite; and the one statement the window used to make from the canvas that
// *can* wait half a minute is the write that records the tab order.
//
// By default the holder commits after a couple of seconds, which is enough to show
// both halves - the read never notices, the write waits for the lock and then goes
// through. Setting MINI_HOLD_WRITE_LOCK_LONG waits out the whole thirty-second
// busy_timeout instead, to show what happens when the other process never lets go.
func TestReadWaitsForNothingButItsOwnWriteLock(t *testing.T) {
	long := os.Getenv("MINI_HOLD_WRITE_LOCK_LONG") != ""
	hold := "2"
	if long {
		hold = "45"
	}
	// The helper half opens the file it was handed, not one of its own: two
	// databases have nothing to contend for.
	if held := os.Getenv("MINI_HOLD_WRITE_LOCK"); held != "" {
		st, err := Open(held, filepath.Dir(held))
		if err != nil {
			fmt.Fprintln(os.Stderr, "child open:", err)
			os.Exit(1)
		}
		tx, err := st.db.Begin() // _txlock=immediate takes the write lock here
		if err != nil {
			fmt.Fprintln(os.Stderr, "child begin:", err)
			os.Exit(1)
		}
		if _, err := tx.Exec(`UPDATE sessions SET updated_at = ?`, time.Now().UnixMilli()); err != nil {
			fmt.Fprintln(os.Stderr, "child exec:", err)
			os.Exit(1)
		}
		os.Stdout.WriteString("held\n")
		time.Sleep(time.Duration(holdSeconds()) * time.Second)
		_ = tx.Commit()
		os.Exit(0)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.db")
	st, err := Open(path, filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Create(Row{ID: uuid.NewV7(), Workdir: "/w", Project: "/p", ModelName: "m"}); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=TestReadWaitsForNothingButItsOwnWriteLock", "-test.timeout=180s")
	cmd.Env = append(os.Environ(), "MINI_HOLD_WRITE_LOCK="+path, "MINI_HOLD_SECONDS="+hold)
	if long {
		cmd.Env = append(cmd.Env, "MINI_HOLD_WRITE_LOCK_LONG=1")
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	buf := make([]byte, 16)
	if _, err := io.ReadAtLeast(out, buf, 3); err != nil { // "held"
		t.Fatal(err)
	}

	start := time.Now()
	var n int
	if err := st.db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatalf("read: %v", err)
	}
	read := time.Since(start)

	wstart := time.Now()
	_, werr := st.db.Exec(`UPDATE sessions SET updated_at = ?`, time.Now().UnixMilli())
	write := time.Since(wstart)

	t.Logf("foreign process holds the write lock: read %-10s, write %-10s (err=%v)",
		read.Round(time.Millisecond), write.Round(time.Millisecond), werr)
	if read > 50*time.Millisecond {
		t.Errorf("a WAL read waited %s for a writer; readers are not meant to wait at all", read)
	}
	if write < 1500*time.Millisecond {
		t.Errorf("the write returned in %s while the lock was held for %ss: it should have waited",
			write.Round(time.Millisecond), hold)
	}
	if long {
		if werr == nil || !strings.Contains(werr.Error(), "database is locked") {
			t.Errorf("the write ended with %v after %s, want busy_timeout to expire with a locked database",
				werr, write.Round(time.Second))
		}
		return
	}
	if werr != nil {
		t.Errorf("the write failed after the holder committed: %v", werr)
	}
}

// holdSeconds is how long the helper process keeps the write lock, in seconds.
func holdSeconds() int {
	if n, err := strconv.Atoi(os.Getenv("MINI_HOLD_SECONDS")); err == nil && n > 0 {
		return n
	}
	return 2
}
