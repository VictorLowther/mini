package skills

// Promotion: a learned skill moving from one project's root to the general one
// (§7.10's second paragraph, step 12 of §7.7).
//
// Per-project is the natural first home for a learned procedure, so most of them start
// there. The one that turns out to describe how this human works rather than how this
// repository works is stuck behind a path: invisible to every other checkout, and the
// agent cannot notice, because it only ever sees the roots of the session it is in. The
// move is a rename and nothing else - §10 found no harness with the step at all (omp's
// learn scope applies to memory and never to skills, qwen's agent writes are
// project-only), which is what makes it fifteen lines rather than a design discussion.
//
// The third step, private to shared, is deliberately not a command: copying a skill into
// `$PROJECT/.agents/skills` and committing it is a human action (§7.3.1 rules A/B), and a
// harness that could promote into a checkout would eventually do it unprompted.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Promotion is one completed move. The paths come back rather than nothing: a caller
// printing "promoted X" wants both ends of it, and the human who changes their mind needs
// the source path to mv it back.
type Promotion struct {
	// Name is the catalog name, which is what a human typed, and From/To are the
	// directories. They are reported separately because a frontmatter name is allowed to
	// differ from its directory - legal, warned about by parse, and the reason a
	// promotion has to say which directory it moved.
	Name string
	From string
	To   string

	// ShadowedBy is the skill that will still win this name after the move, and is nil
	// when nothing does. It exists because §7.10 Rule 1 is a property of roots and not of
	// the move: promoting a learned skill can never take a name a human root holds, so
	// the rename succeeds, the catalog does not change, and a caller that says only
	// "promoted" has described a thing the model will never see. Moving it is still worth
	// doing - the skill leaves its project's archive, its project's TTL and its project's
	// deletable subtree - but it is not what was probably asked for.
	ShadowedBy *Skill

	// Warning reports something that went wrong after the rename had already happened, so
	// that a nil error always means "the move worked". Empty normally.
	Warning string
}

// Notice is the one line for the human: what moved, where to, and the precedence
// consequence if there is one. It lives on the result rather than at each call site
// because the shadow case is the one a caller forgets to mention, and it is the case where
// "promoted" on its own is a sentence the human will disbelieve ten minutes later when
// their skill is still not in the list.
func (p Promotion) Notice() string {
	s := fmt.Sprintf("promoted %s: %s -> %s", p.Name, p.From, p.To)
	if p.ShadowedBy != nil {
		s += fmt.Sprintf("; it stays hidden behind %s (%s): a human root wins the name whatever root yours is in",
			p.ShadowedBy.Dir, p.ShadowedBy.Origin)
	}
	if p.Warning != "" {
		s += "; " + p.Warning
	}
	return s
}

// Promote renames this session's project-scoped learned skill name into the general
// learned root (§7.10). l is the pair the scan was built from: the source is named by
// Learned.ProjectRoot rather than inferred from where a directory happens to sit, so a
// skill found under some other learned root is refused instead of moved somewhere
// surprising - and a run with no project has no project-scoped root to promote from,
// which is said instead of quietly moving the general root onto itself.
//
// name is matched against both the directory and the frontmatter name of every skill in
// that root, because the human knows the one the model reads and the command has to name
// the one on disk. Two of them matching one name is refused rather than guessed at.
// Shadowed skills are looked up too, so this works on the learned copy a human can see
// listed as hidden; see the ShadowedBy field for what promoting one of those achieves.
//
// A nil error means the rename happened. It refuses, changing nothing, in four cases:
//
//   - The destination holds that directory already. Never overwrite: two SKILL.md files
//     cannot share a path, and the destination copy may be the newer one. This is the
//     argument embed.go makes for refusing to clobber a squatter in the builtin root, and
//     here it is the whole data-preservation story - a promote that overwrites is a
//     delete with an extra step.
//   - Another skill in the general root claims the same name from a different directory.
//     Inside one root Discover takes the first directory alphabetically, so the move would
//     silently change which file the model reads today. That is a precedence decision, and
//     precedence is not a side effect of a rename.
//   - The skill is not the agent's own. AgentAuthored's two tests are both needed here:
//     the root says whose directory it is, the marker says whose text it is, and §7.11's
//     lesson is that an agent's directory reads like the natural home for a hand-written
//     skill collection, so someone will put one there.
//   - The name is ambiguous, or is not in this session's learned root at all.
//
// The Set is not updated - it is a scan, not a watcher - so the caller rescans to show the
// result. Nothing in the skill's own file changes either: the marker claims authorship and
// not scope, so the promoted skill keeps the label it had.
func (s *Set) Promote(l Learned, name string) (*Promotion, error) {
	if l.StateDir == "" {
		return nil, errors.New("skills: promote: no state directory, so there is no general learned root to move it into")
	}
	src := l.ProjectRoot()
	if src == "" {
		return nil, fmt.Errorf("skills: promote %q: this session has no project, so it has no project-scoped learned root to promote from", name)
	}
	sk, err := s.learnedIn(l, name)
	if err != nil {
		return nil, err
	}
	if !sk.AgentAuthored() {
		// learnedIn only answers from this project's learned root, so Origin is settled
		// and AgentAuthored can only be failing on the file: a human is using the
		// directory mini writes into. The other half of the disagreement - the marker in a
		// human root - never reaches here, because the lookup reports which root the file
		// is actually in, which is the better sentence for it anyway.
		return nil, fmt.Errorf("skills: promote %q: %s does not claim %s, so mini will not move a file it did not write",
			name, sk.Dir, LearnedMarker)
	}

	dst := l.Root()
	to := filepath.Join(dst, filepath.Base(sk.Dir))
	if _, err := os.Lstat(to); err == nil {
		// Lstat, not the syscall's error. Measured on macOS, os.Rename refuses every
		// collision - EEXIST onto a directory whether empty or full, ENOTDIR onto a file
		// or a dangling symlink - and the source survives all of them, so nothing here
		// could be clobbered on this platform without the check; POSIX does allow rename
		// to *replace an empty directory*, which is the one case where the check is doing
		// real work rather than wording work. What it always buys is the sentence:
		// "moving ...: file exists" names no path and says nothing about whose copy is
		// which, and this is the refusal a human has to act on.
		return nil, fmt.Errorf("skills: promote %q: %s already exists. Nothing was overwritten - rename one of them, or remove the older one, and promote again", name, to)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("skills: promote %q: cannot check %s: %w", name, to, err)
	}
	if clash := s.namedIn(dst, sk.Name, sk); clash != nil {
		return nil, fmt.Errorf("skills: promote %q: %s already holds that name at %s, and inside one root the first directory alphabetically wins it, so this move would change which skill the model reads. Rename one of them first",
			name, dst, clash.Dir)
	}

	if err := os.MkdirAll(dst, 0o755); err != nil {
		return nil, fmt.Errorf("skills: promote %q: creating %s: %w", name, dst, err)
	}
	if err := os.Rename(sk.Dir, to); err != nil {
		return nil, fmt.Errorf("skills: promote %q: moving %s: %w", name, sk.Dir, err)
	}
	p := &Promotion{Name: sk.Name, From: sk.Dir, To: to}
	// The disuse clock starts again here, and it has to: the general root's TTL is
	// measured from the directory's mtime, so a skill learned 100 days ago and promoted
	// today would be archived by the very next sweep. That makes the promotion a no-op
	// with extra steps, and valuing it enough to promote it is the one signal §7.10's
	// formula otherwise has no way to express.
	//
	// Only the directory's times move. The file's own mtime still says when the prose was
	// written, which is a different claim and not this function's to make.
	if err := os.Chtimes(to, time.Time{}, time.Now()); err != nil {
		p.Warning = fmt.Sprintf("could not reset its age (%v), so the next sweep may archive it again", err)
	}
	p.ShadowedBy = s.humanOwnerOf(sk.Name)
	return p, nil
}

// Promotable returns the learned skills in this session's project root that Promote would
// accept, in catalog order. Listing and doing share the tests, because a menu offering
// what Promote then refuses is the same bug as the reverse and has no error channel to
// explain itself with.
//
// A taken destination, or a name the general root already holds, leaves the listing rather
// than appearing in it with a caveat: those need a rename first, which is a different
// conversation from one the menu can have by moving a directory.
func (s *Set) Promotable(l Learned) []*Skill {
	src := l.ProjectRoot()
	if s == nil || l.StateDir == "" || src == "" {
		return nil
	}
	dst := l.Root()
	var out []*Skill
	for _, sk := range s.learnedFrom(src) {
		if !sk.AgentAuthored() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dst, filepath.Base(sk.Dir))); err == nil {
			continue
		}
		if s.namedIn(dst, sk.Name, sk) != nil {
			continue
		}
		out = append(out, sk)
	}
	return out
}

// learnedIn returns the one skill in root matching name by directory or by frontmatter
// name, from the advertised list and the hidden one. An unadvertised match is in scope
// here precisely because a shadowed learned skill is the thing a human reaches for this
// command to fix - and Promotion.ShadowedBy is how the answer tells them it cannot.
func (s *Set) learnedIn(l Learned, name string) (*Skill, error) {
	root := l.ProjectRoot()
	var found []*Skill
	for _, sk := range s.learnedFrom(root) {
		if sk.Name == name || filepath.Base(sk.Dir) == name {
			found = append(found, sk)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		// "Not found" is the wrong answer when the name does exist somewhere else: the
		// human typed the name of a skill they can see in /skills, and the difference
		// between "already global", "that one is yours, human" and "there is no such
		// skill" is the whole of what they can do next.
		if other := s.anyNamed(name); other != nil {
			if other.Root == l.Root() {
				return nil, fmt.Errorf("skills: promote %q: it is already in the general learned root, at %s. Nothing was moved", name, other.Dir)
			}
			// The §7.10 disagreement: a file carrying mini-learned in a human root
			// behaves as a human's - never updated, never archived - and that is the
			// root's answer rather than the file's, so the message names the root.
			return nil, fmt.Errorf("skills: promote %q: that name belongs to %s (%s). Promote moves a skill out of %s, and mini does not move files in a human root. Nothing was moved",
				name, other.Dir, other.Origin, root)
		}
		return nil, fmt.Errorf("skills: promote %q: no learned skill of that name in %s. /skills lists what is there; nothing was moved", name, root)
	default:
		dirs := make([]string, len(found))
		for i, sk := range found {
			dirs[i] = sk.Dir
		}
		return nil, fmt.Errorf("skills: promote %q: %s holds more than one skill by that name (%v). Promote one by its directory name", name, root, dirs)
	}
}

// anyNamed returns whatever the scan found under name, advertised or hidden, in any root.
// It exists to be able to say where a name actually lives when it is not where the caller
// looked, which is the difference between an error a human can act on and a shrug.
func (s *Set) anyNamed(name string) *Skill {
	for _, sk := range append(append([]*Skill{}, s.All()...), s.Shadowed()...) {
		if sk.Name == name || filepath.Base(sk.Dir) == name {
			return sk
		}
	}
	return nil
}

// learnedFrom is every skill the scan found in root, advertised or shadowed. Both are
// needed because Discover hides the loser of a name, and the sweep and the promotion are
// both operations on files that are on disk.
func (s *Set) learnedFrom(root string) []*Skill {
	if s == nil {
		return nil
	}
	var out []*Skill
	for _, sk := range append(append([]*Skill{}, s.All()...), s.Shadowed()...) {
		if sk.Root == root {
			out = append(out, sk)
		}
	}
	return out
}

// namedIn returns the skill already in root claiming name, other than except. The scan
// answers it rather than a directory listing because the question is about frontmatter
// names, which the scan has already read.
//
// Both lists are consulted, not just the advertised one: inside one root the loser of a
// name is hidden rather than dropped, so a promotion that turns today's visible copy into
// tomorrow's hidden one is exactly the silent change this refuses.
func (s *Set) namedIn(root, name string, except *Skill) *Skill {
	for _, other := range s.learnedFrom(root) {
		if other != except && other.Name == name {
			return other
		}
	}
	return nil
}

// humanOwnerOf returns the advertised skill that Rule 1 keeps ahead of name, or nil when
// nothing does. It reads the scan rather than the filesystem because precedence is what
// the scan computed, and the caller's next act is a rescan anyway.
func (s *Set) humanOwnerOf(name string) *Skill {
	if s == nil {
		return nil
	}
	for _, other := range s.All() {
		if other.Name == name && other.Origin != OriginLearned {
			return other
		}
	}
	return nil
}
