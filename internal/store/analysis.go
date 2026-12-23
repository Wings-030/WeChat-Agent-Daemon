package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"unicode/utf8"
	"wechat-agent-daemon/internal/sticker"
)

type AnalysisJob struct {
	ID, Kind, State, Reason string
	Seq                     int64
}

func (s *Store) QueueAnalysis(ctx context.Context, a, kind, id string) error {
	if kind == "retry" {
		_, e := s.db.ExecContext(ctx, "UPDATE sticker_jobs SET state='waiting',reason='' WHERE account=? AND state='failed' AND id IN (SELECT id FROM saved_stickers WHERE account=sticker_jobs.account AND removed=0)", a)
		return e
	}
	// Explicit refresh is separate from filling gaps. Never replace an
	// in-flight job or reset failures on a passive collection sync.
	if kind == "refresh" || (id != "" && kind == "reembed") {
		if kind == "refresh" {
			kind = "describe"
		} else {
			kind = "embed"
		}
		res, err := s.db.ExecContext(ctx, `INSERT INTO sticker_jobs(account,id,kind,state)
          SELECT account,id,?,'waiting' FROM saved_stickers WHERE account=? AND removed=0 AND (id=? OR ?='')
          AND (?='describe' OR COALESCE(json_extract(annotation,'$.Description'),'')!='')
          ON CONFLICT(account,id,kind) DO UPDATE SET state='waiting',reason='' WHERE sticker_jobs.state!='waiting'`, kind, a, id, id, kind)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 && id != "" {
			return ErrNotFound
		}
		return nil
	}
	if kind != "describe" && kind != "embed" {
		return ErrNotFound
	}
	_, e := s.db.ExecContext(ctx, `INSERT INTO sticker_jobs(account,id,kind,state)
 SELECT account,id,?,'waiting' FROM saved_stickers WHERE account=? AND removed=0 AND (id=? OR ?='')
 AND ((?='describe' AND COALESCE(json_extract(annotation,'$.Description'),'')='') OR
 (?='embed' AND COALESCE(json_extract(annotation,'$.Description'),'')!=''))
 ON CONFLICT(account,id,kind) DO UPDATE SET state='waiting' WHERE sticker_jobs.state='done'`, kind, a, id, id, kind, kind)
	return e
}

func (s *Store) AnalysisJobs(ctx context.Context, a string) ([]AnalysisJob, error) {
	rows, e := s.db.QueryContext(ctx, `SELECT j.seq,j.id,j.kind,j.state,j.reason FROM sticker_jobs j JOIN saved_stickers s USING(account,id) WHERE j.account=? AND s.removed=0 AND j.state!='done' ORDER BY j.seq`, a)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var list []AnalysisJob
	for rows.Next() {
		var job AnalysisJob
		if e = rows.Scan(&job.Seq, &job.ID, &job.Kind, &job.State, &job.Reason); e != nil {
			return nil, e
		}
		list = append(list, job)
	}
	return list, rows.Err()
}

// FinishAnalysis stores the outcome; failed jobs keep a short human-readable
// reason so the WebUI and logs can explain what happened.
func (s *Store) FinishAnalysis(ctx context.Context, a string, j AnalysisJob, ok bool, reason string) error {
	state := "failed"
	if ok {
		state, reason = "done", ""
	}
	if len(reason) > 240 {
		cut := 240
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = reason[:cut]
	}
	_, e := s.db.ExecContext(ctx, "UPDATE sticker_jobs SET state=?,reason=? WHERE account=? AND seq=?", state, reason, a, j.Seq)
	return e
}

func (s *Store) MergeDescription(ctx context.Context, a, id string, found Sticker, reindex bool) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var raw string
	if e = tx.QueryRowContext(ctx, "SELECT annotation FROM saved_stickers WHERE account=? AND id=? AND removed=0", a, id).Scan(&raw); e != nil {
		return e
	}
	item := Sticker{Weight: 1}
	if e = json.Unmarshal([]byte(raw), &item); e != nil {
		return e
	}
	item.ApplyAnalysis(found)
	data, _ := json.Marshal(item)
	if _, e = tx.ExecContext(ctx, "UPDATE saved_stickers SET annotation=? WHERE account=? AND id=?", string(data), a, id); e != nil {
		return e
	}
	if reindex && item.Description != "" {
		if e = queueStickerVector(ctx, tx, a, id); e != nil {
			return e
		}
	}
	return tx.Commit()
}

func queueStickerVector(ctx context.Context, tx *sql.Tx, account, id string) error {
	_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO sticker_jobs(account,id,kind,state) VALUES(?,?,'embed','waiting')", account, id)
	return err
}

func stickerDigest(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func (s *Store) SaveVector(ctx context.Context, a, model string, x Sticker, v []float32) error {
	if len(v) == 0 || len(v) > 16384 {
		return ErrNotFound
	}
	data, e := json.Marshal(v)
	if e != nil {
		return e
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw, caption string
	if err = tx.QueryRowContext(ctx, "SELECT annotation,caption FROM saved_stickers WHERE account=? AND id=? AND removed=0", a, x.ID).Scan(&raw, &caption); err != nil {
		return err
	}
	var current Sticker
	if err = json.Unmarshal([]byte(raw), &current); err != nil {
		return err
	}
	current.Caption = caption
	if current.Category != "" {
		current.Category = sticker.Category(current.Category)
	}
	if current.EmbeddingText() != x.EmbeddingText() {
		return ErrNotFound
	}
	_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO sticker_vectors(account,id,model,digest,dimensions,vector) VALUES(?,?,?,?,?,?)", a, x.ID, model, stickerDigest(x.EmbeddingText()), len(v), data)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) StickerVectors(ctx context.Context, a, model string, items []Sticker) (map[string][]float32, error) {
	vectors, _, err := s.loadStickerVectors(ctx, a, model, items, false)
	return vectors, err
}

// SearchVectors includes description-only vectors until the user rebuilds them.
func (s *Store) SearchVectors(ctx context.Context, a, model string, items []Sticker) (map[string][]float32, map[string]bool, error) {
	return s.loadStickerVectors(ctx, a, model, items, true)
}

func (s *Store) loadStickerVectors(ctx context.Context, a, model string, items []Sticker, legacy bool) (map[string][]float32, map[string]bool, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT id,digest,vector FROM sticker_vectors WHERE account=? AND model=?", a, model)
	if e != nil {
		return nil, nil, e
	}
	defer rows.Close()
	wanted := map[string]string{}
	previous := map[string]string{}
	for _, x := range items {
		if !x.Removed && x.Description != "" {
			wanted[x.ID] = stickerDigest(x.EmbeddingText())
			if legacy {
				previous[x.ID] = stickerDigest(x.Description)
			}
		}
	}
	old := map[string]bool{}
	out := map[string][]float32{}
	for rows.Next() {
		var id, digest string
		var raw []byte
		if e = rows.Scan(&id, &digest, &raw); e != nil {
			return nil, nil, e
		}
		if digest != "" && (wanted[id] == digest || previous[id] == digest) {
			var v []float32
			if json.Unmarshal(raw, &v) == nil && len(v) > 0 {
				if previous[id] == digest {
					old[id] = true
				}
				out[id] = v
			}
		}
	}
	return out, old, rows.Err()
}
