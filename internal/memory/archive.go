package memory

import (
	"context"
	"database/sql"
)

func (s *Store) DailyReviewDone(ctx context.Context, day string) (bool, error) {
	var done bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM processed WHERE batch=?)", "daily:"+day).Scan(&done)
	return done, err
}

// FinishDailyReview commits maintenance and its restart marker together.
func (s *Store) FinishDailyReview(ctx context.Context, day string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO processed VALUES(?)", "daily:"+day)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if err = reviewPreferences(ctx, tx); err != nil {
		return err
	}
	if err = archiveDuplicates(ctx, tx, "daily", -1); err != nil {
		return err
	}
	return tx.Commit()
}

// Keep the version chain intact so forgetting either source removes both.
func (s *Store) ArchiveDuplicates(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = archiveDuplicates(ctx, tx, "idle", 32); err != nil {
		return err
	}
	return tx.Commit()
}

func archiveDuplicates(ctx context.Context, tx *sql.Tx, actor string, limit int) error {
	rows, err := tx.QueryContext(ctx, `WITH candidates AS (
 SELECT m.id,e.previous,lag(m.id) OVER (PARTITION BY m.scope,e.person,e.window,e.kind,e.level,m.content ORDER BY m.created_at_ms,m.id) AS older
 FROM memories m JOIN evidence_primary e ON m.id=e.memory_id
 WHERE e.confidence<1 AND e.kind='person' AND e.pinned=0 AND e.expires=0
 AND NOT EXISTS(SELECT 1 FROM disputes WHERE memory_id=m.id)
 AND NOT EXISTS(SELECT 1 FROM derivations WHERE parent=m.id OR child=m.id))
 SELECT id,older FROM candidates WHERE older IS NOT NULL AND previous='' LIMIT ?`, limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	var pairs [][2]string
	for rows.Next() {
		var p [2]string
		if err = rows.Scan(&p[0], &p[1]); err != nil {
			return err
		}
		pairs = append(pairs, p)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, p := range pairs {
		if _, err = tx.ExecContext(ctx, `UPDATE evidence SET previous=? WHERE memory_id=?`, p[1], p[0]); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE evidence SET expires=unixepoch('subsec')*1000 WHERE memory_id=?`, p[1]); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO memory_audit(memory_id,action,scope,actor,created_at_ms) SELECT id,'archive_duplicate',scope,?,unixepoch('subsec')*1000 FROM memories WHERE id=?`, actor, p[1]); err != nil {
			return err
		}
	}
	return nil
}
