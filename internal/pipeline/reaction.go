package pipeline

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"strings"

	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/store"
)

func allowedSticker(x store.Sticker, p store.StickerPolicy) bool {
	return !x.Disabled && !x.Removed && (len(*p.Categories) == 0 || slices.Contains(*p.Categories, x.Category))
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, aa, bb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		aa += x * x
		bb += y * y
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return dot / math.Sqrt(aa*bb)
}

func pickSticker(items []store.Sticker, p store.StickerPolicy, recent map[string]bool, hint mcp.Reaction, query []float32, vectors map[string][]float32) string {
	var id string
	var best, total float64
	for _, x := range items {
		if !allowedSticker(x, p) || recent[x.ID] || hint.Category != "" && x.Category != hint.Category {
			continue
		}
		weight := 1.0
		switch p.Mode {
		case "random":
		case "category":
			if hint.Category == "" {
				continue
			}
		case "semantic", "mixed":
			var score float64
			if len(query) > 0 && len(vectors[x.ID]) == len(query) {
				score = cosine(query, vectors[x.ID])
			} else {
				words := strings.ToLower(x.Keywords())
				for _, term := range []string{hint.Emotion, hint.Description, hint.Category} {
					if term != "" && strings.Contains(words, strings.ToLower(term)) {
						score += 0.7
					}
				}
			}
			if score < 0.60 {
				continue
			}
			if p.Mode == "semantic" {
				if score > best {
					best, id = score, x.ID
				}
				continue
			}
			weight = score * float64(max(1, x.Weight))
		default:
			return ""
		}
		total += weight
		if rand.Float64()*total < weight {
			id = x.ID
		}
	}
	return id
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
	items, err := d.e.store.Saved(ctx, d.account)
	if err != nil {
		return err
	}
	var query []float32
	var vectors map[string][]float32
	text := strings.TrimSpace(hint.Emotion + " " + hint.Description)
	if p.Mode == "semantic" || p.Mode == "mixed" {
		if text == "" && hint.Category == "" {
			return &mcp.GatewayError{Code: "invalid_arguments"}
		}
		c := d.e.cfgFn().Peripherals.Embedding
		if c.Enabled && text != "" {
			vectors, _ = d.e.store.StickerVectors(ctx, d.account, c.BaseURL+"#"+c.Model, items)
			if len(vectors) > 0 && d.valid() && !d.e.IsPaused() && ctx.Err() == nil {
				client := memory.NewOpenAICompatEmbedder(c.BaseURL, c.APIKey, c.Model, c.Timeout.Std())
				if v, err := client.Embed(ctx, []string{text}); err == nil && len(v) == 1 {
					query = v[0]
				}
			}
		}
	}
	id := pickSticker(items, p, recent, hint, query, vectors)
	if id == "" {
		return &mcp.GatewayError{Code: "not_found"}
	}
	return d.queue(ctx, mcp.SendStickerRequest{ChatID: chat, SourceKind: "saved", StickerID: id})
}
