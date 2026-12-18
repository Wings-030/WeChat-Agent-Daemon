package webui

import (
	"net/http"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/pipeline"
)

func ownerPairs(cfg *config.Config) [][4]string {
	if v := cfg.Admins.MemoryOwner; v != [4]string{} {
		return [][4]string{v}
	}
	var out [][4]string
	if len(cfg.Admins.WeixinOCIDs) != 1 {
		return out
	}
	for _, id := range cfg.Admins.NativeIDs {
		c := *cfg
		c.Admins.MemoryOwner = [4]string{c.Channels.Native.AccountID, id, c.Channels.WeixinOC.BotID, c.Admins.WeixinOCIDs[0]}
		if pipeline.VerifiedOwner(&c) != "" {
			out = append(out, c.Admins.MemoryOwner)
		}
	}
	return out
}
func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Action string
		Pair   [4]string
	}
	if !s.opsRequest(w, r, &q) {
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	cfg := s.cfgMgr.Get()
	link := cfg.Admins.MemoryOwner == [4]string{}
	valid := link && q.Action == "link" || !link && q.Action == "split"
	match := false
	for _, candidate := range ownerPairs(cfg) {
		if candidate == q.Pair {
			match = true
		}
	}
	ok := false
	action := "owner_split"
	if link {
		action = "owner_link"
	}
	defer func() { s.logAdmin(r, action, ok) }()
	if !valid || !match || s.memory == nil || s.pipeline == nil || !s.pipeline.IsPaused() || s.pipeline.Monitor().Active > 0 {
		writeJSONError(w, 409, "请暂停自动回复，等待当前回合结束并核对绑定")
		return
	}
	if s.memory.PreparePairChange(r.Context(), q.Pair, link) != nil {
		writeJSONError(w, 403, "请确认两端均有管理员私聊记录")
		return
	}
	if s.store.DiscardPairSamples(r.Context(), q.Pair) != nil || s.cfgMgr.Get() != cfg {
		writeJSONError(w, 409, "身份状态已变化，请刷新")
		return
	}
	next := *cfg
	next.Admins.MemoryOwner = [4]string{}
	if link {
		next.Admins.MemoryOwner = q.Pair
	}
	if _, err := s.cfgMgr.SaveAndReload(&next); err != nil {
		writeJSONError(w, 500, "保存身份绑定失败")
		return
	}
	ok = true
	writeJSON(w, 200, map[string]bool{"ok": true})
}
