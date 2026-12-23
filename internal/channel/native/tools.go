package native

import (
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"wechat-agent-daemon/internal/mcp"
)

type stickerItem struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Caption     string `json:"caption,omitempty"`
	Pack        string `json:"packId,omitempty"`
	Description string `json:"description,omitempty"`
	Emotion     string `json:"emotion,omitempty"`
}

func (a *Adapter) NativeAction(ctx context.Context, r mcp.NativeRequest) (any, error) {
	base := "/v1/accounts/" + url.PathEscape(a.cfg.AccountID) + "/"
	path := "custom-stickers"
	switch r.Tool {
	case "wechat_search_messages":
		return a.searchMessages(ctx, r.Chat, 50, r.Query)
	case "wechat_get_contact", "wechat_get_chat", "wechat_group_members", "wechat_get_group":
		return a.directory(ctx, base, r)
	case "wechat_download_media", "wechat_recall_message":
		return a.messageAction(ctx, base, r)
	case "wechat_send_video", "wechat_send_media_batch":
		return a.sendAlbum(ctx, r)
	case "wechat_send_share", "wechat_send_contact_card", "wechat_group_note", "wechat_pat":
		if r.Tool == "wechat_pat" && strings.HasSuffix(r.Chat, "@chatroom") {
			if !a.groupMember(ctx, r.Chat, r.Body["userId"]) || !r.Valid() {
				return nil, denied
			}
		}
		body := map[string]any{}
		for k, v := range r.Body {
			body[k] = v
		}
		return a.submitSend(ctx, body, r.Body["kind"])
	case "wechat_list_sticker_packs":
		path = "sticker-packs?membership=added"
	case "wechat_list_stickers":
		if r.Pack != "" {
			path = "sticker-packs/" + url.PathEscape(r.Pack) + "/stickers"
		}
	case "wechat_prepare_sticker":
		return a.prepareSticker(ctx, base+"sticker-preparations", r)
	default:
		return nil, &mcp.GatewayError{Code: "unsupported"}
	}
	raw, err := a.doJSON(ctx, "GET", base+path, nil, "")
	if err != nil {
		return nil, err
	}
	var result struct {
		Items []stickerItem `json:"items"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if path == "custom-stickers" && a.store != nil {
		saved, err := a.store.Saved(ctx, a.cfg.AccountID)
		if err != nil {
			return nil, err
		}
		byID := make(map[string]int, len(result.Items))
		for i, item := range result.Items {
			byID[item.ID] = i
		}
		for _, item := range saved {
			if i, ok := byID[item.ID]; ok && !item.Removed && !item.Disabled {
				result.Items[i].Description = item.Description
				result.Items[i].Emotion = item.Emotion
			}
		}
	}
	return result, nil
}
func (a *Adapter) prepareSticker(ctx context.Context, path string, r mcp.NativeRequest) (any, error) {
	var raw []byte
	var err error
	if r.Job != "" {
		raw, err = a.doJSON(ctx, "GET", path+"/"+url.PathEscape(r.Job), nil, "")
	} else {
		source, errUpload := a.uploadFile(ctx, r.Path, filepath.Base(r.Path))
		if errUpload != nil {
			return nil, errUpload
		}
		if !r.Valid() {
			a.deleteUploadBestEffort(source)
			return nil, context.Canceled
		}
		raw, err = a.doJSON(ctx, "POST", path, map[string]any{"sourceId": source, "fit": true}, newIdempotencyKey("prep"))
	}
	if err != nil {
		return nil, err
	}
	var job struct {
		ID     string `json:"id"`
		State  string `json:"state"`
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err = json.Unmarshal(raw, &job); err != nil || job.ID == "" || r.Job != "" && job.ID != r.Job {
		return nil, &mcp.GatewayError{Code: "not_found"}
	}
	out := map[string]string{"job_id": job.ID, "state": job.State}
	if job.State == "available" || job.State == "succeeded" {
		id := job.Result.ID
		if id == "" {
			id = job.ID
		}
		out["prepared_id"] = id
	}
	return out, nil
}

func (a *Adapter) sendAlbum(ctx context.Context, r mcp.NativeRequest) (mcp.SendResult, error) {
	var items []map[string]string
	submitted := false
	defer func() {
		if !submitted {
			for _, item := range items {
				a.deleteUploadBestEffort(item["sourceId"])
			}
		}
	}()
	for _, src := range r.Media {
		if !r.Valid() {
			return mcp.SendResult{}, context.Canceled
		}
		id, err := a.uploadFile(ctx, src.Path, filepath.Base(src.Path))
		if err != nil {
			return mcp.SendResult{}, err
		}
		items = append(items, map[string]string{"kind": src.Kind, "sourceId": id})
	}
	if len(items) == 0 || !r.Valid() {
		return mcp.SendResult{}, context.Canceled
	}
	body := map[string]any{"threadId": r.Chat, "kind": "media_batch", "items": items, "asSet": len(items) >= 3}
	if len(items) == 1 {
		body = map[string]any{"threadId": r.Chat, "kind": "video", "sourceId": items[0]["sourceId"]}
	}
	res, err := a.submitSend(ctx, body, "media")
	submitted = res.Status != "failed" && res.Status != "cancelled"
	return res, err
}
