package model

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// write creates a file in a test directory and hands back its path.
func write(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func lines(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestReadFileLines(t *testing.T) {
	big := lines(500)
	tests := []struct {
		name       string
		content    string
		req        ReadRequest
		wantHeader string
		wantFirst  string // first line of the body
		wantLast   string // last non-empty line of the body
		wantMore   bool
	}{
		{
			// The default is the whole requirement: whatever it is pointed at,
			// the first 100 lines, and the header names the total so the model
			// knows 100 was not all of it.
			name:       "default is the first 100 lines",
			content:    big,
			req:        ReadRequest{},
			wantHeader: "read 1-100 / 500 lines",
			wantFirst:  "line 1", wantLast: "line 100", wantMore: true,
		},
		{
			name:       "a small file is all of it",
			content:    lines(4),
			req:        ReadRequest{},
			wantHeader: "read 1-4 / 4 lines",
			wantFirst:  "line 1", wantLast: "line 4", wantMore: false,
		},
		{
			name:       "an explicit window",
			content:    big,
			req:        ReadRequest{From: 200, Count: 100},
			wantHeader: "read 200-299 / 500 lines",
			wantFirst:  "line 200", wantLast: "line 299", wantMore: true,
		},
		{
			name:       "a window running past EOF is clamped, not an error",
			content:    lines(10),
			req:        ReadRequest{From: 5, Count: 100},
			wantHeader: "read 5-10 / 10 lines",
			wantFirst:  "line 5", wantLast: "line 10", wantMore: false,
		},
		{
			// zero's rule (read_file.go:191): the total named, no exception
			// raised. pi throws here and costs the caller a turn.
			name:       "from past the end answers with the total",
			content:    lines(10),
			req:        ReadRequest{From: 999, Count: 10},
			wantHeader: "read 999- / 10 lines (999 is past the end of the file)",
			wantFirst:  "", wantLast: "", wantMore: false,
		},
		{
			name:       "tail reads the end of the file",
			content:    big,
			req:        ReadRequest{Count: 3, Tail: true},
			wantHeader: "read 498-500 / 500 lines",
			wantFirst:  "line 498", wantLast: "line 500", wantMore: false,
		},
		{
			// A tail longer than the file is the whole file, and the header says
			// so rather than reporting a window the caller did not ask for.
			name:       "tail past the start clamps to the whole file",
			content:    lines(4),
			req:        ReadRequest{Count: 100, Tail: true},
			wantHeader: "read 1-4 / 4 lines",
			wantFirst:  "line 1", wantLast: "line 4", wantMore: false,
		},
		{
			name:       "a final line with no newline is a line",
			content:    "a\nb\nc",
			req:        ReadRequest{Count: 10},
			wantHeader: "read 1-3 / 3 lines",
			wantFirst:  "a", wantLast: "c", wantMore: false,
		},
		{
			// The distinction the whole engine turns on: an empty file and a
			// denied file must not sound alike.
			name:       "an empty file is a success with no body",
			content:    "",
			req:        ReadRequest{},
			wantHeader: "read empty / 0 lines (the file is empty)",
			wantFirst:  "", wantLast: "", wantMore: false,
		},
		{
			name:       "CRLF survives byte-exact",
			content:    "one\r\ntwo\r\n",
			req:        ReadRequest{Count: 2},
			wantHeader: "read 1-2 / 2 lines",
			wantFirst:  "one", wantLast: "two", wantMore: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := ReadFile(write(t, "f.txt", tt.content), tt.req)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if got := res.Header(); got != tt.wantHeader {
				t.Errorf("Header() = %q, want %q", got, tt.wantHeader)
			}
			if res.HasMore != tt.wantMore {
				t.Errorf("HasMore = %v, want %v", res.HasMore, tt.wantMore)
			}
			body := strings.TrimSuffix(strings.TrimSuffix(res.Text, "\n"), "\r")
			switch {
			case tt.wantFirst == "" && body != "":
				t.Errorf("body = %q, want empty", body)
			case tt.wantFirst != "":
				first := strings.TrimSuffix(strings.SplitN(body, "\n", 2)[0], "\r")
				last := strings.TrimSuffix(body[strings.LastIndex(body, "\n")+1:], "\r")
				if first != tt.wantFirst {
					t.Errorf("first body line = %q, want %q", first, tt.wantFirst)
				}
				if last != tt.wantLast {
					t.Errorf("last body line = %q, want %q", last, tt.wantLast)
				}
			}
			// A continuation marker must name the knob, not just the fact.
			if cont := res.Continue(); tt.wantMore && !strings.HasPrefix(cont, "[continue with from=") {
				t.Errorf("Continue() = %q, want a from= hint", cont)
			}
			if !tt.wantMore {
				if cont := res.Continue(); cont != "" {
					t.Errorf("Continue() = %q on a complete read, want none", cont)
				}
			}
		})
	}
}

// The body must be the file's own bytes: no gutter, no CRLF rewrite, no
// re-encoding. What the model is shown here is what grep -n and sed will match, and
// that equivalence is the reason the harness has no line-number prefix at all
// (docs/read-tool-survey.md §8, item 2).
// A head read never consults the tail ring, so a large `from` paired with a
// large `count` must still return its window without sizing an allocation
// only tail reads use. The body bound keeps the answer small.
func TestLargeFromReadWorksWithoutTheTailRing(t *testing.T) {
	content := lines(2000)
	res, err := ReadFile(write(t, "large-from.txt", content),
		ReadRequest{From: 1500, Count: 5_000_000})
	if err != nil {
		t.Fatalf("large from read: %v", err)
	}
	if res.From != 1500 || res.To != 2000 || res.TotalLines != 2000 {
		t.Errorf("window = %d-%d of %d lines, want 1500-2000 of 2000",
			res.From, res.To, res.TotalLines)
	}
	want := content[strings.Index(content, "line 1500\n"):]
	if res.Text != want {
		t.Errorf("large from read returned %d bytes, want %d", len(res.Text), len(want))
	}
}

func TestReadFileBodyIsByteExact(t *testing.T) {
	tests := []struct {
		name    string
		content string
		req     ReadRequest
		want    string
	}{
		{"CRLF kept", "one\r\ntwo\r\n", ReadRequest{Count: 2}, "one\r\ntwo\r\n"},
		{"no trailing newline kept", "a\nb", ReadRequest{Count: 2}, "a\nb"},
		{"a window is a slice of the file", lines(5), ReadRequest{From: 2, Count: 2}, "line 2\nline 3\n"},
		{"tabs and trailing spaces untouched", "\tx  \n", ReadRequest{Count: 1}, "\tx  \n"},
		{"multibyte kept whole", "日本語\n", ReadRequest{Count: 1}, "日本語\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := ReadFile(write(t, "f.txt", tt.content), tt.req)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if res.Text != tt.want {
				t.Errorf("Text = %q, want %q", res.Text, tt.want)
			}
		})
	}
}

func TestReadFileBytes(t *testing.T) {
	content := "0123456789" + strings.Repeat("x", 200)
	tests := []struct {
		name       string
		content    string
		req        ReadRequest
		wantHeader string
		wantLen    int
		wantMore   bool
		wantErr    string
	}{
		{
			name:       "a byte range reports bytes, not lines",
			content:    content,
			req:        ReadRequest{ByteMode: true, Count: 10},
			wantHeader: "read 0-9 / 210 bytes",
			wantLen:    10, wantMore: true,
		},
		{
			name:       "byte_offset pages forward",
			content:    content,
			req:        ReadRequest{ByteMode: true, From: 10, Count: 20},
			wantHeader: "read 10-29 / 210 bytes",
			wantLen:    20, wantMore: true,
		},
		{
			name:       "a byte range ending at EOF has no continuation",
			content:    "abc",
			req:        ReadRequest{ByteMode: true, Count: 100},
			wantHeader: "read 0-2 / 3 bytes",
			wantLen:    3, wantMore: false,
		},
		{
			name:       "byte_offset past EOF answers with the size",
			content:    "abc",
			req:        ReadRequest{ByteMode: true, From: 99},
			wantHeader: "read 99- / 3 bytes (99 is past the end of the file)",
			wantLen:    0, wantMore: false,
		},
		{
			name:    "byte_count over the chunk limit is refused",
			content: content,
			req:     ReadRequest{ByteMode: true, Count: MaxByteChunk + 1},
			wantErr: "exceeds the",
		},
		{
			name:    "byte mode and tail is a contradiction, not a preference",
			content: content,
			req:     ReadRequest{ByteMode: true, Tail: true},
			wantErr: "not both",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := ReadFile(write(t, "f.bin", tt.content), tt.req)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if got := res.Header(); got != tt.wantHeader {
				t.Errorf("Header() = %q, want %q", got, tt.wantHeader)
			}
			if len(res.Text) != tt.wantLen {
				t.Errorf("len(Text) = %d, want %d", len(res.Text), tt.wantLen)
			}
			if res.HasMore != tt.wantMore {
				t.Errorf("HasMore = %v, want %v", res.HasMore, tt.wantMore)
			}
			if tt.wantMore && !strings.Contains(res.Continue(), "byte_offset=") {
				t.Errorf("Continue() = %q, want a byte_offset hint", res.Continue())
			}
		})
	}
}

// A byte offset is the model pointing at an arbitrary byte, which can land inside a
// multibyte rune. The endpoints are repaired rather than the text replaced: a split
// codepoint entering a JSON string is mangled differently by Go and by every later
// reader of the transcript.
// A byte range is the model naming bytes. It returns those bytes, at that offset,
// for any file - including the ones that are text in an encoding mini does not
// decode. An earlier version refused a window that was not valid UTF-8, which made
// the one mode that could reach a UTF-16 or Latin-1 file the one mode that could
// not read it.
func TestReadFileBytesAreExact(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
		from    int
	}{
		{"ascii", []byte("0123456789"), 3},
		// Mid-rune on purpose: the answer starts at the byte asked for, not at
		// the rune boundary nearest it.
		{"inside a UTF-8 rune", []byte("日本語です\n"), 4},
		{"utf-16le, high bytes everywhere", []byte{0xFF, 0xFE, 'h', 0, 'i', 0, '\n', 0}, 2},
		{"latin-1 text, invalid utf-8", []byte("caf\xe9 " + "na\xefve\n"), 3},
		{"shift-jis bytes", []byte{0x82, 0xb1, 0x82, 0xf1, 0x82, 0xc9, 0x0a}, 1},
		{"gzip header, a real binary", []byte{0x1f, 0x8b, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := write(t, "f.bin", string(tt.content))
			res, err := ReadFile(path, ReadRequest{ByteMode: true, From: tt.from, Count: 4})
			if err != nil {
				t.Fatalf("byte_offset=%d over %d bytes: %v", tt.from, len(tt.content), err)
			}
			want := tt.content[tt.from:]
			if len(want) > 4 {
				want = want[:4]
			}
			if []byte(res.Text) == nil || string(res.Text) != string(want) {
				t.Errorf("Text = %q, want the exact bytes %q", res.Text, want)
			}
			if res.From != tt.from {
				t.Errorf("From = %d, want the offset asked for, %d", res.From, tt.from)
			}
			if res.To != tt.from+len(want)-1 {
				t.Errorf("To = %d, want %d", res.To, tt.from+len(want)-1)
			}
		})
	}
}

// encoding/json replaces invalid bytes with U+FFFD, so a non-UTF-8 body arrives
// partly rewritten. That is survivable if the model is told and not survivable if
// it is not: a mangled Latin-1 file that looks like a clean read gets edited.
func TestReadFileReportsNonUTF8(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
		req     ReadRequest
		want    bool
	}{
		{"utf-8 bytes", []byte("caf\u00e9\n"), ReadRequest{ByteMode: true}, false},
		{"latin-1 bytes", []byte("caf\xe9\n"), ReadRequest{ByteMode: true}, true},
		{"utf-16 bytes", []byte{0xFF, 0xFE, 'h', 0, 'i', 0}, ReadRequest{ByteMode: true}, true},
		{"latin-1 through line mode", []byte("caf\xe9\n"), ReadRequest{}, true},
		{"plain ascii through line mode", []byte("cafe\n"), ReadRequest{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := ReadFile(write(t, "f.txt", string(tt.content)), tt.req)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if res.NotUTF8 != tt.want {
				t.Errorf("NotUTF8 = %v, want %v", res.NotUTF8, tt.want)
			}
			if obs := res.Observation(); tt.want && !strings.Contains(obs, "not valid UTF-8") {
				t.Errorf("Observation does not report the lossy body:\n%s", obs)
			} else if !tt.want && strings.Contains(obs, "not valid UTF-8") {
				t.Errorf("Observation claims loss for a clean body:\n%s", obs)
			}
		})
	}
}

func TestReadFileRefusals(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plain.txt"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// NUL in the first 8 KiB: sushi's whole binary check (repl_tools.zig:1182).
	if err := os.WriteFile(filepath.Join(dir, "bin.dat"), []byte("abc\x00"+strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	// A BOM forces text even though the bytes after it are not UTF-8 (qwen-code,
	// fileUtils.ts:591): the model may well want this file, and "binary" is a lie.
	if err := os.WriteFile(filepath.Join(dir, "utf16.txt"), append([]byte{0xFF, 0xFE}, []byte("h\x00i\x00\n\x00")...), 0o600); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}

	tests := []struct {
		name    string
		path    string
		req     ReadRequest
		wantErr string
	}{
		{"missing file", filepath.Join(dir, "nope.txt"), ReadRequest{}, "no file at"},
		{"directory", dir, ReadRequest{}, "is a directory"},
		{"binary line read names the way out", filepath.Join(dir, "bin.dat"), ReadRequest{}, "od -c"},
		// The one that would hang the turn: reads run in-process, where bash has a
		// deadline and a job row.
		{"named pipe is refused", fifo, ReadRequest{}, "named pipe"},
		{"byte mode refuses a pipe too", fifo, ReadRequest{ByteMode: true}, "named pipe"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ReadFile(tt.path, tt.req); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}

	// A BOM file is not called binary: it comes back, decodable or not.
	if _, err := ReadFile(filepath.Join(dir, "utf16.txt"), ReadRequest{}); err != nil {
		t.Errorf("UTF-16 with BOM refused: %v", err)
	}
	// A binary file answers a byte range: refusing it would refuse to read bytes,
	// which is the one thing a model wants from a binary file.
	if res, err := ReadFile(filepath.Join(dir, "bin.dat"), ReadRequest{ByteMode: true, Count: 4}); err != nil {
		t.Errorf("byte mode over a binary file: %v", err)
	} else if res.Text != "abc\x00" {
		t.Errorf("byte mode over a binary file returned %q, want the first four bytes", res.Text)
	}
	// And a plain file must not be.
	if _, err := ReadFile(filepath.Join(dir, "plain.txt"), ReadRequest{}); err != nil {
		t.Errorf("plain file refused: %v", err)
	}
}

// The window bound exists so a read result always fits one observation. A single
// enormous line must not smuggle an unbounded body past it, and it must not be cut
// silently the way crush's MaxLineLength and codex's MAX_LINE_LENGTH cut.
func TestReadFileWindowBound(t *testing.T) {
	huge := strings.Repeat("A", maxKeptBytes*2) + "\nsecond\n"
	res, err := ReadFile(write(t, "huge.txt", huge), ReadRequest{Count: 2})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !res.Cut {
		t.Fatal("Cut = false on a body over the bound")
	}
	if len(res.Text) > maxKeptBytes {
		t.Errorf("len(Text) = %d, want <= %d", len(res.Text), maxKeptBytes)
	}
	if res.To != 0 {
		t.Errorf("To = %d, want 0: the cut line was not returned whole", res.To)
	}
	if obs := res.Observation(); !strings.Contains(obs, "byte_offset") {
		t.Errorf("Observation does not name the byte knobs:\n%s", obs)
	}
	// The same content read as bytes succeeds, which is what makes the marker a
	// route rather than a dead end.
	if _, err := ReadFile(write(t, "huge.txt", huge), ReadRequest{ByteMode: true, Count: MaxByteChunk}); err != nil {
		t.Errorf("byte mode over the same file: %v", err)
	}
}

// Observation is what the model reads, so the header must lead: a body the model
// stops reading halfway cannot hide that there was more of it.
func TestReadResultObservation(t *testing.T) {
	res, err := ReadFile(write(t, "f.txt", lines(500)), ReadRequest{Count: 2})
	if err != nil {
		t.Fatal(err)
	}
	obs := res.Observation()
	if !strings.HasPrefix(obs, "read 1-2 / 500 lines\n") {
		t.Errorf("Observation does not lead with the header:\n%s", obs)
	}
	if !strings.HasSuffix(obs, "[continue with from=3]\n") {
		t.Errorf("Observation does not end with the continuation:\n%s", obs)
	}
	// The body is byte-exact: what grep would match, not a rendering of it.
	if !strings.Contains(obs, "line 1\nline 2\n") {
		t.Errorf("body is not the file's own text:\n%s", obs)
	}
}

// CardLine is the collapsed tool card: the header's numbers, addressed to the
// file the human can see. It has to keep every wording Header has - the empty
// file, the offset past the end - because a card that invents a second spelling is
// a card that can disagree with the observation beside it.
func TestReadCardLineNamesTheFile(t *testing.T) {
	cases := []struct {
		name string
		req  ReadRequest
		body string
		want string
	}{
		{"a window", ReadRequest{From: 10, Count: 2}, lines(500),
			"read ui/blocks.go, 10-11 / 500 lines"},
		{"the whole file", ReadRequest{}, lines(3),
			"read ui/blocks.go, 1-3 / 3 lines"},
		{"past the end", ReadRequest{From: 900, Count: 2}, lines(3),
			"read ui/blocks.go, 900- / 3 lines (900 is past the end of the file)"},
		{"an empty file", ReadRequest{}, "",
			"read ui/blocks.go, empty / 0 lines (the file is empty)"},
		{"bytes", ReadRequest{ByteMode: true, Count: 8}, lines(3),
			"read ui/blocks.go, 0-7 / 21 bytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := ReadFile(write(t, "f.txt", tc.body), tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if got := res.CardLine("ui/blocks.go"); got != tc.want {
				t.Errorf("CardLine =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// The window start is found by byte arithmetic, so it has to be right at a size
// where no single read covers the file: a head window deep into a large file
// skips everything before it, and a tail window can only know where to start
// once the end has been reached.
func TestReadFileWindowOffsetsAtScale(t *testing.T) {
	const n = 5000
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%05d %s\n", i, strings.Repeat("y", 94)) // 100 bytes per line
	}
	path := write(t, "big.txt", b.String())

	tests := []struct {
		name       string
		req        ReadRequest
		wantHeader string
		wantFirst  string
	}{
		{
			name:       "a window far into the file",
			req:        ReadRequest{From: 4500, Count: 3},
			wantHeader: fmt.Sprintf("read 4500-4502 / %d lines", n),
			wantFirst:  "04500 ",
		},
		{
			// The ring is count+1 wide precisely because this offset is one
			// newline older than every line the window contains.
			name:       "tail of a file the window cannot cover",
			req:        ReadRequest{Count: 3, Tail: true},
			wantHeader: fmt.Sprintf("read %d-%d / %d lines", n-2, n, n),
			wantFirst:  fmt.Sprintf("%05d ", n-2),
		},
		{
			name:       "tail of one line",
			req:        ReadRequest{Count: 1, Tail: true},
			wantHeader: fmt.Sprintf("read %d-%d / %d lines", n, n, n),
			wantFirst:  fmt.Sprintf("%05d ", n),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := ReadFile(path, tt.req)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if got := res.Header(); got != tt.wantHeader {
				t.Errorf("Header() = %q, want %q", got, tt.wantHeader)
			}
			if !strings.HasPrefix(res.Text, tt.wantFirst) {
				t.Errorf("body starts %q, want %q", res.Text[:min(len(res.Text), 20)], tt.wantFirst)
			}
			if got := strings.Count(res.Text, "\n"); got != tt.req.Count {
				t.Errorf("body has %d newlines, want %d", got, tt.req.Count)
			}
			if res.Cut {
				t.Error("Cut set on a window that fits")
			}
		})
	}

	// The same arithmetic with no trailing newline on the last line: it is still
	// a line, and a tail must land on it rather than one short.
	noNL := write(t, "nonl.txt", strings.TrimSuffix(b.String(), "\n"))
	res, err := ReadFile(noNL, ReadRequest{Count: 2, Tail: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("read %d-%d / %d lines", n-1, n, n); res.Header() != got {
		t.Errorf("Header() = %q, want %q", res.Header(), got)
	}
	if !strings.HasSuffix(res.Text, fmt.Sprintf("%05d ", n)+strings.Repeat("y", 94)) {
		t.Errorf("tail with no trailing newline does not end on the last line: %.60q", res.Text)
	}
}

// A file in a skill location is read whole or not at all: see SkillMaxViewLines.
// These tests are the difference between that sentence and the numbers doing it.

func TestSkillFileReadDefaultsToTheLargerWindow(t *testing.T) {
	path := write(t, "SKILL.md", lines(400))

	plain, err := ReadFile(path, ReadRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if plain.To != MaxViewLines {
		t.Errorf("an ordinary read returned %d lines, want the %d-line window", plain.To, MaxViewLines)
	}

	skilled, err := ReadFile(path, ReadRequest{SkillFile: true})
	if err != nil {
		t.Fatal(err)
	}
	if skilled.To != 400 {
		t.Errorf("a skill read stopped at line %d of 400; the whole file should arrive", skilled.To)
	}
	if skilled.Cut {
		t.Error("a 400-line skill read was cut; it fits well inside the byte bound")
	}
	// The header still tells the truth about what was returned.
	if !strings.Contains(skilled.Header(), "400 lines") {
		t.Errorf("header does not name the window it used: %q", skilled.Header())
	}
}

func TestSkillFileByteReadDefaultsToTheChunk(t *testing.T) {
	path := write(t, "reference.md", strings.Repeat("x", 50*1024))

	plain, err := ReadFile(path, ReadRequest{ByteMode: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.Text) != MaxViewChars {
		t.Errorf("ordinary byte read returned %d bytes, want the %d default", len(plain.Text), MaxViewChars)
	}

	skilled, err := ReadFile(path, ReadRequest{ByteMode: true, SkillFile: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(skilled.Text) != 50*1024 {
		t.Errorf("skill byte read returned %d bytes, want all %d within the 64 KiB bound",
			len(skilled.Text), 50*1024)
	}
}

// TestCutMarkerNamesTheAppliedBound keeps the "window capped at N bytes" marker
// honest: it is the number a model uses to decide how to re-read, so naming the
// constant instead of the bound that applied sends it to ask for a size that will be
// cut again.
func TestCutMarkerNamesTheAppliedBound(t *testing.T) {
	// ~70 KiB of 10-char lines: past both windows, and long enough that the line
	// bound cannot be what stopped it.
	path := write(t, "huge.md", strings.Repeat("0123456789\n", 7000))

	plain, err := ReadFile(path, ReadRequest{Count: 6000})
	if err != nil {
		t.Fatal(err)
	}
	if !plain.Cut {
		t.Fatal("a 6000-line request past the byte bound should report a cut")
	}
	if !strings.Contains(plain.Observation(), fmt.Sprintf("capped at %d bytes", maxKeptBytes)) {
		t.Errorf("ordinary cut marker names the wrong bound:\n%s", plain.Observation())
	}

	skilled, err := ReadFile(path, ReadRequest{Count: 6000, SkillFile: true})
	if err != nil {
		t.Fatal(err)
	}
	if !skilled.Cut {
		t.Fatal("a 6000-line skill read past 64 KiB should report a cut")
	}
	if !strings.Contains(skilled.Observation(), fmt.Sprintf("capped at %d bytes", skillKeepBytes)) {
		t.Errorf("skill cut marker names the wrong bound:\n%s", skilled.Observation())
	}
}

// TestSkillBudgetIsReachableOnlyThroughTheCaller is the security-shaped half of the
// relaxation: the model can ask for a bigger window on a skill file, but it has no
// argument that sets SkillFile, so it cannot buy a 64 KiB read of an arbitrary path.
func TestSkillBudgetIsReachableOnlyThroughTheCaller(t *testing.T) {
	for _, args := range []map[string]any{
		{"skill_file": true},
		{"SkillFile": true},
		{"count": 5000, "skill_file": true},
	} {
		req, err := Action{Tool: ToolRead, Args: args}.ReadRequestOf()
		if err != nil {
			t.Fatalf("args %v: %v", args, err)
		}
		if req.SkillFile {
			t.Errorf("args %v set the skill budget; only the caller may", args)
		}
	}
}
