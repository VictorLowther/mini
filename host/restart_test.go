package host

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
)

// TestRestartedSubagentStaysTiedToItsParent is the regression for the report
// that vanishes across a mini restart. The parent→job→child edge was kept only
// in Process.agentJobs, so a new process could resume both conversations from
// the store and still have no way to route a follow-up (or its report) between
// them. Here the first process spawns a child and shuts down; the second one
// reopens both halves and asks the child to continue through the parent's job.
func TestRestartedSubagentStaysTiedToItsParent(t *testing.T) {
	base := t.TempDir()
	t.Setenv("MINI_STATE_DIR", base)
	st, err := session.Open(filepath.Join(base, "sessions.db"), filepath.Join(base, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	merged := testConfig(t)
	newProcessOnStore := func() *Process {
		p := New(st, context.Background())
		p.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		return p
	}

	first := newProcessOnStore()
	first.ChildModel = func(string) model.Model {
		return &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
			turn("echo one > pass1.txt"),
			done("REPORT-1: first pass done"),
		}}
	}
	parent, err := first.Open(Spec{
		Config: yolo(t, merged), Workdir: base, Project: base, Model: scripted(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := parent.Spawn(context.Background(), agent.SpawnRequest{
		Name: "worker", Prompt: "first pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForHost(t, "the first pass to settle", func() bool {
		row, err := parent.Sess.GetJob(reply.JobID)
		return err == nil && row.State != session.JobRunning
	})
	kid, ok := first.ChildOfJob(parent.ID.String(), reply.JobID)
	if !ok {
		t.Fatal("the live process does not know its own child")
	}
	childID := kid.ID.String()

	// Shut down without closing the store: this is the restart, not a delete.
	if err := first.Close(); err != nil {
		t.Fatalf("close the first process: %v", err)
	}

	second := newProcessOnStore()
	t.Cleanup(func() { _ = second.Close() })
	second.ChildModel = func(string) model.Model {
		return &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
			done("REPORT-2: continued after the restart"),
		}}
	}
	restoredParent, err := second.Reopen(merged, parent.ID.String())
	if err != nil {
		t.Fatalf("reopen the parent: %v", err)
	}
	restoredChild, err := second.Reopen(merged, childID)
	if err != nil {
		t.Fatalf("reopen the child: %v", err)
	}

	if _, ok := second.ChildOfJob(restoredParent.ID.String(), reply.JobID); !ok {
		t.Error("the restarted process forgot which child runs the parent's agent job")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := restoredParent.Send(ctx, reply.JobID, "second pass, please"); err != nil {
		t.Fatalf("send to a subagent after a restart: %v", err)
	}

	// The continued run is a new row on the parent, and its report lands in
	// that row's file - the same delivery a child spawned in this process gets.
	var reportRow *session.JobRow
	waitForHost(t, "the continued run to settle", func() bool {
		rows, err := restoredParent.Sess.ListJobs()
		if err != nil {
			return false
		}
		for i := range rows {
			if rows[i].ID != reply.JobID && rows[i].State != session.JobRunning {
				reportRow = &rows[i]
				return true
			}
		}
		return false
	})
	body, err := os.ReadFile(reportRow.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "REPORT-2") {
		t.Errorf("continued report = %.160q, want REPORT-2", body)
	}

	// And the parent's conversation is owed a wake naming that row.
	fireings, err := restoredParent.Sess.PendingJobEvents(32)
	if err != nil {
		t.Fatal(err)
	}
	var saw bool
	for _, e := range fireings {
		if e.JobID == reportRow.ID {
			saw = true
		}
	}
	if !saw {
		t.Errorf("no wake for %s in the parent's queue: %+v", reportRow.ID, fireings)
	}
	_ = fmt.Sprint(restoredChild.ID)
}

// TestDirectChildRunReportsToParentAfterRestart covers the other way a human
// continues a restored subagent: typing in its own tab. That run never goes
// through the parent's job wrapper, so nothing used to turn the child's final
// submission into a report on the parent's job row.
func TestDirectChildRunReportsToParentAfterRestart(t *testing.T) {
	base := t.TempDir()
	t.Setenv("MINI_STATE_DIR", base)
	st, err := session.Open(filepath.Join(base, "sessions.db"), filepath.Join(base, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	merged := testConfig(t)
	first := New(st, context.Background())
	first.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	first.ChildModel = func(string) model.Model {
		return &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
			done("REPORT-1: first pass done"),
		}}
	}
	parent, err := first.Open(Spec{
		Config: yolo(t, merged), Workdir: base, Project: base, Model: scripted(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := parent.Spawn(context.Background(), agent.SpawnRequest{
		Name: "worker", Prompt: "first pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForHost(t, "the first pass to settle", func() bool {
		row, err := parent.Sess.GetJob(reply.JobID)
		return err == nil && row.State != session.JobRunning
	})
	kid, ok := first.ChildOfJob(parent.ID.String(), reply.JobID)
	if !ok {
		t.Fatal("the live process does not know its own child")
	}
	childID := kid.ID.String()
	if err := first.Close(); err != nil {
		t.Fatalf("close the first process: %v", err)
	}

	second := New(st, context.Background())
	t.Cleanup(func() { _ = second.Close() })
	second.ChildModel = func(string) model.Model {
		return &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
			done("REPORT-2: delivered from the restored child"),
		}}
	}
	// Reopen the parent with a scripted model so the test can take the next
	// turn and watch the wake land in its transcript. Reopen itself resolves
	// the configured client; only the fixture substitutes one.
	storedParent, err := st.Get(parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	restoredParent, err := second.Open(Spec{
		Config: merged, Workdir: storedParent.Workdir, Project: storedParent.Project,
		Kind: storedParent.Kind, Resume: storedParent,
		Model: &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
			done("parent saw the report"),
			done("parent saw the report, slack one"),
			done("parent saw the report, slack two"),
		}},
	})
	if err != nil {
		t.Fatalf("reopen the parent: %v", err)
	}
	restoredChild, err := second.Reopen(merged, childID)
	if err != nil {
		t.Fatalf("reopen the child: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	info, err := restoredChild.Run(ctx, "continue on your own")
	if err != nil {
		t.Fatalf("continue the restored child: %v", err)
	}
	if got := fmt.Sprint(info["submission"]); !strings.Contains(got, "REPORT-2") {
		t.Fatalf("child submission = %q, want REPORT-2", got)
	}

	row, err := restoredParent.Sess.GetJob(reply.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State == session.JobOrphaned {
		t.Error("the child's final turn left its parent's job marked orphaned")
	}
	if !strings.Contains(row.ExitReason, "REPORT-2") {
		t.Errorf("parent job reason = %q, want the child's report", row.ExitReason)
	}
	body, err := os.ReadFile(row.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "REPORT-2") {
		t.Errorf("parent job file = %.160q, want the child's report", body)
	}
	fireings, err := restoredParent.Sess.PendingJobEvents(32)
	if err != nil {
		t.Fatal(err)
	}
	var saw bool
	for _, e := range fireings {
		if e.JobID == reply.JobID && strings.Contains(e.Reason, "completed") {
			saw = true
		}
	}
	if !saw {
		t.Errorf("the parent was not owed a wake for the child's report: %+v", fireings)
	}

	// The point of the queue is the step that drains it: take the parent's
	// next turn and find the child's report named in its conversation.
	if _, err := restoredParent.runChildTurn(ctx, ""); err != nil {
		t.Fatalf("take the parent's next turn: %v", err)
	}
	var inTranscript bool
	for _, m := range restoredParent.Loop.Messages() {
		if c := fmt.Sprint(m["content"]); strings.Contains(c, "job "+reply.JobID+" ended") {
			inTranscript = true
		}
	}
	if !inTranscript {
		t.Errorf("the child's ending never reached the parent's conversation")
	}
}
