package model

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// read.go is the file-reading engine behind the `read` tool, and it is deliberately
// separate from view.go. The two answer different questions and the difference is the
// whole design: view.go windows the output a command already produced, so it always
// knows the size and always shows the *tail*; read.go answers "what does this file
// say", where the answer is a range the model asked for, the default is the *head*,
// and the file may be gigabytes that must never be loaded to find out.
//
// The shape comes from the peer survey (docs/read-tool-survey.md §4, §6.2). The parts
// worth naming, because each was earned by a harness that shipped the alternative:
//
//   - Two address modes, never mixed. zero has both and makes byte mode exclusive
//     (read_file.go:91), silently preferring lines when the model asks for both;
//     mini returns an error instead, because a silently ignored argument is the
//     failure mode this repo closed in docs/whitelist-gate-hardening.md.
//   - No line-number gutter. Every surveyed harness prints one because its edit tool
//     quotes line numbers back; mini edits through bash, so a gutter is decoration,
//     and zero measured the decoration at ~19% of every read (read_file.go:384-388).
//     Dropping it keeps the body byte-exact, which is the property omp reserves for
//     its `:raw` mode and moves every notice out of the body to protect.
//   - Byte ranges return the bytes named, with no decoding and no repair. A lossy
//     trip through the JSON transport is reported (NotUTF8) instead of prevented,
//     because preventing it means refusing UTF-16 and every legacy codepage - the
//     files where a byte range is the only thing that works.
//   - A range past EOF is a success. zero (read_file.go:191) and omp both answer it
//     with the total named; pi 0.83 throws (read.js:198) and turns an off-by-one into
//     a wasted turn.

const (
	// readChunkBytes is the buffered pass size, and the backward step size for a
	// tail read. 64 KiB is zero's readFileByteChunkMax and omp's READ_CHUNK_SIZE;
	// both chose it for the same reason, that it is comfortably above any
	// realistic line and comfortably below a page-fault cliff.
	readChunkBytes = 64 * 1024

	// MaxByteChunk bounds one byte-mode read. It is zero's readFileByteChunkMax
	// (read_file.go:15), and it is the same value for the same reason: a byte
	// read that needs more is a byte read that should be a line read.
	MaxByteChunk = readChunkBytes

	// binarySniffBytes is the sample a binary check reads. sushi's looksBinary
	// (repl_tools.zig:1182) and qwen-code's isBinarySample both sniff a bounded
	// head rather than the file, and the bound is the point: it is O(1) on a 2 GB
	// file, where crush's whole-content utf8.ValidString (view.go:241) is O(file)
	// and arrives only after the read.
	binarySniffBytes = 8 * 1024

	// SkillMaxViewLines and skillKeepBytes are the window for a file inside a
	// known skill location, and they exist because a skill is read whole or not
	// at all. The 100-line default is right for source: a model that needs more
	// pages with a reason. A SKILL.md and its references are different - the
	// header is a table of contents the harness wrote, the body is instructions
	// that only work in sequence, and a model that has read 100 of 435 lines is
	// holding half a procedure. mini states the same rule to itself about its own
	// skills ("a skill read halfway is worse than one not read at all"), and the
	// tool default was the one thing that made obeying it cost five turns.
	//
	// One stated consequence: a skill read can now be 64 KiB, which is larger than
	// the MaxViewBytes a command result must fit inside. That is safe here and only
	// here because a read is self-contained - model.SelfContained keeps its View off
	// the result-file path entirely, so nothing re-windows it through ViewOf
	// (agent/agent.go:2690-2696). yagni: the bound is per-request, not per-tool, so a
	// second relaxed reader would have to be marked self-contained the same way.
	//
	// 5000 lines is not a guess at a typical skill: it is above every skill in
	// the trees mini ships and discovers, so the bound that bites is the byte one.
	// 64 KiB is then the real limit, chosen because it is already MaxByteChunk -
	// the same number, so a skill read has one ceiling rather than two that
	// differ - and because it is the largest answer that stays a single tool
	// result. A skill file past 64 KiB still pages, and says so.
	SkillMaxViewLines = 5000
	skillKeepBytes    = readChunkBytes

	// maxKeptBytes bounds what one read result holds. It is a view bound, not a
	// file limit: nothing here refuses a large file, exactly as crush streams a 2 GB
	// one and fails only at its content budget. The value is MaxViewBytes so that a
	// read result always fits one observation, which is the property that lets §6.4
	// skip the result file entirely.
	maxKeptBytes = MaxViewBytes
)

// RangeMode is which unit From and To are counted in.
type RangeMode int

const (
	// Lines counts 1-based source lines.
	Lines RangeMode = iota
	// Bytes addresses 0-based byte offsets.
	Bytes
)

// String names the unit the way the header prints it.
func (m RangeMode) String() string {
	if m == Bytes {
		return "bytes"
	}
	return "lines"
}

// ReadRequest is one range. The zero value is "the first 100 lines", which is the
// tool's whole default behaviour and the reason no caller has to set anything.
type ReadRequest struct {
	// From is the 1-based line, or the 0-based byte when ByteMode. 0 means "the
	// start" in both units, which is why ByteMode has its own flag rather than
	// inferring the unit from a zero From.
	From  int
	Count int
	// Tail counts back from the end of the file, for logs - the shape mini's own
	// jobs observation used to tell the model to reach for with `tail -n`.
	Tail bool
	// ByteMode reads byte_offset/byte_count instead of a line range. It is
	// exclusive: see the conflict check in Validate.
	ByteMode bool
	// SkillFile marks a path inside a known skill location, which relaxes the
	// default window and the byte bound: see SkillMaxViewLines. The caller sets it
	// - model does not know where skills live - and nothing the model can type
	// reaches it, so it cannot be used to ask for a bigger window on an ordinary
	// file.
	SkillFile bool
}

// Validate reports a request the harness cannot honour. Splitting it out of ReadFile
// is what lets the parse layer reject the call before a file is opened at all.
func (r ReadRequest) Validate() error {
	if r.ByteMode && r.Tail {
		return errors.New("read takes either a byte range or a line range, not both")
	}
	if r.From < 0 {
		return fmt.Errorf("read from=%d is negative; lines are 1-based and bytes are 0-based", r.From)
	}
	if r.Count < 0 {
		return errors.New("read count is negative")
	}
	if r.ByteMode && r.Count > MaxByteChunk {
		return fmt.Errorf("read byte_count=%d exceeds the %d byte limit; page with byte_offset", r.Count, MaxByteChunk)
	}
	return nil
}

// lines returns the defaults for a line range. The count default is the observation
// window rather than a new number, so one read result is one complete observation
// (docs/read-tool-survey.md §6.1).
func (r ReadRequest) lines() (from, count int) {
	from, count = r.From, r.Count
	if from == 0 {
		from = 1
	}
	if count == 0 {
		count = r.defaultLines()
	}
	return from, count
}

// defaultLines is the window a bare `read path` gets: the observation window for
// an ordinary file, and the skill budget for a file in a skill location.
func (r ReadRequest) defaultLines() int {
	if r.SkillFile {
		return SkillMaxViewLines
	}
	return MaxViewLines
}

func (r ReadRequest) bytes() (from, count int) {
	from, count = r.From, r.Count
	if count == 0 {
		count = MaxViewChars
		if r.SkillFile {
			count = skillKeepBytes
		}
	}
	return from, min(count, MaxByteChunk)
}

// keepBytes is how much body one read may hold. It is a per-request number rather
// than the package constant because the skill budget outranks MaxViewBytes, and
// ReadResult has to carry it: the "window capped at N bytes" marker has to name
// the bound that actually applied, or it sends the model to re-read with a byte
// count that will be cut again.
func (r ReadRequest) keepBytes() int {
	if r.SkillFile {
		return skillKeepBytes
	}
	return maxKeptBytes
}

// ReadResult is one answered read.
type ReadResult struct {
	// Text is the file's own bytes for the window, unaltered: no line numbers, no
	// CRLF rewrite, no per-line truncation. What the model is shown here is what
	// grep and sed will match.
	Text string
	// From and To are the inclusive bounds actually returned, in the request's
	// unit. To < From means the window was empty.
	From, To int
	// TotalLines and TotalBytes describe the whole file.
	TotalLines int
	TotalBytes int64
	// HasMore reports content past To. It comes from bounds arithmetic, never from
	// a guess: crush computes it by peeking one line (view.go:356-360) and this
	// does the equivalent by comparing To against the counted total.
	HasMore bool
	// NotUTF8 reports that Text is not valid UTF-8. It changes nothing about the
	// bytes returned and everything about how much of them survives the trip:
	// encoding/json replaces each invalid byte with U+FFFD, so a UTF-16 or
	// Latin-1 body arrives partly rewritten. Saying so is the difference between
	// a model reading a mangled legacy file knowingly and reading it as if it
	// were intact.
	NotUTF8 bool
	// Cut reports that the byte bound stopped the body before the end of the
	// window. It is not HasMore: the lines after the window still exist, but the
	// one that was cut was never returned whole, which only a byte range can do.
	Cut bool
	// KeepBytes is the bound that produced Cut, so the marker can name the number
	// that actually applied rather than a constant the request may not have used.
	KeepBytes int
	Mode      RangeMode
}

// Header is the single line that precedes Text, and the only place the window is
// described. It leads rather than trails because a body the model stops reading
// halfway would otherwise hide the fact that there was more of it, which is the
// reason qwen-code prints its "Showing lines" header only when truncated and omp
// prints one every time.
func (r ReadResult) Header() string {
	switch {
	case r.Mode == Bytes:
		if r.To < r.From {
			return fmt.Sprintf("read %d- / %d bytes (%d is past the end of the file)", r.From, r.TotalBytes, r.From)
		}
		return fmt.Sprintf("read %d-%d / %d bytes", r.From, r.To, r.TotalBytes)
	case r.TotalLines == 0 && r.From <= 1:
		return "read empty / 0 lines (the file is empty)"
	case r.To < r.From:
		return fmt.Sprintf("read %d- / %d lines (%d is past the end of the file)", r.From, r.TotalLines, r.From)
	default:
		return fmt.Sprintf("read %d-%d / %d lines", r.From, r.To, r.TotalLines)
	}
}

// CardLine is the one line a human-facing tool card prints for this read: the file
// the call named, then the window that came back.
//
// It is Header() with the path spent on the one thing a card cannot infer, rather
// than a second formatting of the same numbers. The two readers differ only in what
// they already know - the model has the call above the observation, a card is one of
// many rows the human is skimming - and the empty-file and past-the-end wordings come
// along for free because they are not re-derived here. A card that formatted the
// range itself could only ever disagree with the observation beside it, which is the
// drift this repo already refuses twice (agent/read.go on the header, env/decompose.go
// on the command).
//
// The path is the caller's, and the convention is to pass what the model typed rather
// than the resolved absolute name: the card sits under a call that said `read go.mod`,
// and a card that renamed it to /Users/…/go.mod would be the second opinion.
// keep is the byte bound that applied to this result, defaulting to the ordinary
// window so a ReadResult built by a test or an older caller still prints a true
// number.
func (r ReadResult) keep() int {
	if r.KeepBytes > 0 {
		return r.KeepBytes
	}
	return maxKeptBytes
}

func (r ReadResult) CardLine(path string) string {
	return "read " + path + ", " + strings.TrimPrefix(r.Header(), "read ")
}

// Continue names the knob that fetches the rest, and is appended only when there is
// a rest to fetch. goose's marker is the model for this: total, window and the retry
// recipe in one line, so the model learns to ask narrowly instead of re-asking wide.
func (r ReadResult) Continue() string {
	if !r.HasMore {
		return ""
	}
	if r.Mode == Bytes {
		return fmt.Sprintf("[continue with byte_offset=%d]", r.To+1)
	}
	return fmt.Sprintf("[continue with from=%d]", r.To+1)
}

// Observation is the whole model-visible result: the header, the body byte-exact,
// and at most one marker naming the knob that gets the rest.
func (r ReadResult) Observation() string {
	out := r.Header() + "\n" + r.Text
	if r.NotUTF8 {
		out += "[body is not valid UTF-8: the transport replaces each invalid byte with U+FFFD, so treat stray \ufffd as lost bytes rather than file content. Read it with bash (iconv, od -c, base64) if the exact bytes matter]\n"
	}
	marker := r.Continue()
	if r.Cut {
		marker = fmt.Sprintf("[window capped at %d bytes; line %d was not returned whole. Re-read it with byte_offset/byte_count, or ask for fewer lines]", r.keep(), r.To+1)
	}
	if marker == "" {
		return out
	}
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out + marker + "\n"
}

// ReadRequestOf turns a parsed action into a range request. The unit is decided by
// which argument names were present, not by their values: `from: 0` is an omitted
// start, while `byte_offset: 0` is a real offset, and confusing those two would
// silently read the wrong half of a file.
//
// Asking for both kinds of range is refused here rather than resolved by a
// preference. zero silently keeps the line range when both arrive
// (read_file.go:91), and a silently dropped argument is the class of bug this
// repo already decided against in docs/whitelist-gate-hardening.md: the model
// asked a question, and the honest answer is "you asked two".
func (a Action) ReadRequestOf() (ReadRequest, error) {
	_, hasByteOff := a.Args["byte_offset"]
	_, hasByteCnt := a.Args["byte_count"]
	_, hasFrom := a.Args["from"]
	_, hasCount := a.Args["count"]
	byteMode := hasByteOff || hasByteCnt
	if byteMode && (hasFrom || hasCount) {
		return ReadRequest{}, errors.New("read takes either a line range (from/count) or a byte range (byte_offset/byte_count), not both")
	}
	return ReadRequest{
		From:     a.Int("from"),
		Count:    a.Int("count"),
		Tail:     a.Bool("tail"),
		ByteMode: byteMode,
	}, nil
}

// ReadFile returns the requested range of path. It never loads the whole file:
// a head range is streamed forward and abandoned at the window, and a tail range
// is read backward from EOF in readChunkBytes steps until the window is full.
//
// The one full pass it does make is the line count, and only for a line-mode read.
// That pass costs an open and a scan of a file the model may not care about the
// length of, and it is still worth it: the total is the number that tells the model
// whether to page, which is the entire difference between `read` and the `tail -n`
// it replaces. yagni: whole-file scan for the count - if counting ever dominates,
// carry the total from the byte offsets a tail read already knows instead.
func ReadFile(path string, req ReadRequest) (ReadResult, error) {
	if err := req.Validate(); err != nil {
		return ReadResult{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ReadResult{}, fmt.Errorf("no file at %s", path)
		}
		return ReadResult{}, fmt.Errorf("stat %s: %w", path, err)
	}
	switch {
	case info.IsDir():
		return ReadResult{}, fmt.Errorf("%s is a directory; list it with bash (ls, find) instead", path)
	case !info.Mode().IsRegular():
		// omp refuses these outright, and the reason is this harness's reason
		// too: reads run in-process, so /dev/stdin or a FIFO would block and
		// /dev/zero would never finish, on a thread no timeout or abort can
		// cancel. bash gets to try because bash has a deadline and a job row.
		return ReadResult{}, fmt.Errorf("%s is %s, not a regular file; read it with bash, which can be interrupted", path, describeMode(info.Mode()))
	}

	res := ReadResult{Mode: Bytes, TotalBytes: info.Size(), From: -1, To: -2}
	if !req.ByteMode {
		res.Mode = Lines
	}

	// The binary check guards line mode only, because line mode is the text
	// access: it splits on \n, counts lines and calls the result prose, and a
	// JPEG has none of those. A byte range makes no claim about the content at
	// all, so refusing one would be refusing to read bytes - which is the one
	// thing a model might legitimately want from a binary file, and the only
	// route this harness has to the middle of a huge one. Whether the bytes
	// decode is reported, not decided here (see NotUTF8).
	if info.Size() > 0 && !req.ByteMode {
		sample := make([]byte, min(info.Size(), int64(binarySniffBytes)))
		if _, err := readAt(path, sample, 0); err != nil {
			return ReadResult{}, fmt.Errorf("read %s: %w", path, err)
		}
		if why := binaryReason(sample); why != "" {
			return ReadResult{}, fmt.Errorf("%s looks like binary (%s); read it with bash if you need it (od -c, strings, base64), or with byte_offset/byte_count if you need the bytes themselves", path, why)
		}
	}

	f, err := os.Open(path)
	if err != nil {
		return ReadResult{}, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()

	if req.ByteMode {
		return readFileBytes(f, req, res)
	}
	return readFileLines(f, req, res)
}

// readFileBytes serves a byte range, and it returns exactly the bytes asked for.
//
// There is deliberately no UTF-8 handling here. An earlier version copied zero's
// endpoint repair - advance past continuation bytes, trim a partial rune, refuse
// the window if it still will not decode (read_file.go:233-244) - and that is
// correct for zero and wrong here, because it makes the one mode that addresses
// raw bytes refuse the files where raw bytes are the point. UTF-16 and every
// legacy 8-bit codepage are "text" to a model and invalid UTF-8 to utf8.Valid,
// so a validity check would turn a Latin-1 changelog into an error and a
// Shift-JIS source file into an error, while doing nothing at all for the
// UTF-16 case the offset was probably chosen to reach. A byte range that moves
// your endpoints is also a byte range you cannot page with: the marker's
// byte_offset would not be the offset you asked for.
//
// What was actually being defended - the lossy trip through the JSON transport -
// is real, so it is reported rather than prevented: see NotUTF8.
func readFileBytes(f *os.File, req ReadRequest, res ReadResult) (ReadResult, error) {
	from, count := req.bytes()
	res.From, res.To = from, from-1
	if from >= int(res.TotalBytes) {
		return res, nil
	}
	buf := make([]byte, min(int64(count), res.TotalBytes-int64(from)))
	n, err := f.ReadAt(buf, int64(from))
	if err != nil && !errors.Is(err, io.EOF) {
		return ReadResult{}, fmt.Errorf("read %s: %w", f.Name(), err)
	}
	res.To = res.From + n - 1
	res.Text = string(buf[:n])
	res.NotUTF8 = n > 0 && !utf8.Valid(buf[:n])
	res.HasMore = int64(res.To)+1 < res.TotalBytes
	return res, nil
}

// readFileLines serves a line range in either direction. Both ends of the file are
// reachable without holding it: a head window stops when it is full, and a tail
// window walks backward from EOF until it has enough newlines.
func readFileLines(f *os.File, req ReadRequest, res ReadResult) (ReadResult, error) {
	from, count := req.lines()
	// One pass finds where the window starts AND how long the file is, and holds
	// neither. An earlier cut walked the file with bufio.Reader.ReadString, which
	// materialises every line it steps over: a 2 GB file with one huge line would
	// then be allocated in full to answer a 40 KB window, on a machine that is
	// also holding a model.
	scan, err := scanLines(f, res.TotalBytes, from, count, req.Tail)
	if err != nil {
		return ReadResult{}, fmt.Errorf("scan %s: %w", f.Name(), err)
	}
	res.TotalLines = scan.total
	res.KeepBytes = req.keepBytes()
	res.From = scan.startLine
	res.To = scan.startLine - 1
	if scan.total == 0 || from > scan.total {
		return res, nil
	}

	// The body is capped at the request's keep bound, so at most that many bytes
	// are read from the window's start. That is also what keeps a single enormous
	// line affordable: it is never held, only its prefix is.
	buf := make([]byte, min(int64(req.keepBytes()), res.TotalBytes-scan.startOffset))
	n, err := f.ReadAt(buf, scan.startOffset)
	if err != nil && !errors.Is(err, io.EOF) {
		return ReadResult{}, fmt.Errorf("read %s: %w", f.Name(), err)
	}
	data := buf[:n]

	// `more` is the distinction that matters: bytes exist past `data` that
	// belong to the file. Without it a line longer than the window reads as the
	// file's final line, and a 40 KB answer about a 2 GB line claims to be
	// complete.
	more := scan.startOffset+int64(len(data)) < res.TotalBytes
	wantLines := min(count, scan.total-scan.startLine+1)
	kept, lines, cut := 0, 0, false
	for lines < wantLines {
		nl := bytes.IndexByte(data[kept:], '\n')
		if nl < 0 {
			if more {
				// The window's byte bound fell inside a line. Keep the
				// rune-aligned prefix and stop with To on the last line that
				// WAS returned whole - the header must never claim a line the
				// body does not contain.
				kept, cut = len(trimRuneTail(data)), true
				break
			}
			// A final line with no trailing newline is still a line.
			if kept < len(data) {
				kept = len(data)
				lines++
			}
			break
		}
		e := kept + nl + 1
		kept, lines = e, lines+1
	}
	res.To = scan.startLine + lines - 1
	res.Text = string(data[:kept])
	res.Cut = cut
	res.NotUTF8 = kept > 0 && !utf8.Valid(data[:kept])
	// HasMore is about the file - lines past the window that were never asked to
	// fit. A budget cut is a different fact and gets its own marker, because
	// "there is more" and "the line you asked for is too big" are different
	// instructions to the model.
	res.HasMore = res.To < scan.total
	return res, nil
}

// lineScan is everything one forward pass can tell you about a file without
// holding it.
type lineScan struct {
	// startLine is the first line of the window: the request's from, or the
	// clamped start of a tail.
	startLine int
	// startOffset is the byte where startLine begins.
	startOffset int64
	// total is the file's line count, exact.
	total int
}

// scanLines counts every line in [0, size) and locates the requested window, in
// one pass that keeps a ring of `count` offsets instead of the file.
//
// The ring is what makes tail affordable: the start of the last N lines cannot be
// known until the end is reached, and recording every line start would be
// O(lines) memory for a value the caller only wants the end of. A head window
// needs no ring at all - its offset is noted the moment the newline before it
// goes by.
func scanLines(f *os.File, size int64, from, count int, tail bool) (lineScan, error) {
	var sc lineScan
	if size == 0 {
		sc.startLine, sc.total = 1, 0
		return sc, nil
	}
	count = max(count, 1)
	// Only a tail read needs the ring: a head window's start is noted as its
	// newline goes by, so allocating and filling count+1 offsets for every
	// other read just charges a large `count` to a caller that never uses it.
	// ring[k] holds the byte offset of the line that follows newline k+1, for
	// the last `ringSize` newlines seen. It is count+1 and not count: a tail
	// window of N lines starts AFTER the newline N lines back, so the offset it
	// needs is one older than any line it contains - the entry that a
	// exactly-count ring evicts first.
	ringSize := 0
	var ring []int64
	if tail {
		ringSize = count + 1
		ring = make([]int64, ringSize)
	}
	var headOffset int64
	headFound := from <= 1

	seen := 0
	buf := make([]byte, readChunkBytes)
	for off := int64(0); off < size; {
		n, err := f.ReadAt(buf, off)
		for i, b := range buf[:n] {
			if b != '\n' {
				continue
			}
			seen++
			next := off + int64(i) + 1
			if tail {
				ring[(seen-1)%ringSize] = next
			}
			if !headFound && seen == from-1 {
				headOffset, headFound = next, true
			}
		}
		off += int64(n)
		if n < len(buf) || (err != nil && !errors.Is(err, io.EOF)) {
			if err != nil && !errors.Is(err, io.EOF) {
				return lineScan{}, err
			}
			break
		}
	}

	// A final line with no trailing newline is a line: omp counts one where its
	// own newline count is zero, and matching that is worth the extra byte -
	// "4 lines" and "5 lines" change what the model asks for next.
	total := seen
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, size-1); err != nil && !errors.Is(err, io.EOF) {
		return lineScan{}, err
	}
	if last[0] != '\n' {
		total++
	}
	sc.total = total

	switch {
	case tail:
		// The last `count` lines, which for a short file means all of them -
		// clamped, because asking for 100 lines of a 40-line file is not an
		// error and should not read like one.
		sc.startLine = max(total-count+1, 1)
		if sc.startLine > 1 {
			sc.startOffset = ring[(sc.startLine-2)%ringSize]
		} else {
			sc.startOffset = 0
		}
	case from <= 1:
		sc.startLine, sc.startOffset = 1, 0
	case headFound:
		sc.startLine, sc.startOffset = from, headOffset
	default:
		// from is past the end; the caller reports the total and the offset
		// never gets read.
		sc.startLine, sc.startOffset = from, size
	}
	return sc, nil
}

// readAt opens, reads and closes in one call, for the binary sample: the file is
// not yet open at the point it is used.
func readAt(path string, p []byte, off int64) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := f.ReadAt(p, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	return n, nil
}

// binaryReason says why a sample is not text, or "" when it is. The predicate is
// qwen-code's (fileUtils.ts:590-598), refinements included: a NUL is decisive, a
// byte-order mark forces text - a UTF-16 file is text the model may well want, even
// though mini will not decode it here - and a third of a sample being control bytes
// means the rest of it is not prose either.
func binaryReason(sample []byte) string {
	if len(sample) == 0 {
		return ""
	}
	if hasBOM(sample) {
		return ""
	}
	nonPrintable := 0
	for _, b := range sample {
		if b == 0 {
			return "NUL byte in the first " + strconv.Itoa(binarySniffBytes) + " bytes"
		}
		if b < 9 || (b > 13 && b < 32) {
			nonPrintable++
		}
	}
	if nonPrintable*10 > len(sample)*3 {
		return fmt.Sprintf("%d%% non-printable bytes in the first %d bytes", nonPrintable*100/len(sample), binarySniffBytes)
	}
	return ""
}

// hasBOM recognises the three byte-order marks. A BOM is not enough to decode the
// file here; it is enough to stop calling it binary.
func hasBOM(b []byte) bool {
	switch {
	case len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF:
		return true
	case len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE:
		return true
	case len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF:
		return true
	}
	return false
}

// trimRuneTail drops a trailing partial rune, so a body cut at the window bound
// never ends mid-character. DecodeLastRune reports (RuneError, 1) for exactly the
// bytes that cannot stand alone, and the loop is bounded by UTFMax because a
// genuinely invalid byte is not a truncation and must not eat the body.
func trimRuneTail(p []byte) []byte {
	for i := 0; i < utf8.UTFMax && len(p) > 0; i++ {
		r, size := utf8.DecodeLastRune(p)
		if r != utf8.RuneError || size > 1 {
			return p
		}
		p = p[:len(p)-1]
	}
	return p
}

// describeMode names a non-regular file the way the error message needs it.
func describeMode(m os.FileMode) string {
	switch {
	case m&os.ModeNamedPipe != 0:
		return "a named pipe"
	case m&os.ModeSocket != 0:
		return "a socket"
	case m&os.ModeDevice != 0:
		return "a device"
	case m&os.ModeCharDevice != 0:
		return "a character device"
	case m&os.ModeSymlink != 0:
		return "a symlink"
	}
	return "not a regular file"
}
