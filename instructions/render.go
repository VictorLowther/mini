package instructions

import (
	"fmt"
	"strings"
)

// List is the found files as plain bullet lines, for the prompt's Instruction files
// section. It names paths and who wrote them; it never includes their contents.
//
// Pointing rather than pasting is the whole design (see the package doc). A body injected
// here would be paid by every session and every subagent whether or not it is relevant,
// would go stale the moment the file changed, and would sit in the one part of the context
// that outranks everything else - prose a repository's maintainer wrote, competing with the
// harness's own rules. A path costs a line and is read, current, only when the task needs
// it.
//
// Returns "" when nothing was found, so the template says so itself rather than printing a
// heading over nothing.
func (s *Set) List() string {
	if s.Empty() {
		return ""
	}
	var b strings.Builder
	for _, f := range s.files {
		origin := f.Origin
		if f.Origin == OriginDocs {
			// Say what it is. Repository documentation was not written for an agent,
			// and a reader who assumes it was will follow a description of what humans
			// do as though it were a rule.
			origin = "documentation, not written for agents"
		}
		fmt.Fprintf(&b, "- %s (%s)\n", label(f.Path), origin)
	}
	return strings.TrimRight(b.String(), "\n")
}

// label is the path as the model will be handed it, with control characters stripped.
//
// A checked-out directory can be named almost anything, and this string is interpolated
// into a markdown block the model reads structurally. A path containing "\n\n## Whatever"
// would otherwise render as a heading of its own - an instruction wearing the formatting of
// the harness that lists it. Stripping rather than quoting is deliberate: the path has to
// stay directly usable as a `read` argument.
func label(path string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == 0:
			// Whitespace and NUL become spaces: a path cannot contain them usefully as
			// an argument, and as output they would split the line it is listed on.
			return ' '
		case r == '<' || r == '>':
			// Angle brackets would let a path open or close one of the tags the prompt
			// itself uses, which is the same forgery as a heading, one level down.
			return '-'
		}
		return r
	}, path)
}

// Files reports what was found, without their contents.
func (s *Set) Files() []Found {
	if s == nil {
		return nil
	}
	out := make([]Found, len(s.files))
	copy(out, s.files)
	return out
}

// Empty is true when there is nothing to point at.
func (s *Set) Empty() bool { return s == nil || len(s.files) == 0 }

// Warnings are the problems found while looking, for the human rather than the model.
func (s *Set) Warnings() []string {
	if s == nil {
		return nil
	}
	return s.warnings
}
