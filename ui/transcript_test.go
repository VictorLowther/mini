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

// TestLedgerCardCollapsesToProgressLine is the other half of the map's card.
// Without the case in observation.summary the collapsed form silently falls back
// to the whole map on every status tick, which is precisely the transcript noise
// the LedgerCardKey extra exists to prevent - and nothing fails to compile.
func TestLedgerCardCollapsesToProgressLine(t *testing.T) {
	view := "objective (human): stop the export timing out\n\n 1 [done] bound the retry window\n" +
		" 2 [active] probe the batch size path\n\n1/2 done · 1 active · map 122 B\n"
	o, ok := observationOf(model.Message{
		"role":    "tool",
		"content": view,
		"extra": map[string]any{
			"command":           "2 items · condition set",
			"tool":              model.ToolLedger,
			"returncode":        0,
			"view":              view,
			model.LedgerCardKey: "1/2 done · probe the batch size path",
		},
	})
	if !ok {
		t.Fatal("a ledger result is not recognised as an observation")
	}
	got := o.summary()
	if len(got) != 1 || got[0] != "1/2 done · probe the batch size path" {
		t.Errorf("the map card did not collapse to its progress line: %v", got)
	}
	// The body stays reachable, since the progress line is not the map.
	if !strings.Contains(strings.Join(o.lines(), "\n"), "bound the retry window") {
		t.Error("the whole map is no longer one press away")
	}
}

// A map write that failed has no progress line, and a card that printed one would
// be reporting a state the session does not have. It keeps the full body, which is
// where the reason lives.
func TestFailedLedgerKeepsItsWholeCard(t *testing.T) {
	o, ok := observationOf(model.Message{
		"role":    "tool",
		"content": "the map was NOT saved: session store: unknown session\n",
		"extra": map[string]any{
			"command":        "1 items",
			"tool":           model.ToolLedger,
			"returncode":     1,
			"view":           "the map was NOT saved: session store: unknown session\n",
			"exception_info": "session store: unknown session",
		},
	})
	if !ok {
		t.Fatal("observation not recognised")
	}
	if got := o.summary(); got != nil {
		t.Errorf("a failed map write collapsed to %v; the reason must be on the card", got)
	}
}
