package webui

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const initialPassword = "wx123456"

func passwordHash(password, salt string) string {
	key, err := pbkdf2.Key(sha256.New, password, []byte(salt), 600000, 32)
	if err != nil {
		return ""
	}
	return "pbkdf2-sha256$600000$" + salt + "$" + hex.EncodeToString(key)
}

func matchesPassword(hash, password string) bool {
	if password == "" || len(password) > 512 {
		return false
	}
	if hash == "" {
		return subtle.ConstantTimeCompare([]byte(password), []byte(initialPassword)) == 1
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || len(parts[2]) != 32 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hash), []byte(passwordHash(password, parts[2]))) == 1
}

func (s *Server) changeAccount(w http.ResponseWriter, r *http.Request) {
	var req struct{ Username, CurrentPassword, NewPassword string }
	if !s.opsRequest(w, r, &req) {
		return
	}
	if !s.loginLimiter.Allow("account", 10, time.Minute, time.Now()) {
		writeJSONError(w, 429, "尝试过于频繁，请稍后再试")
		return
	}
	name := strings.TrimSpace(req.Username)
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		writeJSONError(w, 400, "账号应为 1 至 64 个可见字符")
		return
	}
	if utf8.RuneCountInString(strings.TrimSpace(req.NewPassword)) < 8 || len(req.NewPassword) > 512 || req.NewPassword == initialPassword || req.NewPassword == req.CurrentPassword {
		writeJSONError(w, 400, "新密码至少 8 个字符，不能与当前密码或初始密码相同")
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	if !s.isAuthenticated(r) {
		writeJSONError(w, 401, "请重新登录")
		return
	}
	next := cloneConfig(s.cfgMgr.Get())
	if !matchesPassword(next.WebUI.AdminPasswordHash, req.CurrentPassword) {
		s.logAdmin(r, "change_account", false)
		writeJSONError(w, 403, "当前密码错误")
		return
	}
	next.WebUI.AdminUsername = name
	next.WebUI.AdminPasswordHash = passwordHash(req.NewPassword, randomHex(16))
	next.WebUI.AdminToken = ""
	if next.WebUI.AdminPasswordHash == "" {
		writeJSONError(w, 500, "密码处理失败")
		return
	}
	_, err := s.cfgMgr.SaveAndReload(next)
	s.logAdmin(r, "change_account", err == nil)
	if err != nil {
		writeJSONError(w, 500, "保存失败，请检查配置文件权限")
		return
	}
	s.handleLogout(w, r)
}
