package agy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	prompts "wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

func (a *Adapter) DescribeSticker(ctx context.Context, model string, original []byte) (result store.Sticker, callErr error) {
	if err := a.checkQuota(ctx, model); err != nil {
		return store.Sticker{}, err
	}
	call := a.begin("sticker", model)
	defer func() { a.finish(call, callErr) }()
	var item store.Sticker
	cfg := a.cfgFn()
	cwd, e := os.MkdirTemp("", "wxagd-sticker-")
	if e != nil {
		return item, e
	}
	defer os.RemoveAll(cwd)
	client, e := startACPClient(ctx, a.cmdFactory, cfg.Runtime.Agy.BinaryPath, buildCLIArgs(cfg.Runtime.Agy), cwd, func(context.Context, PermissionParams) bool { return false }, a.logger)
	if e != nil {
		return item, e
	}
	defer client.Close()
	sid, e := client.SessionNew(ctx, cwd, nil, prompts.Join(cfg.Prompts.StickerAnalysis, prompts.Text("sticker")))
	if e != nil {
		return item, e
	}
	if isSafeSessionID(sid) {
		defer a.cleanSessionCache(cfg, sid)
	}
	defer client.SessionClose(ctx, sid)
	if model != "" {
		if e = client.SessionSetModel(ctx, sid, model); e != nil {
			return item, e
		}
	}
	images := []runtime.ImageInput{{MimeType: http.DetectContentType(original), Data: original}}
	var text strings.Builder
	if a.QuotaBlocked(model) {
		return store.Sticker{}, errQuotaPaused
	}
	_, call.usage, e = client.SessionPrompt(ctx, sid, "Analyze this sticker.", images, nil, func(u SessionUpdate) {
		if u.Type == "agent_message_chunk" && text.Len() < 8192 {
			text.WriteString(u.Text)
		}
	})
	if errors.Is(e, runtime.ErrQuotaExceeded) {
		return store.Sticker{}, e
	}
	if e != nil || text.Len() > 6000 || json.Unmarshal([]byte(text.String()), &item) != nil || strings.TrimSpace(item.Description) == "" {
		return store.Sticker{}, errors.New("sticker classification failed")
	}
	return item, nil
}
