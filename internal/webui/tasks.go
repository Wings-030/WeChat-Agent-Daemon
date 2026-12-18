package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
)

func (s *Server) opsRequest(w http.ResponseWriter, r *http.Request, body any) bool {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "POST" || r.Header.Get("X-Wxagd-Action") != "admin" || s.store == nil {
		writeJSONError(w, 403, "请求未授权")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	d.DisallowUnknownFields()
	if d.Decode(body) != nil || d.Decode(&struct{}{}) != io.EOF {
		writeJSONError(w, 400, "请求格式错误")
		return false
	}
	return true
}
func (s *Server) logAdmin(r *http.Request, action string, ok bool) {
	decision := "denied"
	if ok {
		decision = "allowed"
	}
	_, err := s.store.RecordAudit(r.Context(), store.AuditLog{Channel: "webui", Profile: "admin_private", ToolName: action, Decision: decision})
	if err != nil {
		s.logger.Warn("admin audit unavailable")
	}
}
func (s *Server) tasks(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Action, ID, Channel, Chat, Prompt, At, Cron string
		Offset                                      int
	}
	if !s.opsRequest(w, r, &q) {
		return
	}
	ctx := r.Context()
	cfg := s.cfgMgr.Get()
	var result any
	var err error
	switch q.Action {
	case "preview":
		var next int64
		now := time.Now()
		if q.At != "" {
			var local time.Time
			local, err = time.ParseInLocation("2006-01-02T15:04", q.At, time.Local)
			if err != nil || local.Format("2006-01-02T15:04") != q.At {
				writeJSONError(w, 400, "请选择有效的服务器时间")
				return
			}
			q.At = local.Format(time.RFC3339)
		}
		next, err = scheduler.Next(now, q.At, q.Cron)
		result = map[string]any{"at": q.At, "next": time.UnixMilli(next).Format("2006-01-02 15:04 MST -07:00")}
	case "list":
		if q.Offset < 0 {
			writeJSONError(w, 400, "无效页码")
			return
		}
		var tasks []scheduler.Task
		tasks, err = s.store.TaskPage(ctx, q.Offset)
		more := len(tasks) > 30
		if more {
			tasks = tasks[:30]
		}
		filter := logging.NewSecretRegistry(cfg.Secrets()...)
		dates := map[string]string{}
		for i, t := range tasks {
			dates[t.ID] = time.UnixMilli(t.Next).Format("2006-01-02 15:04 MST -07:00")
			tasks[i].Prompt = filter.Redact(t.Prompt)
			if !mcp.ScheduleAllowed(cfg, t.Target) || t.Profile != string(runtime.ProfileAdminPrivate) || !memory.SafeInput(t.Prompt) {
				tasks[i].Prompt = "正文受限"
			}
		}
		zone, offset := time.Now().Zone()
		result = map[string]any{"tasks": tasks, "dates": dates, "more": more, "zone": zone, "offset": offset}
	case "history":
		result, err = s.store.TaskRuns(ctx, q.ID)
	case "edit":
		t, e := s.store.TaskByID(ctx, q.ID)
		q.Prompt = strings.TrimSpace(q.Prompt)
		if e != nil || !mcp.ScheduleAllowed(cfg, t.Target) || t.Profile != string(runtime.ProfileAdminPrivate) || !memory.SafeInput(t.Prompt) || logging.NewSecretRegistry(cfg.Secrets()...).Redact(t.Prompt) != t.Prompt || q.Prompt == "" || len(q.Prompt) > 4096 || !memory.SafeInput(q.Prompt) {
			s.logAdmin(r, "schedule_edit", false)
			writeJSONError(w, 403, "无法编辑该任务，请检查权限与内容")
			return
		}
		_, err = s.store.EditTask(ctx, t, q.Prompt, q.At, q.Cron, time.Now())
	case "create":
		t := scheduler.Target{Channel: q.Channel, Chat: q.Chat, Owner: q.Chat, Account: cfg.Channels.Native.AccountID}
		if t.Channel == "weixinoc" {
			t.Account = cfg.Channels.WeixinOC.BotID
		}
		group := strings.HasSuffix(t.Chat, "@chatroom")
		if t.Channel == "native" && runtime.DetermineProfile(cfg.Admins, t.Channel, t.Chat, group) != runtime.ProfileAdminPrivate {
			if len(cfg.Admins.NativeIDs) == 0 {
				writeJSONError(w, 403, "请先绑定微信管理员")
				return
			}
			t.Owner = cfg.Admins.NativeIDs[0]
		}
		t.Profile = string(runtime.DetermineProfile(cfg.Admins, t.Channel, t.Chat, group))
		q.Prompt = strings.TrimSpace(q.Prompt)
		if !mcp.ScheduleAllowed(cfg, t) || q.Prompt == "" || len(q.Prompt) > 4096 || !memory.SafeInput(q.Prompt) {
			s.logAdmin(r, "schedule_create", false)
			writeJSONError(w, 403, "请检查提示词，并选择管理员私聊或已授权的会话")
			return
		}
		_, err = s.store.CreateTaskFrom(ctx, t, q.Prompt, q.At, q.Cron, time.Now(), "web")
	case "pause", "resume", "run", "delete":
		if q.Action == "run" {
			t, e := s.store.TaskByID(ctx, q.ID)
			if e != nil || !mcp.ScheduleAllowed(cfg, t.Target) || t.Profile != string(runtime.ProfileAdminPrivate) || !memory.SafeInput(t.Prompt) {
				s.logAdmin(r, "schedule_run", false)
				writeJSONError(w, 403, "无法核对任务内容或权限")
				return
			}
		}
		err = s.store.ManageTask(ctx, q.ID, q.Action)
	default:
		writeJSONError(w, 400, "未知操作")
		return
	}
	if q.Action != "list" && q.Action != "history" {
		s.logAdmin(r, "schedule_"+q.Action, err == nil)
	}
	if err != nil {
		writeJSONError(w, 400, "请检查时间、Cron 表达式或任务状态")
		return
	}
	writeJSON(w, 200, result)
}
