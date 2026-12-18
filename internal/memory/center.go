package memory

import "context"

type CenterEntry struct {
	ID, Content, Kind, Previous, Window, Source, Other string
	Level                                              int
	Created, Expires                                   int64
	Pinned, Disputed                                   bool
}
type Center struct {
	Entries       []CenterEntry
	Aliases       []string
	Bound, More   bool
	PendingResets int
}

// Inspect is restricted to public settings and the verified owner's own
// non-group facts. The WebUI never accepts a person or scope from the client.
func (s *Store) Inspect(ctx context.Context, owner, query string, offset int) (Center, error) {
	a := Audience{Person: owner, Admin: true}
	result := Center{Bound: owner != ""}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Center{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO memory_audit(memory_id,action,scope,actor,created_at_ms) VALUES('','inspect','webui',?,unixepoch('subsec')*1000)`, owner); err != nil {
		return Center{}, err
	}
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM pending_reset").Scan(&result.PendingResets); err != nil {
		return Center{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT alias FROM identities WHERE person=? AND person<>'' AND alias<>'' ORDER BY alias LIMIT 30`, owner)
	if err != nil {
		return Center{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var alias string
		if err = rows.Scan(&alias); err != nil {
			return Center{}, err
		}
		result.Aliases = append(result.Aliases, alias)
	}
	if err = rows.Err(); err != nil {
		return Center{}, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT m.id,m.content,m.category,m.created_at_ms,coalesce(e.previous,''),coalesce(e.window,''),coalesce(e.source_id,''),coalesce(e.other,''),coalesce(e.level,0),coalesce(e.expires,0),coalesce(e.pinned,0),EXISTS(SELECT 1 FROM disputes d WHERE d.memory_id=m.id)
 FROM memories m LEFT JOIN evidence e ON e.memory_id=m.id
 WHERE (m.scope=? OR (e.person=? AND e.person<>'' AND m.scope IN (?,?)))
 AND instr(lower(m.content),lower(?))>0 ORDER BY m.created_at_ms DESC,m.id LIMIT 31 OFFSET ?`, ScopeGlobal, owner, a.scope(1), a.scope(4), query, offset)
	if err != nil {
		return Center{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var e CenterEntry
		if err = rows.Scan(&e.ID, &e.Content, &e.Kind, &e.Created, &e.Previous, &e.Window, &e.Source, &e.Other, &e.Level, &e.Expires, &e.Pinned, &e.Disputed); err != nil {
			return Center{}, err
		}
		if len(result.Entries) == 30 {
			result.More = true
			continue
		}
		result.Entries = append(result.Entries, e)
	}
	if err = rows.Err(); err != nil {
		return Center{}, err
	}
	return result, tx.Commit()
}
