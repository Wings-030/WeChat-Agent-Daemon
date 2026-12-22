package webui

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"wechat-agent-daemon/internal/channel/weixinoc"
)

func (s *Server) handleWeixinOCQRStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	oc := s.getWeixinOCAdapter()
	if oc == nil {
		// Create temporary client using current config for QR retrieval.
		oc = weixinoc.New(weixinoc.Options{Config: s.cfgMgr.Get().Channels.WeixinOC, Logger: s.logger})
	}
	sess, err := oc.GetLoginQRCode(r.Context())
	if err != nil {
		writeDynamicError(w, http.StatusBadGateway, "获取登录二维码失败", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleWeixinOCQRPoll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	qrCode := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/channels/weixinoc/qr/"))
	if qrCode == "" {
		writeJSONError(w, http.StatusBadRequest, "missing qrcode")
		return
	}
	oc := s.getWeixinOCAdapter()
	if oc == nil {
		oc = weixinoc.New(weixinoc.Options{Config: s.cfgMgr.Get().Channels.WeixinOC, Logger: s.logger})
	}
	st, botTok, botID, userID, baseURL, err := oc.PollQRCodeStatus(r.Context(), qrCode)
	if err != nil {
		writeDynamicError(w, http.StatusBadGateway, "查询扫码状态失败", err.Error())
		return
	}
	// If confirmed, persist new credentials safely via SaveAndReload without exposing token back to browser.
	if st == "confirmed" {
		userID = strings.TrimSpace(userID)
		if strings.TrimSpace(botTok) == "" || strings.TrimSpace(botID) == "" || userID == "" || strings.HasSuffix(userID, "@chatroom") {
			writeJSONError(w, http.StatusBadGateway, "扫码结果缺少有效的机器人或管理员身份，请重新扫码")
			return
		}
		s.configMu.Lock()
		defer s.configMu.Unlock()
		next := cloneConfig(s.cfgMgr.Get())
		next.Admins.WeixinOCIDs = []string{userID}
		next.Channels.WeixinOC.BotToken = botTok
		next.Channels.WeixinOC.BotID = botID
		if baseURL != "" {
			next.Channels.WeixinOC.BaseURL = baseURL
		}
		if _, err := s.cfgMgr.SaveAndReload(next); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "无法保存扫码凭据与管理员绑定")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": st,
		"botId":  botID,
		"userId": userID,
	})
}

func (s *Server) handleWeixinOCToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if s.cfgMgr != nil {
		s.configMu.Lock()
		defer s.configMu.Unlock()
		next := cloneConfig(s.cfgMgr.Get())
		next.Channels.WeixinOC.Enabled = req.Enabled
		if _, err := s.cfgMgr.SaveAndReload(next); err != nil {
			writeDynamicError(w, http.StatusBadRequest, "保存渠道配置失败", err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": req.Enabled})
}

func (s *Server) getWeixinOCAdapter() *weixinoc.Adapter {
	if s.weixinocFn == nil {
		return nil
	}
	return s.weixinocFn()
}
