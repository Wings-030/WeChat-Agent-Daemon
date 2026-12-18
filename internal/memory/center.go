package memory

import (
	"context"
	"errors"
	"strings"
	"time"
)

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

type CenterChange struct {
	Action, ID, Content, Confirm string
	Expires                      int64
	Pinned                       bool
}

// ChangePrivate never grants global or group write privileges to the console.
func (s *Store) ChangePrivate(ctx context.Context, owner string, c CenterChange) error {
	action := c.Action
	switch action {
	case "create", "correct", "forget":
	default:
		return ErrScopeForbidden
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO memory_audit(memory_id,action,scope,actor,created_at_ms) VALUES('',?,'webui',?,unixepoch('subsec')*1000)`, "request_"+action, owner); err != nil {
		return err
	}
	if owner == "" {
		return ErrScopeForbidden
	}
	source, err := newMemoryID()
	if err != nil {
		return err
	}
	a := Audience{Person: owner, Window: "webui:" + key(owner), Source: source, Admin: true, Text: strings.TrimSpace(c.Content)}
	if action == "forget" {
		if c.ID == "" || c.Confirm != c.ID || c.Content != "" {
			return ErrScopeForbidden
		}
		access := a.Access()
		access.writeScopes = map[string]struct{}{a.scope(4): {}}
		return s.Delete(ctx, access, c.ID, owner)
	}
	level, err := a.Level(a.Text)
	if err != nil || level != 4 || a.Text == "" || c.Confirm != "" {
		return ErrScopeForbidden
	}
	if action == "create" && c.ID == "" {
		pinned := c.Pinned || strings.Contains(a.Text, "永久记住")
		if c.Expires != 0 && (c.Expires <= time.Now().UnixMilli() || pinned) {
			return ErrScopeForbidden
		}
		ev := &Evidence{Audience: a, Level: level, Kind: "person", Confidence: 1, Expires: c.Expires, Pinned: pinned}
		_, err = s.Save(ctx, a.Access(), SaveRequest{Scope: a.scope(level), Content: a.Text, Actor: owner, Category: "person", Evidence: ev})
	} else if action == "correct" && c.ID != "" {
		_, err = s.Correct(ctx, a, c.ID, a.Text)
	} else {
		return ErrScopeForbidden
	}
	return err
}

type ExportEntry struct {
	Content          string
	Level            int
	Pinned           bool
	Created, Expires int64
}

// Export uses one SQLite snapshot and omits source identities and history.
func (s *Store) Export(ctx context.Context, owner string) ([]ExportEntry, error) {
	a := Audience{Person: owner, Admin: true}
	rows, err := s.db.QueryContext(ctx, `SELECT m.content,coalesce(e.level,0),coalesce(e.pinned,0),m.created_at_ms,coalesce(e.expires,0)
 FROM memories m LEFT JOIN evidence e ON e.memory_id=m.id
 WHERE (m.scope=? OR (e.person=? AND e.person<>'' AND m.scope IN (?,?)))`+versionFilter(false)+` ORDER BY m.created_at_ms,m.id `, ScopeGlobal, owner, a.scope(1), a.scope(4), time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExportEntry{}
	size := 0
	for rows.Next() {
		var v ExportEntry
		if err := rows.Scan(&v.Content, &v.Level, &v.Pinned, &v.Created, &v.Expires); err != nil {
			return nil, err
		}
		if !SafeInput(v.Content) {
			continue
		}
		size += len(v.Content)
		if size > 4<<20 || len(out) >= 5000 {
			return nil, errors.New("export too large")
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
