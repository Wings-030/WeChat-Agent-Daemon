package webui

import (
	"net/http"
	"time"
)

func (s *Server) snapshots(w http.ResponseWriter, r *http.Request) {
	var q struct{ Action, ID string }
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
		writeJSONError(w, 409, "操作失败，请检查快照、磁盘空间或稍后重试")
		return
	}
	items, err := s.backups.List()
	if err != nil {
		writeJSONError(w, 503, "无法读取备份目录")
		return
	}
	writeJSON(w, 200, map[string]any{"cleanup": s.sandbox.LastCleanup(), "sizes": s.backups.Sizes(), "interval": time.Duration(s.cfgMgr.Get().Daemon.BackupInterval).String(), "items": items})
}
