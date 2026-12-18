package memory

import (
	"context"
	"errors"
	"strings"
	"time"
)

type CenterEntry struct {
	ID, Content, Kind, Previous, Window, Source, Other, Person, PersonName, Scope string
	Level                                                                         int
	Created, Expires                                                              int64
	Pinned, Disputed                                                              bool
}
type Center struct {
	Entries       []CenterEntry
	Aliases       []string
	Bound, More   bool
	PendingResets int
}

// Inspect returns all memories visible to the authenticated single-admin WebUI
// console (global, owner private, contact DMs, and groups) while keeping
// runtime chat-time recall strictly isolated per audience.
func (s *Store) Inspect(ctx context.Context, owner, query string, offset int) (Center, error) {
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
	aliasMap := make(map[string]string)
	allAliasRows, err := tx.QueryContext(ctx, `SELECT person, alias FROM identities WHERE person<>'' AND alias<>'' ORDER BY seen DESC, alias`)
	if err != nil {
		return Center{}, err
	}
	for allAliasRows.Next() {
		var p, a string
		if err = allAliasRows.Scan(&p, &a); err != nil {
			allAliasRows.Close()
			return Center{}, err
		}
		if _, ok := aliasMap[p]; !ok {
			aliasMap[p] = a
		}
	}
	allAliasRows.Close()
	if err = allAliasRows.Err(); err != nil {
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
	rows, err = tx.QueryContext(ctx, `SELECT m.id,m.content,m.category,m.scope,m.created_at_ms,
 coalesce(e.previous,''),coalesce(e.window,''),coalesce(e.source_id,''),coalesce(e.other,''),coalesce(e.person,''),
 coalesce(e.level,0),coalesce(e.expires,0),coalesce(e.pinned,0),EXISTS(SELECT 1 FROM disputes d WHERE d.memory_id=m.id)
 FROM memories m LEFT JOIN evidence_primary e ON e.memory_id=m.id
 WHERE (?='' OR instr(lower(m.content),lower(?))>0 OR instr(lower(coalesce(e.person,'')),lower(?))>0 OR EXISTS(SELECT 1 FROM identities i WHERE i.person=e.person AND instr(lower(i.alias),lower(?))>0))
 ORDER BY m.created_at_ms DESC,m.id LIMIT 31 OFFSET ?`, query, query, query, query, offset)
	if err != nil {
		return Center{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var e CenterEntry
		if err = rows.Scan(&e.ID, &e.Content, &e.Kind, &e.Scope, &e.Created, &e.Previous, &e.Window, &e.Source, &e.Other, &e.Person, &e.Level, &e.Expires, &e.Pinned, &e.Disputed); err != nil {
			return Center{}, err
		}
		if e.Person != "" {
			e.PersonName = aliasMap[e.Person]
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
	case "create", "correct", "forget", "share", "restrict":
	default:
		return ErrScopeForbidden
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO memory_audit(memory_id,action,scope,actor,created_at_ms) VALUES('',?,'webui',?,unixepoch('subsec')*1000)`, "request_"+action, owner); err != nil {
		return err
	}
	if action == "forget" {
		if c.ID == "" || c.Confirm != c.ID || c.Content != "" {
			return ErrScopeForbidden
		}
		var scope string
		if err := s.db.QueryRowContext(ctx, "SELECT scope FROM memories WHERE id=?", c.ID).Scan(&scope); err != nil {
			return ErrScopeForbidden
		}
		actor := owner
		if actor == "" {
			actor = "webui-admin"
		}
		access := AccessContext{
			window:      "webui",
			person:      owner,
			admin:       true,
			local:       true,
			readScopes:  map[string]struct{}{scope: {}},
			writeScopes: map[string]struct{}{scope: {}},
		}
		return s.Delete(ctx, access, c.ID, actor)
	}
	if owner == "" {
		return ErrScopeForbidden
	}
	source, err := newMemoryID()
	if err != nil {
		return err
	}
	a := Audience{Person: owner, Window: "webui:" + key(owner), Source: source, Admin: true, Text: strings.TrimSpace(c.Content)}
	if action == "share" || action == "restrict" {
		return s.changeAudience(ctx, a, c)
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
	Person           string `json:",omitempty"`
	Level            int
	Pinned           bool
	Created, Expires int64
}

// Export uses one SQLite snapshot across all scopes visible to the admin console
// and omits raw source IDs and historical/disputed entries.
func (s *Store) Export(ctx context.Context, owner string) ([]ExportEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.content,coalesce((SELECT i.alias FROM identities i WHERE i.person=e.person AND i.alias<>'' ORDER BY i.seen DESC,i.alias LIMIT 1),''),coalesce(e.level,0),coalesce(e.pinned,0),m.created_at_ms,coalesce(e.expires,0)
 FROM memories m LEFT JOIN evidence_primary e ON e.memory_id=m.id
 WHERE 1=1`+versionFilter(false)+` ORDER BY m.created_at_ms,m.id`, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExportEntry{}
	size := 0
	for rows.Next() {
		var v ExportEntry
		if err := rows.Scan(&v.Content, &v.Person, &v.Level, &v.Pinned, &v.Created, &v.Expires); err != nil {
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

// Only an explicitly authored standalone preference may gain a wider audience.
func (s *Store) changeAudience(ctx context.Context, a Audience, c CenterChange) error {
	if c.ID == "" || c.ID != c.Confirm || c.Content != "" {
		return ErrScopeForbidden
	}
	from, to := 1, 4
	if c.Action == "share" {
		from, to = 4, 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var body, window string
	err = tx.QueryRowContext(ctx, `SELECT m.content,e.window FROM memories m JOIN evidence e ON e.memory_id=m.id
 WHERE m.id=? AND m.scope=? AND e.person=? AND e.level=? AND e.kind='person' AND e.previous=''
 AND NOT EXISTS (SELECT 1 FROM derivations WHERE child=m.id OR parent=m.id)
 AND NOT EXISTS (SELECT 1 FROM evidence WHERE previous=m.id)`+versionFilter(false), c.ID, a.scope(from), a.Person, from, time.Now().UnixMilli()).Scan(&body, &window)
	if err != nil {
		return ErrScopeForbidden
	}
	if to == 1 {
		a.Text = body + "，可以公开"
		if level, err := a.Level(body); window != a.Window || err != nil || level != 1 {
			return ErrScopeForbidden
		}
	}
	for _, stmt := range []string{"UPDATE memories SET scope=? WHERE id=?", "UPDATE memories_fts SET scope=? WHERE memory_id=?"} {
		if _, err = tx.ExecContext(ctx, stmt, a.scope(to), c.ID); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE evidence SET level=? WHERE memory_id=?", to, c.ID); err != nil {
		return err
	}
	if to == 4 {
		if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO pending_reset(window,token) SELECT window,hex(randomblob(16)) FROM exposed WHERE memory_id=?`, c.ID); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO memory_audit(memory_id,action,scope,actor,created_at_ms) VALUES(?,?,?,?,unixepoch('subsec')*1000)`, c.ID, c.Action, a.scope(to), a.Person); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.vecMu.Lock()
	delete(s.vecCache, c.ID)
	s.vecMu.Unlock()
	return nil
}
