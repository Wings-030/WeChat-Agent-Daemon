package webui

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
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

type adminSession struct {
	expiresAt time.Time
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !s.loginLimiter.Allow("login:"+host, 10, time.Minute, time.Now()) {
		writeJSONError(w, http.StatusTooManyRequests, "登录尝试过于频繁，请 1 分钟后再试")
		return
	}

	var req struct{ Username, Password string }
	if s.cfgMgr == nil || json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
		writeJSONError(w, 400, "无效的登录请求")
		return
	}
	cfg := s.cfgMgr.Get().WebUI
	if req.Username != cfg.AdminUsername || !matchesPassword(cfg.AdminPasswordHash, req.Password) {
		writeJSONError(w, 401, "账号或密码错误")
		return
	}

	sid := randomHex(32)
	s.sessMu.Lock()
	if current := s.cfgMgr.Get().WebUI; current.AdminUsername != cfg.AdminUsername || current.AdminPasswordHash != cfg.AdminPasswordHash {
		s.sessMu.Unlock()
		writeJSONError(w, 401, "账号已变更，请重新登录")
		return
	}
	s.sessions[sid] = adminSession{expiresAt: time.Now().UTC().Add(sessionTTL)}
	s.sessMu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sid,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		s.sessMu.Lock()
		delete(s.sessions, c.Value)
		s.sessMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
}

func (s *Server) handleMe(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isAuthenticated(r) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	now := time.Now().UTC()
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	sess, ok := s.sessions[c.Value]
	if !ok {
		return false
	}
	if now.After(sess.expiresAt) {
		delete(s.sessions, c.Value)
		return false
	}
	return true
}
