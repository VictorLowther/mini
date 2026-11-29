package skills

// Shipped skills: compiled in, extracted to real files, overwritten by the next build.
//
// A builtin is a fourth kind of content rather than a fourth place to put a skill
// (docs/skills-memory-survey.md §7.11), and the machinery here is copied from the peers
// that got it right: embed the source with //go:embed so it is versioned with the code,
// and extract it to the filesystem because mini's catalog hands the model a *path* and
// `sed -n` cannot page into a binary. crush and goose both give builtins a synthetic
// locator (`crush://skills/…`); neither works here, and the survey says not to copy that.
//
// Two properties make this more than a file copy:
//
//   - It is destructive state. The root is rewritten when the binary changes, which is
//     precisely why Roots() puts it last and why nothing a human owns may be lost to it.
//     So the sweep is bounded by the previous marker's manifest: an entry mini did not
//     write is left alone with a warning, even when its name collides with a shipped
//     skill. An unbounded remove_dir_all would destroy a hand-dropped skill at the next
//     upgrade with nothing to explain the loss.
//   - Origin comes from the path, so an edited builtin still announces itself as
//     `builtin` — a claim mini cannot support. codex's equivalent is self-healing by
//     destruction with no integrity check on load (§10.1); this package checks instead of
//     overwriting, because the check is diagnostic and fits the yolo posture (§7.6)
//     where a silent rewrite of someone's file does not.

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed all:builtin
var builtinFS embed.FS

// builtinEmbedDir is the package directory holding the shipped tree, and the path a
// builtin lint test walks. Unexported: the tree is this package's own business, and the
// installer plus the marker are the only things outside it that need naming.
const builtinEmbedDir = "builtin"

// MarkerName holds the manifest of the install: the salt, then one
// `path sha256 mode` line per shipped file. It doubles as the fingerprint (equality is the "nothing changed"
// test) and as the list of what mini may delete here. Dot-prefixed so scanRoot skips it
// and so it reads as harness state rather than as content.
const MarkerName = ".mini-builtin.marker"

// builtinSalt bounds the format. Bump it when the meaning of a marker changes so an old
// install is rewritten rather than misread.
const builtinSalt = "mini-builtin-v1"

// BuiltinRoot is where shipped skills are extracted. One definition, because Roots()
// scans this path and the installer writes it: two spellings of the join is how they
// would drift apart.
func BuiltinRoot(stateDir string) string { return filepath.Join(stateDir, "skills") }

// InstallBuiltins materialises the embedded tree under root and returns warnings worth
// showing a human. It never fails a start: every caller logs the warnings and carries on,
// because a preference layer must not be able to refuse a session.
func InstallBuiltins(root string) ([]string, error) { return install(root, builtinFS) }

// builtinFile is one shipped file. mode is what the FS reports, which for //go:embed is
// read-only for every file whatever the source said — see modeFor.
type builtinFile struct {
	path string // slash-separated, relative to root
	data []byte
	mode fs.FileMode
}

// modeFor decides the bits an extracted file gets.
//
// //go:embed reports a file as read-only whatever its source mode: a 0755 script in the
// repo arrives here as 0444, so a skill that says "run scripts/check.sh" would fail with
// permission denied after extraction. The shebang is what the kernel and every shell
// already use to decide this, so it decides it here too. The fs.FS mode is still the
// floor, because a fake or a future embed that does carry bits should not be overridden.
func modeFor(data []byte, from fs.FileMode) fs.FileMode {
	perm := from.Perm()
	if perm == 0 {
		perm = 0o644 // an FS that reports no mode must not produce an unreadable file
	}
	if bytes.HasPrefix(data, []byte("#!")) {
		perm |= 0o111
	}
	return fs.FileMode(perm)
}

// install is InstallBuiltins over an injected tree, so the prune/keep/verify branches can
// be tested without rebuilding the binary. The lock covers the whole install: a reader of
// the marker must never see one process's manifest over another's half-written files.
func install(root string, tree fs.FS) ([]string, error) {
	if root == "" {
		return nil, errors.New("skills: no directory to install builtin skills into")
	}
	var warns []string
	err := withRootLock(root, func() error {
		var err error
		warns, err = installUnlocked(root, tree)
		return err
	})
	return warns, err
}

func installUnlocked(root string, tree fs.FS) ([]string, error) {
	files, err := builtinEntries(tree)
	if err != nil {
		return nil, err
	}
	var warns []string

	prev, hadPrev := readMarker(root)
	want := manifestOf(files)
	if hadPrev && prev == want {
		// Nothing shipped has changed, so nothing is rewritten — but the files are
		// still checked, because that is exactly the case codex gets wrong: a marker
		// that matches says "current", not "untouched since".
		// shortcut: this runs at process start, so a builtin edited mid-session is
		// reported on the next start, not on the next Rescan. §7.11 asks for the check
		// at catalog build; upgrade it there if /skills ever has to be exact about
		// drift within a live session.
		return verify(root, files), nil
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		return warns, fmt.Errorf("creating builtin skill directory %s: %w", root, err)
	}

	// Prune only what a previous install recorded. With no marker there is nothing
	// mini can prove it wrote, so nothing is deleted here either.
	for _, name := range topLevels(prev) {
		if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
			return warns, fmt.Errorf("removing superseded builtin %s: %w", name, err)
		}
	}

	// Whatever is left was not written by this install, and is not ours to remove.
	skip := map[string]bool{}
	ship := map[string]bool{}
	for _, f := range files {
		ship[topLevel(f.path)] = true
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return warns, fmt.Errorf("reading builtin skill directory %s: %w", root, err)
	}
	for _, e := range entries {
		name := e.Name()
		if name == MarkerName || strings.HasPrefix(name, ".") {
			continue
		}
		if !ship[name] {
			warns = append(warns, fmt.Sprintf(
				"left %s in %s: it is not shipped with mini, and mini will not delete it", name, root))
			continue
		}
		skip[name] = true
		warns = append(warns, fmt.Sprintf(
			"builtin skill %s was not installed: %s holds a %s that mini did not write. "+
				"An override belongs in .agents/skills, which wins anyway; remove %s to let mini manage its own directory",
			name, filepath.Join(root, name), kindOf(e), filepath.Join(root, name)))
	}

	var installed []builtinFile
	for _, f := range files {
		if skip[topLevel(f.path)] {
			continue
		}
		p := filepath.Join(root, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return warns, fmt.Errorf("creating directory for builtin %s: %w", f.path, err)
		}
		if err := writeBuiltinFile(p, f.data, modeFor(f.data, f.mode)); err != nil {
			return warns, fmt.Errorf("writing builtin %s: %w", f.path, err)
		}
		installed = append(installed, f)
	}

	// The marker describes what is on disk, not what was shipped. Recording a file that
	// was skipped would claim an install that did not happen, and the next start would
	// short-circuit into verify and call the squatter current. It is published last, after
	// every file it names is complete, so a reader cannot take a half-install for current.
	if err := writeBuiltinFile(filepath.Join(root, MarkerName), []byte(manifestOf(installed)), 0o644); err != nil {
		return warns, fmt.Errorf("writing builtin skill marker: %w", err)
	}
	return warns, nil
}

// writeBuiltinFile writes a sibling and renames it into place. A reader of the catalog
// sees either the old file or the whole new one, never an empty file mid-write; the unique
// temp name also keeps two installers from writing the same bytes.
func writeBuiltinFile(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op once the rename succeeds
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// verify reports the drift between the shipped bytes and what is actually there. It
// warns and never repairs: the file may be someone's, and the origin label is already a
// claim the harness cannot keep.
func verify(root string, files []builtinFile) []string {
	var warns []string
	for _, f := range files {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.path)))
		switch {
		case err != nil:
			warns = append(warns, fmt.Sprintf("builtin skill %s is missing from %s", f.path, root))
		case hash(f.data) != hash(got):
			warns = append(warns, fmt.Sprintf("builtin skill %s differs from the shipped version", f.path))
		}
	}
	return warns
}

// builtinEntries walks the embedded tree and returns its files sorted by path, which is
// what makes a fingerprint stable across builds and platforms.
func builtinEntries(tree fs.FS) ([]builtinFile, error) {
	var out []builtinFile
	err := fs.WalkDir(tree, builtinEmbedDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(tree, p)
		if err != nil {
			return fmt.Errorf("reading embedded %s: %w", p, err)
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("statting embedded %s: %w", p, err)
		}
		out = append(out, builtinFile{
			path: strings.TrimPrefix(p, builtinEmbedDir+"/"),
			data: data,
			mode: info.Mode(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

// manifestOf is the fingerprint: the salt, then every file with its hash and its
// extracted mode.
//
// The mode belongs here, not just in the writer. A fingerprint over content alone is
// current for the wrong reason: change how this package *extracts* — a permission policy,
// a layout fix — and every install made by the old build still matches its marker and
// short-circuits, keeping the old result forever. Recording what the files are supposed to
// look like makes an installer change re-extract on its own, without anyone remembering to
// bump the salt.
func manifestOf(files []builtinFile) string {
	var b strings.Builder
	b.WriteString(builtinSalt)
	b.WriteByte('\n')
	for _, f := range files {
		fmt.Fprintf(&b, "%s %s %04o\n", f.path, hash(f.data), modeFor(f.data, f.mode).Perm())
	}
	return b.String()
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func readMarker(root string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(root, MarkerName))
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// topLevel is the path segment that names a skill, or the file itself when it sits at the
// root of the extracted tree.
func topLevel(p string) string {
	if i := strings.IndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return p
}

// topLevels parses a marker back into the entry names it recorded. Malformed lines are
// dropped rather than fatal: a marker is harness state, and losing it must cost a
// re-install, not a start.
func topLevels(marker string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(marker, "\n") {
		// Three fields per line, but only the path matters here; Cut takes the first
		// and leaves "hash mode" behind, which is enough to prove the line is real.
		path, rest, ok := strings.Cut(line, " ")
		if !ok || path == builtinSalt || path == "" || rest == "" {
			continue
		}
		if name := topLevel(filepath.ToSlash(path)); !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func kindOf(e fs.DirEntry) string {
	if e.IsDir() {
		return "directory"
	}
	return "file"
}
