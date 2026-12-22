package memory

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
)

// FlagConflict keeps unconfirmed evidence outside the factual and FTS tables.
// Only the speaker can dispute their own fact, without widening its audience.
func (s *Store) FlagConflict(ctx context.Context, a Audience, id, claim string) error {
	a, err := s.chainAudience(ctx, a, id)
	if err != nil {
		return err
	}
	level, err := a.Level(claim)
	if err != nil || id == "" || a.Source == "" || strings.TrimSpace(claim) == "" || !strings.Contains(a.Text, claim) || !a.Access().CanWrite(a.scope(level)) {
		return ErrScopeForbidden
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO disputes(memory_id,window,source_id,claim,created_ms)
 SELECT m.id,?1,?2,?3,unixepoch('subsec')*1000 FROM memories m JOIN evidence e ON e.memory_id=m.id
 WHERE m.id=?4 AND m.scope=?5 AND e.person=?6 AND (e.expires=0 OR e.expires>unixepoch('subsec')*1000)
 AND NOT EXISTS(SELECT 1 FROM forgotten WHERE window=?1 AND source_id=?2)
 AND NOT EXISTS(SELECT 1 FROM evidence WHERE window=?1 AND source_id=?2)`, a.Window, a.Source, claim, id, a.scope(level), a.Person)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrScopeForbidden
	}
	return nil
}

// BlockedSource prevents background learning from treating a disputed or
// forgotten message as an independent fact.
func (s *Store) BlockedSource(ctx context.Context, window, source string) (bool, error) {
	var blocked bool
	err := s.db.QueryRowContext(ctx, blockedSourceSQL, window, source).Scan(&blocked)
	return blocked, err
}

const blockedSourceSQL = `SELECT EXISTS(SELECT 1 FROM forgotten WHERE window=?1 AND source_id=?2
 UNION ALL SELECT 1 FROM disputes WHERE window=?1 AND source_id=?2)`

var ErrPendingConfirmation = errors.New("memory: pending speaker confirmation")

// Only compare direct first-person assertions with an identical object.
// Questions, quotations and differences in subject are left to explicit review.
var preference = regexp.MustCompile(`^我(不?喜欢)([一-龥A-Za-z]{1,16})[。！!]?$`)

func checkPreference(ctx context.Context, tx *sql.Tx, access AccessContext, e *Evidence, scope, content string) (string, error) {
	if e.Kind != "person" || e.Previous != "" || strings.TrimSpace(e.Text) != content {
		return "", nil
	}
	parts := preference.FindStringSubmatch(content)
	if parts == nil {
		return "", nil
	}
	opposite := "我不喜欢" + parts[2]
	if parts[1] == "不喜欢" {
		opposite = "我喜欢" + parts[2]
	}
	var target string
	// Only compare the same disclosure level. Never connect group and private claims.
	filter := "(m.scope=? AND e.person=?)"
	args := []any{scope, e.Person}
	for sc, old := range access.linked {
		if old.level == e.Level {
			filter += " OR (m.scope=? AND e.person=?)"
			args = append(args, sc, old.person)
		}
	}
	err := tx.QueryRowContext(ctx, `SELECT m.id FROM memories m JOIN evidence e ON e.memory_id=m.id
 WHERE (`+filter+`) AND e.kind='person' AND (e.expires=0 OR e.expires>unixepoch('subsec')*1000)
 AND rtrim(m.content,'。！!')=? ORDER BY m.created_at_ms DESC LIMIT 1`, append(args, opposite)...).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO disputes VALUES(?,?,?,?,unixepoch('subsec')*1000)`, target, e.Window, e.Source, content)
	return target, err
}

// reviewPreferences checks historical direct statements within one audience.
// Flag each side with its own evidence so forgetting one source cannot remove
// another speaker's evidence or turn the opposite claim into a confirmed fact.
func reviewPreferences(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT m.id,m.scope,e.person,e.window,e.source_id,m.content
 FROM memories m JOIN evidence_primary e ON e.memory_id=m.id
 WHERE e.kind='person' AND e.person<>'' AND e.source_id<>'' AND e.previous=''
 AND (e.expires=0 OR e.expires>unixepoch('subsec')*1000)
 AND trim(e.source_text)=m.content AND m.content LIKE '我%喜欢%'
 AND NOT EXISTS(SELECT 1 FROM disputes d WHERE d.memory_id=m.id)
 AND NOT EXISTS(SELECT 1 FROM forgotten f WHERE f.window=e.window AND f.source_id=e.source_id)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type subject struct{ scope, person, window, object string }
	type claim struct{ id, source, text string }
	groups := map[subject][]claim{}
	for rows.Next() {
		var k subject
		var c claim
		if err = rows.Scan(&c.id, &k.scope, &k.person, &k.window, &c.source, &c.text); err != nil {
			return err
		}
		parts := preference.FindStringSubmatch(c.text)
		if parts == nil {
			continue
		}
		k.object = parts[2]
		groups[k] = append(groups[k], c)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for k, claims := range groups {
		positive, negative := false, false
		for _, c := range claims {
			if strings.HasPrefix(c.text, "我喜欢") {
				positive = true
			} else {
				negative = true
			}
		}
		if !positive || !negative {
			continue
		}
		for _, c := range claims {
			if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO disputes(memory_id,window,source_id,claim,created_ms) VALUES(?,?,?,?,unixepoch('subsec')*1000)`, c.id, k.window, c.source, c.text); err != nil {
				return err
			}
		}
	}
	return nil
}
