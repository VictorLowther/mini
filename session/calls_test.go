package session

import (
	"fmt"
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

// Transcript DERIVES the result-file path from the tcno rather than reading it off
// the row, which is right for every call that has a file and wrong for a `read`,
// which has none. Without the SelfContained guard here, a resumed session shows
// "(tool result unreadable: …)" over content that is sitting in the row - and only
// after a restart, because the live loop never re-derives anything.
func TestTranscriptDoesNotInventAPathForARead(t *testing.T) {
	st, base := openStore(t)
	sess := newSession(t, st)
	readAction := model.Action{Tool: model.ToolRead, Command: "src/main.go", ToolCallID: "call_r"}
	bashAction := model.Action{Tool: model.ToolBash, Command: "go test ./...", ToolCallID: "call_b"}

	seq := record(t, sess, model.Message{
		"role": "assistant", "content": "read then test",
		"extra": map[string]any{"actions": []model.Action{readAction, bashAction}},
	})
	msg := mustMsg(t, sess, seq)

	calls := map[string]model.ToolCall{}
	for i, a := range []model.Action{readAction, bashAction} {
		tc, err := sess.OpenToolCall(msg, i, a)
		if err != nil {
			t.Fatalf("OpenToolCall(%s): %v", a.ToolName(), err)
		}
		if err := sess.CompleteToolCall(tc, model.ToolOutcome{Bytes: 100, ReturnCode: 0, CWD: "/w"}); err != nil {
			t.Fatal(err)
		}
		calls[a.ToolCallID] = tc
	}
	// The observations, recorded the way the loop records them: the read's extra
	// carries its text inline because there is no file to point at.
	for id, view := range map[string]string{"call_r": "read 1-100 / 500 lines\n…", "call_b": ""} {
		extra := map[string]any{
			"tcno": calls[id].Number, "command": calls[id].Action.Command,
			"returncode": 0, "tcr_path": calls[id].Path, "tcr_bytes": 100,
		}
		if view != "" {
			extra["view"] = view
		}
		record(t, sess, model.Message{
			"role": "tool", "content": "observation", "tool_call_id": id, "extra": extra,
		})
	}

	msgs, err := sess.Transcript()
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, m := range msgs {
		id, _ := m["tool_call_id"].(string)
		extra, ok := m["extra"].(map[string]any)
		if !ok || (id != "call_r" && id != "call_b") {
			continue
		}
		seen++
		path, _ := extra["tcr_path"].(string)
		want := filepath.Join(base, "tcr", sess.ID.String(), fmt.Sprintf("%d.log", extra["tcno"]))
		switch id {
		case "call_r":
			// The bug: a derived path to a file that was never created, which
			// sends the transcript down the ReadView branch and errors.
			if path != "" {
				t.Errorf("resumed read was given a result path %q for a file that does not exist", path)
			}
			if v, _ := extra["view"].(string); v == "" {
				t.Error("resumed read lost the inline view the loop stored")
			}
		default:
			if path != want {
				t.Errorf("bash call path = %q, want the derived %q", path, want)
			}
			if _, err := os.Stat(path); err != nil {
				t.Errorf("the resumed bash path must name a real file: %v", err)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("checked %d observations, want 2", seen)
	}
}
