package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/pipeline"
	"wechat-agent-daemon/internal/sticker"
	"wechat-agent-daemon/internal/store"
)

type frequentStickerView struct {
	ID, Caption, Category string
	Total                 int
}

func (s *Server) stickerSettings(w http.ResponseWriter, r *http.Request, q native.ManagementRequest) {
	var err error
	var result any
	defer func() {
		s.logAdmin(r, "native_"+q.Action, err == nil)
		if err != nil {
			writeJSONError(w, 400, "表情设置无效或不可用")
			return
		}
		writeJSON(w, 200, map[string]any{"data": result})
	}()
	switch q.Action {
	case "sticker_search":
		if len([]rune(q.Search)) > 80 || len([]rune(q.Message)) > 80 || strings.TrimSpace(q.Search+q.Message) == "" {
			err = store.ErrNotFound
			return
		}
		p, _, e := s.store.StickerPolicy(r.Context(), q.Account, "")
		if e != nil {
			err = e
			return
		}
		// A global semantic preview never queues a send, applies chat cooldown,
		// or consumes a chat's recent history.
		p.Mode = "semantic"
		c := s.cfgMgr.Get().Peripherals.Embedding
		if s.previewNative != nil {
			c.Enabled = false
		}
		hits, e := pipeline.SearchStickers(r.Context(), s.store, q.Account, c, p, nil, mcp.Reaction{Emotion: strings.TrimSpace(q.Search), Description: strings.TrimSpace(q.Message)})
		if e != nil {
			err = e
			return
		}
		hits.Matches = hits.Matches[:min(len(hits.Matches), 5)]
		result = hits
	case "analysis":
		if q.Message == "all" {
			err = s.queueAllAnalysis(r.Context(), q.Account)
		} else {
			kind := q.Message
			if q.ID != "" {
				switch kind {
				case "describe":
					kind = "refresh"
				case "embed":
					kind = "reembed"
				}
			}
			err = s.store.QueueAnalysis(r.Context(), q.Account, kind, q.ID)
		}
	case "sticker_settings", "save_sticker_settings":
		var p store.StickerSettings
		if q.Action == "save_sticker_settings" {
			if err = json.Unmarshal(q.Data, &p); err != nil {
				return
			}
			current, e := s.store.StickerSettings(r.Context(), q.Account)
			if e != nil {
				err = e
				return
			}
			p.Exclude = current.Exclude
			if err = s.store.SetStickerSettings(r.Context(), q.Account, p); err != nil {
				return
			}
		}
		p, err = s.store.StickerSettings(r.Context(), q.Account)
		if err != nil {
			return
		}
		var history []map[string]string
		history, err = s.store.CollectionHistory(r.Context(), q.Account)
		if err != nil {
			return
		}
		jobs, e := s.store.AnalysisJobs(r.Context(), q.Account)
		if e != nil {
			err = e
			return
		}
		items, e := s.store.Saved(r.Context(), q.Account)
		if e != nil {
			err = e
			return
		}
		cfg := s.cfgMgr.Get().Peripherals.Embedding
		vectors, legacy, e := s.store.SearchVectors(r.Context(), q.Account, cfg.BaseURL+"#"+cfg.Model, items)
		if e != nil {
			err = e
			return
		}
		total, described := 0, 0
		for _, x := range items {
			if !x.Removed {
				total++
				if x.Description != "" {
					described++
				}
			}
		}
		frequencies, e := s.store.FrequentSavedStickers(r.Context(), q.Account, p, 24)
		if e != nil {
			err = e
			return
		}
		saved := make(map[string]store.Sticker, len(items))
		for _, x := range items {
			if !x.Removed {
				saved[strings.ToLower(x.ID)] = x
			}
		}
		frequent := make([]frequentStickerView, 0, len(frequencies))
		for _, f := range frequencies {
			item, ok := saved[strings.ToLower(f.Content)]
			if !ok {
				item, ok = saved[strings.ToLower(f.Hash)]
			}
			if !ok {
				continue
			}
			frequent = append(frequent, frequentStickerView{
				ID: item.ID, Caption: item.Caption, Category: item.Category,
				Total: f.Total,
			})
		}
		embeddingReady := cfg.Enabled && strings.TrimSpace(cfg.BaseURL) != "" &&
			strings.TrimSpace(cfg.Model) != "" && strings.TrimSpace(cfg.APIKey) != ""
		totals, e := s.store.StickerTotals(r.Context(), q.Account)
		if e != nil {
			err = e
			return
		}
		indexed := make(map[string]bool, len(vectors))
		for id := range vectors {
			indexed[id] = true
		}
		result = map[string]any{
			"categories": sticker.Categories(), "indexed": indexed, "legacy": legacy, "totals": totals,
			"settings": p, "history": history, "jobs": jobs, "total": total, "described": described,
			"vectors": len(vectors), "frequent": frequent, "embeddingReady": embeddingReady,
			"embeddingModel": cfg.Model, "modelReady": strings.TrimSpace(p.Model) != "",
		}
	case "annotate":
		var items []store.Sticker
		if err = json.Unmarshal(q.Data, &items); err == nil {
			err = s.store.EditStickers(r.Context(), q.Account, items, store.StickerEdit{CategoryOnly: q.Message == "category", Reindex: s.cfgMgr.Get().Peripherals.Embedding.Enabled})
		}
	case "policy", "save_policy":
		if q.Action == "save_policy" {
			var policy store.StickerPolicy
			if err = json.Unmarshal(q.Data, &policy); err != nil {
				return
			}
			if err = s.store.SaveStickerPolicy(r.Context(), q.Account, q.ID, policy); err != nil {
				return
			}
		}
		var effective, local store.StickerPolicy
		effective, local, err = s.store.StickerPolicy(r.Context(), q.Account, q.ID)
		result = map[string]any{"effective": effective, "local": local, "categories": sticker.Categories()}
	}
}

// queueAllAnalysis fills missing descriptions, refreshes missing vectors for
// described stickers and leaves failures for explicit retry.
func (s *Server) queueAllAnalysis(ctx context.Context, account string) error {
	if err := s.store.QueueAnalysis(ctx, account, "describe", ""); err != nil {
		return err
	}
	emb := s.cfgMgr.Get().Peripherals.Embedding
	if !emb.Enabled || strings.TrimSpace(emb.BaseURL) == "" ||
		strings.TrimSpace(emb.Model) == "" || strings.TrimSpace(emb.APIKey) == "" {
		return nil
	}
	items, err := s.store.Saved(ctx, account)
	if err != nil {
		return err
	}
	vectors, err := s.store.StickerVectors(ctx, account, emb.BaseURL+"#"+emb.Model, items)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.Removed || item.Description == "" || len(vectors[item.ID]) > 0 {
			continue
		}
		if err := s.store.QueueAnalysis(ctx, account, "embed", item.ID); err != nil {
			return err
		}
	}
	return nil
}
