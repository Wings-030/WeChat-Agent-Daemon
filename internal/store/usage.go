package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"wechat-agent-daemon/internal/usage"
)

const turnFields = `id,trace,engine,model,purpose,session,mode,status,channel,account,chat,chat_type,task,
 started,finished,elapsed,tools,reused,steps,input,output,cache_read,cache_write,total,reported,step_total,source,quality`

// SaveUsage atomically commits counters, steps and checkpoints. Retries reuse the turn ID.
func (s *Store) SaveUsage(ctx context.Context, batch []usage.Turn) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range batch {
		res, err := tx.ExecContext(ctx, `INSERT INTO usage_turns (`+turnFields+`,known_input)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`,
			r.ID, r.Trace, r.Engine, r.Model, r.Purpose, r.Session, r.Mode, r.Status, r.Channel, r.Account, r.Chat, r.ChatType, r.Task,
			r.Started, r.Finished, r.Elapsed, r.Tools, r.Reused, len(r.Steps), r.Input, r.Output, r.Read, r.Write, r.Total, r.Reported, r.StepTotal, r.Source, r.Quality, r.KnownInput())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		gen := ""
		if c := r.Cursor; c != nil {
			gen = c.Generation
			if r.Mode == "persistent" {
				_, err = tx.ExecContext(ctx, `INSERT INTO usage_cursors VALUES(?,?,?,?,?,?)
 ON CONFLICT(engine,session) DO UPDATE SET generation=excluded.generation,offset_bytes=excluded.offset_bytes,last_step=excluded.last_step,updated=excluded.updated
 WHERE excluded.updated>=usage_cursors.updated`, r.Engine, r.Session, gen, c.Offset, c.LastStep, r.Finished)
				if err != nil {
					return err
				}
			}
		}
		if err := insertSteps(ctx, tx, r.ID, r.Engine, r.Session, gen, r.Steps); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func insertSteps(ctx context.Context, tx *sql.Tx, id, engine, session, gen string, steps []usage.Step) error {
	for _, step := range steps {
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_steps VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, engine, session, gen, step.Index, step.Model, step.Input, step.Output, step.Read, step.Write, step.Total)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) UsageCursor(ctx context.Context, engine, session string) (usage.Cursor, error) {
	var c usage.Cursor
	err := s.db.QueryRowContext(ctx, "SELECT generation,offset_bytes,last_step FROM usage_cursors WHERE engine=? AND session=?", engine, session).Scan(&c.Generation, &c.Offset, &c.LastStep)
	return c, err
}

// UsageFilter uses a half-open interval. Only fixed identifiers enter SQL.
type UsageFilter struct {
	From, To, Before                                                     int64
	Channel, Account, Chat, ChatType, Task, Model, Mode, Purpose, Status string
	Limit                                                                int
}

func (q UsageFilter) where() (string, []any) {
	sql := " WHERE started>=? AND started<?"
	args := []any{q.From, q.To}
	for _, f := range [][2]string{{"channel", q.Channel}, {"account", q.Account}, {"chat", q.Chat}, {"chat_type", q.ChatType}, {"task", q.Task}, {"model", q.Model}, {"mode", q.Mode}, {"purpose", q.Purpose}, {"status", q.Status}} {
		if f[1] != "" {
			sql += " AND " + f[0] + "=?"
			args = append(args, f[1])
		}
	}
	return sql, args
}

type UsageRow struct {
	Key, Channel, Account                                               string
	Calls, Failures, Reused, Elapsed, Steps, Tools, Reports, KnownCount int64
	usage.Counts
	Peak                                                      *int64
	HitRate, Average                                          *float64
	SuccessRate, ReuseRate, Coverage, AverageMS, AverageTools float64
}

const dimensions = "engine,model,purpose,mode,status,channel,account,chat,chat_type,task"
const measures = "calls,failures,reused,elapsed,steps,tools,input,output,cache_read,cache_write,total,reports,known_input,known_read,known_count,peak"
const rawMeasures = `1 AS calls,status!='success' AS failures,reused,elapsed,steps,tools,input,output,cache_read,cache_write,total,
 total IS NOT NULL AS reports,known_input,CASE WHEN known_input IS NOT NULL THEN cache_read END AS known_read,
 known_input IS NOT NULL AS known_count,total AS peak`
const sums = `SUM(calls),SUM(failures),SUM(reused),SUM(elapsed),SUM(steps),SUM(tools),SUM(input),SUM(output),
 SUM(cache_read),SUM(cache_write),SUM(total),SUM(reports),SUM(known_input),SUM(known_read),SUM(known_count),MAX(peak)`

func (s *Store) UsageStats(ctx context.Context, q UsageFilter, group string) ([]UsageRow, error) {
	key, scope, by, order := "''", "'',''", "1", "1"
	extra := ""
	switch group {
	case "summary":
	case "hour", "day", "month":
		layout := map[string]string{"hour": "%Y-%m-%d %H", "day": "%Y-%m-%d", "month": "%Y-%m"}[group]
		key = "strftime('" + layout + "',started/1000,'unixepoch','localtime')"
	case "model", "channel", "purpose", "mode", "task", "chat", "account", "status":
		key = group
		order = "SUM(total) DESC,1,2,3"
		if group == "chat" || group == "task" || group == "account" {
			scope = "channel,account"
			by = "1,2,3"
			extra = " WHERE " + group + "<>''"
		}
	default:
		return nil, errors.New("unknown usage dimension")
	}
	where, args := q.where()
	// Archived records and live turns are disjoint. Use a single read snapshot.
	query := `WITH data AS (SELECT started,` + dimensions + "," + rawMeasures + " FROM usage_turns" + where +
		" UNION ALL SELECT started," + dimensions + "," + measures + " FROM usage_daily" + where +
		") SELECT " + key + "," + scope + "," + sums + " FROM data" + extra + " GROUP BY " + by + " ORDER BY " + order + " LIMIT 5000"
	rows, err := s.db.QueryContext(ctx, query, append(args, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageRow{}
	for rows.Next() {
		var r UsageRow
		var known, read *int64
		if err := rows.Scan(&r.Key, &r.Channel, &r.Account, &r.Calls, &r.Failures, &r.Reused, &r.Elapsed, &r.Steps, &r.Tools, &r.Input, &r.Output, &r.Read, &r.Write, &r.Total, &r.Reports, &known, &read, &r.KnownCount, &r.Peak); err != nil {
			return nil, err
		}
		if known != nil && *known > 0 && read != nil && r.KnownCount == r.Calls {
			rate := float64(*read) / float64(*known)
			r.HitRate = &rate
		}
		if r.Reports > 0 && r.Total != nil {
			avg := float64(*r.Total) / float64(r.Reports)
			r.Average = &avg
		}
		n := float64(r.Calls)
		r.SuccessRate = float64(r.Calls-r.Failures) / n
		r.ReuseRate = float64(r.Reused) / n
		r.Coverage = float64(r.Reports) / n
		r.AverageMS = float64(r.Elapsed) / n
		r.AverageTools = float64(r.Tools) / n
		out = append(out, r)
	}
	return out, rows.Err()
}

type UsageDetail struct {
	usage.Turn
	Seq, StepCount int64
}

func (s *Store) UsageTurns(ctx context.Context, q UsageFilter, id string) ([]UsageDetail, error) {
	where, args := q.where()
	if id != "" {
		where = " WHERE id=?"
		args = []any{id}
	} else if q.Before > 0 {
		where += " AND seq<?"
		args = append(args, q.Before)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT seq,"+turnFields+" FROM usage_turns"+where+" ORDER BY seq DESC LIMIT ?", append(args, min(501, max(1, q.Limit)))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageDetail{}
	for rows.Next() {
		var r UsageDetail
		if err := rows.Scan(&r.Seq, &r.ID, &r.Trace, &r.Engine, &r.Model, &r.Purpose, &r.Session, &r.Mode, &r.Status, &r.Channel, &r.Account, &r.Chat, &r.ChatType, &r.Task,
			&r.Started, &r.Finished, &r.Elapsed, &r.Tools, &r.Reused, &r.StepCount, &r.Input, &r.Output, &r.Read, &r.Write, &r.Total, &r.Reported, &r.StepTotal, &r.Source, &r.Quality); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if id == "" || len(out) == 0 {
		return out, nil
	}
	steps, err := s.db.QueryContext(ctx, "SELECT step,model,input,output,cache_read,cache_write,total FROM usage_steps WHERE turn_id=? ORDER BY step", id)
	if err != nil {
		return nil, err
	}
	defer steps.Close()
	for steps.Next() {
		var r usage.Step
		if err := steps.Scan(&r.Index, &r.Model, &r.Input, &r.Output, &r.Read, &r.Write, &r.Total); err != nil {
			return nil, err
		}
		out[0].Steps = append(out[0].Steps, r)
	}
	return out, steps.Err()
}

// PruneUsage archives one local calendar day per transaction. The detail rows
// disappear only if the corresponding sums commit. Late arrivals merge by key.
func (s *Store) PruneUsage(ctx context.Context, now time.Time, days, stepDays int) error {
	now = now.Local()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM usage_steps WHERE turn_id IN
 (SELECT id FROM usage_turns WHERE started<? AND steps>0)`, midnight.AddDate(0, 0, -stepDays).UnixMilli()); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM usage_cursors WHERE updated<? AND NOT EXISTS
 (SELECT 1 FROM chat_sessions WHERE agent_session_id=usage_cursors.session AND engine=usage_cursors.engine)`, midnight.AddDate(0, 0, -days).UnixMilli()); err != nil {
		return err
	}
	cutoff := midnight.AddDate(0, 0, -days).UnixMilli()
	for {
		var oldest int64
		err := s.db.QueryRowContext(ctx, "SELECT started FROM usage_turns WHERE started<? ORDER BY started LIMIT 1", cutoff).Scan(&oldest)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		d := time.UnixMilli(oldest).Local()
		day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.Local)
		if err := s.archiveDay(ctx, day.UnixMilli(), day.AddDate(0, 0, 1).UnixMilli()); err != nil {
			return err
		}
	}
}

func (s *Store) archiveDay(ctx context.Context, from, to int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var updates []string
	for _, col := range strings.Split(measures, ",") {
		expr := "COALESCE(" + col + ",0)+COALESCE(excluded." + col + ",0)"
		if col == "peak" {
			expr = "MAX(COALESCE(peak,0),COALESCE(excluded.peak,0))"
		}
		updates = append(updates, col+"=CASE WHEN "+col+" IS NULL AND excluded."+col+" IS NULL THEN NULL ELSE "+expr+" END")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_daily(started,`+dimensions+","+measures+") SELECT ?,"+dimensions+","+sums+
		" FROM (SELECT "+dimensions+","+rawMeasures+" FROM usage_turns WHERE started>=? AND started<?) WHERE true GROUP BY "+dimensions+
		" ON CONFLICT DO UPDATE SET "+strings.Join(updates, ","), from, from, to)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM usage_turns WHERE started>=? AND started<?", from, to); err != nil {
		return err
	}
	return tx.Commit()
}

// CompleteUsageTail attaches delayed steps only when they exactly close the
// last reported total. Never create a second turn or change a counted total.
func (s *Store) CompleteUsageTail(ctx context.Context, engine, session string, before, after usage.Cursor, steps []usage.Step) error {
	if len(steps) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id string
	var outstanding int64
	err = tx.QueryRowContext(ctx, `SELECT id,reported-COALESCE(step_total,0) FROM usage_turns t
 JOIN usage_cursors c USING(engine,session)
 WHERE engine=? AND session=? AND generation=? AND offset_bytes=? AND last_step=?
 AND finished=updated AND reported IS NOT NULL AND (steps=0 OR step_total IS NOT NULL)
 AND steps=(SELECT COUNT(*) FROM usage_steps WHERE turn_id=t.id)
 ORDER BY seq DESC LIMIT 1`, engine, session, before.Generation, before.Offset, before.LastStep).Scan(&id, &outstanding)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if outstanding <= 0 {
		return nil
	}
	for _, step := range steps {
		if step.Total == nil {
			return nil
		}
		outstanding -= *step.Total
	}
	if outstanding != 0 {
		return nil
	}
	if err = insertSteps(ctx, tx, id, engine, session, before.Generation, steps); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE usage_turns SET steps=steps+?,step_total=reported,source='both',quality='matched' WHERE id=?`, len(steps), id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE usage_cursors SET offset_bytes=?,last_step=? WHERE engine=? AND session=?`, after.Offset, after.LastStep, engine, session); err != nil {
		return err
	}
	return tx.Commit()
}
