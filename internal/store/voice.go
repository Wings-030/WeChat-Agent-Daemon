package store

import (
	"context"
	"time"
)

// ReserveVoice charges one synthesis attempt before the external request.
// Cooldown is per window, daily spend is shared across the daemon.
func (s *Store) ReserveVoice(ctx context.Context, window string, now time.Time, cooldown time.Duration, limit int) (bool, error) {
	if window == "" || limit < 1 || cooldown < 0 {
		return false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO voice_cooldown VALUES(?,?)
 ON CONFLICT(window) DO UPDATE SET last_ms=excluded.last_ms WHERE last_ms<=?`, window, now.UnixMilli(), now.Add(-cooldown).UnixMilli())
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	res, err = tx.ExecContext(ctx, `INSERT INTO voice_daily VALUES(1,?,1)
 ON CONFLICT(singleton) DO UPDATE SET day=excluded.day, used=CASE WHEN day<excluded.day THEN 1 ELSE used+1 END
 WHERE day<excluded.day OR (day=excluded.day AND used<?)`, now.Format(time.DateOnly), limit)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
