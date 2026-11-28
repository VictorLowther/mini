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
	// The real session as the recorder, not the fake one newRecorderLoop installs.
	// With a fake nothing reaches the store, a resumed transcript comes back empty,
	// and every "does this survive a restart" assertion below passes while testing
	// nothing - which is how the first version of this feature shipped a Critical.
	l.Recorder = sess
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
// agent.skills_enabled a switch a comparison can rely on rather than a change that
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
const shippedPromptDigest = "sha256:" + "09338b3079e68e67e944cf8fe1409d01e9c549b8ec07767d1e546afdf8ded0a5"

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

// TestStaleResumeIsToldTheNewPromptWithoutEditingHistory is the rollout, asserted the
// way the design now requires: the stored system message is untouched, and the current
// instructions arrive as one appended harness notice.
//
// Both halves matter. Replacing the system message is what §12.5 was first built to do
// and it is wrong: that message is the prompt cache prefix, so editing it costs every
// later request its prefill to achieve something an appended message achieves for
// free. And an appended message nobody persists is equally wrong - it is the bug the
// first version of this feature shipped with, where the row claimed the new revision
// while the store still held the old prompt.
func TestStaleResumeIsToldTheNewPromptWithoutEditingHistory(t *testing.T) {
	l, sess, st := versionedLoop(t, done("finished"))
	resumedAs(t, l, sess, st, PromptVersion-1)

	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}
	msgs := l.Messages()

	// The prefix survives byte for byte.
	if got, _ := msgs[0]["content"].(string); got != storedPrompt {
		t.Error("the stored system message was edited; the prompt cache prefix is not ours to rewrite")
	}

	// The current instructions are present, once, as harness guidance.
	hits := 0
	for _, m := range msgs[1:] {
		extra, _ := m["extra"].(map[string]any)
		if kind, _ := extra["interrupt_type"].(string); kind != model.KindPromptUpdate {
			continue
		}
		hits++
		content, _ := m["content"].(string)
		if !strings.Contains(content, "You are a helpful assistant") {
			t.Errorf("the prompt update carries no current instructions:\n%.200s", content)
		}
		if !strings.Contains(content, promptRevisionBegin) || !strings.Contains(content, promptRevisionEnd) {
			t.Error("the injected instructions are not delimited, so the model cannot tell where they end")
		}
	}
	if hits != 1 {
		t.Errorf("%d prompt-update notices in one resume, want exactly 1", hits)
	}

	back, err := st.Get(sess.Row.ID)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	if back.Row.PromptVersion != PromptVersion {
		t.Errorf("row still says revision %d after the session was told", back.Row.PromptVersion)
	}
}

// The regression test for the Critical: the notice is persisted, so a *second* resume
// from the same store still runs under the current instructions and does not receive a
// second copy. The first version of this feature passed every test written against it
// and failed exactly this one - the re-render lived in memory only, the row was stamped
// anyway, and the next resume replayed the stale prompt forever while claiming the new
// revision. A guard that compares a row against a transcript the row never described is
// not a guard.
func TestSecondResumeKeepsTheNewPromptAndStopsAnnouncingIt(t *testing.T) {
	l, sess, st := versionedLoop(t, done("finished"))
	resumedAs(t, l, sess, st, PromptVersion-1)
	if _, err := run(t, l, "carry on"); err != nil {
		t.Fatal(err)
	}

	// Re-open exactly as host does: load the transcript back out of the store.
	back, err := st.Get(sess.Row.ID)
	if err != nil {
		t.Fatalf("re-read: %v", err)
	}
	stored, err := back.Transcript()
	if err != nil {
		t.Fatalf("transcript: %v", err)
	}
	l2, _, _ := versionedLoopFrom(t, st, back)
	l2.Resume(stored)
	if _, err := run(t, l2, "carry on again"); err != nil {
		t.Fatal(err)
	}

	// What the model is actually sent on the second resume must contain the current
	// instructions somewhere in the request, whether or not the first message is old.
	var sent strings.Builder
	for _, m := range l2.Messages() {
		c, _ := m["content"].(string)
		sent.WriteString(c)
	}
	if !strings.Contains(sent.String(), "You are a helpful assistant") {
		t.Error("the second resume runs without ever seeing the current prompt: the rollout lasts one process")
	}
	notices := 0
	for _, m := range l2.Messages() {
		extra, _ := m["extra"].(map[string]any)
		if kind, _ := extra["interrupt_type"].(string); kind == model.KindPromptUpdate {
			notices++
		}
	}
	if notices != 1 {
		t.Errorf("%d prompt-update notices after two resumes, want the one already in the history", notices)
	}
}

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
	// The prompt update really did carry a catalog, so the assertion above declines
	// to repeat something shown rather than passing because nothing was loaded.
	var seen bool
	for _, m := range l.Messages() {
		extra, _ := m["extra"].(map[string]any)
		if kind, _ := extra["interrupt_type"].(string); kind == model.KindPromptUpdate {
			content, _ := m["content"].(string)
			seen = strings.Contains(content, "<available_skills>")
		}
	}
	if !seen {
		t.Fatal("the injected prompt has no catalog, so the assertion above proves nothing")
	}
}

// versionedLoopFrom builds a second loop bound to an existing session row, which is the
// only way to ask what a later process sends.
func versionedLoopFrom(t *testing.T, st *session.Store, sess *session.Session) (*Loop, *session.Session, *session.Store) {
	t.Helper()
	m, err := config.Embedded("mini")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	c := agentConfig(t)
	c.SystemTemplate = config.String(m, "agent.system_template", "")
	l, _ := newRecorderLoop(t, &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{done("finished")}},
		&env.Local{Timeout: 5 * time.Second})
	l.Cfg = c
	l.Sess = sess
	return l, sess, st
}
