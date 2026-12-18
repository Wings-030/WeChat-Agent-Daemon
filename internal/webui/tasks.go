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
		for i, t := range tasks {
			tasks[i].Prompt = filter.Redact(t.Prompt)
			if !mcp.ScheduleAllowed(cfg, t.Target) || t.Profile != string(runtime.ProfileAdminPrivate) || !memory.SafeInput(t.Prompt) {
				tasks[i].Prompt = "正文受限"
			}
		}
		zone, offset := time.Now().Zone()
		result = map[string]any{"tasks": tasks, "more": more, "zone": zone, "offset": offset}
	case "history":
		result, err = s.store.TaskRuns(ctx, q.ID)
	case "create":
		t := scheduler.Target{Channel: q.Channel, Chat: q.Chat, Owner: q.Chat, Account: cfg.Channels.Native.AccountID}
		if t.Channel == "weixinoc" {
			t.Account = cfg.Channels.WeixinOC.BotID
		}
		group := strings.HasSuffix(t.Chat, "@chatroom")
		if group && len(cfg.Admins.NativeIDs) > 0 {
			t.Owner = cfg.Admins.NativeIDs[0]
		}
		t.Profile = string(runtime.DetermineProfile(cfg.Admins, t.Channel, t.Owner, group))
		q.Prompt = strings.TrimSpace(q.Prompt)
		if !mcp.ScheduleAllowed(cfg, t) || q.Prompt == "" || len(q.Prompt) > 4096 || !memory.SafeInput(q.Prompt) {
			s.logAdmin(r, "schedule_create", false)
			writeJSONError(w, 403, "请检查提示词，并选择管理员私聊或已授权的会话")
			return
		}
		_, err = s.store.CreateTask(ctx, t, q.Prompt, q.At, q.Cron, time.Now())
	case "pause", "resume", "run", "delete":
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
