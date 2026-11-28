package skills

// Aging by disuse: §7.10 Rule 3, step 10 of §7.7.
//
// A learned skill that nobody reads and nobody edits stops earning its line in the
// catalog, and the survey's answer is a rename rather than a state file: activity is
// max(dir mtime, last read in the ledger), and after agent.skills_learn_ttl the skill's
// directory moves to the skills-archived/ sibling of whichever learned root it came from.
// Nothing is ever deleted. An archived skill is one of mini's own past judgements about
// what was worth remembering, and only the human may reverse it - which is also why a
// same-named entry already in the archive is refused rather than merged: two directories
// of one name cannot both be mv'd back, so the second stays where it is and says so.
//
// Two parts of qwen's curator are absent on §7.10's instruction. The 30-day
// metadata-only `stale` state is skipped outright ("no behavioural effect at all", and
// 26% of that subsystem): an entry is advertised or it is archived, never
// advertised-but-flagged. And there is no skill-curator.json, no lock, no atomic write
// and no rollback, because the reason qwen needs them is that its harness has no record
// of tool invocations it can ask about. mini's does: session.(*Store).WalkToolCalls reads
// the command text of every call out of rows that already exist, so a state file would be
// a second record that can disagree with the first.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DefaultLearnTTL is §7.10's default for agent.skills_learn_ttl - qwen's number. The
// shipped value belongs in mini.yaml and the config ladder like every other knob; this is
// the fallback for a caller that reads the key and gets nothing, so that a missing
// config line means "age after 90 days" rather than "never age" or "age everything".
const DefaultLearnTTL = 90 * 24 * time.Hour

// Aging configures one disuse sweep. The zero value does nothing at all, which is the
// right failure for a preference layer: a TTL that arrived as zero would otherwise
// archive every learned skill on the machine on the first start after an upgrade, and
// "must never be able to wreck a session" outranks the convenience of a default here.
type Aging struct {
	// Learned names the two agent roots, from the same values Roots() was given: the
	// sweep needs to know which root is the project's, because that is the only one whose
	// ledger can be narrowed to a project.
	Learned
	// TTL is agent.skills_learn_ttl. Zero or negative disables the sweep, so a host that
	// wants the feature off passes 0 and a host that forgot the key gets nothing done.
	TTL time.Duration
	// LastUsed is the "was it read" half of the signal: the newest recorded use of
	// each skill directory, keyed by that directory as the scan spells it. It comes
	// from the store's own skill_usage table, which is why it can be a plain map - the
	// sweep needs no database, no callback and no walk, and nothing in this package
	// has to know that a session store exists.
	//
	// A nil map with a positive TTL is an error and not an mtime-only sweep. The
	// newest read of a learned skill is normally far later than its directory mtime, so
	// without evidence the sweep ages out the skills that get opened daily and keeps
	// the ones nobody touched.
	//
	// A directory simply absent from the map means something different than it did when
	// this was a trawl over tool_calls. There, absence could mean "collected by GC 15
	// days ago"; here the table has no retention policy and no foreign key to sessions,
	// so absence means it was never recorded as used. That distinction is the reason
	// this replaced the query: aging must not be bounded by another subsystem's
	// collection policy.
	LastUsed map[string]time.Time
	// Now is the instant age is measured against; zero means time.Now(). It is a field so
	// the TTL boundary can be tested at a fixed instant instead of by backdating files,
	// which is how embed_test.go pins its own dates.
	Now time.Time
}

// ArchivedSkill is one learned skill the sweep moved, and where it went. The destination
// is the field that matters: the only thing a human can do about an archived skill is
// move it back, and a notice that says "2 skills archived" without a path is a mystery
// with a count attached.
type ArchivedSkill struct {
	Name string // the catalog name it was advertised under
	From string // the directory it moved out of
	To   string // .../skills-archived/<directory>, which is still a skill directory
	// LastUse is the newest evidence of use the sweep found: a read, or a timestamp on
	// the skill's own files. It is the date a human checking whether the sweep was wrong
	// needs, which is not the same as the duration the notice prints.
	LastUse time.Time
}

// SweepResult is what one disuse sweep did.
type SweepResult struct {
	// TTL is the threshold the sweep used, so a report can be read after the fact.
	TTL time.Duration
	// Archived lists every skill that moved, in catalog order.
	Archived []ArchivedSkill
	// Refused names, as "skill: reason", every skill that was the agent's own, was past
	// due, and stayed where it was because of something the sweep could not get past: a
	// same-named entry already in the archive, or a rename or MkdirAll that failed. They
	// are counted rather than dropped (§7.10's surviving form of `count, don't drop`)
	// because the notice is the only place a human learns the sweep did not finish:
	// "2 archived" after moving 1 of 2 is a notice that lied.
	//
	// Two kinds of entry are deliberately absent. A hand-written skill in an agent root is
	// not the sweep's business, and the marker's purpose is to let mini manage its own
	// files, not to report on who wrote anyone else's. And an entry with no timestamp at
	// all - a directory that could not be stat'ed, which in practice means something moved
	// or deleted it after the scan - is reported as nothing, because "I could not find it"
	// is not a fact about anyone's skill and the human watching would learn only that mini
	// is confused. The next scan drops it from the catalog by itself.
	Refused []string
}

// Empty reports whether the sweep decided nothing, which is the overwhelmingly common
// case and the reason the notice is suppressed rather than printed as "0 skills".
func (r SweepResult) Empty() bool {
	return len(r.Archived) == 0 && len(r.Refused) == 0
}

// Notice is §7.10's one-line catalog notice, or "" when there is nothing to report.
//
// One line, because Rule 3 asked for one and because aging is the most routine thing the
// learned roots do: a banner that recites it every run teaches a human to ignore banners,
// which costs the warnings that matter. So a sweep that found nothing past due, and one
// that found only files it may not touch, are both silent by design.
func (r SweepResult) Notice() string {
	if r.Empty() {
		return ""
	}
	var b strings.Builder
	if n := len(r.Archived); n > 0 {
		word := "skill"
		if n != 1 {
			word = "skills"
		}
		fmt.Fprintf(&b, "aged %d learned %s with no read or edit in %s into %s (%s); nothing was deleted, and mv moves %s back",
			n, word, humanTTL(r.TTL), strings.Join(r.destinations(), " and "), strings.Join(r.named(n), ", "), pronoun(n))
	}
	for _, refused := range r.Refused {
		if b.Len() > 0 {
			b.WriteString("; ")
		} else {
			b.WriteString("learned skills left in place by the " + humanTTL(r.TTL) + " aging sweep: ")
		}
		b.WriteString("not archived: " + refused)
	}
	return b.String()
}

// noticeNames is how many of the moved skills the line names. A first sweep after an
// upgrade, or after a TTL that was configured but never read, finds every learned skill on
// the machine at once - and a notice that recites forty names is not one line in any sense
// that matters, when the count is already the first three words of the sentence and the
// report the caller can print in full has every path.
const noticeNames = 4

// named is the first noticeNames moved skills, with the remainder counted instead of
// listed.
func (r SweepResult) named(n int) []string {
	names := make([]string, 0, noticeNames+1)
	for i, a := range r.Archived {
		if i == noticeNames {
			return append(names, fmt.Sprintf("and %d more", n-noticeNames))
		}
		names = append(names, a.Name)
	}
	return names
}

// destinations is the distinct archive directories anything moved into, sorted. A sweep
// over both learned roots writes two of them, and a notice naming one of two sends a
// human to the wrong directory looking for the other.
func (r SweepResult) destinations() []string {
	seen := map[string]bool{}
	var out []string
	for _, a := range r.Archived {
		if d := filepath.Dir(a.To); !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

func pronoun(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// humanTTL writes a duration the way the config key and the survey write it: 90d, not
// 2160h0m0s. A line a human cannot read in one pass is a line that gets ignored, which is
// the same reason the notice is one line.
func humanTTL(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", int64(d/(24*time.Hour)))
	}
	return d.Round(time.Minute).String()
}

// SweepAged renames every learned skill that has been neither read nor edited for the TTL
// into the skills-archived/ sibling of the root it came from (§7.10 Rule 3), and returns
// what it moved. Nothing it moves is deleted, and it never deletes anything else either:
// the archive is created on the way to the first rename and not before, so a machine that
// has never aged anything out does not acquire an empty skills-archived/ that looks like a
// place things are being hidden.
//
// Three things narrow what it may touch, and each is load-bearing:
//
//   - The scan's own entries, advertised and shadowed, rather than a directory read. A
//     malformed SKILL.md is a warning a human has to see, not evidence of disuse. The
//     shadowed entries belong: a learned skill that lost its name to a human root is
//     advertised nowhere, so it can never accrue a read and its mtime is the only signal
//     it has - which is precisely the dead weight Rule 3 exists to clear out, and Rule 1's
//     "kept, marked and reported" is about a scan rather than a promise of immortality.
//   - AgentAuthored: the marker's second named use (§7.10). This renames directories with
//     nobody watching, and ~/.mini/skills-learned reads exactly like the natural home for
//     a hand-written skill collection, so someone will put one there - §7.11's lesson
//     about the builtin root, one root over. An unmarked file stays.
//   - Only entries older than the TTL by the filesystem's own clock are put in front of
//     the ledger at all, so the expensive half of the feature is not paid by a directory
//     with nothing old in it. Aging a skill the walk could only rescue would also be
//     backwards, which is why the gate costs nothing in correctness.
//
// The Set is a scan and is not updated: the caller rescans (or rediscovers) before handing
// the catalog to a session, which is how the notice and the menu stay in agreement with
// the disk. No SKILL.md is rewritten - the marker claims authorship, not scope, and an
// archived skill still says who wrote it.
func (s *Set) SweepAged(a Aging) (SweepResult, error) {
	res := SweepResult{TTL: a.TTL}
	if s == nil || a.TTL <= 0 {
		return res, nil
	}
	if a.LastUsed == nil {
		// Not "age on mtime alone": that is the mtime-only curator §7.10 cites qwen for
		// having, and here it would archive the skills that are read daily while keeping
		// the ones nobody opened. Loud and inert beats silent and wrong.
		return res, errors.New("skills: the disuse sweep needs the recorded use of each learned skill; on a directory mtime alone it would archive the ones that get read every day")
	}
	now := a.Now
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := now.Add(-a.TTL)

	// A skill whose own files are newer than the cutoff cannot be aged by any amount of
	// ledger evidence, since activity is a max of the two. That makes the mtime test a
	// free gate in front of the walk, and it is what makes running this at every process
	// start affordable: session/callhistory.go measured ~0.3 s per 17,692 rows, and a
	// fresh learned root should not pay any of it.
	var cands []*Skill
	for _, sk := range append(append([]*Skill{}, s.All()...), s.Shadowed()...) {
		if !sk.AgentAuthored() {
			continue
		}
		// Never-age a skill that is hidden behind another name. It is advertised
		// nowhere, so it can never accrue a read, and mtime alone would condemn it:
		// the notice would claim "no read or edit in 90d" about a file that was never
		// given a way to be read. That is not disuse, it is unreachability, and
		// archiving it buries the one symptom that tells a human the name was taken.
		if sk.ShadowedBy != nil {
			continue
		}
		// A directory the sweep cannot timestamp is left alone and not reported: see
		// SweepResult.Refused. The scan saw it, so this is a race with something else
		// moving it, and a startup pass that failed over a vanished directory would be
		// able to refuse a session on nothing.
		mt, err := dirMtime(sk.Dir)
		if err != nil || !olderThan(mt, cutoff) {
			continue
		}
		cands = append(cands, sk)
	}
	if len(cands) == 0 {
		return res, nil
	}

	// One lookup per candidate, from the store's own usage table. This is the whole
	// cost of the evidence phase now, and it is the point of the table: the previous
	// design walked every recorded command once per learned root, measured at ~0.3s
	// over 17,692 rows, and paid it at every session open including each subagent.
	//
	// The report stays deterministic without a scope pass because it is built from
	// cands, which the scan yields in first-seen order; a map range would have made the
	// notice text depend on Go's hash seed, the mistake §7.7's Diff() comment calls out
	// for the change notice.
	reads := make(map[string]time.Time, len(cands))
	for _, sk := range cands {
		if at, ok := a.LastUsed[filepath.Clean(sk.Dir)]; ok && !at.IsZero() {
			reads[sk.Dir] = at
		}
	}

	for _, sk := range cands {
		at := lastActivity(sk, reads[sk.Dir])
		if !olderThan(at, cutoff) {
			continue // a read, or an edit, inside the window kept it alive
		}
		// An empty root would join the archive name onto "", and a relative rename is
		// one that lands in whatever the process's cwd happens to be. Discover cannot
		// produce an entry with no root, so this is the guard against a hand-built Set
		// rather than a live case - which is exactly the kind of thing worth refusing
		// loudly on a path that moves directories.
		arch := ArchivedRoot(sk.Root)
		if arch == "" {
			res.Refused = append(res.Refused, fmt.Sprintf("%s: %s has no archive sibling", sk.Name, sk.Root))
			continue
		}
		to := filepath.Join(arch, filepath.Base(sk.Dir))
		if _, err := os.Lstat(to); err == nil {
			// The realistic case is the agent re-learning a name it had already
			// archived, which is a fact a human needs to see rather than a reason to
			// merge two directories under one name. The syscall is not the guard here:
			// measured, os.Rename onto an empty directory succeeds and replaces it, so
			// without this check an empty archive entry would vanish and the notice
			// would say nothing. Naming the destination also makes the line actionable
			// instead of a bare "file exists".
			res.Refused = append(res.Refused, fmt.Sprintf("%s: %s is already there", sk.Name, to))
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			res.Refused = append(res.Refused, fmt.Sprintf("%s: %v", sk.Name, err))
			continue
		}
		if err := os.MkdirAll(arch, 0o755); err != nil {
			res.Refused = append(res.Refused, fmt.Sprintf("%s: %v", sk.Name, err))
			continue
		}
		// A rename within one directory is the whole operation: atomic on every platform
		// mini runs on, and it cannot half-move a skill's references/ or scripts/ the way
		// a copy-and-delete can. Anything that fails here leaves the skill advertised,
		// which is the state it started in.
		if err := os.Rename(sk.Dir, to); err != nil {
			res.Refused = append(res.Refused, fmt.Sprintf("%s: %v", sk.Name, err))
			continue
		}
		res.Archived = append(res.Archived, ArchivedSkill{Name: sk.Name, From: sk.Dir, To: to, LastUse: at})
	}
	return res, nil
}

// scope names the ledger to consult for a learned root: the project's own history for its
// project-scoped root, and every project's for the general one. The fallbacks all widen
// the evidence rather than narrowing it: with no project, or a root that is not the
// project's, the answer is "" = every project, which can only ever find more reads and so

// lastActivity is §7.10 Rule 3's age signal: max(dir mtime, last read in the ledger), plus
// one term the survey's formula does not have - the SKILL.md's own mtime.
//
// It is not decoration. Rule 4's authoring path is the agent updating an existing skill in
// place, which rewrites the file and leaves the directory's mtime exactly where it was:
// renaming nothing into a directory is not a change to the directory. On the survey's
// formula alone, the skill the agent has polished every week for a month is archived on
// the strength of the day it was created. The extra term can only ever raise the activity
// time, so it can only keep a skill advertised longer than §7.10 would - the safe
// direction for an operation whose undo is a manual mv.
//
// A zero dir means the entry could not be stat'ed at all, which is no evidence of
// anything; the caller has already dropped those, so it is not handled here.
func lastActivity(sk *Skill, lastRead time.Time) time.Time {
	at := lastRead
	if sk.Dir != "" {
		if st, err := os.Stat(sk.Dir); err == nil && st.ModTime().After(at) {
			at = st.ModTime()
		}
	}
	if st, err := os.Stat(sk.Path); err == nil && st.ModTime().After(at) {
		at = st.ModTime()
	}
	return at
}

// olderThan is "at least the TTL old", and it is one function because the sweep compares
// the age twice - once at the gate in front of the ledger and once at the decision after
// it - and the two have to agree about the boundary instant. An entry whose newest
// evidence is exactly the cutoff stays advertised: "after agent.skills_learn_ttl" means
// older than it. Two half-open intervals, one of which is open on the other side, is the
// kind of difference that only shows up as a skill that vanished a day early.
func olderThan(at, cutoff time.Time) bool {
	return at.Before(cutoff)
}

// dirMtime is the filesystem half of the age signal, and the cheap gate in front of the
// expensive one.
func dirMtime(dir string) (time.Time, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return time.Time{}, err
	}
	return st.ModTime(), nil
}
