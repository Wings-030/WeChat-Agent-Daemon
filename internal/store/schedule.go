package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"
	"wechat-agent-daemon/internal/scheduler"
)

func (s *Store) CreateTask(ctx context.Context, target scheduler.Target, prompt, at, expr string, now time.Time) (scheduler.Task, error) {
	next, err := scheduler.Next(now, at, expr)
	if err != nil {
		return scheduler.Task{}, err
	}
	t := scheduler.Task{Target: target, ID: rand.Text(), Prompt: prompt, Cron: expr, Next: next, Status: "pending"}
	_, err = s.db.ExecContext(ctx, "INSERT INTO schedules VALUES(?,?,?,?,?,?,?,?,?,?)", t.ID, t.Channel, t.Account, t.Chat, t.Owner, t.Profile, t.Prompt, t.Cron, t.Next, t.Status)
	return t, err
}

const taskScope = "channel=? AND account=? AND chat=? AND owner=? AND profile=?"

func (s *Store) Tasks(ctx context.Context, a scheduler.Target) ([]scheduler.Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,prompt,cron,next_ms,status FROM schedules WHERE "+taskScope+" ORDER BY next_ms=0,next_ms,id LIMIT 100", a.Channel, a.Account, a.Chat, a.Owner, a.Profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []scheduler.Task{}
	for rows.Next() {
		t := scheduler.Task{Target: a}
		if err := rows.Scan(&t.ID, &t.Prompt, &t.Cron, &t.Next, &t.Status); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
func (s *Store) DeleteTask(ctx context.Context, a scheduler.Target, id string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM schedules WHERE id=? AND "+taskScope, id, a.Channel, a.Account, a.Chat, a.Owner, a.Profile)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

// ClaimTask advances before dispatch. Missed cron ticks are coalesced.
// An interrupted delivery remains unconfirmed instead of being sent twice.
func (s *Store) ClaimTask(ctx context.Context, now time.Time, busy ...scheduler.Target) (*scheduler.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var t scheduler.Task
	query := "SELECT id,channel,account,chat,owner,profile,prompt,cron,next_ms FROM schedules WHERE next_ms>0 AND next_ms<=?"
	args := []any{now.UnixMilli()}
	for _, target := range busy {
		query += " AND NOT (channel=? AND chat=?)"
		args = append(args, target.Channel, target.Chat)
	}
	err = tx.QueryRowContext(ctx, query+" ORDER BY next_ms,id LIMIT 1", args...).Scan(&t.ID, &t.Channel, &t.Account, &t.Chat, &t.Owner, &t.Profile, &t.Prompt, &t.Cron, &t.Next)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var next int64
	if t.Cron != "" {
		next, err = scheduler.Next(now, "", t.Cron)
		if err != nil {
			return nil, err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE schedules SET next_ms=?,status='unconfirmed' WHERE id=?", next, t.ID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &t, nil
}
func (s *Store) FinishTask(ctx context.Context, id, status string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE schedules SET status=? WHERE id=?", status, id)
	return err
}

func (s *Store) TaskExists(ctx context.Context, id string) bool {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schedules WHERE id=?)", id).Scan(&exists)
	return err == nil && exists
}
