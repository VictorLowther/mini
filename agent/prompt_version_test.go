package agent

// Step 13 of docs/skills-memory-survey.md §7.7, implementing §12.5: the stamp that
// lets a prompt change reach a conversation already in progress, and the tests for
// the two ways it can be got wrong.
//
// The failure mode §12.5 is written against is silent. Constraint 2 - a resumed
// session replays the system prompt stored on its row - is correct for configuration
// and means a methodology rewrite lands on nobody who is already talking. The
// sessions that most need a changed habit are the long ones, so a rollout that
// reaches only fresh conversations is not a rollout, and an A/B comparison between a
// resumed arm and a fresh one measures when the session started rather than the
// change under test.
//
// The failure mode of the *fix* is louder but easier to wave away: re-rendering a
// resumed session throws away the prompt it has been operating under, which is the
// very guarantee constraint 2 exists to give. So these tests hold both halves - a
// stale revision re-renders exactly once, and a current revision never does - and
// the second is the one that keeps the off-switch on built-in skills meaningful,
// since flipping it must not move a live session into a different arm.

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
)

// storedPrompt is what a session from an earlier revision would be carrying: short,
// recognisable, and nothing like what the current template renders.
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
	return l, sess, st
}

// resumedAs loads a transcript the way a resume does, after stamping the row with the
// revision the fictional earlier process would have written.
func resumedAs(t *testing.T, l *Loop, sess *session.Session, st *session.Store, rev int) {
	t.Helper()
	if err := sess.SetPromptVersion(rev); err != nil {
		t.Fatalf("stamp: %v", err)
	}
	back, err := st.Get(sess.Row.ID)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	*l.Sess = *back
	l.Resume([]model.Message{
		{"role": "system", "content": storedPrompt},
		{"role": "user", "content": "a turn from before the restart"},
	})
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
		t.Errorf("a fresh session was stamped %d, want %d: an unstamped session re-renders on every resume, so the prompt it carries stops being recorded anywhere",
			back.Row.PromptVersion, PromptVersion)
	}
}

// The guarantee constraint 2 was written for, which the stamp must not erode: within
// one revision a resumed session keeps the prompt it started with, even though the
// current config would render something different. This is what makes
// agent.builtin_skills a switch a comparison can rely on rather than a change that
// quietly lands on a live conversation.
func TestResumeKeepsItsStoredPromptWithinOneRevision(t *testing.T) {
	l, sess, st := versionedLoop(t, done("finished"))
	resumedAs(t, l, sess, st, PromptVersion)

	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	got, _ := l.Messages()[0]["content"].(string)
	if got != storedPrompt {
		t.Errorf("a session at the current revision was re-rendered anyway; constraint 2 says the stored prompt wins until the revision moves")
	}
}

func TestStaleResumeRendersTheCurrentPromptOnce(t *testing.T) {
	l, sess, st := versionedLoop(t, done("finished"))
	resumedAs(t, l, sess, st, PromptVersion-1)

	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	msgs := l.Messages()
	got, _ := msgs[0]["content"].(string)
	if got == storedPrompt {
		t.Error("a session on an older prompt revision kept the old prompt; §12.5's rollout does not happen")
	}
	if !strings.Contains(got, "You are a helpful assistant") {
		t.Errorf("the re-rendered first message is not the shipped prompt:\n%.200s", got)
	}
	// Once, not per resume: the stamp has to be written before the next step, or
	// every boundary pays a cache miss for the rest of the session's life.
	back, err := st.Get(sess.Row.ID)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	if back.Row.PromptVersion != PromptVersion {
		t.Errorf("row still says revision %d after the re-render", back.Row.PromptVersion)
	}
	// The replacement edits in place rather than stacking a second system message:
	// two prompts in one history is a transcript that contradicts itself, and the
	// server would be sent both.
	for i, m := range msgs[1:] {
		if role, _ := m["role"].(string); role == "system" {
			t.Errorf("a second system message appeared at %d; the re-render must replace, not append", i+1)
		}
	}
}

// The interaction that makes this change dangerous, and the reason the re-render is
// ordered before the diff base is taken. advertisedBaseline rebuilds what the model
// has been shown by reading the system prompt, so if it ran first it would read the
// old prompt, find no catalog, and every revision bump would re-announce the entire
// skill list to every resumed session - reinstating on a schedule exactly the spam
// commit 4950cee removed.
func TestStaleResumeDoesNotReAnnounceTheCatalog(t *testing.T) {
	set, _ := skillTree(t, "revising", "Use when a session needs the revision skill.")
	l, sess, st := versionedLoop(t, done("finished"))
	l.Skills = set
	resumedAs(t, l, sess, st, PromptVersion-1)

	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	for _, m := range l.Messages() {
		extra, _ := m["extra"].(map[string]any)
		if kind, _ := extra["interrupt_type"].(string); kind == model.KindSkillsUpdate {
			t.Errorf("a revision bump re-announced the catalog:\n%.200v", m["content"])
		}
	}
	// Belt for the same fact from the other side: the re-rendered prompt really
	// does carry the catalog, so the test above is declining to repeat something
	// the model has now been shown rather than passing because nothing was loaded.
	sys, _ := l.Messages()[0]["content"].(string)
	if !strings.Contains(sys, "<available_skills>") {
		t.Fatal("the re-rendered prompt has no catalog, so the assertion above proves nothing")
	}
}

// A loop with no session row is the headless and subagent shape, and it must keep
// working: there is nothing to compare against, so the prompt it renders now is the
// one it runs, and no resume of that shape exists to be wrong.
func TestPromptVersionWithoutASessionRowIsANoOp(t *testing.T) {
	l, _, _ := versionedLoop(t, done("finished"))
	l.Sess = nil
	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	if len(l.Messages()) == 0 {
		t.Fatal("a storeless run produced no history")
	}
}

// shippedPromptDigest is the digest of agent.system_template as it stands at
// PromptVersion. It is pinned rather than derived, and unlike a behavioural expected
// value it is deliberately a snapshot of what the file says today: the point is not
// that the digest is correct in some absolute sense, it is that it cannot be left
// stale by accident.
//
// Without this, PromptVersion is a convention in a comment, and the whole mechanism
// fails the way the extraction marker nearly did - a bump nobody remembers is
// indistinguishable from a revision that needs none, and the sessions a methodology
// change was written for keep their old loop silently. So the rule is enforced in
// code: change the shipped prompt, this fails, and the fix is to bump the revision
// and re-pin the digest in the same commit, which is the "say the number out loud"
// discipline §12.4 already applies to the prompt's size.
//
// The template source and not the rendered prompt, because rendering varies with the
// tool set and the catalog: the thing that must earn a bump is a change to what the
// loop tells the model, and that is what this string is.
const shippedPromptDigest = "sha256:" + "34366066cb980421bb8fe85dccbf156c815e8247ad9095c833de8d89b9e83056"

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
			"if the change alters what the loop tells the model, bump agent.PromptVersion "+
			"so resumed sessions are re-rendered onto it, and re-pin this digest, in the "+
			"same commit. If it is a typo fix, re-pin the digest and say so.\n"+
			"want %s\ngot  %s", PromptVersion, shippedPromptDigest, got)
	}
}
