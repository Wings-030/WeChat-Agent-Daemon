package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/config"
)

// Discovery may run while replies are disabled. Never start an event loop here.
func (s *Server) nativeAccounts(w http.ResponseWriter, r *http.Request, c config.NativeChannelConfig) ([]native.AccountStatus, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if s.previewNative != nil || c.ValidateEndpoint() != nil || (!c.UsesLocalToken() && c.Token == "") {
		writeJSONError(w, 400, "无法连接 Agent WeChat，请检查本机服务")
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	items, err := native.New(native.Options{Config: c}).Accounts(ctx)
	if err != nil {
		writeDynamicError(w, 502, "获取微信账号失败", err.Error())
		return nil, false
	}
	return items, true
}

func (s *Server) handleNativeAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, 405, "method not allowed")
		return
	}
	c := s.cfgMgr.Get().Channels.Native
	items, ok := s.nativeAccounts(w, r, c)
	if !ok {
		return
	}
	account, _ := native.SelectAccount(items, c.AccountID)
	writeJSON(w, 200, map[string]any{"items": items, "selected": account.ID, "bound": c.AccountID})
}

func (s *Server) handleNativeToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !nativeOrigin(r) || s.previewNative != nil {
		writeJSONError(w, 403, "操作不可用")
		return
	}
	var req struct {
		Enabled *bool
		Account string
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || req.Enabled == nil || req.Account == "" {
		writeJSONError(w, 400, "请选择账号")
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	next := cloneConfig(s.cfgMgr.Get())
	c := &next.Channels.Native
	if c.Enabled && c.AccountID != req.Account {
		writeJSONError(w, 409, "账号已切换，请刷新后重试")
		return
	}
	if *req.Enabled {
		items, ok := s.nativeAccounts(w, r, *c)
		if !ok {
			return
		}
		if _, ok := native.SelectAccount(items, req.Account); !ok {
			writeJSONError(w, 409, "未找到所选账号")
			return
		}
		c.AccountID = req.Account
	}
	c.Enabled = *req.Enabled
	if _, err := s.cfgMgr.SaveAndReload(next); err != nil {
		writeJSONError(w, 400, "保存渠道失败，请检查配置")
		return
	}
	writeJSON(w, 200, map[string]bool{"enabled": c.Enabled})
}

func (s *Server) handleNativeQRStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !nativeOrigin(r) {
		writeJSONError(w, 403, "操作不可用")
		return
	}
	c := s.cfgMgr.Get().Channels.Native
	items, ok := s.nativeAccounts(w, r, c)
	if !ok {
		return
	}
	id := r.URL.Query().Get("account")
	if id == "" {
		id = c.AccountID
	}
	if c.Enabled && id != c.AccountID {
		writeJSONError(w, 409, "账号已切换，请刷新后重试")
		return
	}
	account, found := native.SelectAccount(items, id)
	if len(items) == 0 && id == "" && r.URL.Query().Get("create") == "1" {
		created, err := native.New(native.Options{Config: c}).CreateLoginAccount(r.Context())
		if err != nil {
			writeDynamicError(w, 502, "切换微信账号失败", err.Error())
			return
		}
		account.ID = created
	} else if !found {
		writeJSONError(w, 409, "请刷新并选择 Agent WeChat 账号")
		return
	}
	if account.Authenticated {
		writeJSON(w, 200, map[string]string{"status": "succeeded", "account": account.ID})
		return
	}
	c.AccountID = account.ID
	sess, err := native.New(native.Options{Config: c}).StartQRLogin(r.Context(), false)
	if err != nil {
		writeJSONError(w, 502, "无法发起登录，请检查 Agent WeChat 登录权限")
		return
	}
	writeJSON(w, 200, map[string]string{"operationId": sess.OperationID, "status": sess.Status, "account": account.ID})
}

func (s *Server) loginClient(w http.ResponseWriter, r *http.Request) *native.Adapter {
	w.Header().Set("Cache-Control", "no-store")
	c := s.cfgMgr.Get().Channels.Native
	id := r.URL.Query().Get("account")
	if id == "" {
		id = c.AccountID
	}
	if s.previewNative != nil || c.ValidateEndpoint() != nil || (c.Enabled && id != c.AccountID) || id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\") {
		writeJSONError(w, 409, "账号已切换，请刷新后重试")
		return nil
	}
	c.AccountID = id
	return native.New(native.Options{Config: c})
}
