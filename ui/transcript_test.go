package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/model"
)

// The transcript's contract is "the same bytes the model was shown". A call with
// no result file has no file to go and read, so its text must come from the row.
// Before that was handled, a successful `read` rendered as "(no output)" - a
// human watching a session conclude the file was empty.
func TestTranscriptShowsAFileLessResult(t *testing.T) {
	view := "read 1-2 / 4 lines\nalpha\nbravo\n[continue with from=3]\n"
	m := model.Message{
		"role":    "tool",
		"content": view,
		"extra": map[string]any{
			"command":    "read data.txt",
			"tool":       "read",
			"returncode": 0,
			"tcr_path":   "",
			"tcr_bytes":  len(view),
			"view":       view,
		},
	}
	o, ok := observationOf(m)
	if !ok {
		t.Fatal("a read result is not recognised as an observation")
	}
	lines := o.lines()
	got := strings.Join(lines, "\n")
	for _, want := range []string{"$ read data.txt", "read 1-2 / 4 lines", "alpha", "bravo"} {
		if !strings.Contains(got, want) {
			t.Errorf("transcript missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "(no output)") {
		t.Errorf("a call that returned content renders as empty:\n%s", got)
	}
}

// The file-backed path must keep working exactly as before: ReadView of the
// recorded offset, not the whole file.
func TestTranscriptStillReadsResultFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "1.log")
	body := strings.Repeat("x\n", 300)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	view, offset, elided, err := model.ViewOf(path)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := observationOf(model.Message{
		"role":    "tool",
		"content": view,
		"extra": map[string]any{
			"command":      "seq 300",
			"returncode":   0,
			"tcr_path":     path,
			"tcr_bytes":    len(body),
			"tcr_offset":   offset,
			"elided_lines": elided,
		},
	})
	lines := o.lines()
	got := strings.Join(lines, "\n")
	if !strings.Contains(got, "300") || strings.Contains(got, "(no output)") {
		t.Errorf("file-backed transcript = %.200s", got)
	}
	if !strings.Contains(got, "more lines") {
		t.Errorf("an elided file-backed view should say how much was elided:\n%.300s", got)
	}
}
