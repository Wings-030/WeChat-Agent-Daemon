package webui

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"wechat-agent-daemon/internal/prompt"

	"gopkg.in/yaml.v3"

	"wechat-agent-daemon/internal/backup"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/channel/weixinoc"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/ops"
	"wechat-agent-daemon/internal/pipeline"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
	"wechat-agent-daemon/web"
)

const (
	sessionCookieName = "wxagd_session"
	sessionTTL        = 24 * time.Hour
)

// Options wires daemon components into the embedded Chinese WebUI server.
type Options struct {
	PreviewNative  func(context.Context, native.ManagementRequest) (any, error)
	ListenAddr     string
	Version        string
	StartedAt      time.Time
	Sandbox        *media.Sandbox
	Backups        *backup.Manager
	ConfigManager  *config.Manager
	Store          *store.Store
	Memory         *memory.Store
	Pipeline       *pipeline.Engine
	Channels       *channel.Registry
	NativeAdapter  func() *native.Adapter
	WeixinOCGetter func() *weixinoc.Adapter
	Logger         *slog.Logger
}

type adminSession struct {
	expiresAt time.Time
}

// Server hosts the embedded P0 Chinese WebUI and authenticated admin REST API.
type Server struct {
	previewNative func(context.Context, native.ManagementRequest) (any, error)
	listenAddr    string
	version       string
	startedAt     time.Time
	sandbox       *media.Sandbox
	backups       *backup.Manager
	cfgMgr        *config.Manager
	store         *store.Store
	memory        *memory.Store
	pipeline      *pipeline.Engine
	channels      *channel.Registry
	nativeFn      func() *native.Adapter
	weixinocFn    func() *weixinoc.Adapter
	logger        *slog.Logger

	configMu     sync.Mutex // Serialize WebUI configuration writes and QR account changes.
	sessMu       sync.Mutex
	sessions     map[string]adminSession
	loginLimiter *runtime.SlidingWindowLimiter

	srvMu   sync.RWMutex
	httpSrv *http.Server
	baseURL string
}

func NewServer(opts Options) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	addr := strings.TrimSpace(opts.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:8765"
	}
	started := opts.StartedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	s := &Server{
		listenAddr:    addr,
		version:       opts.Version,
		startedAt:     started,
		cfgMgr:        opts.ConfigManager,
		sandbox:       opts.Sandbox,
		backups:       opts.Backups,
		store:         opts.Store,
		memory:        opts.Memory,
		pipeline:      opts.Pipeline,
		channels:      opts.Channels,
		previewNative: opts.PreviewNative, nativeFn: opts.NativeAdapter,
		weixinocFn:   opts.WeixinOCGetter,
		logger:       logger,
		sessions:     make(map[string]adminSession),
		loginLimiter: runtime.NewSlidingWindowLimiter(),
	}
	if s.cfgMgr != nil {
		s.cfgMgr.OnChange(func(old, next *config.Config) {
			if old.WebUI.AdminUsername != next.WebUI.AdminUsername || old.WebUI.AdminPasswordHash != next.WebUI.AdminPasswordHash {
				s.sessMu.Lock()
				clear(s.sessions)
				s.sessMu.Unlock()
			}
		})
	}
	return s
}

// BaseURL returns the active HTTP listen URL (e.g. "http://127.0.0.1:8765").
func (s *Server) BaseURL() string {
	s.srvMu.RLock()
	defer s.srvMu.RUnlock()
	return s.baseURL
}

// Start binds the HTTP listener and begins serving the embedded WebUI.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.listenAddr)
	if err != nil {
		return fmt.Errorf("webui: listen %q: %w", s.listenAddr, err)
	}

	srv := &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	s.srvMu.Lock()
	s.httpSrv = srv
	s.baseURL = "http://" + ln.Addr().String()
	s.srvMu.Unlock()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.logger.Error("webui http server exited with error", "error", serveErr)
		}
	}()

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.Close(shutCtx)
	}()

	return nil
}

// Close gracefully shuts down the WebUI HTTP server.
func (s *Server) Close(ctx context.Context) error {
	s.srvMu.RLock()
	srv := s.httpSrv
	s.srvMu.RUnlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// Auth endpoints
	mux.HandleFunc("/api/auth/login", s.handleLogin)
	mux.HandleFunc("/api/auth/account", s.requireAuth(s.changeAccount))
	mux.HandleFunc("/api/auth/logout", s.handleLogout)
	mux.HandleFunc("/api/auth/me", s.requireAuth(s.handleMe))

	// Overview & controls
	mux.HandleFunc("/api/memory/pair", s.requireAuth(s.pair))
	mux.HandleFunc("/api/memory/change", s.requireAuth(s.handleMemoryChange))
	mux.HandleFunc("/api/memory/graph", s.requireAuth(s.handleMemoryGraph))
	mux.HandleFunc("/api/memory", s.requireAuth(s.handleMemory))
	mux.HandleFunc("/api/memory/export", s.requireAuth(s.exportMemory))
	mux.HandleFunc("/api/backups", s.requireAuth(s.snapshots))
	mux.HandleFunc("/api/tasks", s.requireAuth(s.tasks))
	mux.HandleFunc("/api/activity", s.requireAuth(s.activity))
	mux.HandleFunc("/api/quota", s.requireAuth(s.handleQuota))
	mux.HandleFunc("/api/models", s.requireAuth(s.refreshModels))
	mux.HandleFunc("/api/overview", s.requireAuth(s.handleOverview))
	mux.HandleFunc("/api/control/pause", s.requireAuth(s.handlePause(true)))
	mux.HandleFunc("/api/control/resume", s.requireAuth(s.handlePause(false)))

	// Config hot management
	mux.HandleFunc("/api/config", s.requireAuth(s.handleConfig))
	mux.HandleFunc("/api/mail/test", s.requireAuth(s.handleMailTest))

	// Proactive messaging
	mux.HandleFunc("/api/native", s.nativeManagement)
	mux.HandleFunc("/api/native/upload", s.nativeManagement)
	mux.HandleFunc("/api/chats", s.requireAuth(s.handleChats))
	mux.HandleFunc("/api/proactive/preview", s.requireAuth(s.handleProactiveSend))
	mux.HandleFunc("/api/proactive/send", s.requireAuth(s.handleProactiveSend))

	// Channel login / connect / toggle
	mux.HandleFunc("/api/channels/native/connect", s.requireAuth(s.handleNativeConnect))
	mux.HandleFunc("/api/channels/native/toggle", s.requireAuth(s.handleNativeToggle))
	mux.HandleFunc("/api/channels/native/account", s.requireAuth(s.handleNativeAccount))
	mux.HandleFunc("/api/channels/native/qr", s.requireAuth(s.handleNativeQRStart))
	mux.HandleFunc("/api/channels/native/qr/", s.requireAuth(s.handleNativeQRPoll))
	mux.HandleFunc("/api/channels/weixinoc/qr", s.requireAuth(s.handleWeixinOCQRStart))
	mux.HandleFunc("/api/channels/weixinoc/qr/", s.requireAuth(s.handleWeixinOCQRPoll))
	mux.HandleFunc("/api/channels/weixinoc/toggle", s.requireAuth(s.handleWeixinOCToggle))

	// Embedded static WebUI assets
	staticFS, err := fs.Sub(web.Assets, ".")
	if err != nil {
		staticFS = web.Assets
	}
	fileSrv := http.FileServer(http.FS(staticFS))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSONError(w, http.StatusNotFound, "api route not found")
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		fileSrv.ServeHTTP(w, r)
	}))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.store == nil || !strings.HasPrefix(r.URL.Path, "/api/") {
			mux.ServeHTTP(w, r)
			return
		}
		rw := &statusWriter{ResponseWriter: w}
		started := time.Now()
		mux.ServeHTTP(rw, r)
		if rw.status >= 400 && r.Pattern != "/" && r.Pattern != "" && !(rw.status == 401 && r.Pattern != "/api/auth/login") {
			feature, _, _ := strings.Cut(strings.TrimPrefix(r.Pattern, "/api/"), "/")
			if rw.reason == "" {
				rw.reason = http.StatusText(rw.status)
			}
			s.store.RecordIncident(store.Incident{Feature: feature, Category: "http", Stage: r.Pattern, Code: rw.status, Reason: rw.reason, Source: "wxagd", DurationMS: time.Since(started).Milliseconds()})
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
	reason string
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *statusWriter) WriteHeader(code int)        { w.status = code; w.ResponseWriter.WriteHeader(code) }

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

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cfg := s.cfgMgr.Get()
	paused := cfg.Daemon.Paused
	if s.pipeline != nil {
		paused = s.pipeline.IsPaused()
	}

	var monitor runtime.Monitor
	if s.pipeline != nil {
		monitor = s.pipeline.Monitor()
	}
	activeSessions := 0
	if s.store != nil {
		if list, err := s.store.ListChatSessions(r.Context()); err == nil {
			activeSessions = len(list)
		}
	}
	memoryCount := 0
	if s.memory != nil {
		if n, err := s.memory.Count(r.Context()); err == nil {
			memoryCount = n
		}
	}
	var chStatuses []channel.HealthStatus
	nativeEnabled, ocEnabled := cfg.Channels.Native.Enabled, cfg.Channels.WeixinOC.Enabled
	if s.channels != nil {
		_, nativeEnabled = s.channels.Get("native")
		_, ocEnabled = s.channels.Get("weixinoc")
		chStatuses = s.channels.Statuses()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"version":         s.version,
		"preview":         s.previewNative != nil,
		"engine":          cfg.Runtime.DefaultEngine,
		"paused":          paused,
		"nativeEnabled":   nativeEnabled,
		"weixinocEnabled": ocEnabled,
		"activeSessions":  activeSessions,
		"monitor":         monitor,
		"alerts":          ops.Alerts(chStatuses, monitor, cfg.Channels.Native.Enabled, cfg.Channels.WeixinOC.Enabled),
		"memoryCount":     memoryCount,
		"uptimeSeconds":   int64(time.Since(s.startedAt).Seconds()),
		"channels":        chStatuses,
	})
}

func (s *Server) handlePause(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if s.pipeline != nil {
			s.pipeline.SetPaused(paused)
		}
		writeJSON(w, http.StatusOK, map[string]any{"paused": paused})
	}
}

func (s *Server) handleMailTest(w http.ResponseWriter, r *http.Request) {
	if !s.opsRequest(w, r, &struct{}{}) {
		return
	}
	c := s.cfgMgr.Get().Mail
	if err := c.ValidateDelivery(); err != nil {
		writeDynamicError(w, 400, "邮件配置校验失败", err.Error())
		return
	}
	if s.previewNative != nil {
		writeJSON(w, 200, map[string]bool{"preview": true})
		return
	}
	err := ops.TestMail(r.Context(), c)
	s.logAdmin(r, "mail_test", err == nil)
	if err != nil {
		writeDynamicError(w, 502, "测试邮件发送失败", err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"accepted": true})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.cfgMgr.Get()
		masked, flags := maskConfigSecrets(cfg)
		yamlBytes, err := yaml.Marshal(masked)
		if err != nil {
			writeDynamicError(w, http.StatusInternalServerError, "读取配置序列化失败", err.Error())
			return
		}
		var generic map[string]any
		if err := yaml.Unmarshal(yamlBytes, &generic); err != nil {
			writeDynamicError(w, http.StatusInternalServerError, "读取配置解析失败", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"config":          generic,
			"secrets":         flags,
			"builtinCommands": config.BuiltinCommands(),
			"promptDefaults":  prompt.Defaults(),
			"promptFormats":   prompt.ContextFormats(),
			"promptTools":     prompt.ToolDefaults(),
		})

	case http.MethodPut:
		var body struct {
			Config map[string]any `json:"config"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil || body.Config == nil {
			writeJSONError(w, http.StatusBadRequest, "无效的配置 JSON 请求")
			return
		}
		yamlBytes, err := yaml.Marshal(body.Config)
		if err != nil {
			writeDynamicError(w, http.StatusBadRequest, "配置序列化失败", fmt.Sprintf("配置序列化失败: %v", err))
			return
		}

		next := config.Default()
		dec := yaml.NewDecoder(bytes.NewReader(yamlBytes))
		dec.KnownFields(true)
		if err := dec.Decode(next); err != nil && !errors.Is(err, io.EOF) {
			writeDynamicError(w, http.StatusBadRequest, "配置字段解析失败", fmt.Sprintf("配置字段解析失败: %v", err))
			return
		}

		s.configMu.Lock()
		defer s.configMu.Unlock()
		current := s.cfgMgr.Get()
		// The account and its owner are updated together only by QR login.
		next.Admins.MemoryOwner = current.Admins.MemoryOwner
		next.Admins.WeixinOCIDs = current.Admins.WeixinOCIDs
		next.Channels.WeixinOC = current.Channels.WeixinOC
		next.Runtime.Agy.BinaryPath = current.Runtime.Agy.BinaryPath
		next.Daemon.MediaSandboxDir = current.Daemon.MediaSandboxDir
		next.Daemon.DataDir = current.Daemon.DataDir
		next.Daemon.DBPath = current.Daemon.DBPath
		next.Daemon.MemoryDBPath = current.Daemon.MemoryDBPath
		// The native account and its credential are managed outside the form,
		// but the send confirmation timeout is an ordinary form field.
		native := current.Channels.Native
		if rawChannels, ok := body.Config["channels"].(map[string]any); ok {
			if rawNative, ok := rawChannels["native"].(map[string]any); ok {
				if _, ok := rawNative["send_confirm_timeout"]; ok {
					native.SendConfirmTimeout = next.Channels.Native.SendConfirmTimeout
				}
			}
		}
		next.Channels.Native = native
		if _, ok := body.Config["mail"]; !ok {
			next.Mail = current.Mail
		}
		// Never forward an existing credential to a newly selected SMTP host.
		if current.Mail.SMTP.Password != "" && next.Mail.SMTP.Password == "" && next.Mail.SMTP.Host != current.Mail.SMTP.Host {
			writeJSONError(w, 400, "更换 SMTP 服务器时请重新输入授权码")
			return
		}
		if err := restoreBlankSecrets(next, current); err != nil {
			writeDynamicError(w, http.StatusBadRequest, "恢复配置凭证失败", err.Error())
			return
		}
		if _, err := s.cfgMgr.SaveAndReload(next); err != nil {
			writeDynamicError(w, http.StatusBadRequest, "配置校验或保存失败", fmt.Sprintf("配置校验或保存失败: %v", err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"saved": true})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleChats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	type chatOpt struct {
		Channel string `json:"channel"`
		ChatID  string `json:"chatId"`
		Name    string `json:"name"`
	}
	seen := make(map[string]int)
	var chats []chatOpt

	if s.store != nil {
		if sessions, err := s.store.ListChatSessions(r.Context()); err == nil {
			for _, cs := range sessions {
				key := cs.Channel + "\x00" + cs.ChatID
				if _, ok := seen[key]; !ok {
					seen[key] = len(chats)
					chats = append(chats, chatOpt{Channel: cs.Channel, ChatID: cs.ChatID})
				}
			}
		}
	}
	if s.channels != nil {
		for _, ch := range s.channels.All() {
			if !ch.Capabilities().ListChats {
				continue
			}
			if list, err := ch.ListChats(r.Context(), 50); err == nil {
				for _, item := range list {
					key := ch.Name() + "\x00" + item.ChatID
					if idx, ok := seen[key]; ok {
						if chats[idx].Name == "" && item.Name != "" {
							chats[idx].Name = item.Name
						}
					} else {
						seen[key] = len(chats)
						chats = append(chats, chatOpt{Channel: ch.Name(), ChatID: item.ChatID, Name: item.Name})
					}
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"chats": chats})
}

func (s *Server) handleProactiveSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.pipeline == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "消息管线未初始化")
		return
	}
	var req pipeline.ProactiveRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "无效的请求体")
		return
	}
	if r.URL.Path == "/api/proactive/preview" {
		v, err := s.pipeline.PreviewPrompt(r.Context(), req)
		if err != nil {
			writeDynamicError(w, http.StatusBadRequest, "提示词预览失败", err.Error())
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, v)
		return
	}
	res, err := s.pipeline.TriggerProactive(r.Context(), req)
	if err != nil {
		writeDynamicError(w, http.StatusBadRequest, "发言处理失败", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleNativeConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	na := s.getNativeAdapter()
	if na == nil {
		writeJSONError(w, http.StatusBadRequest, "agent-wechat-native 渠道未启用")
		return
	}
	if err := na.Connect(r.Context()); err != nil {
		writeDynamicError(w, http.StatusBadGateway, "微信连接失败", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleNativeQRPoll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	na := s.loginClient(w, r)
	if na == nil {
		return
	}
	opID := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/channels/native/qr/"))
	if opID == "" || opID == "." || opID == ".." || strings.ContainsAny(opID, "/\\") {
		writeJSONError(w, http.StatusBadRequest, "missing operation id")
		return
	}
	st, err := na.PollAccountOperation(r.Context(), opID)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "无法查询登录进度，请检查 Agent WeChat 服务")
		return
	}
	resp := map[string]any{"status": st}
	if st == "awaiting_scan" {
		pngBytes, qrErr := na.GetLoginQR(r.Context(), opID)
		if qrErr != nil || len(pngBytes) == 0 {
			writeJSONError(w, 502, "未获取到登录二维码，请重新尝试")
			return
		}
		resp["qrPngBase64"] = base64.StdEncoding.EncodeToString(pngBytes)
	}
	writeJSON(w, http.StatusOK, resp)
}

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

func (s *Server) getNativeAdapter() *native.Adapter {
	if s.nativeFn == nil {
		return nil
	}
	return s.nativeFn()
}

func (s *Server) getWeixinOCAdapter() *weixinoc.Adapter {
	if s.weixinocFn == nil {
		return nil
	}
	return s.weixinocFn()
}

func maskConfigSecrets(src *config.Config) (*config.Config, map[string]bool) {
	cp := cloneConfig(src)
	flags := map[string]bool{
		"smtp_password":      cp.Mail.SMTP.Password != "",
		"resend_api_key":     cp.Mail.Resend.APIKey != "",
		"native_token":       strings.TrimSpace(cp.Channels.Native.Token) != "",
		"weixinoc_bot_token": strings.TrimSpace(cp.Channels.WeixinOC.BotToken) != "",
		"embedding_api_key":  strings.TrimSpace(cp.Peripherals.Embedding.APIKey) != "",
		"tts_api_key":        strings.TrimSpace(cp.Peripherals.TTS.APIKey) != "",
		"webui_password":     cp.WebUI.AdminPasswordHash != "",
	}
	cp.Channels.Native.Token = ""
	cp.Mail.SMTP.Password = ""
	cp.Mail.Resend.APIKey = ""
	cp.Channels.WeixinOC.BotToken = ""
	cp.Peripherals.Embedding.APIKey = ""
	cp.Peripherals.TTS.APIKey = ""
	cp.WebUI.AdminToken = ""
	cp.WebUI.AdminPasswordHash = ""
	return cp, flags
}

// Compare effective origins even when a provider is temporarily disabled.
func sameProvider(a, b string) bool {
	if a == b {
		return true
	}
	origin := func(raw string) string {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return ""
		}
		port := u.Port()
		if port == "" {
			port = "443"
			if u.Scheme == "http" {
				port = "80"
			}
		}
		return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
	}
	first := origin(a)
	return first != "" && first == origin(b)
}

func restoreBlankSecrets(dst, cur *config.Config) error {
	if dst == nil || cur == nil {
		return errors.New("缺少配置")
	}
	if strings.TrimSpace(dst.Channels.Native.Token) == "" {
		dst.Channels.Native.Token = cur.Channels.Native.Token
	}
	if dst.Mail.SMTP.Password == "" {
		dst.Mail.SMTP.Password = cur.Mail.SMTP.Password
	}
	if dst.Mail.Resend.APIKey == "" {
		dst.Mail.Resend.APIKey = cur.Mail.Resend.APIKey
	}
	if strings.TrimSpace(dst.Channels.WeixinOC.BotToken) == "" {
		dst.Channels.WeixinOC.BotToken = cur.Channels.WeixinOC.BotToken
	}
	if strings.TrimSpace(dst.Peripherals.Embedding.APIKey) == "" {
		if cur.Peripherals.Embedding.APIKey != "" && !sameProvider(cur.Peripherals.Embedding.BaseURL, dst.Peripherals.Embedding.BaseURL) {
			return errors.New("Embedding 服务地址已更改，请重新输入 API Key")
		}
		dst.Peripherals.Embedding.APIKey = cur.Peripherals.Embedding.APIKey
	}
	if strings.TrimSpace(dst.Peripherals.TTS.APIKey) == "" {
		if cur.Peripherals.TTS.APIKey != "" && !sameProvider(cur.Peripherals.TTS.BaseURL, dst.Peripherals.TTS.BaseURL) {
			return errors.New("TTS 服务地址已更改，请重新输入 API Key")
		}
		dst.Peripherals.TTS.APIKey = cur.Peripherals.TTS.APIKey
	}
	dst.WebUI.AdminToken = cur.WebUI.AdminToken
	dst.WebUI.AdminUsername = cur.WebUI.AdminUsername
	dst.WebUI.AdminPasswordHash = cur.WebUI.AdminPasswordHash
	return nil
}

func cloneConfig(src *config.Config) *config.Config {
	raw, _ := yaml.Marshal(src)
	cp, err := config.Parse(raw)
	if err != nil {
		c := *src
		return &c
	}
	return cp
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// Keep the diagnostic label separate from responses containing dynamic data.
type incidentLabel string

func writeJSONError(w http.ResponseWriter, status int, msg incidentLabel) {
	writeDynamicError(w, status, msg, string(msg))
}
func writeDynamicError(w http.ResponseWriter, status int, label incidentLabel, msg string) {
	if rw, ok := w.(*statusWriter); ok {
		rw.reason = string(label)
	}
	writeJSON(w, status, map[string]any{"error": msg})
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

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
	center, err := s.memory.Inspect(r.Context(), pipeline.VerifiedOwner(cfg), strings.TrimSpace(req.Query), req.Offset)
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
	graph, err := s.memory.Graph(r.Context(), pipeline.VerifiedOwner(cfg))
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
	err := s.memory.ChangePrivate(r.Context(), pipeline.VerifiedOwner(s.cfgMgr.Get()), change)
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

func (s *Server) refreshModels(w http.ResponseWriter, r *http.Request) {
	if !s.opsRequest(w, r, &struct{}{}) {
		return
	}
	ok := s.pipeline != nil && (s.previewNative != nil || s.pipeline.RefreshModels(r.Context()) == nil)
	s.logAdmin(r, "refresh_models", ok)
	if !ok {
		writeJSONError(w, 503, "刷新失败，已保留原清单。请检查 agy 登录状态或稍后再试。")
		return
	}
	writeJSON(w, 200, s.pipeline.Monitor().ModelOptions)
}

func (s *Server) handleQuota(w http.ResponseWriter, r *http.Request) {
	var q struct{ Action, Group, Model string }
	if !s.opsRequest(w, r, &q) {
		return
	}
	if s.pipeline == nil || s.pipeline.QuotaControl() == nil {
		writeJSONError(w, 503, "当前引擎不支持额度操作")
		return
	}
	control := s.pipeline.QuotaControl()
	switch q.Action {
	case "refresh":
		err := control.RefreshQuota(r.Context())
		s.logAdmin(r, "refresh_quota", err == nil)
		if err != nil {
			writeJSONError(w, 503, "额度查询未完成，请稍后重试")
			return
		}
	case "release":
		err := control.ReleaseQuota(q.Group, q.Model)
		s.logAdmin(r, "release_quota", err == nil)
		if err != nil {
			writeJSONError(w, 409, "熔断状态已变化，请刷新后再试")
			return
		}
	default:
		writeJSONError(w, 400, "无效的额度操作")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
