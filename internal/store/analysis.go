package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"unicode/utf8"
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

func (s *Store) MergeDescription(ctx context.Context, a, id string, found Sticker) error {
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
	return tx.Commit()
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
	_, e = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO sticker_vectors SELECT account,id,?,?,?,? FROM saved_stickers
 WHERE account=? AND id=? AND removed=0 AND json_extract(annotation,'$.Description')=?`, model, stickerDigest(x.Description), len(v), data, a, x.ID, x.Description)
	return e
}
func (s *Store) StickerVectors(ctx context.Context, a, model string, items []Sticker) (map[string][]float32, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT id,digest,vector FROM sticker_vectors WHERE account=? AND model=?", a, model)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	wanted := map[string]string{}
	for _, x := range items {
		if !x.Removed && x.Description != "" {
			wanted[x.ID] = stickerDigest(x.Description)
		}
	}
	out := map[string][]float32{}
	for rows.Next() {
		var id, digest string
		var raw []byte
		if e = rows.Scan(&id, &digest, &raw); e != nil {
			return nil, e
		}
		if wanted[id] == digest {
			var v []float32
			if json.Unmarshal(raw, &v) == nil {
				out[id] = v
			}
		}
	}
	return out, rows.Err()
}
