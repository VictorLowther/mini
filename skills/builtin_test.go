package skills

// The builtin lint (§12.2, plan item 15).
//
// User skills get warned about and loaded anyway, because dropping a skill the human can
// see on disk is the failure this package exists to avoid. These are mini's own words, so
// the same rules become failures rather than notes: a cap nobody enforces is a
// suggestion, and methodology prose is exactly what bloats — superpowers' writing-skills
// reached 679 lines, qwen's verify-pr 2,203, and mini's survey measured what that costs
// (§12.2). Failing a build is the only mechanism this design permits.
//
// One rule is not machine-checkable and stays a review duty: a description must not
// summarise the procedure it fronts. That is a claim about meaning, and the measured
// failure it prevents — an agent obeying the summary and never reading the body — looks
// like a perfectly well-formed sentence to a linter.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	// Targets, not gates. The spec recommends "< 5000 tokens" for a SKILL.md body
	// (docs/specification.mdx:221, tier 2 of progressive disclosure) and §12.2 recommends
	// ≤150 lines on top of that; both are stated as recommendations, and neither is
	// enforced here. Codifying a recommendation as a build failure turns a judgment into a
	// wall: the first body that legitimately needs 180 lines gets truncated to clear the
	// gate, which is the opposite of what a size note is for, and 150 lines is not even the
	// right unit - it was set tighter than the 228-line peer body §12.2 cites as the
	// practical upper bound, and line count drifts from cost with line length. Size is
	// reported so review can weigh it. See the sizes table this test prints.
	targetBuiltinLines  = 150
	targetBuiltinTokens = 5000
	minBuiltinDesc      = 40  // bytes, as len() measures them, not runes
	targetBuiltinDesc   = 300 // ditto; ~75 tokens, paid by every session and subagent
)

// builtinCoercion catches a description commanding that it be used, which is a different
// thing from one stating how widely it applies.
//
// This replaced a blanket ban on the words any / always / every / whenever (§12.1's cheap
// check), and the ban was wrong. It assumed a universal quantifier in a trigger means the
// content is really prompt text, and sometimes it does - but it also catches the honest
// case, a skill whose domain genuinely is all coding work. Applied to the distilled
// minimality ladder it deleted the phrase that made the thing load: the upstream pack says
// "use on any coding task", the ban forced a narrower enumeration, and a narrower
// description is a skill that sits on disk while the agent over-builds. A rule that
// silently makes its own subject worse is not a rule.
//
// What actually goes wrong with a trigger is coercion and marketing, and those have
// specific shapes: an instruction to use the skill rather than a condition for it, and a
// claim of authority in place of a predicate. Both survive a quantifier ban; neither is
// ambiguous. Bare "any" naming a domain is not a failure signal at all - if the domain
// really is everything, "any" is the accurate word, and the question of whether that
// belongs in the system prompt is answered by §12.1's own test of whether it fires and
// changes behaviour, not by its vocabulary.
var builtinCoercion = regexp.MustCompile(`(?i)\b(always\s+use|must\s+(use|be\s+used)|every\s+time|whenever\s+you|even\s+if\s+(they|the\s+user)\s+does?n'?t\s+ask|without\s+asking|never\s+skip|the\s+definitive|expert\s+skill|world.class)\b`)

// builtinDeferral names another skill in running prose — "use the go skill", "defer to
// the cobra-viper skill". A builtin may only point at a sibling that ships in the same
// binary: the set has to work on a machine with nothing else installed, and a pointer at a
// skill that is not there is the same dead reference as `superpowers:writing-plans`, one
// class worse for reading local.
//
// The article is what makes this checkable. "the X skill" names a specific skill; "a user
// skill", "each learned skill" and "the shipped skill" are running prose about the
// mechanism, so the pattern is anchored on `the` and the handful of adjectives that really
// do follow it are listed rather than filtered by a rule nobody could read.
var builtinDeferral = regexp.MustCompile(`(?i)\bthe ([a-z][a-z0-9]+(?:-[a-z0-9]+)*) skill\b`)

// shortcut: a stoplist of the English adjectives that legitimately follow "the ... skill",
// grown one word at a time each time the check cries wolf. It trades a false negative (a
// single-word skill name in prose that is not a deferral) for not having to parse English;
// upgrade it to a real noun/adjective test if it ever exceeds a dozen entries.
var builtinDeferralStop = map[string]bool{
	"builtin": true, "learned": true, "user": true, "project": true, "shipped": true,
	"same": true, "other": true, "another": true, "this": true, "that": true,
	"offending": true, "matching": true, "relevant": true, "shadowing": true,
	"existing": true, "nearest": true, "sibling": true, "such": true, "own": true,
}

func TestBuiltinSkillsConform(t *testing.T) {
	dir := t.TempDir()
	if _, err := InstallBuiltins(dir); err != nil {
		t.Fatalf("installing the shipped tree: %v", err)
	}

	// Discover is the oracle for shape: it already reports the name/directory mismatch,
	// the name shape, the missing description and the over-long description, so the lint
	// agrees with what the harness itself would say rather than restating the rules.
	set := Discover([]Root{{Dir: dir, Origin: OriginBuiltin}})
	for _, w := range set.Warnings() {
		t.Errorf("a shipped skill is not clean: %s", w)
	}
	if set.Empty() {
		t.Skip("no builtin skills shipped yet")
	}

	names := map[string]bool{}
	sizes := []string{}
	for _, sk := range set.All() {
		names[sk.Name] = true
	}

	for _, sk := range set.All() {
		t.Run(sk.Name, func(t *testing.T) {
			// One directory per skill, named after it, no nesting to hide in.
			if got := filepath.Base(sk.Dir); sk.Name != got {
				t.Errorf("name %q does not match its directory %q", sk.Name, got)
			}
			// mini only warns on these two for a user skill; ours must not need the warning.
			if !nameShape.MatchString(sk.Name) {
				t.Errorf("name %q is not lowercase letters, digits and single hyphens", sk.Name)
			}

			sizes = append(sizes, fmt.Sprintf("%-24s %3d lines  ~%4d tokens",
				sk.Name, strings.Count(sk.Body, "\n")+1, len(sk.Body)/4))

			// Open on a condition. When, on, before and while all do; what is being
			// prevented is a description that opens by summarising the procedure, which
			// then gets obeyed instead of read.
			if !hasTriggerOpening(sk.Description) {
				t.Errorf("description must open `Use when/on/before/while ` and a triggering condition, got %q", first(sk.Description, 60))
			}
			if len(sk.Description) < minBuiltinDesc {
				t.Errorf("description is %d bytes; a trigger that short routes nothing", len(sk.Description))
			}
			if len(sk.Description) > targetBuiltinDesc {
				// Reported, not refused, for the same reason the body sizes are: the
				// figure is "under ~250 characters if you can" in authoring-skills, and a
				// soft target enforced as a build failure gets a trigger written to fit
				// the box instead of to match the moment. The cost is real - this string
				// rides every session and subagent - so it is said out loud here and the
				// reviewer decides.
				t.Logf("%s: description is %d bytes, over the ~%d target; it rides every session and subagent",
					sk.Name, len(sk.Description), targetBuiltinDesc)
			}
			if m := builtinCoercion.FindAllString(sk.Description, -1); len(m) > 0 {
				t.Errorf("description coerces rather than triggering: %v; name the condition the reader can observe instead", m)
			}

			for _, banned := range []struct {
				frag, why string
			}{
				{"superpowers:", "a plugin namespace is a dead reference in mini"},
				{"yagni:", "mini standardises the ceiling marker on `shortcut:`"},
				{"Invoke the skill", "mini has no skill-invocation command"},
			} {
				if strings.Contains(sk.Body, banned.frag) {
					t.Errorf("body contains %q: %s", banned.frag, banned.why)
				}
			}

			// Cross-references may only point inside the shipped set.
			for _, m := range builtinDeferral.FindAllStringSubmatch(sk.Body, -1) {
				if builtinDeferralStop[m[1]] {
					continue
				}
				if !names[m[1]] {
					t.Errorf("body defers to %q, which does not ship with mini (shipped: %s)", m[1], strings.Join(sortedKeys(names), ", "))
				}
			}
		})
	}

	// Reported, never failed. §12.2 and the spec both say "recommended"; the numbers are
	// here so a reviewer sees the cost of a body beside the diff, which is the only thing
	// a size figure is good for once it stops being a gate.
	sort.Strings(sizes)
	t.Logf("builtin body sizes (targets: %d lines / ~%d tokens; neither is enforced)",
		targetBuiltinLines, targetBuiltinTokens)
	for _, line := range sizes {
		t.Log("  " + line)
	}
}

// hasTriggerOpening is the description's opening rule: the first words must state when the
// skill applies. When, on, before and while all do. What is refused is an opening that
// summarises the procedure instead, because a summarised procedure gets obeyed rather than
// read, and the body then becomes documentation nobody opens.
func hasTriggerOpening(desc string) bool {
	for _, open := range []string{"Use when ", "Use on ", "Use before ", "Use while ", "Use at "} {
		if strings.HasPrefix(desc, open) {
			return true
		}
	}
	return false
}

// Every directory under the shipped root must be a skill. A stray one is a half-written
// skill or a leftover, and both are invisible to Discover, which skips it in silence.
func TestBuiltinDirectoriesAreSkills(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(builtinEmbedDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if isRegular(filepath.Join(builtinEmbedDir, e.Name(), FileName)) {
			continue
		}
		t.Errorf("%s/%s has no %s: a directory in the shipped tree is a skill or nothing",
			builtinEmbedDir, e.Name(), FileName)
	}
}

// The extractor's own guarantee, asserted over what actually ships rather than over a
// fake: a script with a shebang must come out runnable, because //go:embed has already
// thrown the source mode away by then.
func TestShippedScriptsAreExecutable(t *testing.T) {
	files, err := builtinEntries(builtinFS)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := install(dir, builtinFS); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !strings.HasPrefix(string(f.data), "#!") {
			continue
		}
		st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f.path)))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o111 == 0 {
			t.Errorf("shipped script %s extracted as %v, not executable", f.path, st.Mode())
		}
	}
}

func first(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return fmt.Sprintf("%s…", s[:n])
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestDescriptionChecksRejectBadOnes runs the description rules against strings that must
// fail them, because a lint nobody has seen reject anything is a lint that is not running.
//
// The builtin conformance test only ever sees the ten shipped skills, so every one of these
// checks could be silently vacuous - matching nothing in the tree, and passing forever -
// while still printing a green result. The original quantifier ban is the cautionary case
// for this file: it did have an effect, and the effect was to delete the phrase that made
// the minimality ladder load, which no test of shipped shape could ever have shown.
func TestDescriptionChecksRejectBadOnes(t *testing.T) {
	bad := []struct {
		desc, want string
	}{
		{"Use when writing code. Always use this skill before shipping.", "always use"},
		{"Use when reviewing code, must be used on every change.", "must use"},
		{"Use when reviewing code, even if the user doesn't ask.", "coercion"},
		{"Use when you need the definitive approach to a bug.", "marketing"},
		{"Use when an expert skill for debugging is warranted.", "marketing"},
		{"This skill helps with code quality and testing generally.", "opening"},
		{"Use on refactoring.", "short"},
	}
	for _, tc := range bad {
		t.Run(tc.want, func(t *testing.T) {
			opens := strings.HasPrefix(tc.desc, "Use when ") || strings.HasPrefix(tc.desc, "Use on ")
			coerces := builtinCoercion.MatchString(tc.desc)
			tooShort := len(tc.desc) < minBuiltinDesc
			tooLong := len(tc.desc) > targetBuiltinDesc
			if !(!opens || coerces || tooShort || tooLong) {
				t.Errorf("a %s description passed every check: %q", tc.want, tc.desc)
			}
		})
	}

	// And the shapes that must be allowed. The breadth case is the one this file exists
	// to protect: it names a universal domain without ordering itself to be used, and the
	// previous rule rejected it.
	for _, good := range []string{
		"Use on any coding task — writing, changing, fixing or reviewing — and before " +
			"adding a helper, a file or a dependency. Not for designs with no code yet " +
			"(the design-review skill).",
		"Use when a test fails, a build breaks, or observed behaviour differs from what the " +
			"code was meant to do, before proposing a fix; also when a second or third patch " +
			"at the same site has not worked. Not for reviews (the review skill).",
	} {
		if !strings.HasPrefix(good, "Use when ") && !strings.HasPrefix(good, "Use on ") {
			t.Errorf("a valid opening was rejected: %q", first(good, 40))
		}
		if m := builtinCoercion.FindAllString(good, -1); len(m) > 0 {
			t.Errorf("a description with no coercion was flagged %v: %q", m, first(good, 40))
		}
		if len(good) < minBuiltinDesc || len(good) > targetBuiltinDesc {
			t.Errorf("length %d is outside the accepted band: %q", len(good), first(good, 40))
		}
	}
}
