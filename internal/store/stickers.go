package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
	"wechat-agent-daemon/internal/sticker"
)

type Sticker = sticker.Item

type StickerPolicy struct {
	Enabled                 *bool
	Mode, Tendency          string
	Categories              *[]string
	Limit, Cooldown, Recent *int
}

func (p StickerPolicy) Valid() bool {
	switch p.Mode {
	case "", "exact", "semantic", "category", "random", "mixed":
	default:
		return false
	}
	if !slices.Contains([]string{"", "low", "normal", "high"}, p.Tendency) {
		return false
	}
	return (p.Limit == nil || *p.Limit >= 1 && *p.Limit <= 5) && (p.Cooldown == nil || *p.Cooldown >= 0 && *p.Cooldown <= 86400) && (p.Recent == nil || *p.Recent >= 0 && *p.Recent <= 100)
}
func (s *Store) StickerPolicy(ctx context.Context, account, chat string) (StickerPolicy, StickerPolicy, error) {
	enabled, limit, cooldown, recent, cats := true, 1, 0, 0, []string{}
	effective := StickerPolicy{&enabled, "exact", "normal", &cats, &limit, &cooldown, &recent}
	var local StickerPolicy
	for _, id := range []string{"", chat} {
		var raw string
		err := s.db.QueryRowContext(ctx, "SELECT policy FROM sticker_policy WHERE account=? AND chat=?", account, id).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return effective, local, err
		}
		if err == nil {
			var p StickerPolicy
			if json.Unmarshal([]byte(raw), &p) != nil || !p.Valid() {
				return effective, local, errors.New("invalid sticker policy")
			}
			if p.Categories != nil {
				for i, category := range *p.Categories {
					(*p.Categories)[i] = sticker.Category(category)
				}
			}
			if id == chat {
				local = p
			}
			if p.Enabled != nil {
				effective.Enabled = p.Enabled
			}
			if p.Mode != "" {
				effective.Mode = p.Mode
			}
			if p.Tendency != "" {
				effective.Tendency = p.Tendency
			}
			if p.Categories != nil {
				effective.Categories = p.Categories
			}
			if p.Limit != nil {
				effective.Limit = p.Limit
			}
			if p.Cooldown != nil {
				effective.Cooldown = p.Cooldown
			}
			if p.Recent != nil {
				effective.Recent = p.Recent
			}
		}
		if chat == "" {
			break
		}
	}
	return effective, local, nil
}

func (s *Store) SaveStickerPolicy(ctx context.Context, account, chat string, p StickerPolicy) error {
	if p.Categories != nil {
		for _, category := range *p.Categories {
			if category != sticker.Category(category) {
				return errors.New("invalid sticker category")
			}
		}
	}
	if !p.Valid() {
		return errors.New("invalid sticker policy")
	}
	raw, _ := json.Marshal(p)
	_, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO sticker_policy(account,chat,policy) VALUES(?,?,?)", account, chat, string(raw))
	return err
}

// SyncSaved accepts only complete snapshots. Retain annotations and opt-outs on removal.
func (s *Store) SyncSaved(ctx context.Context, account string, items []Sticker) error {
	if items == nil {
		return errors.New("missing saved snapshot")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Compare IDs with the previous snapshot before marking missing rows.
	// A first empty snapshot has no saved rows to serve as a baseline.
	if len(items) == 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO sticker_settings(account,settings) VALUES(?,'{"Synced":true}')
 ON CONFLICT(account) DO UPDATE SET settings=json_set(settings,'$.Synced',1)`, account); err != nil {
			return err
		}
	} else {
		ids := make([]string, len(items))
		for i, item := range items {
			ids[i] = item.ID
		}
		data, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		// Removal drops the vector, but the saved description survives.
		if _, err = tx.ExecContext(ctx, `INSERT INTO sticker_jobs(account,id,kind,state)
 SELECT s.account,s.id,'embed','waiting' FROM saved_stickers s JOIN sticker_settings p ON p.account=s.account
 JOIN json_each(?) j ON s.id=j.value
 WHERE s.account=? AND s.removed=1 AND json_extract(p.settings,'$.AutoAnalyze')=1
 AND COALESCE(json_extract(s.annotation,'$.Description'),'')!=''
 ON CONFLICT(account,id,kind) DO UPDATE SET state='waiting',reason='' WHERE sticker_jobs.state='done'`, string(data), account); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO sticker_jobs(account,id,kind,state)
 SELECT p.account,j.value,'describe','waiting'
 FROM sticker_settings p JOIN json_each(?) j
 LEFT JOIN saved_stickers s ON s.account=p.account AND s.id=j.value
 WHERE p.account=? AND json_extract(p.settings,'$.AutoAnalyze')=1
 AND (json_extract(p.settings,'$.Synced')=1 OR EXISTS(SELECT 1 FROM saved_stickers WHERE account=p.account))
 AND (s.id IS NULL OR s.removed=1) AND COALESCE(json_extract(s.annotation,'$.Description'),'')=''`, string(data), account); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE saved_stickers SET removed=1 WHERE account=?", account); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, item := range items {
		if item.ID == "" || seen[item.ID] {
			return errors.New("invalid saved snapshot")
		}
		seen[item.ID] = true
		_, err = tx.ExecContext(ctx, `INSERT INTO saved_stickers(account,id,caption,position,removed) VALUES(?,?,?,?,0)
 ON CONFLICT(account,id) DO UPDATE SET caption=excluded.caption,position=excluded.position,removed=0`, account, item.ID, item.Caption, i)
		if err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM sticker_vectors WHERE account=? AND id IN(SELECT id FROM saved_stickers WHERE account=? AND removed=1)`, account, account); err != nil {
		return err
	}
	if err = migrateExclusions(ctx, tx, account); err != nil {
		return err
	}
	return tx.Commit()
}

// Move legacy hashes to the matching picture's annotation so unchecking it
// actually removes the rule. Keep unknown hashes until a matching sync.
func migrateExclusions(ctx context.Context, tx *sql.Tx, account string) error {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT json_extract(settings,'$.Exclude') FROM sticker_settings
 WHERE account=? AND json_array_length(settings,'$.Exclude')>0`, account).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var hashes []string
	if err = json.Unmarshal([]byte(raw), &hashes); err != nil {
		return err
	}
	pending := make([]string, 0, len(hashes))
	for _, hash := range hashes {
		res, err := tx.ExecContext(ctx, `UPDATE saved_stickers SET annotation=json_set(annotation,'$.Excluded',json('true'))
 WHERE account=? AND (id=? COLLATE NOCASE OR id COLLATE NOCASE IN
 (SELECT content FROM sticker_hits WHERE account=? AND hash=?))`, account, hash, account, hash)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			pending = append(pending, hash)
		}
	}
	if len(pending) == len(hashes) {
		return nil
	}
	data, _ := json.Marshal(pending)
	_, err = tx.ExecContext(ctx, `UPDATE sticker_settings SET settings=json_set(settings,'$.Exclude',json(?)) WHERE account=?`, string(data), account)
	return err
}

func (s *Store) Saved(ctx context.Context, account string) ([]Sticker, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,caption,removed,annotation FROM saved_stickers WHERE account=? ORDER BY removed,position", account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Sticker{}
	for rows.Next() {
		var id, caption, raw string
		var removed bool
		if err = rows.Scan(&id, &caption, &removed, &raw); err != nil {
			return nil, err
		}
		item := Sticker{Weight: 1}
		if err = json.Unmarshal([]byte(raw), &item); err != nil {
			return nil, err
		}
		if item.Category != "" {
			item.Category = sticker.Category(item.Category)
		}
		item.ID, item.Caption, item.Removed = id, caption, removed
		list = append(list, item)
	}
	return list, rows.Err()
}

func (s *Store) Annotate(ctx context.Context, account string, items []Sticker) error {
	return s.EditStickers(ctx, account, items, StickerEdit{})
}

type StickerEdit struct{ CategoryOnly, Reindex bool }

// EditStickers commits manual annotations and their requested reindex together.
// Replacing a queued job gives it a new sequence so an older completion cannot
// consume changes made while the embedding request was in flight.
func (s *Store) EditStickers(ctx context.Context, account string, items []Sticker, edit StickerEdit) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range items {
		var prior, caption string
		var removed bool
		if e := tx.QueryRowContext(ctx, "SELECT annotation,caption,removed FROM saved_stickers WHERE account=? AND id=?", account, item.ID).Scan(&prior, &caption, &removed); e != nil {
			return e
		}
		old := Sticker{Weight: 1}
		if e := json.Unmarshal([]byte(prior), &old); e != nil {
			return e
		}
		if edit.CategoryOnly {
			old.ID = item.ID
			category := item.Category
			item = old
			item.Category = category
		}
		if item.Category != "" && item.Category != sticker.Category(item.Category) && item.Category != old.Category {
			return errors.New("invalid sticker category")
		}
		if item.Category != "" {
			item.Category = sticker.Category(item.Category)
		}
		if old.Category != "" {
			old.Category = sticker.Category(old.Category)
		}
		item.TrackEdits(old)
		old.Caption, item.Caption = caption, caption
		if edit.Reindex && !removed && item.Description != "" && old.EmbeddingText() != item.EmbeddingText() {
			if _, e := tx.ExecContext(ctx, "INSERT OR REPLACE INTO sticker_jobs(account,id,kind,state) VALUES(?,?,'embed','waiting')", account, item.ID); e != nil {
				return e
			}
		}
		raw, _ := json.Marshal(item)
		if item.Weight < 1 || item.Weight > 100 || len(raw) > 8192 {
			return errors.New("invalid sticker annotation")
		}
		res, e := tx.ExecContext(ctx, "UPDATE saved_stickers SET annotation=? WHERE account=? AND id=?", string(raw), account, item.ID)
		if e != nil {
			return e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
	}
	return tx.Commit()
}

func (s *Store) RecentStickers(ctx context.Context, account, chat string, p StickerPolicy) (map[string]bool, bool, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT sticker,used FROM sticker_usage WHERE account=? AND chat=? ORDER BY seq DESC LIMIT ?", account, chat, max(1, *p.Recent))
	if e != nil {
		return nil, false, e
	}
	defer rows.Close()
	recent := map[string]bool{}
	cooling := false
	for rows.Next() {
		var id string
		var at int64
		if e = rows.Scan(&id, &at); e != nil {
			return nil, false, e
		}
		if *p.Recent > 0 {
			recent[id] = true
		}
		cooling = cooling || time.Now().Unix()-at < int64(*p.Cooldown)
	}
	return recent, cooling, rows.Err()
}

func (s *Store) RecordSticker(ctx context.Context, account, chat, id string) error {
	_, e := s.db.ExecContext(ctx, "INSERT INTO sticker_usage(account,chat,sticker,used) VALUES(?,?,?,?)", account, chat, id, time.Now().Unix())
	if e != nil {
		return e
	}
	_, e = s.db.ExecContext(ctx, `DELETE FROM sticker_usage WHERE account=? AND chat=? AND seq NOT IN
 (SELECT seq FROM sticker_usage WHERE account=? AND chat=? ORDER BY seq DESC LIMIT 100)`, account, chat, account, chat)
	return e
}

// SavedSticker is called after Native verifies membership. A previously unseen
// sticker has default settings until the first full sync.
func (s *Store) SavedSticker(ctx context.Context, account, id string) (Sticker, error) {
	item := Sticker{ID: id, Weight: 1}
	var raw string
	var removed bool
	err := s.db.QueryRowContext(ctx, "SELECT annotation,removed FROM saved_stickers WHERE account=? AND id=?", account, id).Scan(&raw, &removed)
	if errors.Is(err, sql.ErrNoRows) {
		return item, nil
	}
	if err != nil {
		return item, err
	}
	err = json.Unmarshal([]byte(raw), &item)
	if item.Category != "" {
		item.Category = sticker.Category(item.Category)
	}
	item.ID, item.Removed = id, removed
	return item, err
}

type StickerUsage struct{ Sends, LastUsed int64 }

func (s *Store) StickerTotals(ctx context.Context, account string) (map[string]StickerUsage, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT sticker,sends,last_used FROM sticker_totals WHERE account=?", account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]StickerUsage{}
	for rows.Next() {
		var id string
		var u StickerUsage
		if err = rows.Scan(&id, &u.Sends, &u.LastUsed); err != nil {
			return nil, err
		}
		out[id] = u
	}
	return out, rows.Err()
}
