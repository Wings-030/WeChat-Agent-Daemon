package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	prompts "wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/sticker"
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
	sid, e := client.SessionNew(ctx, cwd, nil, prompts.Join(cfg.Prompts.StickerAnalysis, prompts.StickerAnalysis(sticker.Categories())))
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
	call.stop, call.usage, e = client.SessionPrompt(ctx, sid, prompts.StickerAnalysis(sticker.Categories()), images, nil, func(u SessionUpdate) {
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
	return parseSticker(text.String())
}

func parseSticker(text string) (store.Sticker, error) {
	text = strings.TrimSpace(text)
	if header, body, ok := strings.Cut(text, "\n"); ok && (strings.EqualFold(strings.TrimSpace(header), "```json") || strings.TrimSpace(header) == "```") && strings.HasSuffix(body, "```") {
		text = strings.TrimSpace(strings.TrimSuffix(body, "```"))
	}
	// Only accept annotation fields. Model output cannot set IDs or policy.
	var wire struct {
		Description, Text, Category, Emotion, Scene string
		Tags                                        json.RawMessage
	}
	if json.Unmarshal([]byte(text), &wire) != nil {
		return store.Sticker{}, fmt.Errorf("%w: expected one sticker JSON object with string fields", errInvalid)
	}
	if strings.TrimSpace(wire.Description) == "" {
		return store.Sticker{}, fmt.Errorf("%w: missing sticker description", errInvalid)
	}
	var tags string
	if len(wire.Tags) > 0 && json.Unmarshal(wire.Tags, &tags) != nil {
		var list []string
		if json.Unmarshal(wire.Tags, &list) != nil {
			return store.Sticker{}, fmt.Errorf("%w: expected sticker tags as text or a string list", errInvalid)
		}
		tags = strings.Join(list, ", ")
	}
	return store.Sticker{Description: wire.Description, Text: wire.Text, Category: sticker.Category(wire.Category), Emotion: wire.Emotion, Scene: wire.Scene, Tags: tags}, nil
}
