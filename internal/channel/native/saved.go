package native

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
)

func (a *Adapter) savedRequest(ctx context.Context, ep *endpoint, q ManagementRequest) (any, error) {
	switch q.Action {
	case "sticker_sync":
		return map[string]string{"scope": "saved"}, nil
	case "sticker_download":
		if !safeID(q.ID) {
			return nil, invalid
		}
		return map[string]string{"stickerId": q.ID}, nil
	case "sticker_preview":
		raw, e := a.doJSON(ctx, "GET", a.root()+"custom-stickers/"+url.PathEscape(q.ID), nil, "")
		var item struct {
			ID       string
			Original struct{ ID, State string }
		}
		if e != nil || json.Unmarshal(raw, &item) != nil || item.ID != q.ID || item.Original.State != "available" || !safeID(item.Original.ID) {
			return nil, invalid
		}
		ep.path = "media/" + url.PathEscape(item.Original.ID) + "/content"
	case "sticker_move", "sticker_delete":
		if q.Version == "" || len(q.Version) > 512 || strings.ContainsAny(q.Version, "*\r\n\" ,") {
			return nil, invalid
		}
		if q.Action == "sticker_move" {
			var pos struct {
				After *string `json:"afterId"`
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(q.Data, &fields) != nil || fields["afterId"] == nil || json.Unmarshal(q.Data, &pos) != nil || pos.After != nil && (!safeID(*pos.After) || *pos.After == q.ID) {
				return nil, invalid
			}
			return map[string]any{"position": pos}, nil
		}
	case "sticker_add":
		var src struct{ MessageID, AssetID, PreparationID string }
		if json.Unmarshal(q.Data, &src) != nil {
			return nil, invalid
		}
		if src.PreparationID != "" {
			if !safeID(src.PreparationID) || src.MessageID != "" || src.AssetID != "" {
				return nil, invalid
			}
			raw, e := a.doJSON(ctx, "GET", a.root()+"sticker-preparations/"+url.PathEscape(src.PreparationID), nil, "")
			var job struct{ ID, AccountID, State string }
			if e != nil || json.Unmarshal(raw, &job) != nil || job.ID != src.PreparationID || job.AccountID != q.Account || job.State != "available" && job.State != "succeeded" {
				return nil, invalid
			}
			return map[string]any{"source": map[string]string{"kind": "prepared", "preparationId": src.PreparationID}}, nil
		}
		if !safeID(src.MessageID) || !safeID(src.AssetID) || !safeID(q.ID) {
			return nil, invalid
		}
		msg, e := a.fetchMessage(ctx, src.MessageID)
		if e != nil || msg.ID != src.MessageID || msg.ThreadID != q.ID || msg.Direction != "incoming" || msg.Type != 47 || msg.Recall != nil {
			return nil, invalid
		}
		raw, e := a.doJSON(ctx, "GET", a.root()+"messages/"+url.PathEscape(msg.ID)+"/media", nil, "")
		type asset struct{ ID, Kind string }
		var page struct{ Items []asset }
		if e != nil || json.Unmarshal(raw, &page) != nil && json.Unmarshal(raw, &page.Items) != nil {
			return nil, invalid
		}
		for _, v := range page.Items {
			if v.ID == src.AssetID && v.Kind == "sticker" {
				return map[string]any{"source": map[string]string{"kind": "message", "messageId": msg.ID, "assetId": v.ID}}, nil
			}
		}
		return nil, invalid
	}
	return nil, nil
}
