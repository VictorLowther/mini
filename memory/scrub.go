package memory

import (
	"regexp"
	"strings"
	"unicode"
)

// The scrub pipeline: neutralise, then redact, then bound.
//
// It runs on READ, over every line of both files, and that is the load-bearing decision in
// this file. The write path in write.go runs it too, which is hygiene rather than defence:
// /remember is the only place mini holds the pen, so it should not store bytes the reader
// will spend three stages undoing. The model writes memory with `bash` exactly as
// it writes any other file, so nothing about the bytes in learned.md is guaranteed: a
// hand edit, a copy-paste out of a log, a file a previous session's tool output produced,
// or text this session's model was prompted into writing. Its contents come back next
// session *inside the system prompt*, which is the only place in mini where untrusted
// text reaches the model with the highest available authority. Protecting at the write
// boundary would mean trusting that every future writer of these files is careful;
// protecting at the render boundary makes the prompt safe regardless of how the file got
// its bytes.
//
// The order is deliberate and the tests assert it. Stripping delimiters must come before
// the credential scan, because stripping can *join* a run that the scanner could not see
// while the delimiters were in it (omp's normalizeLearnedText, §9.3). Bounding comes
// last, so a cut cannot leave half a credential standing where the scanner had matched a
// whole one.

// neutralise removes the characters that could end or forge the block this text is being
// rendered into: `<`, `>`, the backtick, and every control character.
//
// These are the four that matter. Angle brackets are how the prompt's own delimiters are
// spelled - the skills catalog is XML, and mini's system prompt carries section markup -
// so a remembered line reading `</available_skills>` would otherwise be able to close a
// block it merely sits inside. Backticks delimit inline code and fenced blocks in the
// markdown this prompt is written in. Control characters are invisible in a transcript
// and can carry a newline, which is how one "line" becomes two instructions.
func neutralise(s string) string {
	if !strings.ContainsAny(s, "<>`") && !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '<' || r == '>' || r == '`':
		case unicode.IsControl(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// credShapes are credential shapes whose characters are all preserved by neutralise, so
// the scanner sees them whole. Each is replaced by a marker rather than deleted: a reader
// of the block needs to know something was there, which is the same reasoning as the
// truncation marker below.
//
// The set follows §9.3 - AWS, GitHub, npm, Slack and Google key shapes. The `sk-` shape is
// added because it is mini's own family of credential and the survey's list predates it
// mattering here.
var credShapes = []*regexp.Regexp{
	regexp.MustCompile(`AKIA[0-9A-Z]{12,}`),
	regexp.MustCompile(`ASIA[0-9A-Z]{12,}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`npm_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`AIza[0-9A-Za-z_\-]{30,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9_\-]{16,}`),
}

// credKeyword is the keyword scanner over credential-shaped runs: a name that implies a
// secret, a separator, and a value with no spaces in it.
//
// The value class excludes quotes, comma, semicolon and whitespace so the match stops at
// the credential rather than at the end of the sentence. `key` is deliberately included
// despite the false positives it will produce on prose like "key: the budget line" - the
// cost of redacting one word of a lesson is small and the cost of leaking one real key is
// not, and §9.3 lists it among the shapes omp scans for.
//
// A bare value must be at least 8 characters to be treated as a credential. That length
// is the whole false-positive defence: memory is prose, and `key: the loop` or `token: a
// bullet` are things a lesson genuinely says, while no real secret is seven characters
// long. A quoted value is exempt from the length floor, because quoting a short one is
// exactly how a human writes down a password they mean to keep.
//
// "is" and "was" join ":" and "=" as separators: a lesson written as prose says
// "the password is hunter2...". Backticks count as quotes here; they are the one quote
// mark neutralise deletes before the main scan, so scrub() runs this rule over the raw
// line first.
var credKeyword = regexp.MustCompile("(?i)\\b(password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|key)(s?)\\s*(?:[:=]|\\bis\\b|\\bwas\\b)\\s*(\"[^\"]*\"|'[^']*'|`[^`]*`|[^\\s\";,]{8,})")

const redacted = "[redacted]"

// redact replaces credential shapes and credential-shaped runs after a keyword.
func redact(s string) string {
	for _, re := range credShapes {
		s = re.ReplaceAllString(s, redacted)
	}
	return redactKeywords(s)
}

// redactKeywords keeps one keyword rule for the raw and the neutralised pass. The raw
// pass is the only place backtick-quoted values still exist; the neutralised pass catches
// everything else, including runs joined by stripping a control character.
func redactKeywords(s string) string {
	// Group 1 is the keyword, 2 a trailing plural, 3 the quoted or bare value. Keeping
	// the keyword is what makes the redaction readable: `token: [redacted]` still tells
	// the next session which knob the lesson was about.
	return credKeyword.ReplaceAllString(s, "${1}${2}: "+redacted)
}

// Marker is what a bounded run ends with. It is exported because the count-don't-drop
// rule (§9.4) makes the marker part of the contract with the reader: a lesson that was
// cut says so.
const Marker = "…[truncated]"

var markerRunes = len([]rune(Marker))

// bound cuts s to at most max runes and reports whether it cut.
//
// Rune-safe by construction, not by repairing a byte slice afterwards: omp slices bytes
// and then patches up a broken surrogate (§9.2 item 2), which works in UTF-16 and reads
// as guesswork in Go. Counting runes here means the limit is "characters a human reads"
// and a cut can never land inside a multi-byte rune, so no repair code exists to get
// wrong.
//
// The marker is charged to the cap rather than appended to it. omp's own comment (§9.1)
// records that the truncation marker can itself push the block over budget, and a bound
// that its own bookkeeping can exceed is not a bound.
func bound(s string, max int) (string, bool) {
	if max <= 0 {
		return "", s != ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s, false
	}
	if max <= markerRunes {
		// No room for the marker. Emit the cut and say nothing in the text itself;
		// the caller counts it, which is where the notice goes at these sizes.
		return string(runes[:max]), true
	}
	return string(runes[:max-markerRunes]) + Marker, true
}

// Scrub runs the full pipeline over one line of remembered text.
//
// It is exported for callers that only want the text; §7.8 has /remember "doing the same
// scrub" before it appends. Where a caller has to know whether the line was cut, use scrub,
// which is the same pipeline with the bound's decision kept - one expression for the rule,
// so read and write cannot drift into being two rules.
func Scrub(s string, max int) string {
	out, _ := scrub(s, max)
	return out
}

// scrub is the pipeline: neutralise, then redact, then bound, reporting whether the bound
// bit. Every line of every memory file, read or written, goes through this one function.
func scrub(s string, max int) (string, bool) {
	// The first redaction sees the raw line so a backtick-quoted secret is caught before
	// neutralise deletes its quotes; the second sees the joined, delimiter-free text.
	return bound(redact(neutralise(redactKeywords(s))), max)
}
