package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// readAction builds the action a parsed `read` call turns into: the path is both
// the addressed argument and the ledger's command column, which is what every
// panel shows for a call.
func readAction(path string, args map[string]any) model.Action {
	if args == nil {
		args = map[string]any{"path": path}
	}
	return model.Action{Tool: model.ToolRead, Command: path, Args: args}
}

// countFiles is the requirement made checkable: docs/read-tool-survey.md §2
// measured 11,306 result files holding 22 MB of apparent bytes, and §6.4 exists
// to stop a read from adding to that number.
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func TestReadWritesNoResultFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("first\nsecond\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction("f.txt", nil)),
		done("done"),
	}}
	l, rec := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	// The recorder hands out a directory; a read must not touch it.
	if _, err := run(t, l, "read f.txt then finish"); err != nil {
		t.Fatal(err)
	}
	if n := countFiles(t, rec.dir); n != 0 {
		t.Errorf("%d file(s) under the recorder's directory after one read, want 0: a read that fits the observation needs no result file", n)
	}
	obs := observations(l)
	if len(obs) != 1 {
		t.Fatalf("observations = %d, want 1: %v", len(obs), obs)
	}
	if !strings.Contains(obs[0], "read 1-2 / 2 lines") || !strings.Contains(obs[0], "first\nsecond") {
		t.Errorf("observation = %q, want the header and the file's own text", obs[0])
	}
	// The row still exists, with the size the loop measured rather than a
	// file's: the ledger is the record of the call whether or not a file was.
	if len(rec.comps) != 1 {
		t.Fatalf("completed calls = %d, want 1", len(rec.comps))
	}
	// The ledger's size column is the length of the view, not of the rendered
	// observation: the template adds its own framing around the text, and the
	// number stored is the one `sizeOf` would have measured on a file.
	want, err := model.ReadFile(filepath.Join(dir, "f.txt"), model.ReadRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if rec.comps[0].out.Bytes != int64(len(want.Observation())) {
		t.Errorf("recorded output_bytes = %d, want %d (the length of the view)",
			rec.comps[0].out.Bytes, len(want.Observation()))
	}
	if rec.comps[0].out.ViewOffset != 0 || rec.comps[0].out.ViewElided != 0 {
		t.Errorf("recorded view offset %d / elided %d, want 0/0: a read is never re-windowed from a tail",
			rec.comps[0].out.ViewOffset, rec.comps[0].out.ViewElided)
	}
}

// A read must NOT be re-windowed. The file path through phase 3 keeps the LAST
// MaxViewLines, which is right for `go test` and would hand back the bottom of a
// file with its header stripped and its first lines silently gone.
// A collapsed tool card says which file and which window without showing the
// body, so it needs those numbers without the text they describe. The loop records
// one extra key for it - see ui/blocks.go, which paints it - and this is the
// guard that the key is the card's and not the model's: extra is stripped before
// the request, and the observation template renders only the keys it names, so a
// read's card line must appear on the row and nowhere in the text the model read.
func TestReadRecordsItsCardLineForTheCard(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("first\nsecond\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction("f.txt", map[string]any{"path": "f.txt", "from": 1, "count": 1})),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	if _, err := run(t, l, "read f.txt then finish"); err != nil {
		t.Fatal(err)
	}
	got := readRowExtra(t, l)[model.ReadCardKey]
	// The path is the one that was typed rather than the resolved absolute one:
	// the card sits under a call the human watched say `read f.txt`.
	if want := "read f.txt, 1-1 / 2 lines"; got != want {
		t.Errorf("%s = %v, want %q", model.ReadCardKey, got, want)
	}
	if obs := observations(l); len(obs) != 1 || strings.Contains(obs[0], model.ReadCardKey) {
		t.Errorf("the card line reached the model: %q", obs)
	}

	// A read that failed records no card line. That absence is what tells the
	// front end to keep the card whole: a refusal or a missing file is not
	// contents worth hiding behind a summary.
	m2 := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction("nope.txt", nil)),
		done("done"),
	}}
	l2, _ := newRecorderLoop(t, m2, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	if _, err := run(t, l2, "read nope.txt then finish"); err != nil {
		t.Fatal(err)
	}
	if _, ok := readRowExtra(t, l2)[model.ReadCardKey]; ok {
		t.Error("a failed read recorded a card line, and its card will be collapsed")
	}
}

// readRowExtra is the extra map of the run's first tool result.
func readRowExtra(t *testing.T, l *Loop) map[string]any {
	t.Helper()
	for _, msg := range l.messages {
		if model.IsToolResult(msg) {
			e, _ := msg["extra"].(map[string]any)
			return e
		}
	}
	t.Fatal("the run recorded no tool result")
	return nil
}

func TestReadKeepsTheHeadNotTheTail(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 400; i++ {
		// Long enough that a tail window would drop the first lines outright.
		fmt.Fprintf(&b, "line %03d %s\n", i, strings.Repeat("x", 300))
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "long.txt"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction("long.txt", nil)),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	if _, err := run(t, l, "read it"); err != nil {
		t.Fatal(err)
	}
	obs := observations(l)[0]
	if !strings.Contains(obs, "line 001 ") {
		t.Errorf("a read returned the tail of the file, not the head:\n%.200s", obs)
	}
	if strings.Contains(obs, "line 400 ") {
		t.Error("a default read returned the end of a 400-line file")
	}
}

func TestReadRelativePathResolvesToTheEnvironmentsDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nested.txt"), []byte("hello from nested\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction("nested.txt", nil)),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	if _, err := run(t, l, "read nested.txt"); err != nil {
		t.Fatal(err)
	}
	obs := observations(l)[0]
	if !strings.Contains(obs, "hello from nested") {
		t.Errorf("observation = %q, want the file found relative to the session's directory", obs)
	}
	// The observation names no path at all - the model just named one, and the
	// header is the metadata. What must name a path is a FAILURE: "no file at X"
	// with the resolved X, so a wrong guess about the working directory is
	// diagnosable from the one line the model sees next.
	if strings.Contains(obs, dir) {
		t.Errorf("a successful read repeats the absolute path back: %q", obs)
	}
}

// The gate and the tool must be looking at the same file. A prompt about
// `main.go` that approves a different path than the one opened is not a prompt.
func TestReadPolicyDenyRefuses(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token.txt"), []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err := model.NewPathPolicy(dir, nil, []string{"token.txt"}, nil, "ask")
	if err != nil {
		t.Fatal(err)
	}
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction("token.txt", nil)),
		done("done"),
	}}
	l, rec := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	l.Paths = policy
	if _, err := run(t, l, "read the token"); err != nil {
		t.Fatal(err)
	}
	obs := observations(l)[0]
	if !strings.Contains(obs, "deny list") {
		t.Errorf("observation = %q, want the policy refusal with its reason", obs)
	}
	if !strings.Contains(obs, "do not try to reach the same file through bash") {
		t.Error("a denial that does not name the bypass invites the bypass")
	}
	if strings.Contains(obs, "secret") {
		t.Errorf("a denied read still returned the content: %q", obs)
	}
	if n := countFiles(t, rec.dir); n != 0 {
		t.Errorf("%d file(s) after a refused read, want 0", n)
	}
}

// Ask is the gate's business, not the tool's: by the time a call has been
// dispatched the human has already been asked, and a session with nobody to ask
// (print mode, yolo) must not have its reads refused by a verdict that means
// "check with a human".
func TestReadPolicyAskIsNotEnforcedByTheTool(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "elsewhere.txt")
	if err := os.WriteFile(outside, []byte("outside content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy, err := model.NewPathPolicy(dir, nil, nil, nil, "ask")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := policy.Check(outside); v != model.PathAsk {
		t.Fatalf("policy verdict = %v, want ask (the premise of this test)", v)
	}
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction(outside, nil)),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	l.Paths = policy
	if _, err := run(t, l, "read outside"); err != nil {
		t.Fatal(err)
	}
	if obs := observations(l)[0]; !strings.Contains(obs, "outside content") {
		t.Errorf("observation = %q, want the read to proceed: the gate asks, the tool only denies", obs)
	}
}

func TestReadFailureIsAnObservationNotACrash(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction("nope.txt", nil)),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: t.TempDir(), Timeout: 5 * time.Second})
	if _, err := run(t, l, "read a missing file"); err != nil {
		t.Fatal(err)
	}
	obs := observations(l)[0]
	if !strings.Contains(obs, "no file at") {
		t.Errorf("observation = %q, want the reason the model needs to pick another path", obs)
	}
	if strings.Contains(obs, "secret") || strings.Contains(obs, "\n\n\n") {
		t.Errorf("unexpected observation shape: %q", obs)
	}
}

// Both kinds of range at once is refused rather than resolved by a preference,
// which is the difference between answering a question and guessing one
// (zero prefers lines silently, read_file.go:91).
func TestReadRejectsContradictoryRanges(t *testing.T) {
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction("f.txt", map[string]any{
			"path": "f.txt", "from": 3, "byte_offset": 10,
		})),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: t.TempDir(), Timeout: 5 * time.Second})
	if _, err := run(t, l, "read both ways"); err != nil {
		t.Fatal(err)
	}
	if obs := observations(l)[0]; !strings.Contains(obs, "not both") {
		t.Errorf("observation = %q, want the contradiction named", obs)
	}
}

// The loop-breaker. oh-my-pi measured 29 bare re-reads of one file at ~645k tokens
// and fixed it by naming the repetition (read.ts:1023-1028); the hint is worth its
// line only if it fires on a genuine repeat and NOT on a file that changed, so both
// directions are asserted here.
func TestRepeatReadHintBreaksTheLoop(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("stable\ncontent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ := newRecorderLoop(t, &model.Deterministic{}, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	a := readAction("f.txt", nil)

	for i := 1; i <= 2; i++ {
		res := l.readObservation(a)
		if strings.Contains(res.View, "times") {
			t.Fatalf("hint appeared on read %d, want it held until the third", i)
		}
	}
	third := l.readObservation(a)
	if !strings.Contains(third.View, "3 times") || !strings.Contains(third.View, "will not change it") {
		t.Errorf("third identical read has no loop hint:\n%s", third.View)
	}
	if !strings.Contains(third.View, "from=") {
		t.Error("the hint must name the knob that gets something new, not just forbid the repeat")
	}

	// A write in between means the next read is genuinely new information, and a
	// hint claiming otherwise would talk the model out of reading a file it needs.
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("stable\nchanged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := l.readObservation(a)
	if strings.Contains(fresh.View, "will not change it") {
		t.Errorf("a changed file was called a repeat:\n%s", fresh.View)
	}
	if !strings.Contains(fresh.View, "changed") {
		t.Errorf("fresh content missing from the result:\n%s", fresh.View)
	}
}

// A failure repeated is not an identical output: counting errors would tell a model
// that a path it has never opened will not change.
func TestRepeatReadIgnoresFailures(t *testing.T) {
	l, _ := newRecorderLoop(t, &model.Deterministic{}, &env.Local{CWD: t.TempDir(), Timeout: 5 * time.Second})
	a := readAction("nope.txt", nil)
	for i := 1; i <= 4; i++ {
		res := l.readObservation(a)
		if res.ReturnCode != -1 {
			t.Fatalf("read %d of a missing file returned %d, want -1", i, res.ReturnCode)
		}
		if strings.Contains(res.View, "times") {
			t.Errorf("a repeated FAILURE gained the repeat hint: %q", res.View)
		}
	}
}

// TestReadOfASkillFileArrivesWhole is the end-to-end point of the relaxation: a
// skill's SKILL.md comes back in one read instead of in quarters, while an ordinary
// file of the same size keeps the tight window.
func TestReadOfASkillFileArrivesWhole(t *testing.T) {
	set, root := skillTree(t, "reproduce", "Reproduce a reported bug before touching code.")
	l := promptLoop(t)
	l.Skills = set

	body := "Reproduce a reported bug before touching code.\n" + strings.Repeat("step\n", 300)
	skillPath := filepath.Join(root, "reproduce", "SKILL.md")
	if err := os.WriteFile(skillPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(t.TempDir(), "plain.txt")
	if err := os.WriteFile(plainPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// The header is the claim under test: it names the window actually returned,
	// so asserting on it does not depend on how many notice lines ride along.
	skilled := l.readObservation(readAction(skillPath, nil))
	if !strings.Contains(skilled.View, "read 1-301 / 301 lines") {
		t.Errorf("a skill read did not arrive whole. Header:\n%s", firstLineOf(skilled.View))
	}
	plain := l.readObservation(readAction(plainPath, nil))
	if !strings.Contains(plain.View, fmt.Sprintf("read 1-%d / 301 lines", model.MaxViewLines)) {
		t.Errorf("an ordinary read escaped its window. Header:\n%s", firstLineOf(plain.View))
	}

	// And a suggestion about the skill file names the count that actually fits it,
	// not the ordinary window - a hint to read 100 lines is a hint to page.
	if got := l.readCommand(skillPath, false); !strings.Contains(got, fmt.Sprintf("count:%d", model.SkillMaxViewLines)) {
		t.Errorf("the hint for a skill file was %q", got)
	}
	if got := l.readCommand(plainPath, false); !strings.Contains(got, fmt.Sprintf("count:%d", model.MaxViewLines)) {
		t.Errorf("the hint for an ordinary file was %q", got)
	}
}

// firstLineOf is the header of a read observation, for a failure message that names
// the number that was actually returned.
func firstLineOf(view string) string {
	if i := strings.IndexByte(view, '\n'); i >= 0 {
		return view[:i]
	}
	return view
}

// The repeat tracker is shared by a whole session, and a parallel tool batch
// can call read before any single goroutine has finished recording the first
// result. The double-checked lazy pointer used to race on that first use (and
// could split the count across two trackers); a value field has no first use.
func TestConcurrentFirstReadCountsEveryResult(t *testing.T) {
	const readers = 16
	for round := 0; round < 20; round++ {
		var l Loop
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < readers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				l.repeatsOf("f.txt", "same body")
			}()
		}
		close(start)
		wg.Wait()
		want := fmt.Sprintf("%d times", readers+1)
		if hint := l.repeatsOf("f.txt", "same body"); !strings.Contains(hint, want) {
			t.Fatalf("round %d: concurrent reads were not counted together, want %q:\n%s", round, want, hint)
		}
	}
}
