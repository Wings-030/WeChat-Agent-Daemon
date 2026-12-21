package store

import "context"

type Sample struct {
	ID                                                    int64
	Window, Channel, Account, Chat, Sender, Message, Body string
	Reply                                                 string
}

func (s *Store) EnqueueSample(ctx context.Context, r Sample) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO learning(window,channel,account,chat,sender,message,body,reply) VALUES(?,?,?,?,?,?,?,?)`, r.Window, r.Channel, r.Account, r.Chat, r.Sender, r.Message, r.Body, r.Reply)
	return err
}

// LearningBoundary freezes a review at the first ID outside its backlog.
func (s *Store) LearningBoundary(ctx context.Context) (int64, error) {
	var before int64
	err := s.db.QueryRowContext(ctx, "SELECT coalesce(max(id),0)+1 FROM learning").Scan(&before)
	return before, err
}

// LearningBatch picks one window whose pending samples reached its threshold.
// A private chat counts completed rounds only: a round is one inbound message
// plus the reply that followed it. A group chat counts every valid message.
// Partial reviews relax admission only, keeping the configured batch cap.
// A nonzero before excludes later arrivals from both counting and selection.
func (s *Store) LearningBatch(ctx context.Context, dm, group int, partial bool, before int64, skip ...string) ([]Sample, error) {
	args := []any{group, dm, before}
	filter := ""
	for _, window := range skip {
		filter += " AND window<>?"
		args = append(args, window)
	}
	args = append(args, partial)
	query := `WITH ready AS (
SELECT window, CASE WHEN chat LIKE '%@chatroom' THEN ? ELSE ? END AS threshold,
       sum(CASE WHEN chat LIKE '%@chatroom' THEN 1 ELSE (reply<>'') END) AS have
FROM learning WHERE done=0 AND (?3=0 OR id<?3)` + filter + `
GROUP BY window HAVING have>=CASE WHEN ? THEN 1 ELSE threshold END ORDER BY min(id) LIMIT 1)
SELECT l.id,l.window,l.channel,l.account,l.chat,l.sender,l.message,l.body,l.reply
FROM learning l JOIN ready USING(window)
WHERE l.done=0 AND (?3=0 OR l.id<?3) AND (CASE WHEN l.chat LIKE '%@chatroom' THEN 1 ELSE (l.reply<>'') END)=1
ORDER BY l.id LIMIT (SELECT coalesce(max(threshold),0) FROM ready)`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Sample
	for rows.Next() {
		var r Sample
		if err := rows.Scan(&r.ID, &r.Window, &r.Channel, &r.Account, &r.Chat, &r.Sender, &r.Message, &r.Body, &r.Reply); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}
func (s *Store) CompleteSample(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE learning SET done=1,body='',reply='' WHERE id=?", id)
	return err
}

func (s *Store) PendingLearning(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM learning WHERE done=0").Scan(&n)
	return n, err
}

func (s *Store) DiscardPairSamples(ctx context.Context, v [4]string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE learning SET done=1,body='',reply='' WHERE done=0 AND
 ((channel='native' AND account=? AND sender=?) OR (channel='weixinoc' AND account=? AND sender=?))`, v[0], v[1], v[2], v[3])
	return err
}
