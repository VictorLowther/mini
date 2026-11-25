package model

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// The read path policy: which files the `read` tool may open.
//
// It is a different object from the command whitelist, and the difference is not
// cosmetic. ui/whitelist.go answers "is this command text one the human
// authorized", which needs regexes because a human writes commands; this answers
// "is this file one the human authorized", which wants the shape of a directory
// tree. Forcing paths through the command matcher is how you end up documenting
// that `dir/*` also matches `dir` and that `[` has to be escaped (crush), and
// mini's whole-command anchoring exists for a reason specific to shell text
// (docs/whitelist-gate-hardening.md).
//
// The model is zero's (docs/read-tool-survey.md §4.2): the workspace is readable,
// a deny entry removes a subtree, and an allow entry only ever re-includes
// something *inside* a deny - it never widens reads beyond the workspace. That
// asymmetry is the reason there is no way to configure "read everything" here by
// accident: the way to read anything is `agent.mode: yolo` plus bash, which is at
// least a decision someone typed.
//
// WHAT THIS IS NOT: a security boundary. The shell is not covered - mini has no
// OS sandbox, so `cat` reaches anything the process can reach - and a deny list
// that pretends otherwise is worse than none, because the human believes it. The
// limitation belongs in the config comment, in `mini help modes`, and in the
// refusal text (see Deny's message), and the day a seatbelt or landlock layer
// exists it should consume these same lists, which is where zero ends up
// (internal/sandbox/runner.go:809 compiles DenyRead into the OS profile).

// PathVerdict is one answer about one path.
type PathVerdict int

const (
	// PathAllow opens the file without asking.
	PathAllow PathVerdict = iota
	// PathAsk wants a human, and arrives only when the policy is configured to
	// ask rather than to refuse.
	PathAsk
	// PathDeny refuses, and does not ask.
	PathDeny
)

func (v PathVerdict) String() string {
	switch v {
	case PathDeny:
		return "deny"
	case PathAsk:
		return "ask"
	}
	return "allow"
}

// PathPolicy is the compiled form of the three read settings.
//
// Allow is mutable during a run, because the confirmation prompt can grant a path
// for the rest of the session; everything else is fixed at construction. The lock
// is not paranoia: tool calls in one batch run concurrently (runCallsConcurrently),
// so a grant answered on the human's goroutine is written while a read on an agent
// goroutine is being checked.
type PathPolicy struct {
	mu sync.RWMutex
	// Workspace is the directory reads are free in. Empty means "no base
	// permission", which is what a session with no working directory has.
	Workspace string
	// Allow and Deny are cleaned absolute path patterns. A pattern with no
	// metacharacter is a directory subtree: it covers the entry itself and
	// everything under it, because "read_deny: [~/.ssh]" meaning only the
	// literal directory would be a deny list nobody writes.
	Allow []string
	Deny  []string
	// Extra are roots that are allowed the way the workspace is - the skill
	// directories, principally. Reads of these never ask.
	Extra []string
	// OutsideWorkspace is what to do with a readable-looking path that is in
	// none of the above: "allow", "ask" (the default) or "deny".
	OutsideWorkspace string
}

// ErrDenied is the sentinel a refusal carries, so a caller can tell "the user
// said no to this path" from "the file is not there" without matching prose.
var ErrDenied = errors.New("not readable under the configured policy")

// NewPathPolicy compiles the raw config values. Every entry is expanded the same
// way: `~`, then absolute, then Clean. A pattern that cannot be expanded is an
// error rather than a silent no-match, because a deny entry that quietly matches
// nothing is the exact failure this type exists to avoid.
func NewPathPolicy(workspace string, allow, deny, extra []string, outside string) (*PathPolicy, error) {
	p := &PathPolicy{
		Workspace:        canonical(workspace, ""),
		OutsideWorkspace: outside,
	}
	switch outside {
	case "allow", "ask", "deny":
	default:
		return nil, fmt.Errorf("agent.read_outside_workspace must be allow, ask or deny, not %q", outside)
	}
	for _, spec := range []struct {
		in  []string
		out *[]string
	}{
		{allow, &p.Allow},
		{deny, &p.Deny},
		{extra, &p.Extra},
	} {
		for _, raw := range spec.in {
			v := canonical(raw, p.Workspace)
			if v == "" {
				return nil, fmt.Errorf("empty read policy path %q", raw)
			}
			*spec.out = append(*spec.out, v)
		}
	}
	return p, nil
}

// expandPath turns a configured value into a cleaned absolute path. A leading `~`
// is the user's home; a relative pattern is relative to the workspace, since
// `read_deny: [vendor]` plainly means this project's vendor directory.
func expandPath(raw, base string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			raw = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(raw, "~"), "/"))
		}
	}
	if !filepath.IsAbs(raw) {
		if base == "" {
			base, _ = os.Getwd()
		}
		raw = filepath.Join(base, raw)
	}
	return filepath.Clean(raw)
}

// canonical turns any path into the one the kernel will open: absolute, no `..`,
// and symlinks resolved as far as the filesystem allows - the final component may
// legitimately not exist yet, so its parent is resolved instead.
//
// Matching happens on this form on BOTH sides, and that is load-bearing rather
// than tidy. On macOS every /var/folders path is really /private/var/folders, so
// resolving only the target made a session's own workspace fail to cover its own
// files: every read looked "outside the workspace", every deny entry matched
// nothing, and the policy still reported itself as configured. qwen-code splits
// the two sides (deny canonically, grants lexically, rule-parser.ts:1937) to stop
// a checked-in symlink relocating an allowed root; that hazard is real but it is
// the smaller one here, because a pattern that matches nothing is the failure no
// one notices. A policy whose rules are entered as absolute paths after following
// the symlink is the same policy, and `mini help modes` should say so.
func canonical(path, base string) string {
	abs := expandPath(path, base)
	if abs == "" {
		// An empty configured entry must stay empty. Falling through would
		// resolve "" against the process cwd, which is some directory, and the
		// caller's "is this entry blank" check would never fire.
		return ""
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		if filepath.IsAbs(real) {
			return filepath.Clean(real)
		}
		return filepath.Clean(filepath.Join(filepath.Dir(abs), real))
	}
	// The final component may not exist yet; resolve the parent, which is the
	// only place a symlink could be hiding.
	dir := filepath.Dir(abs)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(real, filepath.Base(abs))
	}
	return abs
}

// Check reports whether path may be read, and why. The reason is part of the
// answer rather than a debug string: a refusal the model cannot interpret just
// gets retried, and one the human cannot interpret gets them turning the gate
// off instead of fixing the pattern.
func (p *PathPolicy) Check(path string) (PathVerdict, string) {
	if p == nil {
		return PathAllow, ""
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	target := canonical(path, p.Workspace)

	// Deny first, unconditionally. zero's grants.go:309 returns the moment a
	// covering deny matches, before any allow is considered, and that one-pass
	// rule is why there is no precedence table to get wrong here.
	for _, d := range p.Deny {
		if !covers(d, target) {
			continue
		}
		// The carve-out: an allow nested *inside* this deny re-includes it, and
		// nothing else does (types.go:180-183).
		reopened := false
		for _, a := range p.Allow {
			if covers(target, a) && covers(d, a) {
				reopened = true
				break
			}
		}
		if !reopened {
			if d == target {
				// The entry IS the file; naming it twice reads like two rules
				// were involved.
				return PathDeny, fmt.Sprintf("%s is on the read deny list", target)
			}
			return PathDeny, fmt.Sprintf("%s is on the read deny list (%s)", target, d)
		}
	}
	for _, a := range p.Allow {
		if covers(a, target) {
			return PathAllow, fmt.Sprintf("%s is on the read allow list (%s)", target, a)
		}
	}
	if p.inBase(target) {
		return PathAllow, ""
	}
	switch p.OutsideWorkspace {
	case "allow":
		return PathAllow, ""
	case "deny":
		return PathDeny, fmt.Sprintf("%s is outside the working directory %s, and reads outside it are refused", target, p.Workspace)
	}
	return PathAsk, fmt.Sprintf("%s is outside the working directory %s", target, p.Workspace)
}

func (p *PathPolicy) inBase(target string) bool {
	if p.Workspace != "" && covers(p.Workspace, target) {
		return true
	}
	for _, e := range p.Extra {
		if covers(e, target) {
			return true
		}
	}
	return false
}

// covers reports whether root contains or equals path. Segment-aware on purpose:
// a plain strings.HasPrefix would let /tmp/src deny /tmp/source, which is the
// oldest mistake in this genre.
//
// Metacharacters are supported in the last segment only (a trailing `/**` is
// accepted and ignored, since containment already means the subtree). Anything
// else is treated literally: mini has no doublestar dependency, and a path
// grammar invented from scratch is a second grammar to document and misremember.
func covers(root, path string) bool {
	root = strings.TrimSuffix(root, string(filepath.Separator))
	if r := strings.TrimSuffix(root, "/**"); r != root {
		root = r
	}
	if root == "" {
		return false
	}
	if path == root {
		return true
	}
	return strings.HasPrefix(path, root+string(filepath.Separator))
}

// Grant adds a directory or file to the allow list for the rest of this session and
// returns the canonical form that was recorded, so the caller can tell the human
// what they just agreed to rather than echoing their own words back.
//
// It is deliberately session-scoped. Making it stand across runs means writing a
// list into the settings table, and the settings layer stores one string per key
// while config.StringSlice reads a bare string as ONE element (config/get.go:131) -
// so a persisted grant needs an encoding decision of its own, not a json.Marshal
// slipped into the prompt handler. The refusal text therefore names the config key
// as the way to make it permanent.
func (p *PathPolicy) Grant(pattern string) string {
	if p == nil {
		return ""
	}
	v := canonical(pattern, p.Workspace)
	if v == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.Allow, v) {
		p.Allow = append(p.Allow, v)
	}
	return v
}
