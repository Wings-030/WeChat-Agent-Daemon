package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/store"
)

func nativeOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && origin.User == nil && origin.Path == "" && origin.RawQuery == "" && origin.Fragment == "" &&
		(origin.Scheme == "https" || origin.Scheme == "http" && r.TLS == nil) && strings.EqualFold(origin.Host, r.Host) &&
		r.Header.Get("Sec-Fetch-Site") != "cross-site" && r.Header.Get("X-Wxagd-Action") == "admin"
}

func (s *Server) nativeManagement(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	reject := func(code int, reason incidentLabel) {
		if s.store != nil {
			s.logAdmin(r, "native_management", false)
		}
		writeJSONError(w, code, reason)
	}
	if !s.isAuthenticated(r) || r.Method != "POST" || !nativeOrigin(r) {
		reject(403, "请求未授权")
		return
	}
	var body struct {
		native.ManagementRequest
		Upload []byte
	}
	limit := int64(65536)
	if r.URL.Path == "/api/native/upload" {
		limit = 14 << 20
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(&struct{}{}) != io.EOF {
		reject(400, "请求格式或大小错误")
		return
	}
	q := body.ManagementRequest
	q.Image = body.Upload
	cfg := s.cfgMgr.Get()
	account := cfg.Channels.Native.AccountID
	if q.Action == "binding" {
		writeJSON(w, 200, map[string]any{"account": account, "preview": s.nativeFn == nil, "enabled": cfg.Channels.Native.Enabled})
		return
	}
	if s.previewNative != nil {
		if q.Account != account || account == "" {
			reject(409, "预览账号不匹配")
			return
		}
		switch q.Action {
		case "policy", "sticker_settings", "sticker_search":
			s.stickerSettings(w, r, q)
			return
		case "contacts", "contact", "requests", "labels", "discover", "profile", "avatar", "own_avatar", "own_cover", "qr", "operations", "poll", "stickers", "sticker_preview":
			result, err := s.previewNative(r.Context(), q)
			if err != nil {
				reject(404, "没有对应的预览数据")
				return
			}
			if img, ok := result.([]byte); ok {
				writeJSON(w, 200, map[string]any{"image": img, "mime": "image/svg+xml"})
				return
			}
			writeJSON(w, 200, map[string]any{"data": result})
		default:
			reject(403, "预览模式不提交微信操作")
		}
		return
	}
	adapter := s.getNativeAdapter()
	if adapter == nil || !cfg.Channels.Native.Enabled || account == "" || account != q.Account {
		reject(409, "Native 账号不可用或已切换")
		return
	}
	switch q.Action {
	case "analysis", "sticker_search", "sticker_settings", "save_sticker_settings", "annotate", "policy", "save_policy":
		s.stickerSettings(w, r, q)
		return
	}
	if q.Action == "forward" {
		var f native.Forward
		if json.Unmarshal(q.Data, &f) != nil || len(f.IDs) < 1 || len(f.IDs) > 100 {
			reject(400, "无效的转发请求")
			return
		}
		logs, e := s.store.ListRecentChatLogs(r.Context(), "native", f.Source, 100)
		allowed := map[string]bool{}
		for _, l := range logs {
			if l.AccountID == account && l.MessageID != "" && !l.Recalled {
				allowed[l.MessageID] = true
			}
		}
		for _, id := range f.IDs {
			if e != nil || !allowed[id] {
				reject(409, "流水已变化或原消息不可用")
				return
			}
		}
	}
	auth := native.Authority{Actor: "admin", Entry: "webui", Account: account, Allowed: native.Read | native.Media | native.Send | native.Admin, Valid: func() bool {
		return s.cfgMgr.Get() == cfg && s.getNativeAdapter() == adapter && s.isAuthenticated(r)
	}}
	out, err := adapter.Manage(r.Context(), auth, q)
	if !auth.Valid() {
		reject(409, "绑定或登录已变化，请查看操作记录")
		return
	}
	if err != nil {
		var msg incidentLabel = "操作失败，请检查目标和权限"
		switch err.Error() {
		case "native result unknown":
			msg = "结果未知，请查询操作记录，勿重复提交"
		case "version conflict":
			msg = "版本冲突，请刷新后再编辑"
		case "native request rejected":
			msg = "微信端拒绝了请求"
		}
		writeJSONError(w, 409, msg)
		return
	}
	if q.Action == "stickers" {
		var snap struct {
			Items                []store.Sticker
			Revision, NextCursor string
		}
		if json.Unmarshal(out.Data, &snap) != nil || snap.Revision == "" || snap.NextCursor != "" || s.store.SyncSaved(r.Context(), account, snap.Items) != nil {
			reject(409, "收藏快照不完整")
			return
		}
		items, e := s.store.Saved(r.Context(), account)
		if e != nil {
			reject(503, "读取收藏失败")
			return
		}
		writeJSON(w, 200, map[string]any{"data": map[string]any{"items": items, "revision": snap.Revision}})
		return
	}
	if out.Image != nil {
		writeJSON(w, 200, map[string]any{"image": out.Image, "mime": http.DetectContentType(out.Image)})
		return
	}
	writeJSON(w, 200, out)
}
