package webui

import (
	"encoding/json"
	"net/http"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/store"
)

func (s *Server) stickerSettings(w http.ResponseWriter, r *http.Request, q native.ManagementRequest) {
	var err error
	var result any
	defer func() {
		s.logAdmin(r, "native_"+q.Action, err == nil)
		if err != nil {
			writeJSONError(w, 400, "表情设置无效或不可用")
			return
		}
		writeJSON(w, 200, map[string]any{"data": result})
	}()
	switch q.Action {
	case "annotate":
		var items []store.Sticker
		if err = json.Unmarshal(q.Data, &items); err == nil {
			err = s.store.Annotate(r.Context(), q.Account, items)
		}
	case "policy", "save_policy":
		if q.Action == "save_policy" {
			var policy store.StickerPolicy
			if err = json.Unmarshal(q.Data, &policy); err != nil {
				return
			}
			if err = s.store.SaveStickerPolicy(r.Context(), q.Account, q.ID, policy); err != nil {
				return
			}
		}
		var effective, local store.StickerPolicy
		effective, local, err = s.store.StickerPolicy(r.Context(), q.Account, q.ID)
		result = map[string]any{"effective": effective, "local": local}
	}
}
