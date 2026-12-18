package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

type StickerSettings struct {
	AutoSave, AutoAnalyze, Paused             bool
	Days, Global, PerChat, Daily, Concurrency int
	Model                                     string
	Exclude                                   []string
}

func (s *Store) StickerSettings(ctx context.Context, a string) (StickerSettings, error) {
	settings := StickerSettings{Days: 7, Global: 10, PerChat: 5, Daily: 5, Concurrency: 1}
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
	Hash, Content         string
	Total, MaxChat, Chats int
	LastSeen              int64
}

// FrequentStickers returns the stickers that reached the account-wide or
// single-chat threshold inside the current rolling window.
func (s *Store) FrequentStickers(ctx context.Context, account string, p StickerSettings, limit int) ([]StickerFrequency, error) {
	if limit <= 0 {
		limit = 20
	}
	since := time.Now().AddDate(0, 0, -p.Days).Unix()
	rows, err := s.db.QueryContext(ctx, `SELECT hash,MAX(content),chat,COUNT(*),MAX(at) FROM sticker_hits
 WHERE account=? AND at>=? GROUP BY hash,chat`, account, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byHash := map[string]*StickerFrequency{}
	for rows.Next() {
		var hash, content, chat string
		var count int
		var last int64
		if err = rows.Scan(&hash, &content, &chat, &count, &last); err != nil {
			return nil, err
		}
		item := byHash[hash]
		if item == nil {
			item = &StickerFrequency{Hash: hash}
			byHash[hash] = item
		}
		item.Total += count
		item.Chats++
		if count > item.MaxChat {
			item.MaxChat = count
		}
		if last > item.LastSeen {
			item.LastSeen, item.Content = last, content
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	out := make([]StickerFrequency, 0, len(byHash))
	for _, item := range byHash {
		if item.Total >= p.Global || item.MaxChat >= p.PerChat {
			out = append(out, *item)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].Hash < out[j].Hash
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) SetStickerSettings(ctx context.Context, a string, p StickerSettings) error {
	if p.Days < 1 || p.Days > 365 || p.Global < 1 || p.PerChat < 1 || p.Daily < 1 || p.Daily > 100 || p.Concurrency < 1 || p.Concurrency > 3 || len(p.Model) > 128 {
		return errors.New("invalid sticker settings")
	}
	raw, _ := json.Marshal(p)
	_, e := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO sticker_settings VALUES(?,?)", a, string(raw))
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
	_, err := s.db.ExecContext(ctx, "DELETE FROM sticker_hits WHERE account=? AND at<?", h.Account, cutoff)
	if err != nil {
		return false, err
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
	rows, e := s.db.QueryContext(ctx, `SELECT chat,message,asset,at,COUNT(*) OVER(),COUNT(*) OVER(PARTITION BY chat) FROM sticker_hits
 WHERE account=? AND hash=? AND at>=? ORDER BY at DESC LIMIT 100`, h.Account, h.Hash, since)
	if e != nil {
		return nil, "", e
	}
	defer rows.Close()
	var hits []StickerHit
	var global, local bool
	for rows.Next() {
		var total, group int
		if e = rows.Scan(&h.Chat, &h.Message, &h.Asset, &h.At, &total, &group); e != nil {
			return nil, "", e
		}
		global = total >= p.Global
		local = local || group >= p.PerChat
		hits = append(hits, h)
	}
	reason := ""
	if global {
		reason = "global"
	}
	if local {
		if global {
			reason = "both"
		} else {
			reason = "chat"
		}
	}
	return hits, reason, rows.Err()
}
func (s *Store) ClaimCollection(ctx context.Context, h StickerHit, reason, key string, maxDaily int) (bool, error) {
	now := time.Now()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	res, e := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO sticker_collections SELECT ?,?,?,?,?,?
 WHERE (SELECT count(*) FROM sticker_collections WHERE account=? AND at>=?)<?`, h.Account, h.Hash, h.Content, reason, key, now.Unix(), h.Account, day, maxDaily)
	if e != nil {
		return false, e
	}
	n, e := res.RowsAffected()
	return n == 1, e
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
