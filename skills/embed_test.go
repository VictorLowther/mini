package skills

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

// The tests below drive install() with a fake embedded tree rather than the real one.
// The real tree is whatever the person reading this last committed, and an assertion
// about it would fail on someone else's skill rather than on a broken installer.

// ship builds an embedded tree from path -> content. Every file reports 0444, because
// that is what //go:embed really reports for a 0755 source: a fake carrying the source
// mode would test the fake instead of the installer, which is exactly how the executable
// bit got lost once.
func ship(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for p, c := range files {
		m[filepath.ToSlash(filepath.Join(builtinEmbedDir, p))] = &fstest.MapFile{
			Data: []byte(c), Mode: 0o444,
		}
	}
	return m
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func warnText(warns []string) string { return strings.Join(warns, "\n") }

const skillBody = "---\nname: %s\ndescription: use when testing\n---\n\nbody\n"

func TestInstallWritesTreeAndIsQuietWhenCurrent(t *testing.T) {
	root := t.TempDir()
	tree := ship(map[string]string{
		"go/SKILL.md":            strings.Replace(skillBody, "%s", "go", 1),
		"go/references/notes.md": "notes",
		"README.md":              "layout note",
	})

	warns, err := install(root, tree)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if len(warns) != 0 {
		t.Fatalf("first install warned: %s", warnText(warns))
	}
	for _, p := range []string{"go/SKILL.md", "go/references/notes.md", "README.md", MarkerName} {
		if !exists(filepath.Join(root, p)) {
			t.Errorf("missing %s after install", p)
		}
	}

	// A second run with nothing shipped changed must not touch anything, which is
	// observable: an empty directory placed inside a skill survives only if the
	// prune did not run, since the prune deletes the whole top-level entry.
	probe := filepath.Join(root, "go", "probe")
	if err := os.Mkdir(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	if warns, err := install(root, tree); err != nil || len(warns) != 0 {
		t.Fatalf("second install: warns=%v err=%v", warns, err)
	}
	if !exists(probe) {
		t.Error("an up-to-date install rewrote the tree instead of short-circuiting")
	}
}

func TestInstallPrunesOnlyWhatItWrote(t *testing.T) {
	root := t.TempDir()
	v1 := ship(map[string]string{"go/SKILL.md": "old go", "deploy/SKILL.md": "old deploy"})
	if _, err := install(root, v1); err != nil {
		t.Fatal(err)
	}
	// A skill someone dropped in themselves, and one added inside a builtin's own
	// directory. Only the first is not mini's; the second goes with the entry mini
	// wrote, which is what §7.11 buys to make a deleted builtin stay deleted.
	foreign := filepath.Join(root, "mine")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "SKILL.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "deploy", "extra.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// v2 drops deploy entirely.
	v2 := ship(map[string]string{"go/SKILL.md": "new go"})
	warns, err := install(root, v2)
	if err != nil {
		t.Fatalf("install v2: %v", err)
	}
	if exists(filepath.Join(root, "deploy")) {
		t.Error("a builtin removed from the shipped tree survived; the marker prune is not running")
	}
	if got := mustRead(t, filepath.Join(root, "go", "SKILL.md")); got != "new go" {
		t.Errorf("go/SKILL.md = %q, want the new content", got)
	}
	if got := mustRead(t, filepath.Join(root, "mine", "SKILL.md")); got != "mine" {
		t.Errorf("a hand-dropped skill was clobbered: %q", got)
	}
	if !strings.Contains(warnText(warns), "mine") {
		t.Errorf("no warning named the unrecognised entry: %q", warnText(warns))
	}
}

func TestInstallRefusesToClobberASquatter(t *testing.T) {
	root := t.TempDir()
	// go/ exists with content mini did not write, and there is no marker to say
	// otherwise. This is the case an unbounded sweep would destroy.
	if err := os.MkdirAll(filepath.Join(root, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go", "SKILL.md"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	warns, err := install(root, ship(map[string]string{"go/SKILL.md": "shipped", "other/SKILL.md": "other"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, filepath.Join(root, "go", "SKILL.md")); got != "mine" {
		t.Errorf("the squatter's file was overwritten: %q", got)
	}
	if !exists(filepath.Join(root, "other", "SKILL.md")) {
		t.Error("a squatted name must not stop the rest of the tree installing")
	}
	if !strings.Contains(warnText(warns), ".agents/skills") {
		t.Errorf("the warning does not point at the place an override belongs: %q", warnText(warns))
	}
	// And the marker must not claim go/SKILL.md was installed, or the next start
	// short-circuits past the conflict.
	if strings.Contains(mustRead(t, filepath.Join(root, MarkerName)), "go/SKILL.md") {
		t.Error("the marker recorded a file mini did not write")
	}
}

// Origin is derived from the path, so an edited builtin still labels itself builtin.
// The check is the only thing that makes that label honest, and it must fire on the
// path where nothing shipped has changed — the case codex serves silently.
func TestInstallWarnsOnDriftInsteadOfSilentlyRepairing(t *testing.T) {
	root := t.TempDir()
	tree := ship(map[string]string{"go/SKILL.md": "shipped"})
	if _, err := install(root, tree); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(root, "go", "SKILL.md")
	// Extraction leaves shipped content read-only, so editing it takes the same
	// deliberate step a real editor would take. That the files land read-only is
	// itself worth pinning: see the assertion below.
	if st, err := os.Stat(victim); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm()&0o222 != 0 {
		t.Errorf("shipped content extracted writable: %v", st.Mode())
	}
	if err := os.Chmod(victim, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("edited in place"), 0o644); err != nil {
		t.Fatal(err)
	}

	warns, err := install(root, tree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warnText(warns), "differs from the shipped version") {
		t.Fatalf("no drift warning: %q", warnText(warns))
	}
	if got := mustRead(t, victim); got != "edited in place" {
		t.Error("drift was repaired silently; the survey says warn, never overwrite")
	}

	// Same short-circuit path, file gone.
	if err := os.RemoveAll(filepath.Join(root, "go")); err != nil {
		t.Fatal(err)
	}
	if warns, _ := install(root, tree); !strings.Contains(warnText(warns), "missing") {
		t.Errorf("no warning for a deleted builtin: %q", warnText(warns))
	}
}

// A skill's scripts/ are meant to be run, and embed has already thrown the bit away by
// the time this package sees the file, so the shebang is the only thing left to go on.
func TestInstallMakesAShebangScriptExecutable(t *testing.T) {
	root := t.TempDir()
	tree := ship(map[string]string{
		"go/SKILL.md":         "prose",
		"go/scripts/check.sh": "#!/bin/sh\necho ok\n",
	})
	if _, err := install(root, tree); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "go", "scripts", "check.sh")
	if st, err := os.Stat(script); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm()&0o111 == 0 {
		t.Errorf("scripts/check.sh mode = %v, want the executable bit", st.Mode())
	}
	for _, p := range []string{"go/SKILL.md"} {
		if st, err := os.Stat(filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		} else if st.Mode().Perm()&0o111 != 0 {
			t.Errorf("%s mode = %v, want it not executable", p, st.Mode())
		}
	}
}

// modeFor's two fallbacks, which the FS-driven tests above cannot both reach: an
// embedded tree always reports 0444, so only a fake with no mode at all exercises the
// unreadable-file guard.
func TestModeFor(t *testing.T) {
	cases := []struct {
		name string
		data string
		from fs.FileMode
		want fs.FileMode
	}{
		{"embed reports 0444 for a script", "#!/bin/sh\nx", 0o444, 0o555},
		{"prose stays non-executable", "---\nname: go", 0o444, 0o444},
		{"no mode at all must still be readable", "x", 0, 0o644},
		{"a source exec bit is not lost", "#!/bin/sh\n", 0o700, 0o711},
	}
	for _, c := range cases {
		if got := modeFor([]byte(c.data), c.from); got != c.want {
			t.Errorf("%s: modeFor = %04o, want %04o", c.name, got, c.want)
		}
	}
}

func TestBuiltinRootMatchesTheScanRoot(t *testing.T) {
	roots := Roots("/w", "/w", "/state", "", nil)
	last := roots[len(roots)-1]
	if last.Origin != OriginBuiltin || last.Dir != BuiltinRoot("/state") {
		t.Errorf("builtin root = %q (%s), want %q", last.Dir, last.Origin, BuiltinRoot("/state"))
	}
}

// The real embedded tree must at least parse as the layout it claims: one directory per
// skill with a SKILL.md that discovers cleanly. Content lint (body length, description
// phrasing) is §12.2 and belongs to the skills themselves.
func TestShippedTreeDiscoversCleanly(t *testing.T) {
	root := t.TempDir()
	warns, err := InstallBuiltins(root)
	if err != nil {
		t.Fatalf("InstallBuiltins: %v", err)
	}
	for _, w := range warns {
		t.Errorf("installing the shipped tree warned: %s", w)
	}
	set := Discover([]Root{{Dir: root, Origin: OriginBuiltin}})
	if len(set.All()) == 0 {
		t.Skip("no builtin skills shipped yet; the tree is only a README")
	}
	for _, sk := range set.All() {
		if sk.Origin != OriginBuiltin {
			t.Errorf("%s: origin %q, want builtin", sk.Name, sk.Origin)
		}
		if sk.Name != filepath.Base(sk.Dir) {
			t.Errorf("%s: name does not match its directory %s", sk.Name, sk.Dir)
		}
	}
}

// TestConcurrentInstallsPublishOneCompleteTree: two processes starting against the same
// empty root must not leave the marker describing one tree over a directory holding both.
// Every marker path is compared with what is on disk, which catches a half-published tree
// even when both installers wrote every file before either wrote its marker.
func TestConcurrentInstallsPublishOneCompleteTree(t *testing.T) {
	for round := 0; round < 10; round++ {
		root := t.TempDir()
		a := ship(map[string]string{"one/SKILL.md": "a", "one/a.md": "a"})
		b := ship(map[string]string{"one/SKILL.md": "b", "one/b.md": "b"})
		var wg sync.WaitGroup
		for _, tree := range []fstest.MapFS{a, b} {
			wg.Add(1)
			go func(tree fstest.MapFS) {
				defer wg.Done()
				if _, err := install(root, tree); err != nil {
					t.Errorf("install: %v", err)
				}
			}(tree)
		}
		wg.Wait()

		declared := map[string]bool{}
		for _, line := range strings.Split(mustRead(t, filepath.Join(root, MarkerName)), "\n") {
			parts := strings.Fields(line)
			if len(parts) < 2 || parts[0] == builtinSalt {
				continue
			}
			declared[filepath.Base(parts[0])] = true
		}
		entries, err := os.ReadDir(filepath.Join(root, "one"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if !declared[e.Name()] {
				t.Errorf("round %d: %s is on disk but absent from the marker", round, e.Name())
			}
		}
		for name := range declared {
			if !exists(filepath.Join(root, "one", name)) {
				t.Errorf("round %d: marker declares missing %s", round, name)
			}
		}
	}
}
