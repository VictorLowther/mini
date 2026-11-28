package session

import (
	"fmt"
	"time"
)

// SkillUse is one recorded fact: this skill directory was opened. It outlives every
// session, which is the entire reason it is a table and not a query over tool_calls.
type SkillUse struct {
	Dir      string
	Skill    string
	Origin   string
	Project  string
	LastUsed time.Time
	Uses     int
}

// RecordSkillUse notes that one skill was read in this session.
//
// It is an upsert against the directory, not an insert per read: aging only ever asks
// "when was this last touched", and a row per read would make the table grow with use
// rather than with the number of skills, which is the property that let it be kept
// forever. The counter is there so a human can see a much-used skill from a barely-
// opened one; nothing ages on it.
//
// A failed write is returned rather than swallowed because the caller has nothing else
// to do with it, but it must never be able to fail a read: see the loop's caller, which
// logs and moves on. Losing one usage row costs a skill its evidence for one session;
// refusing a read the model asked for costs the session its work.
func (s *Session) RecordSkillUse(dir, skill, origin string, at time.Time) error {
	if dir == "" {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	project := s.Row.Project
	// The conflict target is the primary key, so this is one statement and there is
	// no read-modify-write window to lose a concurrent session's update inside.
	_, err := s.store.db.Exec(`INSERT INTO skill_usage (dir, skill, origin, project, last_used, uses)
VALUES (?, ?, ?, ?, ?, 1)
ON CONFLICT (dir) DO UPDATE SET
	last_used = max(last_used, excluded.last_used),
	uses      = uses + 1,
	-- Keep the first name and origin we saw: they describe the directory, and a
	-- re-scan that resolves the name differently is a scan problem, not a new skill.
	skill     = CASE WHEN skill = '' THEN excluded.skill ELSE skill END,
	origin    = CASE WHEN origin = '' THEN excluded.origin ELSE origin END,
	project   = CASE WHEN project = '' THEN excluded.project ELSE project END`,
		dir, skill, origin, project, at.UnixMilli())
	if err != nil {
		return fmt.Errorf("session store: record skill use: %w", err)
	}
	return nil
}

// SkillUses returns every recorded use, newest first. project "" returns all projects;
// aging wants the union, because the general learned root is read from every checkout
// and narrowing it to one project would age out a skill the other projects use daily.
func (s *Store) SkillUses(project string) ([]SkillUse, error) {
	q := `SELECT dir, skill, origin, project, last_used, uses FROM skill_usage`
	args := []any{}
	if project != "" {
		q += ` WHERE project = ?`
		args = append(args, project)
	}
	q += ` ORDER BY last_used DESC`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("session store: read skill usage: %w", err)
	}
	defer rows.Close()
	var out []SkillUse
	for rows.Next() {
		var (
			u    SkillUse
			ms   int64
			proj string
		)
		if err := rows.Scan(&u.Dir, &u.Skill, &u.Origin, &proj, &ms, &u.Uses); err != nil {
			return nil, fmt.Errorf("session store: scan skill usage: %w", err)
		}
		u.Project = proj
		u.LastUsed = time.UnixMilli(ms)
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("session store: read skill usage: %w", err)
	}
	return out, nil
}

// ForgetSkillUsage drops the row for a directory that no longer exists.
//
// This is the whole lifecycle: a skill the human deleted should stop being reported as
// used, and the table cannot be allowed to accumulate directories that are gone, since
// its size is supposed to track the skills on disk rather than the history of the
// machine. It is called with directories the caller has just confirmed absent, never
// with a prefix or a pattern - deleting use records for a skill that still exists would
// re-create the blind spot this table exists to remove.
func (s *Store) ForgetSkillUsage(dirs []string) error {
	if len(dirs) == 0 {
		return nil
	}
	for _, d := range dirs {
		if _, err := s.db.Exec(`DELETE FROM skill_usage WHERE dir = ?`, d); err != nil {
			return fmt.Errorf("session store: forget skill usage %s: %w", d, err)
		}
	}
	return nil
}
