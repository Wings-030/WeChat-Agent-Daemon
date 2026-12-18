package memory

import "context"

// Only opaque window keys and memory IDs are retained. Register a read before
// releasing results, so deletion either fences this window or wins the race.
func (s *Store) trackReads(ctx context.Context, window string, hits []SearchHit) error {
	if window == "" || len(hits) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, hit := range hits {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recall_counts VALUES(?,1) ON CONFLICT(memory_id) DO UPDATE SET reads=reads+1`, hit.Memory.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO exposed(window,memory_id) VALUES(?,?)`, window, hit.Memory.ID)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PendingReset is nonempty until both cold history and the live session are fenced.
func (s *Store) PendingReset(ctx context.Context, window string) (string, error) {
	var token string
	err := s.db.QueryRowContext(ctx, "SELECT coalesce((SELECT token FROM pending_reset WHERE window=?),'')", window).Scan(&token)
	return token, err
}

func (s *Store) FinishReset(ctx context.Context, window, token string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM pending_reset WHERE window=? AND token=?", window, token)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrScopeForbidden
	}
	return nil
}
