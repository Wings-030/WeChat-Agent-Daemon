package agy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	prompts "wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
	"wechat-agent-daemon/internal/usage"
)

func (a *Adapter) DescribeSticker(ctx context.Context, model string, original []byte) (result store.Sticker, callErr error) {
	if err := a.preflight(ctx, "sticker", model, ""); err != nil {
		return store.Sticker{}, err
	}
	call := a.begin("sticker", model)
	call.turn.Target = usage.TargetFrom(ctx)
	defer func() { a.finish(call, callErr) }()
	var item store.Sticker
	cfg := a.cfgFn()
	cwd, e := os.MkdirTemp("", "wxagd-sticker-")
	if e != nil {
		return item, e
	}
	defer os.RemoveAll(cwd)
	call.stage = "process_start"
	client, e := startACPClient(ctx, a.cmdFactory, cfg.Runtime.Agy.BinaryPath, buildCLIArgs(cfg.Runtime.Agy), cwd, a.denyAll(call), a.logger)
	if e != nil {
		return item, e
	}
	defer client.Close()
	call.stage = "session_new"
	sid, e := client.SessionNew(ctx, cwd, nil, prompts.Join(cfg.Prompts.StickerAnalysis, prompts.StickerAnalysis()))
	if e != nil {
		return item, e
	}
	call.turn.Session = sid
	if isSafeSessionID(sid) {
		defer a.cleanSessionCache(cfg, sid)
		defer a.startUsage(cfg, call).collect(call)
	}
	defer client.SessionClose(ctx, sid)
	call.stage = "set_model"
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
	call.stage = "prompt"
	call.stop, call.usage, e = client.SessionPrompt(ctx, sid, prompts.Text("sticker_request"), images, nil, func(u SessionUpdate) {
		a.observeTool(call, u)
		if u.Type == "agent_message_chunk" && text.Len() < 8192 {
			text.WriteString(u.Text)
		}
	})
	if e != nil {
		return store.Sticker{}, e
	}
	if err := call.checkStop(); err != nil {
		return item, err
	}
	call.stage = "validate"
	if text.Len() > 6000 {
		return item, errLarge
	}
	if json.Unmarshal([]byte(text.String()), &item) != nil || strings.TrimSpace(item.Description) == "" {
		return store.Sticker{}, errInvalid
	}
	return item, nil
}
