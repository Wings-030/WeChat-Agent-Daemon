package native

import (
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"wechat-agent-daemon/internal/mcp"
)

type stickerItem struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Caption string `json:"caption,omitempty"`
	Pack    string `json:"packId,omitempty"`
}

func (a *Adapter) NativeAction(ctx context.Context, r mcp.NativeRequest) (any, error) {
	base := "/v1/accounts/" + url.PathEscape(a.cfg.AccountID) + "/"
	path := "custom-stickers"
	switch r.Tool {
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
	if job.State == "succeeded" {
		id := job.Result.ID
		if id == "" {
			id = job.ID
		}
		out["prepared_id"] = id
	}
	return out, nil
}
