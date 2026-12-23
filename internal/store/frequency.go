package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type StickerSettings struct {
	AutoSave, AutoAnalyze, Paused    bool
	Days, Global, Daily, Concurrency int
	Model                            string
	Exclude                          []string
}

func (s *Store) StickerSettings(ctx context.Context, a string) (StickerSettings, error) {
	settings := StickerSettings{Days: 7, Global: 10, Daily: 5, Concurrency: 1}
	var raw string
	err := s.db.QueryRowContext(ctx, "SELECT settings FROM sticker_settings WHERE account=?", a).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &settings)
	}
	return settings, err
}

type StickerFrequency struct {
	Hash, Content string
	Total         int
	LastSeen      int64
}

// Apply the account-wide threshold before limiting previews or source messages.
const frequencyThreshold = " GROUP BY hash HAVING COUNT(*) >= ? "

func (s *Store) FrequentSavedStickers(ctx context.Context, account string, p StickerSettings, limit int) ([]StickerFrequency, error) {
	if limit <= 0 {
		limit = 20
	}
	since := time.Now().AddDate(0, 0, -p.Days).Unix()
	rows, err := s.db.QueryContext(ctx, `WITH counts AS (
 SELECT hash,MAX(content) AS alias,COUNT(*) AS total,MAX(at) AS last_seen
 FROM sticker_hits WHERE account=? AND at>=?`+frequencyThreshold+`),
 saved AS (SELECT lower(id) FROM saved_stickers WHERE account=? AND removed=0)
 SELECT hash,alias,total,last_seen FROM counts
 WHERE lower(alias) IN saved OR lower(hash) IN saved
 ORDER BY total DESC,last_seen DESC,hash LIMIT ?`, account, since, p.Global, account, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StickerFrequency
	for rows.Next() {
		var f StickerFrequency
		if err = rows.Scan(&f.Hash, &f.Content, &f.Total, &f.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) SetStickerSettings(ctx context.Context, a string, p StickerSettings) error {
	if p.Days < 1 || p.Days > 365 || p.Global < 1 || p.Daily < 1 || p.Daily > 100 || p.Concurrency < 1 || p.Concurrency > 3 || len(p.Model) > 128 {
		return errors.New("invalid sticker settings")
	}
	raw, _ := json.Marshal(p)
	_, e := s.db.ExecContext(ctx, `INSERT INTO sticker_settings(account,settings) VALUES(?,?)
 ON CONFLICT(account) DO UPDATE SET settings=json_set(excluded.settings,'$.Synced',json_extract(settings,'$.Synced'))`, a, string(raw))
	return e
}

type StickerHit struct {
	Account, Chat, Message, Asset, Hash, Content string
	At                                           int64
}

func (s *Store) CountSticker(ctx context.Context, h StickerHit, p StickerSettings) (bool, error) {
	cutoff := time.Now().AddDate(0, 0, -p.Days).Unix()
	if h.At < cutoff || h.At > time.Now().Unix()+60 {
		return false, nil
	}
	res, e := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO sticker_hits SELECT ?,?,?,?,?,?,? WHERE NOT EXISTS
 (SELECT 1 FROM chat_logs WHERE channel='native' AND account_id=? AND message_id=? AND recalled=1)`, h.Account, h.Message, h.Chat, h.Asset, h.Hash, h.Content, h.At, h.Account, h.Message)
	if e != nil {
		return false, e
	}
	n, e := res.RowsAffected()
	return n == 1, e
}
func (s *Store) ForgetStickerHit(ctx context.Context, a, msg string) error {
	_, e := s.db.ExecContext(ctx, "DELETE FROM sticker_hits WHERE account=? AND message=?", a, msg)
	return e
}
func (s *Store) StickerSources(ctx context.Context, h StickerHit, p StickerSettings) ([]StickerHit, string, error) {
	since := time.Now().AddDate(0, 0, -p.Days).Unix()
	rows, e := s.db.QueryContext(ctx, `SELECT chat,message,asset,at FROM sticker_hits
 WHERE account=? AND hash=? AND at>=? AND EXISTS (
 SELECT 1 FROM sticker_hits WHERE account=? AND hash=? AND at>=?`+frequencyThreshold+`)
 ORDER BY at DESC LIMIT 100`, h.Account, h.Hash, since, h.Account, h.Hash, since, p.Global)
	if e != nil {
		return nil, "", e
	}
	defer rows.Close()
	var hits []StickerHit
	for rows.Next() {
		if e = rows.Scan(&h.Chat, &h.Message, &h.Asset, &h.At); e != nil {
			return nil, "", e
		}
		hits = append(hits, h)
	}
	reason := ""
	if len(hits) > 0 {
		reason = "global"
	}
	return hits, reason, rows.Err()
}
func (s *Store) ClaimCollection(ctx context.Context, h StickerHit, reason, key string, maxDaily int) (bool, error) {
	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	// Only a definitive rejection can be reclaimed on a later observation.
	// Pending and unknown outcomes must never result in another submission.
	res, e := s.db.ExecContext(ctx, `INSERT INTO sticker_collections SELECT ?,?,?,?,?,?
 WHERE (SELECT count(*) FROM sticker_collections c
    WHERE c.account=? AND c.at>=? AND NOT EXISTS (
       SELECT 1 FROM native_operations o WHERE o.account=c.account AND o.request_id=c.request_id
       AND o.action='sticker_add' AND o.state IN ('failed','cancelled')))<?
 ON CONFLICT(account,hash) DO UPDATE SET content=excluded.content,reason=excluded.reason,request_id=excluded.request_id,at=excluded.at
 WHERE EXISTS (SELECT 1 FROM native_operations o WHERE o.account=sticker_collections.account AND o.request_id=sticker_collections.request_id
 AND o.action='sticker_add' AND o.state IN ('failed','cancelled'))`, h.Account, h.Hash, h.Content, reason, key, now.Unix(), h.Account, day, maxDaily)
	if e != nil {
		return false, e
	}
	n, e := res.RowsAffected()
	return n == 1, e
}
func (s *Store) ReleaseUnsubmittedCollection(ctx context.Context, h StickerHit, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sticker_collections WHERE account=? AND hash=? AND request_id=?
    AND NOT EXISTS(SELECT 1 FROM native_operations WHERE account=? AND request_id=?)`, h.Account, h.Hash, key, h.Account, key)
	return err
}

func (s *Store) CollectionHistory(ctx context.Context, a string) ([]map[string]string, error) {
	rows, e := s.db.QueryContext(ctx, `SELECT content,reason,c.request_id,COALESCE(o.state,'unknown') FROM sticker_collections c LEFT JOIN native_operations o USING(account,request_id) WHERE c.account=? ORDER BY at DESC LIMIT 50`, a)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []map[string]string{}
	for rows.Next() {
		var id, reason, key, state string
		if e = rows.Scan(&id, &reason, &key, &state); e != nil {
			return nil, e
		}
		out = append(out, map[string]string{"id": id, "reason": reason, "key": key, "state": state})
	}
	return out, rows.Err()
}

// PruneStickerHits also covers inactive accounts and disabled collection.
func (s *Store) PruneStickerHits(ctx context.Context, now time.Time) error {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT account FROM sticker_hits")
	if err != nil {
		return err
	}
	defer rows.Close()
	var accounts []string
	for rows.Next() {
		var account string
		if err = rows.Scan(&account); err != nil {
			return err
		}
		accounts = append(accounts, account)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, account := range accounts {
		p, err := s.StickerSettings(ctx, account)
		if err != nil {
			return err
		}
		cutoff := now.AddDate(0, 0, -p.Days).Unix()
		if _, err = s.db.ExecContext(ctx, "DELETE FROM sticker_hits WHERE account=? AND at<?", account, cutoff); err != nil {
			return err
		}
	}
	return nil
}
