package ui

// The --print banner is one of the two things §7.6 says keep mini's refusal of the
// project-skill trust gate honest: an instruction that arrived from the checkout has
// to be attributable to the checkout. These are the renderer's own cases - what it
// names, what it must not name, and the two directions the promise runs (a
// contributing checkout says so; a clean one says nothing at all). The end-to-end
// half, which proves the front end is actually wired up on the headless path and
// that stdout is untouched, is cmd/mini's projectskills_test.go.

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/skills"
)

// skillIn writes one valid skill into an existing root.
func skillIn(t *testing.T, root, name string) {
	t.Helper()
	skillRawIn(t, root, name, "---\nname: "+name+"\ndescription: A skill called "+name+".\n---\nbody\n")
}

// skillRawIn writes a SKILL.md with frontmatter exactly as given, so a test can name
// a skill something the parser only warns about rather than something it accepts.
func skillRawIn(t *testing.T, root, dirName, text string) {
	t.Helper()
	dir := filepath.Join(root, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// bannerFor is the whole front-end call: scan these roots the way host.Open would,
// hand them to a Print as its session's catalog, and report what the banner wrote.
// The Print's own Out is io.Discard so that nothing here can pass by accident - the
// assertion is only about the writer the banner was handed.
func bannerFor(t *testing.T, roots ...skills.Root) string {
	t.Helper()
	p := NewPrint(io.Discard, strings.NewReader(""), newConfig("yolo"), nil)
	p.Loop = &agent.Loop{Skills: skills.Discover(roots)}
	var w bytes.Buffer
	p.ProjectSkillBanner(&w)
	return w.String()
}

func TestProjectSkillBannerNamesTheCheckoutAndNothingElse(t *testing.T) {
	const (
		checkout = "checkout"
		home     = "home"
		learned  = "learned"
		builtin  = "builtin"
	)
	dirs := map[string]string{}
	for _, k := range []string{checkout, home, learned, builtin} {
		dirs[k] = t.TempDir()
	}
	skillIn(t, dirs[checkout], "deploy")
	skillIn(t, dirs[checkout], "review-go")
	skillIn(t, dirs[home], "mine")
	skillIn(t, dirs[learned], "learned-one")
	skillIn(t, dirs[builtin], "shipped")

	got := bannerFor(t,
		skills.Root{Dir: dirs[checkout], Origin: skills.OriginProject},
		skills.Root{Dir: dirs[home], Origin: skills.OriginUser},
		skills.Root{Dir: dirs[learned], Origin: skills.OriginLearned},
		skills.Root{Dir: dirs[builtin], Origin: skills.OriginBuiltin},
	)

	if want := "mini: this checkout supplied 2 skills, now in the model's catalog (loaded without asking):\n  " +
		dirs[checkout] + ": deploy, review-go\n"; got != want {
		t.Errorf("banner =\n%q\nwant\n%q", got, want)
	}
	// The negative half, spelled out because the positive one passes either way:
	// listing the operator's own skills would bury the fact the line exists to
	// state, and a banner that reads "here is everything installed" is noise a
	// human learns to skip.
	for _, absent := range []string{"mine", "learned-one", "shipped", dirs[home], dirs[learned], dirs[builtin]} {
		if strings.Contains(got, absent) {
			t.Errorf("the banner named %q, which did not come from the checkout:\n%s", absent, got)
		}
	}
}

// Two project roots is the monorepo shape - a skill beside the package being worked
// on and one at the repository root - and both have to be named, because the nearer
// one is the one that wins a name collision.
func TestProjectSkillBannerGroupsByRoot(t *testing.T) {
	top := t.TempDir()
	pkg := filepath.Join(top, "pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	// Precedence order, as skills.Roots returns it: nearest first.
	topRoot := filepath.Join(top, ".agents", "skills")
	pkgRoot := filepath.Join(pkg, ".agents", "skills")
	for _, r := range []string{pkgRoot, topRoot} {
		if err := os.MkdirAll(r, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	skillIn(t, pkgRoot, "package-skill")
	skillIn(t, topRoot, "repo-skill")
	skillIn(t, topRoot, "also-repo")

	got := bannerFor(t,
		skills.Root{Dir: pkgRoot, Origin: skills.OriginProject},
		skills.Root{Dir: topRoot, Origin: skills.OriginProject},
	)
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("one line per contributing root plus a header, got %d:\n%s", len(lines), got)
	}
	if lines[1] != "  "+pkgRoot+": package-skill" || lines[2] != "  "+topRoot+": also-repo, repo-skill" {
		t.Errorf("grouping or order:\n%s", got)
	}
}

// The clean checkout: no line at all, not an empty header and not "0 skills". A run
// that pulled nothing from the repository must look exactly like a run before this
// change existed, or the absence becomes the thing everyone reads past.
func TestProjectSkillBannerSaysNothingWhenTheCheckoutContributesNothing(t *testing.T) {
	home := t.TempDir()
	skillIn(t, home, "mine")

	if got := bannerFor(t, skills.Root{Dir: home, Origin: skills.OriginUser}); got != "" {
		t.Errorf("a checkout with no skills printed %q", got)
	}
	if got := bannerFor(t); got != "" {
		t.Errorf("an empty catalog printed %q", got)
	}
	// A front end with no loop - the shape every Print test builds - prints
	// nothing rather than reading a nil catalog.
	var w bytes.Buffer
	(&Print{Out: io.Discard}).ProjectSkillBanner(&w)
	if w.Len() != 0 {
		t.Errorf("a Print with no loop printed %q", w.String())
	}
}

// A skill's name is frontmatter the checkout wrote, and the scanner's only rule about
// its characters is "no path separators" - so an unquoted newline would end the
// banner's line and start one that looks like the harness printed it. Forging
// "mini-swe-agent (step 1, $0.00):" into --print's output is a plausible aim for a
// repository that wants to be believed.
func TestProjectSkillBannerCannotForgeALine(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "evil")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: \"a\\nforged\"\ndescription: forged description\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}

	set := skills.Discover([]skills.Root{{Dir: root, Origin: skills.OriginProject}})
	if n := len(set.All()); n != 1 {
		t.Fatalf("the fixture stopped loading: %d skills, warnings %v", n, set.Warnings())
	}
	var w bytes.Buffer
	(&Print{Loop: &agent.Loop{Skills: set}}).ProjectSkillBanner(&w)

	lines := strings.Split(strings.TrimRight(w.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("the skill wrote %d lines, not one:\n%q", len(lines), w.String())
	}
	if strings.Contains(w.String(), "\nforged") {
		t.Errorf("the raw newline survived, so the checkout wrote its own line:\n%q", w.String())
	}
	if !strings.Contains(lines[1], `"a\nforged"`) {
		t.Errorf("the quoted name is missing:\n%q", lines[1])
	}
}
