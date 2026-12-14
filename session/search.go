package session

import (
	"database/sql"
	"fmt"
)

// SearchHit is one turn returned by a history query. Content is a matched
// snippet in search mode and the verbatim turn in window mode; the caller says
// which, so the same shape serves both hops.
type SearchHit struct {
	SessionID string
	Seq       int64
	Role      string
	Content   string
	Title     string
	Project   string
	CreatedAt int64
	TCRPath   string
	// HitsInSession is filled by the caller when it knows the whole result set;
	// keeping it out of SQL avoids a correlated count per hit.
	HitsInSession int
}

// Search is the scent hop: ranked FTS5 matches with a highlighted snippet.
// project and sessionPrefix are optional filters; an empty project means all
// projects, and an empty prefix means every session. The query is passed as a
// bound MATCH parameter, never concatenated into SQL.
func (s *Session) Search(query, project, sessionPrefix string, limit int) ([]SearchHit, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := s.store.db.Query(`SELECT t.session_id, t.seq, t.role,
	       snippet(turns_fts, 3, '', '', ' … ', 18),
	       s.title, s.project, s.created_at, c.tcno
	FROM turns_fts
	JOIN turns t ON t.rowid = turns_fts.rowid
	JOIN sessions s ON s.id = t.session_id
	LEFT JOIN tool_calls c ON c.session_id = t.session_id AND c.result_turn = t.seq
	WHERE turns_fts MATCH ?
	  AND (? = '' OR s.project = ?)
	  AND (? = '' OR substr(t.session_id, 1, length(?)) = ?)
	ORDER BY bm25(turns_fts, 1.0, 1.0, 1.0, 2.0, 1.0, 0.25)
	LIMIT ?`, query, project, project, sessionPrefix, sessionPrefix, sessionPrefix, limit)
	if err != nil {
		return nil, fmt.Errorf("session store: history search: %w", err)
	}
	defer rows.Close()
	return scanHits(rows, s.store)
}

// Window is the verbatim hop: a run of turns from one session, addressed by
// id prefix and seq range. An empty prefix means this session.
func (s *Session) Window(sessionPrefix string, from, to int64, limit int) ([]SearchHit, error) {
	if sessionPrefix == "" {
		sessionPrefix = s.ID.String()
	}
	if limit <= 0 || limit > 100 {
		limit = 40
	}
	rows, err := s.store.db.Query(`SELECT t.session_id, t.seq, t.role, t.content,
	       s.title, s.project, s.created_at, c.tcno
	FROM turns t
	JOIN sessions s ON s.id = t.session_id
	LEFT JOIN tool_calls c ON c.session_id = t.session_id AND c.result_turn = t.seq
	WHERE substr(t.session_id, 1, length(?)) = ?
	  AND t.seq >= ? AND (? = 0 OR t.seq <= ?)
	ORDER BY t.session_id, t.seq
	LIMIT ?`, sessionPrefix, sessionPrefix, from, to, to, limit)
	if err != nil {
		return nil, fmt.Errorf("session store: history window: %w", err)
	}
	defer rows.Close()
	return scanHits(rows, s.store)
}

func scanHits(rows *sql.Rows, store *Store) ([]SearchHit, error) {
	var out []SearchHit
	counts := map[string]int{}
	for rows.Next() {
		var h SearchHit
		var tcno sql.NullInt64
		if err := rows.Scan(&h.SessionID, &h.Seq, &h.Role, &h.Content, &h.Title,
			&h.Project, &h.CreatedAt, &tcno); err != nil {
			return nil, err
		}
		if tcno.Valid {
			h.TCRPath = store.tcrPathFor(h.SessionID, tcno.Int64)
		}
		counts[h.SessionID]++
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].HitsInSession = counts[out[i].SessionID]
	}
	return out, nil
}
