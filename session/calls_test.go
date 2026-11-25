package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/VictorLowther/mini/model"
)

// A self-contained tool's call gets a row and no file.
//
// This is the store half of the disk requirement (docs/read-tool-survey.md §6.4),
// and it is asserted here rather than only through the loop because the whole
// point is what lands on disk: 11,306 result files holding 22 apparent MB in 52 MB
// of APFS blocks, 98% of them small enough that the transcript already had the
// bytes. The row is not dropped along with the file - it is the ledger's record
// of the call, the pre-allocated transcript slot's ordering key, and the only
// place the tool's name is kept.
func TestSelfContainedCallGetsNoResultFile(t *testing.T) {
	st, base := openStore(t)
	sess := newSession(t, st)
	seq := record(t, sess, model.Message{
		"role":    "assistant",
		"content": "read a file",
		"extra": map[string]any{
			"actions": []model.Action{{Tool: model.ToolRead, Command: "src/main.go"}},
		},
	})
	msg := mustMsg(t, sess, seq)

	rd, err := sess.OpenToolCall(msg, 0, model.Action{Tool: model.ToolRead, Command: "src/main.go"})
	if err != nil {
		t.Fatalf("OpenToolCall(read): %v", err)
	}
	if rd.File != nil {
		t.Error("a read was handed an open file, which is the thing being removed")
	}
	if rd.Path != "" {
		t.Errorf("read call reports Path %q, want empty", rd.Path)
	}
	if rd.Number == 0 {
		t.Fatal("a read call got no tcno: the ledger row is not optional, only the file is")
	}
	if _, err := os.Stat(sess.tcrPath(rd.Number)); !os.IsNotExist(err) {
		t.Errorf("the read's result file exists (%v), want nothing at %s", err, sess.tcrPath(rd.Number))
	}

	var name, command string
	var rows int
	if err := st.db.QueryRow(`SELECT count(*) FROM tool_calls WHERE session_id = ?`, sess.ID.String()).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("tool_calls has %d rows, want 1", rows)
	}
	if err := st.db.QueryRow(`SELECT name, command FROM tool_calls WHERE session_id = ?`, sess.ID.String()).Scan(&name, &command); err != nil {
		t.Fatal(err)
	}
	if name != model.ToolRead || command != "src/main.go" {
		t.Errorf("row = (%q, %q), want (read, src/main.go): the path belongs in the command column", name, command)
	}

	// Closing the row must work with no file behind it: CompleteToolCall writes
	// the numbers the loop measured and never touches bytes.
	if err := sess.CompleteToolCall(rd, model.ToolOutcome{Bytes: 512, ReturnCode: 0, CWD: "/w"}); err != nil {
		t.Fatalf("CompleteToolCall on a file-less call: %v", err)
	}
	var bytes int
	if err := st.db.QueryRow(`SELECT output_bytes FROM tool_calls WHERE session_id = ?`, sess.ID.String()).Scan(&bytes); err != nil {
		t.Fatal(err)
	}
	if bytes != 512 {
		t.Errorf("output_bytes = %d, want the view length the loop passed in", bytes)
	}

	// A bash call in the same session still gets its file, so the skip is a
	// property of the tool and not a global change of behaviour.
	bd, err := sess.OpenToolCall(msg, 1, model.Action{Command: "go test ./..."})
	if err != nil {
		t.Fatalf("OpenToolCall(bash): %v", err)
	}
	if bd.File == nil {
		t.Fatal("a bash call got no sink: a child process needs an fd at spawn time")
	}
	defer bd.File.Close()
	if _, err := os.Stat(filepath.Join(base, "tcr")); err != nil {
		t.Errorf("tcr tree missing after a bash call: %v", err)
	}
}
