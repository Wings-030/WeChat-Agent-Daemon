package webui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/pipeline"
)

func (s *Server) handleMemory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "仅支持 POST")
		return
	}
	var req struct {
		Query  string
		Offset int
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || req.Offset < 0 || req.Offset > 1000000 {
		writeJSONError(w, 400, "无效的查询")
		return
	}
	if s.memory == nil || s.store == nil {
		writeJSONError(w, 503, "记忆库不可用")
		return
	}
	cfg := s.cfgMgr.Get()
	pending, err := s.store.PendingLearning(r.Context())
	if err != nil {
		writeJSONError(w, 500, "读取整理进度失败")
		return
	}
	center, err := s.memory.Inspect(r.Context(), pipeline.VerifiedPair(cfg), strings.TrimSpace(req.Query), req.Offset)
	if err != nil || cfg != s.cfgMgr.Get() {
		writeJSONError(w, 503, "记忆查询失败，请刷新")
		return
	}
	writeJSON(w, 200, map[string]any{"center": center, "pending": pending, "pairs": ownerPairs(cfg), "paired": cfg.Admins.MemoryOwner != [4]string{}})
}

func (s *Server) handleMemoryGraph(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "仅支持 POST")
		return
	}
	var req struct{}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSONError(w, 400, "无效的查询")
		return
	}
	if s.memory == nil || s.store == nil {
		writeJSONError(w, 503, "记忆库不可用")
		return
	}
	cfg := s.cfgMgr.Get()
	pending, err := s.store.PendingLearning(r.Context())
	if err != nil {
		writeJSONError(w, 500, "读取整理进度失败")
		return
	}
	graph, err := s.memory.Graph(r.Context(), pipeline.VerifiedPair(cfg))
	if err != nil || cfg != s.cfgMgr.Get() {
		writeJSONError(w, 503, "记忆星图加载失败，请刷新")
		return
	}
	writeJSON(w, 200, map[string]any{"graph": graph, "pending": pending, "pairs": ownerPairs(cfg), "paired": cfg.Admins.MemoryOwner != [4]string{}})
}

func (s *Server) handleMemoryChange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, "仅支持 POST")
		return
	}
	if s.memory == nil || r.Header.Get("X-Wxagd-Action") != "memory" {
		writeJSONError(w, 403, "请求未授权")
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	var change memory.CenterChange
	if dec.Decode(&change) != nil {
		writeJSONError(w, 400, "无效的操作")
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	err := s.memory.ChangePrivate(r.Context(), pipeline.VerifiedPair(s.cfgMgr.Get()), change)
	if errors.Is(err, memory.ErrPendingConfirmation) {
		writeJSONError(w, 409, "与已有偏好冲突，已暂停召回。请核实并更正原记录。")
		return
	}
	if err != nil {
		writeJSONError(w, 403, "操作未完成，请核对身份、内容及记录版本")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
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
