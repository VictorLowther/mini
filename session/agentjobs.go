package session

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// This file owns the parent-job ↔ child-session edge. It is a table rather
// than a field on a job row because the two ends live in different sessions:
// the job belongs to the parent's registry, the transcript to the child, and a
// process restart must be able to put them back together from the database
// alone. host keeps a handle cache on top of this, never instead of it. The
// revival ruling in docs/parallel-sessions.md §9.3 still decides what a
// parent-initiated follow-up is; this table only remembers where it ran.

// BindAgentJob is the store-level form, used when the caller has the two ids
// but no parent session object - which is the common case, since the edge is
// recorded just after a job starts.
func (s *Store) BindAgentJob(parentID, jobID, childID string) error {
	if _, err := s.db.Exec(`INSERT INTO agent_jobs (parent_id, job_id, child_id)
VALUES (?, ?, ?) ON CONFLICT (parent_id, job_id) DO UPDATE SET child_id = excluded.child_id`,
		parentID, jobID, childID); err != nil {
		return fmt.Errorf("session store: bind agent job %s: %w", jobID, err)
	}
	return nil
}

// BindAgentJob records which child session a parent's agent job runs. It is an
// upsert because a revival starts a second job over the same child; the older
// row keeps its own binding and the newest one becomes the child's current job.
func (s *Session) BindAgentJob(jobID, childID string) error {
	return s.store.BindAgentJob(s.ID.String(), jobID, childID)
}

// AgentJobChild answers one of the two directions of the edge: given one of
// this session's agent-job rows, which child session is running it. A job with
// no binding (a bash job, or one from before this table existed) reports no
// rows rather than a guessed child.
func (s *Session) AgentJobChild(jobID string) (string, error) {
	var childID string
	err := s.store.db.QueryRow(`SELECT child_id FROM agent_jobs
WHERE parent_id = ? AND job_id = ?`, s.ID.String(), jobID).Scan(&childID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("session store: agent job child %s: %w", jobID, err)
	}
	return childID, nil
}

// AgentJobChildFor is the store-level form of the parent-scoped read, for a
// host that has two ids and no parent session object in hand.
func (s *Store) AgentJobChildFor(parentID, jobID string) (string, error) {
	var childID string
	err := s.db.QueryRow(`SELECT child_id FROM agent_jobs
WHERE parent_id = ? AND job_id = ?`, parentID, jobID).Scan(&childID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("session store: agent job child %s: %w", jobID, err)
	}
	return childID, nil
}

// ChildAgentJob answers the other direction: which job of the child's parent
// is currently owed this child's report. Several rows can point at one child
// after revivals, so an outstanding row outranks a settled one and the newest
// of equal rows wins. That ordering is what keeps a follow-up from reporting
// into a job that already delivered.
func (s *Store) ChildAgentJob(childID string) (string, string, error) {
	var parentID, jobID string
	err := s.db.QueryRow(`SELECT parent_id, job_id FROM agent_jobs
WHERE child_id = ?
ORDER BY CASE WHEN (SELECT state FROM jobs j WHERE j.session_id = agent_jobs.parent_id
                    AND j.id = agent_jobs.job_id) IN ('running', 'orphaned') THEN 0 ELSE 1 END,
         (SELECT started_at FROM jobs j WHERE j.session_id = agent_jobs.parent_id
                    AND j.id = agent_jobs.job_id) DESC, job_id DESC
LIMIT 1`, childID).Scan(&parentID, &jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("session store: child agent job %s: %w", childID, err)
	}
	return parentID, jobID, nil
}

// FinishAgentReport settles the agent job a child reports through, in one
// transaction with its firing. Unlike FinishJobWithEvent it also accepts a row
// the startup sweep marked orphaned: after a restart the process that started
// the child is gone, and the child's own final turn is exactly the evidence
// that corrects "nobody owns this" into an honest ending. A row in any other
// state is already decided, so the report is dropped rather than written over.
//
// The bool says whether this call was the one that settled the row. Callers
// use it to decide whether a front end still needs waking; a false answer is
// the no-op that keeps two run paths from delivering one result twice.
func (s *Session) FinishAgentReport(jobID, reason string) (*JobRow, bool, error) {
	tx, err := s.store.db.Begin()
	if err != nil {
		return nil, false, fmt.Errorf("session store: begin agent report: %w", err)
	}
	defer tx.Rollback()

	now := time.Now().UnixMilli()
	row, err := scanJob(tx.QueryRow(`UPDATE jobs
SET state = ?, exit_code = 0, exit_reason = ?, ended_at = ?, updated_at = ?
WHERE session_id = ? AND id = ? AND state IN ('running', 'orphaned')
RETURNING `+jobColumns,
		JobCompleted, reason, now, now, s.ID.String(), jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("session store: finish agent report %s: %w", jobID, err)
	}
	elapsed := now - row.StartedAt
	if row.EndedAt != nil {
		elapsed = *row.EndedAt - row.StartedAt
	}
	if _, err := insertJobEvent(tx, s.ID.String(), JobEventRow{
		JobID: row.ID, MonitorID: "exit", Reason: JobCompleted,
		ExitCode: row.ExitCode, Elapsed: elapsed, FiredAt: now,
	}); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("session store: commit agent report: %w", err)
	}
	return &row, true, nil
}

// AddAgentReport records a later report on a subagent row that already
// delivered. A child continued from its own front end has no new parent row -
// the parent never started a second job - so the row that names the child is
// the honest home for the new report. The file keeps both reports, appended in
// order; the row's reason names the latest one, and a fresh firing makes the
// parent take a step to read it. The kind guard keeps a bash job's settled
// outcome out of reach of this path.
func (s *Session) AddAgentReport(jobID, reason string) (*JobRow, error) {
	tx, err := s.store.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("session store: begin agent report: %w", err)
	}
	defer tx.Rollback()

	now := time.Now().UnixMilli()
	row, err := scanJob(tx.QueryRow(`UPDATE jobs
SET state = ?, exit_code = 0, exit_reason = ?, ended_at = ?, updated_at = ?
WHERE session_id = ? AND id = ? AND kind = ? AND state <> ?
RETURNING `+jobColumns,
		JobCompleted, reason, now, now, s.ID.String(), jobID, KindSubagent, JobRunning))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session store: add agent report %s: %w", jobID, err)
	}
	elapsed := now - row.StartedAt
	if row.EndedAt != nil {
		elapsed = *row.EndedAt - row.StartedAt
	}
	if _, err := insertJobEvent(tx, s.ID.String(), JobEventRow{
		JobID: row.ID, MonitorID: "exit", Reason: JobCompleted,
		ExitCode: row.ExitCode, Elapsed: elapsed, FiredAt: now,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("session store: commit agent report: %w", err)
	}
	return &row, nil
}
