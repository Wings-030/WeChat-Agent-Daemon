package pipeline

import (
	"context"
	"slices"
	"strings"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/sticker"
	"wechat-agent-daemon/internal/store"
)

func allowedSticker(x store.Sticker, p store.StickerPolicy) bool {
	return !x.Disabled && !x.Removed && (p.Categories == nil || len(*p.Categories) == 0 || slices.Contains(*p.Categories, x.Category))
}

func rankStickers(items []store.Sticker, p store.StickerPolicy, recent map[string]bool, hint mcp.Reaction, query []float32, vectors map[string][]float32) sticker.Results {
	var candidates []sticker.Item
	for _, item := range items {
		if allowedSticker(item, p) && !recent[item.ID] {
			candidates = append(candidates, item)
		}
	}
	return sticker.Rank(candidates, p.Mode, hint.Emotion, hint.Description, hint.Category, query, vectors)
}

// SearchStickers shares read-only selection between delivery and the console.
// It has no access to the outbound channel or the turn queue.
func SearchStickers(ctx context.Context, db *store.Store, account string, c config.PeripheralHTTPConfig, p store.StickerPolicy, recent map[string]bool, hint mcp.Reaction) (sticker.Results, error) {
	items, err := db.Saved(ctx, account)
	if err != nil {
		return sticker.Results{}, err
	}
	var vectors map[string][]float32
	var query []float32
	status := "disabled"
	text := strings.TrimSpace(hint.Emotion + " " + hint.Description)
	if p.Mode == "semantic" || p.Mode == "mixed" {
		if text == "" && hint.Category == "" {
			return sticker.Results{}, &mcp.GatewayError{Code: "invalid_arguments"}
		}
		if c.Enabled && text != "" {
			vectors, _, err = db.SearchVectors(ctx, account, c.BaseURL+"#"+c.Model, items)
			switch {
			case err != nil:
				status = "index_error"
			case len(vectors) == 0:
				status = "missing"
			default:
				client := memory.NewOpenAICompatEmbedder(c.BaseURL, c.APIKey, c.Model, c.Timeout.Std())
				v, err := client.Embed(ctx, []string{text})
				if err != nil || len(v) != 1 {
					status = "query_failed"
				} else {
					query = v[0]
					status = "dimension_mismatch"
					for _, vec := range vectors {
						if len(vec) == len(query) {
							status = "ready"
							break
						}
					}
				}
			}
		}
	}
	if ctx.Err() != nil {
		return sticker.Results{}, ctx.Err()
	}
	result := rankStickers(items, p, recent, hint, query, vectors)
	result.VectorStatus = status
	return result, nil
}

func (d *delivery) react(ctx context.Context, hint mcp.Reaction) error {
	chat := hint.ChatID
	if chat == "" {
		chat = d.chat
	}
	if chat != d.chat && !d.allowTargets {
		return context.Canceled
	}
	p, _, err := d.e.store.StickerPolicy(ctx, d.account, chat)
	if err != nil || !*p.Enabled || p.Mode == "exact" || !d.valid() || d.e.IsPaused() {
		return &mcp.GatewayError{Code: "permission_denied"}
	}
	recent, cooling, err := d.e.store.RecentStickers(ctx, d.account, chat, p)
	if err != nil || cooling {
		return &mcp.GatewayError{Code: "rate_limited"}
	}
	d.mu.Lock()
	if d.closed || d.failed != nil {
		d.mu.Unlock()
		return context.Canceled
	}
	count := 0
	for _, r := range d.stickers {
		if r.ChatID == chat {
			count++
			if *p.Recent > 0 {
				recent[stickerKey(r)] = true
			}
		}
	}
	if count >= *p.Limit || (d.modes[chat] != "" && d.modes[chat] != p.Mode) {
		d.mu.Unlock()
		return &mcp.GatewayError{Code: "rate_limited"}
	}
	d.modes[chat] = p.Mode
	d.mu.Unlock()
	if !d.valid() || d.e.IsPaused() {
		return context.Canceled
	}
	var emb config.PeripheralHTTPConfig
	if p.Mode == "semantic" || p.Mode == "mixed" {
		emb = d.e.cfgFn().Peripherals.Embedding
	}
	result, err := SearchStickers(ctx, d.e.store, d.account, emb, p, recent, hint)
	if err != nil {
		return err
	}
	id := result.Choose(p.Mode)
	if d.e.logger != nil {
		top := 0.0
		if len(result.Matches) > 0 {
			top = result.Matches[0].Score
		}
		d.e.logger.Info("sticker selection", "mode", p.Mode, "candidates", result.Candidates, "best", top, "threshold", result.Threshold, "vectors", result.VectorStatus, "matched", id != "")
	}
	if id == "" {
		return &mcp.GatewayError{Code: "sticker_no_match"}
	}
	return d.queue(ctx, mcp.SendStickerRequest{ChatID: chat, SourceKind: "saved", StickerID: id})
}
