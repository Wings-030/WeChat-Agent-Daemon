package memory

import (
	"context"
	"strings"
)

// FlagConflict keeps unconfirmed evidence outside the factual and FTS tables.
// Only the speaker can dispute their own fact, without widening its audience.
func (s *Store) FlagConflict(ctx context.Context, a Audience, id, claim string) error {
	level, err := a.Level(claim)
	if err != nil || id == "" || a.Source == "" || strings.TrimSpace(claim) == "" || !strings.Contains(a.Text, claim) || !a.Access().CanWrite(a.scope(level)) {
		return ErrScopeForbidden
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO disputes(memory_id,window,source_id,claim,created_ms)
 SELECT m.id,?1,?2,?3,unixepoch('subsec')*1000 FROM memories m JOIN evidence e ON e.memory_id=m.id
 WHERE m.id=?4 AND m.scope=?5 AND e.person=?6 AND e.expires=0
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
