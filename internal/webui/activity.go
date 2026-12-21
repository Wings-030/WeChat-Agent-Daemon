package webui

import (
	"net/http"
	"time"
	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/pipeline"
	"wechat-agent-daemon/internal/runtime"
)

type activityRow struct {
	When                time.Time
	Name, Detail, State string
	NativeID            string `json:"nativeId,omitempty"`
}

func (s *Server) activity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "GET" || s.store == nil {
		writeJSONError(w, 405, "不可用")
		return
	}
	q := r.URL.Query()
	ctx := r.Context()
	cfg := s.cfgMgr.Get()
	filter := logging.NewSecretRegistry(cfg.Secrets()...)
	var rows []activityRow
	fail := func() { writeJSONError(w, 503, "记录暂不可用") }
	switch q.Get("view") {
	case "errors":
		var since int64
		switch q.Get("hours") {
		case "1", "24", "168":
			period, _ := time.ParseDuration(q.Get("hours") + "h")
			since = time.Now().Add(-period).UnixMilli()
		}
		entries, err := s.store.Incidents(ctx, since, q.Get("feature"), q.Get("model"), q.Get("category"))
		if err != nil {
			fail()
			return
		}
		filters, err := s.store.IncidentFilters(ctx)
		if err != nil || s.cfgMgr.Get() != cfg {
			fail()
			return
		}
		for j := range entries {
			i := &entries[j]
			i.Tool = filter.Redact(i.Tool)
			i.Model = filter.Redact(i.Model)
			i.Reason = filter.Redact(i.Reason)
		}
		for k, values := range filters {
			for j, v := range values {
				filters[k][j] = filter.Redact(v)
			}
		}
		writeJSON(w, 200, map[string]any{"rows": entries, "filters": filters})
		return
	case "messages":
		ch, chat := q.Get("channel"), q.Get("chat")
		_, err := s.store.GetChatSession(ctx, ch, chat)
		if err != nil {
			writeJSONError(w, 404, "未找到会话")
			return
		}
		logs, err := s.store.ListRecentChatLogs(ctx, ch, chat, 100)
		if err != nil {
			fail()
			return
		}
		private := runtime.IsAdmin(cfg.Admins, ch, chat, false)
		for i := len(logs) - 1; i >= 0; i-- {
			l := logs[i]
			body := "正文受限"
			if (private || s.previewNative != nil) && memory.SafeInput(l.Content) {
				body = filter.Redact(l.Content)
				if s.previewNative != nil {
					body = l.SenderName + " · " + body
				}
			}
			id := ""
			if ch == "native" && l.AccountID != "" && l.AccountID == cfg.Channels.Native.AccountID && !l.Recalled {
				id = l.MessageID
			}
			rows = append(rows, activityRow{l.OccurredAt, l.MsgType, body, l.Direction, id})
		}
	case "memory":
		if s.memory == nil {
			fail()
			return
		}
		entries, err := s.memory.ListAudit(ctx, memory.OwnerAccess("webui"), 100)
		if err != nil {
			fail()
			return
		}
		for _, e := range entries {
			rows = append(rows, activityRow{e.CreatedAt, e.Action, "记忆操作", e.MemoryID, ""})
		}
	case "tools", "denied":
		decision := ""
		if q.Get("view") == "denied" {
			decision = "denied"
		}
		entries, err := s.store.ListAuditLogs(ctx, 100, decision)
		if err != nil {
			fail()
			return
		}
		for _, e := range entries {
			rows = append(rows, activityRow{e.CreatedAt, filter.Redact(e.ToolName), filter.Redact(e.Channel + " · " + e.ChatID + " · " + e.Reason + " · " + (time.Duration(e.DurationMS) * time.Millisecond).String()), e.Decision, ""})
		}
	default:
		writeJSONError(w, 400, "无效视图")
		return
	}
	if s.cfgMgr.Get() != cfg {
		fail()
		return
	}
	writeJSON(w, 200, map[string]any{"preview": s.previewNative != nil, "rows": rows, "account": cfg.Channels.Native.AccountID})
}

func (s *Server) exportMemory(w http.ResponseWriter, r *http.Request) {
	if !s.opsRequest(w, r, &struct{}{}) {
		return
	}
	cfg := s.cfgMgr.Get()
	if s.memory == nil {
		s.logAdmin(r, "memory_export", false)
		writeJSONError(w, 503, "记忆库未启用")
		return
	}
	data, err := s.memory.Export(r.Context(), pipeline.VerifiedOwner(cfg))
	filter := logging.NewSecretRegistry(cfg.Secrets()...)
	for i := range data {
		data[i].Content = filter.Redact(data[i].Content)
	}
	ok := err == nil && s.cfgMgr.Get() == cfg
	s.logAdmin(r, "memory_export", ok)
	if !ok {
		writeJSONError(w, 409, "导出失败，请检查配置或导出大小")
		return
	}
	writeJSON(w, 200, data)
}
