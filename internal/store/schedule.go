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
	return s.CreateTaskFrom(ctx, target, prompt, at, expr, now, "")
}
func (s *Store) CreateTaskFrom(ctx context.Context, target scheduler.Target, prompt, at, expr string, now time.Time, source string) (scheduler.Task, error) {
	next, err := scheduler.Next(now, at, expr)
	if err != nil {
		return scheduler.Task{}, err
	}
	t := scheduler.Task{Target: target, ID: rand.Text(), Prompt: prompt, Cron: expr, Next: next, Status: "pending", Source: source}
	_, err = s.db.ExecContext(ctx, "INSERT INTO schedules(id,channel,account,chat,owner,profile,prompt,cron,next_ms,status,source) VALUES(?,?,?,?,?,?,?,?,?,?,?)", t.ID, t.Channel, t.Account, t.Chat, t.Owner, t.Profile, t.Prompt, t.Cron, t.Next, t.Status, source)
	return t, err
}

const taskScope = "channel=? AND account=? AND chat=? AND owner=? AND profile=?"

func (s *Store) Tasks(ctx context.Context, a scheduler.Target) ([]scheduler.Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,prompt,cron,next_ms,status,paused,source FROM schedules WHERE "+taskScope+" ORDER BY next_ms=0,next_ms,id LIMIT 100", a.Channel, a.Account, a.Chat, a.Owner, a.Profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []scheduler.Task{}
	for rows.Next() {
		t := scheduler.Task{Target: a}
		if err := rows.Scan(&t.ID, &t.Prompt, &t.Cron, &t.Next, &t.Status, &t.Paused, &t.Source); err != nil {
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
	query := "SELECT id,channel,account,chat,owner,profile,prompt,cron,next_ms FROM schedules WHERE paused=0 AND next_ms>0 AND next_ms<=?"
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
	if _, err = tx.ExecContext(ctx, "INSERT INTO schedule_runs(task,started,status) VALUES(?,?,'unconfirmed')", t.ID, now.UnixMilli()); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM schedule_runs WHERE task=? AND seq NOT IN (SELECT seq FROM schedule_runs WHERE task=? ORDER BY seq DESC LIMIT 20)", t.ID, t.ID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &t, nil
}
func (s *Store) FinishTask(ctx context.Context, id, status string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE schedules SET status=? WHERE id=? AND status='unconfirmed'", status, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE schedule_runs SET status=? WHERE seq=(SELECT max(seq) FROM schedule_runs WHERE task=?)", status, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) TaskExists(ctx context.Context, id string) bool {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schedules WHERE id=? AND paused=0)", id).Scan(&exists)
	return err == nil && exists
}

type TaskRun struct {
	Started int64
	Status  string
}

func (s *Store) TaskPage(ctx context.Context, offset int) ([]scheduler.Task, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,channel,account,chat,owner,profile,prompt,cron,next_ms,status,paused,source FROM schedules ORDER BY next_ms=0,next_ms,id LIMIT 31 OFFSET ?", offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []scheduler.Task{}
	for rows.Next() {
		var t scheduler.Task
		if err := rows.Scan(&t.ID, &t.Channel, &t.Account, &t.Chat, &t.Owner, &t.Profile, &t.Prompt, &t.Cron, &t.Next, &t.Status, &t.Paused, &t.Source); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}
func (s *Store) TaskRuns(ctx context.Context, id string) ([]TaskRun, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT started,status FROM schedule_runs WHERE task=? ORDER BY seq DESC LIMIT 20", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskRun{}
	for rows.Next() {
		var v TaskRun
		if err = rows.Scan(&v.Started, &v.Status); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) ManageTask(ctx context.Context, id, action string) error {
	q := map[string]string{"pause": "UPDATE schedules SET paused=1 WHERE paused=0 AND next_ms>0 AND id=?", "resume": "UPDATE schedules SET paused=0 WHERE paused=1 AND id=?", "run": "UPDATE schedules SET next_ms=1,status='pending' WHERE paused=0 AND next_ms>1 AND status<>'unconfirmed' AND id=?", "delete": "DELETE FROM schedules WHERE id=?"}[action]
	if q == "" || id == "" {
		return sql.ErrNoRows
	}
	res, err := s.db.ExecContext(ctx, q, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) TaskByID(ctx context.Context, id string) (scheduler.Task, error) {
	var t scheduler.Task
	err := s.db.QueryRowContext(ctx, "SELECT id,channel,account,chat,owner,profile,prompt,cron,next_ms,status,paused,source FROM schedules WHERE id=?", id).Scan(&t.ID, &t.Channel, &t.Account, &t.Chat, &t.Owner, &t.Profile, &t.Prompt, &t.Cron, &t.Next, &t.Status, &t.Paused, &t.Source)
	return t, err
}

// EditTask keeps ownership immutable and rejects concurrent dispatch or edits.
func (s *Store) EditTask(ctx context.Context, t scheduler.Task, prompt, at, cron string, now time.Time) (scheduler.Task, error) {
	next := t.Next
	if at != "" || cron != "" {
		var err error
		next, err = scheduler.Next(now, at, cron)
		if err != nil {
			return scheduler.Task{}, err
		}
	} else {
		if prompt == "" {
			return scheduler.Task{}, sql.ErrNoRows
		}
		cron = t.Cron
	}
	if prompt == "" {
		prompt = t.Prompt
	}
	res, err := s.db.ExecContext(ctx, "UPDATE schedules SET prompt=?,cron=?,next_ms=? WHERE id=? AND next_ms=? AND prompt=? AND cron=? AND next_ms>1 AND status<>'unconfirmed' AND "+taskScope, prompt, cron, next, t.ID, t.Next, t.Prompt, t.Cron, t.Channel, t.Account, t.Chat, t.Owner, t.Profile)
	if err != nil {
		return scheduler.Task{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return scheduler.Task{}, sql.ErrNoRows
	}
	return s.TaskByID(ctx, t.ID)
}
