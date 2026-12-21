package webui

import (
	"net/http"
	"time"
	"wechat-agent-daemon/internal/config"
)

func (s *Server) snapshots(w http.ResponseWriter, r *http.Request) {
	var q struct{ Action, ID, Interval string }
	if !s.opsRequest(w, r, &q) {
		return
	}
	if s.backups == nil {
		writeJSONError(w, 503, "备份服务不可用")
		return
	}
	var err error
	switch q.Action {
	case "list":
	case "interval":
		d, e := time.ParseDuration(q.Interval)
		if e != nil || d != 0 && d < time.Hour {
			writeJSONError(w, 400, "请输入至少一小时的间隔，或关闭自动备份")
			return
		}
		s.configMu.Lock()
		next := cloneConfig(s.cfgMgr.Get())
		next.Daemon.BackupInterval = config.Duration(d)
		_, err = s.cfgMgr.SaveAndReload(next)
		s.configMu.Unlock()
	case "create":
		_, err = s.backups.Create(r.Context())
	case "verify":
		err = s.backups.Verify(r.Context(), q.ID)
	default:
		writeJSONError(w, 400, "未知操作")
		return
	}
	if q.Action != "list" {
		s.logAdmin(r, "backup_"+q.Action, err == nil)
	}
	if err != nil {
		labels := map[string]incidentLabel{"interval": "保存备份间隔失败", "create": "创建备份失败", "verify": "校验备份失败"}
		writeDynamicError(w, 409, labels[q.Action], "操作失败，请检查快照、磁盘空间或稍后重试")
		return
	}
	items, err := s.backups.List()
	if err != nil {
		writeJSONError(w, 503, "无法读取备份目录")
		return
	}
	writeJSON(w, 200, map[string]any{"cleanup": s.sandbox.LastCleanup(), "sizes": s.backups.Sizes(), "hours": time.Duration(s.cfgMgr.Get().Daemon.BackupInterval).Hours(), "root": s.backups.Root, "failure": s.backups.LastFailure(), "items": items})
}
