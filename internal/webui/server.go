package webui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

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
