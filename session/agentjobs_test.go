package session

import (
	"path/filepath"
	"strings"
	"testing"

	"uuid"
)

func agentChild(t *testing.T, st *Store, parent *Session, label string) *Session {
	t.Helper()
	child, err := st.Create(Row{
		ID: uuid.NewV7(), ParentID: parent.ID.String(), Kind: KindSubagent,
		Title: label, Workdir: "/w", Project: "/p",
	})
	if err != nil {
		t.Fatal(err)
	}
	return child
}

func agentJob(t *testing.T, parent *Session, id string) *JobRow {
	t.Helper()
	row, err := parent.CreateJob(JobRow{
		ID: id, Kind: KindSubagent, Label: "worker", Command: "subagent worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// TestAgentJobBindingSurvivesReopen is the whole reason the edge is a table:
// a new store over the same file has no in-memory handles and still has to
// answer both "which child runs this job" and "which job owes this child".
func TestAgentJobBindingSurvivesReopen(t *testing.T) {
	st, dir := openStore(t)
	parent := newSession(t, st)
	child := agentChild(t, st, parent, "worker")
	agentJob(t, parent, "j1")
	if err := parent.BindAgentJob("j1", child.ID.String()); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	p, err := reopened.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotChild, err := p.AgentJobChild("j1")
	if err != nil || gotChild != child.ID.String() {
		t.Fatalf("child of j1 = %q (%v), want %s", gotChild, err, child.ID)
	}
	gotParent, gotJob, err := reopened.ChildAgentJob(child.ID.String())
	if err != nil || gotParent != parent.ID.String() || gotJob != "j1" {
		t.Fatalf("child's job = %q/%q (%v), want %s/j1", gotParent, gotJob, err, parent.ID)
	}
	// Rebinding (a revival) points the same job at the newer child handle.
	other := agentChild(t, reopened, p, "worker-again")
	if err := p.BindAgentJob("j1", other.ID.String()); err != nil {
		t.Fatal(err)
	}
	gotChild, _ = p.AgentJobChild("j1")
	if gotChild != other.ID.String() {
		t.Errorf("rebinding left j1 on %s, want %s", gotChild, other.ID)
	}
}

func TestAgentJobBindingIsScopedToParent(t *testing.T) {
	st, _ := openStore(t)
	one, two := newSession(t, st), newSession(t, st)
	kidOne, kidTwo := agentChild(t, st, one, "one"), agentChild(t, st, two, "two")
	// Job ids are per-session handles; the same id under two parents must not
	// cross the two children.
	agentJob(t, one, "j1")
	agentJob(t, two, "j1")
	if err := one.BindAgentJob("j1", kidOne.ID.String()); err != nil {
		t.Fatal(err)
	}
	if err := two.BindAgentJob("j1", kidTwo.ID.String()); err != nil {
		t.Fatal(err)
	}
	got, err := one.AgentJobChild("j1")
	if err != nil || got != kidOne.ID.String() {
		t.Fatalf("parent one sees %q (%v)", got, err)
	}
	got, err = two.AgentJobChild("j1")
	if err != nil || got != kidTwo.ID.String() {
		t.Fatalf("parent two sees %q (%v)", got, err)
	}
	if got, err := st.AgentJobChildFor(one.ID.String(), "j9"); err != nil || got != "" {
		t.Errorf("unknown job resolved to %q (%v)", got, err)
	}
}

func TestFinishAgentReportFromOrphan(t *testing.T) {
	st, _ := openStore(t)
	parent := newSession(t, st)
	child := agentChild(t, st, parent, "worker")
	job := agentJob(t, parent, "j1")
	if err := parent.BindAgentJob(job.ID, child.ID.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE jobs SET state = 'orphaned' WHERE session_id = ? AND id = ?`,
		parent.ID.String(), job.ID); err != nil {
		t.Fatal(err)
	}

	row, settled, err := parent.FinishAgentReport(job.ID, "the child's final answer")
	if err != nil || !settled {
		t.Fatalf("finish = %+v, settled %v, err %v", row, settled, err)
	}
	if row.State != JobCompleted || row.ExitReason != "the child's final answer" {
		t.Errorf("settled row = %+v", row)
	}
	firings, err := parent.PendingJobEvents(8)
	if err != nil || len(firings) != 1 || firings[0].JobID != job.ID {
		t.Fatalf("firings = %+v (%v), want one for the job", firings, err)
	}
	// A second writer must not deliver the same report twice.
	if _, settled, err := parent.FinishAgentReport(job.ID, "again"); err != nil || settled {
		t.Errorf("second finish = settled %v, err %v", settled, err)
	}
	firings, _ = parent.PendingJobEvents(8)
	if len(firings) != 1 {
		t.Errorf("duplicate firing: %d rows", len(firings))
	}
}

func TestAddAgentReportKeepsAContinuation(t *testing.T) {
	st, _ := openStore(t)
	parent := newSession(t, st)
	child := agentChild(t, st, parent, "worker")
	job := agentJob(t, parent, "j1")
	if err := parent.BindAgentJob(job.ID, child.ID.String()); err != nil {
		t.Fatal(err)
	}
	if _, settled, err := parent.FinishAgentReport(job.ID, "first pass"); err != nil || !settled {
		t.Fatalf("first report: settled %v, err %v", settled, err)
	}
	added, err := parent.AddAgentReport(job.ID, "second pass")
	if err != nil || added == nil || added.ExitReason != "second pass" {
		t.Fatalf("second report = %+v (%v)", added, err)
	}
	firings, err := parent.PendingJobEvents(8)
	if err != nil || len(firings) != 2 {
		t.Fatalf("firings = %d (%v), want one per report", len(firings), err)
	}
	var reasons []string
	for _, f := range firings {
		reasons = append(reasons, f.Reason)
	}
	if !strings.Contains(strings.Join(reasons, ","), JobCompleted) {
		t.Errorf("no completed firing: %v", reasons)
	}
	// A bash job's settled outcome is not this path's to rewrite.
	bash := mkJob(t, parent, "b1")
	if _, err := parent.FinishJob("b1", JobCompleted, nil, "done"); err != nil {
		t.Fatal(err)
	}
	if added, err := parent.AddAgentReport(bash.ID, "overwritten?"); err != nil || added != nil {
		t.Errorf("bash job was rewritten: %+v (%v)", added, err)
	}
}

func TestChildAgentJobPrefersAnOutstandingRow(t *testing.T) {
	st, _ := openStore(t)
	parent := newSession(t, st)
	child := agentChild(t, st, parent, "worker")
	old := agentJob(t, parent, "j1")
	newer := agentJob(t, parent, "j2")
	if err := parent.BindAgentJob(old.ID, child.ID.String()); err != nil {
		t.Fatal(err)
	}
	if err := parent.BindAgentJob(newer.ID, child.ID.String()); err != nil {
		t.Fatal(err)
	}
	if _, settled, err := parent.FinishAgentReport(newer.ID, "delivered long ago"); err != nil || !settled {
		t.Fatalf("finish newer: settled %v, err %v", settled, err)
	}
	if _, err := st.db.Exec(`UPDATE jobs SET state = 'orphaned' WHERE session_id = ? AND id = ?`,
		parent.ID.String(), old.ID); err != nil {
		t.Fatal(err)
	}
	_, job, err := st.ChildAgentJob(child.ID.String())
	if err != nil || job != old.ID {
		t.Fatalf("child's job = %q (%v), want the outstanding %s", job, err, old.ID)
	}
}
