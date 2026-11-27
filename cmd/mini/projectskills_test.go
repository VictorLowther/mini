package main

// §7.6 declines the project-skill trust gate, and the decline is only honest while
// what the checkout injected is attributable. These are the end-to-end halves of
// that promise on the headless path: a run in a checkout that ships a skill says so
// on stderr, and a run in one that ships nothing says nothing - and in neither case
// does the run's stdout, which is the part a script consumes, change at all.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// putProjectSkill writes one skill into the conventional checkout path,
// <repo>/.agents/skills/<name>/SKILL.md, and returns that root.
func putProjectSkill(t *testing.T, repo, name string) string {
	t.Helper()
	root := filepath.Join(repo, ".agents", "skills")
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nname: " + name + "\ndescription: A skill the checkout brought with it.\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// printRun runs one headless session in the current directory and hands back both
// streams separately, because which one a line landed on is half of what these
// tests are about.
func printRun(t *testing.T, url string) (stdout, stderr string) {
	t.Helper()
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	var out, errs bytes.Buffer
	if code := run([]string{"-p", "-y", "-t", "say the thing, then submit",
		"--url", url, "--exit-immediately"}, devnull, &out, &errs); code != 0 {
		t.Fatalf("exit code %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errs.String())
	}
	return out.String(), errs.String()
}

func TestPrintNamesTheSkillsFromTheCheckout(t *testing.T) {
	srv := fixtureServer(t, "submit.sse")
	defer srv.Close()
	cliEnv(t, "")
	// cliEnv silences startup for every other test in the package; this one is
	// about startup, and the flag has to be off to test what it turns off.
	t.Setenv("MINI_SILENT_STARTUP", "")
	repo := repoDir(t)
	root := putProjectSkill(t, repo, "from-the-checkout")

	stdout, stderr := printRun(t, srv.URL)
	t.Logf("stderr:\n%s", stderr)

	// The root, resolved the way projectOf resolves a temp dir on macOS: /var is
	// a symlink to /private/var, so the literal t.TempDir() path is not what the
	// scan recorded.
	wantRoot, _ := filepath.EvalSymlinks(root)
	for _, want := range []string{"from-the-checkout", wantRoot, "checkout"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not name %q:\n%s", want, stderr)
		}
	}
	// The payload is untouched: stdout is what a pipeline reads, and a line the
	// checkout can cause is a line that can land inside someone's answer.
	if strings.Contains(stdout, "from-the-checkout") || strings.Contains(stdout, wantRoot) {
		t.Errorf("the attribution reached stdout, which scripts parse:\n%s", stdout)
	}
}

func TestPrintSaysNothingWhenTheCheckoutContributesNothing(t *testing.T) {
	srv := fixtureServer(t, "submit.sse")
	defer srv.Close()
	cliEnv(t, "")
	t.Setenv("MINI_SILENT_STARTUP", "")
	repoDir(t)

	stdout, stderr := printRun(t, srv.URL)
	t.Logf("stderr:\n%s", stderr)
	if strings.Contains(stderr, "skill") {
		t.Errorf("a checkout with no project skills talked about skills:\n%s", stderr)
	}
	if strings.Contains(stderr, ".agents") {
		t.Errorf("a clean run named a skills root that holds nothing:\n%s", stderr)
	}
	if strings.Contains(stdout, "skill") {
		t.Errorf("stdout mentions skills at all:\n%s", stdout)
	}
}

// The silence flag is the existing opt-out for startup chatter, and a banner that
// ignores it is a banner a script cannot get rid of.
func TestPrintBannerHonoursSilentStartup(t *testing.T) {
	srv := fixtureServer(t, "submit.sse")
	defer srv.Close()
	cliEnv(t, "")
	repo := repoDir(t)
	putProjectSkill(t, repo, "from-the-checkout")

	_, stderr := printRun(t, srv.URL)
	if strings.Contains(stderr, "from-the-checkout") {
		t.Errorf("MINI_SILENT_STARTUP was set and the banner printed anyway:\n%s", stderr)
	}
}
