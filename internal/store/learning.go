package store

import "context"

type Sample struct {
	ID                                                    int64
	Window, Channel, Account, Chat, Sender, Message, Body string
}

func (s *Store) EnqueueSample(ctx context.Context, r Sample) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO learning(window,channel,account,chat,sender,message,body) VALUES(?,?,?,?,?,?,?)`, r.Window, r.Channel, r.Account, r.Chat, r.Sender, r.Message, r.Body)
	return err
}
func (s *Store) LearningBatch(ctx context.Context, dm, group int, skip ...string) ([]Sample, error) {
	args := []any{group, dm}
	query := `WITH ready AS (
SELECT window,CASE WHEN chat LIKE '%@chatroom' THEN ? ELSE ? END AS threshold FROM learning WHERE done=0`
	for _, window := range skip {
		query += " AND window<>?"
		args = append(args, window)
	}
	query += ` GROUP BY window HAVING count(*)>=threshold ORDER BY min(id) LIMIT 1)
SELECT id,window,channel,account,chat,sender,message,body FROM learning JOIN ready USING(window) WHERE done=0 ORDER BY id LIMIT (SELECT coalesce(max(threshold),0) FROM ready)`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Sample
	for rows.Next() {
		var r Sample
		if err := rows.Scan(&r.ID, &r.Window, &r.Channel, &r.Account, &r.Chat, &r.Sender, &r.Message, &r.Body); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}
func (s *Store) CompleteSample(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE learning SET done=1,body='' WHERE id=?", id)
	return err
}

func (s *Store) PendingLearning(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM learning WHERE done=0").Scan(&n)
	return n, err
}

func (s *Store) DiscardPairSamples(ctx context.Context, v [4]string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE learning SET done=1,body='' WHERE done=0 AND
 ((channel='native' AND account=? AND sender=?) OR (channel='weixinoc' AND account=? AND sender=?))`, v[0], v[1], v[2], v[3])
	return err
}
