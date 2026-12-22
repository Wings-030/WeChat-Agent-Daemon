package store

import (
	"context"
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
		for _, step := range r.Steps {
			_, err = tx.ExecContext(ctx, `INSERT INTO usage_steps VALUES(?,?,?,?,?,?,?,?,?,?,?)`, r.ID, r.Engine, r.Session, gen, step.Index, step.Model, step.Input, step.Output, step.Read, step.Write, step.Total)
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *Store) UsageCursor(ctx context.Context, engine, session string) (usage.Cursor, error) {
	var c usage.Cursor
	err := s.db.QueryRowContext(ctx, "SELECT generation,offset_bytes,last_step FROM usage_cursors WHERE engine=? AND session=?", engine, session).Scan(&c.Generation, &c.Offset, &c.LastStep)
	return c, err
}
