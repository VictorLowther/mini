package agent

// Step 13, as amended. The original purpose here was §12.5's rollout: get a changed
// system prompt onto a long-running conversation. That was the wrong design and it is
// gone. A session operates with the system prompt it started with for its whole life -
// that message is the cache prefix, and rewriting it would cost every later request its
// prefill - and pasting a second copy of the prompt in as a message turned out to be both
// expensive and not what was asked for.
//
// What remains is a record. prompt_version says which revision a session began under, and
// the harness's only mid-life updates are notices about things that genuinely changed
// underneath the session: the skills it can see, the tools it has, the instruction files
// it was pointed at. Those are appended at a step boundary, which is how 4950cee already
// works for skills.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/instructions"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
)

const storedPrompt = "You are an assistant from an older build of mini."

func versionedLoop(t *testing.T, outputs ...model.Message) (*Loop, *session.Session, *session.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := session.Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	sess, err := st.Create(session.Row{ID: uuid.NewV7(), Workdir: dir, Project: dir, ModelName: "test"})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	c := agentConfig(t)
	c.SystemTemplate = config.String(m, "agent.system_template", "")
	l, _ := newRecorderLoop(t, &model.Deterministic{CostPerCall: 1, Outputs: outputs},
		&env.Local{Timeout: 5 * time.Second})
	l.Cfg = c
	l.Sess = sess
	// The real session as the recorder. With the fake one nothing reaches the store,
	// a transcript re-read comes back empty, and every "does this survive a restart"
	// assertion here passes while testing nothing.
	l.Recorder = sess
	return l, sess, st
}

// resumedAs stamps the row with the revision a fictional earlier process wrote and loads
// a transcript the way a resume does.
func resumedAs(t *testing.T, l *Loop, sess *session.Session, st *session.Store, rev int) {
	t.Helper()
	if err := sess.SetPromptVersion(rev); err != nil {
		t.Fatalf("stamp: %v", err)
	}
	l.Resume([]model.Message{
		{"role": "system", "content": storedPrompt},
		{"role": "user", "content": "a turn from before the restart"},
	})
}

func countKind(msgs []model.Message, kind string) int {
	n := 0
	for _, m := range msgs {
		extra, _ := m["extra"].(map[string]any)
		if k, _ := extra["interrupt_type"].(string); k == kind {
			n++
		}
	}
	return n
}

// TestResumedSessionKeepsItsSystemPromptForever is the whole amended contract, asserted
// from both ends: a session started under an older revision does not get the current
// prompt injected, and nothing in its transcript is rewritten.
//
// Red if: the removed re-injection comes back, in either form.
func TestResumedSessionKeepsItsSystemPromptForever(t *testing.T) {
	l, sess, st := versionedLoop(t, done("finished"))
	resumedAs(t, l, sess, st, PromptVersion-1)

	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	msgs := l.Messages()
	if got, _ := msgs[0]["content"].(string); got != storedPrompt {
		t.Error("a resumed session's system prompt was altered; it is the cache prefix and the session's own")
	}
	for i, m := range msgs[1:] {
		if role, _ := m["role"].(string); role == "system" {
			t.Errorf("a second system message appeared at %d; the prompt is written once per session", i+1)
		}
	}
	// No notice of any kind may carry the operating instructions either.
	for i, m := range msgs {
		c, _ := m["content"].(string)
		if strings.Contains(c, "supersedes the system prompt") || strings.Contains(c, "<mini-operating-instructions") {
			t.Errorf("message %d re-sends the operating instructions: %.80s", i, c)
		}
	}

	// The row still records the revision the session began under, as a fact rather
	// than as a promise that something was re-rendered.
	back, err := st.Get(sess.Row.ID)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	if back.Row.PromptVersion != PromptVersion-1 {
		t.Errorf("row revision = %d, want the %d it started under; nothing should rewrite it",
			back.Row.PromptVersion, PromptVersion-1)
	}
}

func TestNewSessionIsStampedWithThePromptRevision(t *testing.T) {
	l, sess, st := versionedLoop(t, done("finished"))
	if _, err := run(t, l, "just answer"); err != nil {
		t.Fatal(err)
	}
	back, err := st.Get(sess.Row.ID)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	if back.Row.PromptVersion != PromptVersion {
		t.Errorf("a fresh session was stamped %d, want %d", back.Row.PromptVersion, PromptVersion)
	}
	if got, _ := l.Messages()[0]["content"].(string); !strings.Contains(got, "You are a helpful assistant") {
		t.Error("a fresh session did not render the shipped prompt")
	}
}

// TestResumeReissuesTheInstructionSteer is the one mid-life update that replaced the
// re-injection. The files the session was pointed at can change while it sleeps; the
// pointer is cheap to refresh and the content stays the model's to go and read.
func TestResumeReissuesTheInstructionSteer(t *testing.T) {
	l, _, st := versionedLoop(t, done("finished"))
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("read me"), 0o644)
	l.Instructions = instructions.Discover(repo, repo, dir)
	resumedAs(t, l, l.Sess, st, PromptVersion)

	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	msgs := l.Messages()
	if n := countKind(msgs, model.KindInstructionUpdate); n != 1 {
		t.Fatalf("%d instruction steers on resume, want exactly 1", n)
	}
	var content string
	for _, m := range msgs {
		extra, _ := m["extra"].(map[string]any)
		if k, _ := extra["interrupt_type"].(string); k == model.KindInstructionUpdate {
			content, _ = m["content"].(string)
		}
	}
	if !strings.Contains(content, "AGENTS.md") {
		t.Errorf("the steer does not name the file: %q", content)
	}
	if strings.Contains(content, "read me") {
		t.Error("the steer pasted the file's contents; it points, it does not deliver")
	}
	// And the session's own prompt is untouched by it.
	if got, _ := msgs[0]["content"].(string); got != storedPrompt {
		t.Error("the system prompt was rewritten while steering")
	}
}

// TestFreshSessionIsNotSteered: the steer is a resume thing. A new session has the
// guidance in its prompt already, and repeating it would be the noise 4950cee exists to
// prevent.
func TestFreshSessionIsNotSteered(t *testing.T) {
	l, _, _ := versionedLoop(t, done("finished"))
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("x"), 0o644)
	l.Instructions = instructions.Discover(dir, dir, dir)
	if _, err := run(t, l, "answer"); err != nil {
		t.Fatal(err)
	}
	if n := countKind(l.Messages(), model.KindInstructionUpdate); n != 0 {
		t.Errorf("%d steers on a fresh session, want 0", n)
	}
}

// TestNoInstructionsMeansNoSteer: a session in a bare tree gets no empty reminder.
func TestNoInstructionsMeansNoSteer(t *testing.T) {
	l, _, st := versionedLoop(t, done("finished"))
	resumedAs(t, l, l.Sess, st, PromptVersion)
	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	if n := countKind(l.Messages(), model.KindInstructionUpdate); n != 0 {
		t.Errorf("%d steers with nothing to point at, want 0", n)
	}
}

// shippedPromptDigest pins the digest of agent.system_template at the current revision.
// The prompt is now write-once per session, so this is a record rather than a trigger: it
// says which shipped text revision N means, which is the only thing that makes the stored
// revision interpretable a month later.
const shippedPromptDigest = "sha256:" + "980806074585266540511878ba92468572422b9d4163f03e3b725f4f0787a5df"

func TestShippedPromptRevisionMatchesItsTemplate(t *testing.T) {
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	tmpl := config.String(m, "agent.system_template", "")
	if tmpl == "" {
		t.Fatal("the shipped config has no system template to digest")
	}
	sum := sha256.Sum256([]byte(tmpl))
	got := "sha256:" + hex.EncodeToString(sum[:])
	if got != shippedPromptDigest {
		t.Fatalf("the shipped system prompt changed while PromptVersion stayed at %d.\n"+
			"Bump PromptVersion and re-pin this digest in the same commit: the revision a\n"+
			"session carries is its only record of which text it began under.\nwant %s\ngot  %s",
			PromptVersion, shippedPromptDigest, got)
	}
}
