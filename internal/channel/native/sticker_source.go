package native

import (
	"context"
	"encoding/json"
	"net/url"
	"time"
	"wechat-agent-daemon/internal/mcp"
)

// CheckSticker verifies ownership against this adapter, not an agent-provided account.
func (a *Adapter) CheckSticker(ctx context.Context, account string, r mcp.SendStickerRequest) error {
	if account != a.cfg.AccountID || !a.cfg.Enabled {
		return denied
	}
	get := func(path string, dst any) bool {
		raw, err := a.doJSON(ctx, "GET", a.root()+path, nil, "")
		return err == nil && json.Unmarshal(raw, dst) == nil
	}
	switch r.SourceKind {
	case "saved":
		var item struct{ ID string }
		if !safeID(r.StickerID) || r.PackID != "" || r.PreparedID != "" || !get("custom-stickers/"+url.PathEscape(r.StickerID), &item) || item.ID != r.StickerID {
			return invalid
		}
	case "pack":
		if !safeID(r.PackID) || !safeID(r.StickerID) || r.PreparedID != "" {
			return invalid
		}
		var list struct{ Items []stickerItem }
		if !get("sticker-packs?membership=added", &list) {
			return invalid
		}
		for _, pack := range list.Items {
			if pack.ID != r.PackID {
				continue
			}
			var item stickerItem
			if get("sticker-packs/"+url.PathEscape(r.PackID)+"/stickers/"+url.PathEscape(r.StickerID), &item) && item.ID == r.StickerID && item.Pack == r.PackID {
				return nil
			}
		}
		return invalid
	case "prepared":
		if !safeID(r.PreparedID) || r.StickerID != "" || r.PackID != "" {
			return invalid
		}
		var job struct {
			ID, AccountID, State string
			Result               struct {
				ID        string
				ExpiresAt *time.Time
			}
		}
		if !get("sticker-preparations/"+url.PathEscape(r.PreparedID), &job) || job.AccountID != account || job.ID != r.PreparedID && job.Result.ID != r.PreparedID || job.State != "available" && job.State != "succeeded" || job.Result.ExpiresAt != nil && !time.Now().Before(*job.Result.ExpiresAt) {
			return invalid
		}
	default:
		return invalid
	}
	return nil
}
