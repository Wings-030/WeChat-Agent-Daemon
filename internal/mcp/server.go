package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

const mcpProtocolVersion = "2025-03-26"

type TextSender func(context.Context, string) (SendResult, error)
type TurnHooks struct {
	// Report sends for this chat outside the pipeline's text and sticker paths.
	OnDelivery func(error)
	// OnSent records the actual destination independently of this turn's reply count.
	OnSent   func(chat, kind, body string, res SendResult)
	React    func(context.Context, Reaction) error
	SendText func(context.Context, SendTextRequest) (SendResult, error)
	Queue    func(context.Context, SendStickerRequest) error
	Text     TextSender
	Admin    *AdminTurn
}

// checkDelivery counts only actual sends to the turn's recipient. A queued
// sticker, a suppressed sentinel or a send to another chat is not a reply.
func (b SessionBinding) checkDelivery(chat, kind, body string, res SendResult, err error) error {
	if err == nil {
		err = res.Check()
	}
	if err == nil && res.Status != "skipped" && b.Hooks.OnSent != nil {
		b.Hooks.OnSent(chat, kind, body, res)
	}
	if chat == b.ChatID && b.Hooks.OnDelivery != nil && res.Status != "skipped" {
		b.Hooks.OnDelivery(err)
	}
	return err
}

func (s *Server) sendTurnText(ctx context.Context, b SessionBinding, req SendTextRequest) (SendResult, error) {
	if isSkipSentinel(req.Text) {
		return SendResult{Status: "skipped"}, nil
	}
	if b.Hooks.SendText != nil {
		return b.Hooks.SendText(ctx, req)
	}
	res, err := s.gateway.SendText(ctx, b.Channel, req)
	return res, b.checkDelivery(req.ChatID, "text", req.Text, res, err)
}

func isSkipSentinel(s string) bool {
	u := strings.ToUpper(strings.TrimSpace(s))
	return u == "[SKIP]" || u == "SKIP"
}

// SessionBinding binds an ephemeral MCP session token to a single WeChat chat
// and the verified sender's live administrator status.
type SessionBinding struct {
	DraftOnly       bool
	Hooks           TurnHooks
	Audience        *memory.Audience
	Lifetime        context.Context
	StartedAt       time.Time
	Valid           func() bool
	OutputDir       func() string
	Token           string
	Channel         string
	ChatID          string
	SenderID        string
	Admin           bool
	MediaSandboxDir string
	Capabilities    Capabilities
}

// ServerOptions configures the local HTTP JSON-RPC MCP server.
type ServerOptions struct {
	Config     func() *config.Config
	State      *store.Store
	ListenAddr string
	Gateway    WeChatGateway
	Memory     *memory.Store
	Images     *ImageBridge
	Audit      runtime.AuditRecorder
	Logger     *slog.Logger
}

// Server exposes controlled P0 WeChat and Memory tools over local HTTP JSON-RPC 2.0.
type Server struct {
	config     func() *config.Config
	state      *store.Store
	listenAddr string
	gateway    WeChatGateway
	memory     *memory.Store
	images     *ImageBridge
	audit      runtime.AuditRecorder
	logger     *slog.Logger

	mu       sync.RWMutex
	sessions map[string]SessionBinding
	baseURL  string
	httpSrv  *http.Server
	listener net.Listener
}

// NewServer constructs an MCP Server instance.
func NewServer(opts ServerOptions) *Server {
	gw := opts.Gateway
	if gw == nil {
		gw = UnavailableGateway{}
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	addr := strings.TrimSpace(opts.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:8766"
	}
	return &Server{
		listenAddr: addr,
		config:     opts.Config, state: opts.State,
		gateway:  gw,
		memory:   opts.Memory,
		images:   opts.Images,
		audit:    opts.Audit,
		logger:   logger,
		sessions: make(map[string]SessionBinding),
	}
}

// Start binds the HTTP listener and begins serving MCP requests in the background.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.listenAddr)
	if err != nil {
		return fmt.Errorf("mcp: listen %q: %w", s.listenAddr, err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", s.handleMCP)
	mux.HandleFunc("/mcp/", s.handleMCP)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	s.mu.Lock()
	s.listener = ln
	s.httpSrv = srv
	s.baseURL = "http://" + ln.Addr().String()
	s.mu.Unlock()

	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.logger.Error("mcp http server exited with error", "error", serveErr)
		}
	}()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.Close(shutdownCtx)
	}()

	return nil
}

// Close gracefully shuts down the HTTP MCP server.
func (s *Server) Close(ctx context.Context) error {
	s.mu.RLock()
	srv := s.httpSrv
	s.mu.RUnlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// BaseURL returns the listening HTTP base URL (e.g. "http://127.0.0.1:8766").
func (s *Server) BaseURL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.baseURL
}

// RegisterSession issues an ephemeral per-session token and returns the
// session token and endpoint URL.
func (s *Server) RegisterSession(binding SessionBinding) (string, string, error) {
	return s.activate("", binding)
}

// AttachTurn shares the session directory only after the runtime has
// established its session ID. Neither the model nor tool arguments can set it.
func (s *Server) AttachTurn(ctx context.Context, spec *runtime.SessionSpec, caps Capabilities, hooks TurnHooks) {
	var output atomic.Pointer[string]
	spec.SetOutputDir = func(dir string) { output.Store(&dir) }
	binding := SessionBinding{
		DraftOnly: spec.DraftOnly, Hooks: hooks, Audience: spec.Audience,
		Channel: spec.Channel, ChatID: spec.ChatID, SenderID: spec.SenderID, Admin: spec.Admin,
		MediaSandboxDir: spec.MediaSandboxDir, Capabilities: caps, Valid: spec.Valid,
		Lifetime: ctx, StartedAt: time.Now(),
		OutputDir: func() string {
			if dir := output.Load(); dir != nil {
				return *dir
			}
			return ""
		},
	}
	spec.BindMCP = s.BindTurn(binding)
	if spec.PreviewTools != nil {
		for _, t := range s.listToolsForBinding(binding) {
			spec.PreviewTools(t.Name)
		}
	}
}

// BindTurn keeps the endpoint stable across prompts, but grants access only
// while its owning process is serving the current prompt.
func (s *Server) BindTurn(binding SessionBinding) runtime.BindMCP {
	return func(previous string) (string, runtime.MCPServerSpec, func(), error) {
		turn := binding
		parent := turn.Lifetime
		if parent == nil {
			parent = context.Background()
		}
		lifetime, cancel := context.WithCancel(parent)
		turn.Lifetime = lifetime
		turn.Valid = func() bool { return lifetime.Err() == nil && (binding.Valid == nil || binding.Valid()) }
		token, endpoint, err := s.activate(previous, turn)
		if err != nil {
			cancel()
			return "", runtime.MCPServerSpec{}, nil, err
		}
		return token, runtime.MCPServerSpec{Name: "wxagd", URL: endpoint}, func() { cancel(); s.UnregisterSession(token) }, nil
	}
}

func (s *Server) activate(token string, binding SessionBinding) (string, string, error) {
	if token == "" {
		var err error
		token, err = generateToken()
		if err != nil {
			return "", "", fmt.Errorf("mcp: generate session token: %w", err)
		}
	}
	binding.Token = token

	s.mu.Lock()
	if _, active := s.sessions[token]; active {
		s.mu.Unlock()
		return "", "", fmt.Errorf("mcp: endpoint already active")
	}
	s.sessions[token] = binding
	base := s.baseURL
	s.mu.Unlock()

	if base == "" {
		base = "http://" + s.listenAddr
	}
	return token, base + "/mcp/" + token, nil
}

// UnregisterSession invalidates a registered MCP session token.
func (s *Server) UnregisterSession(token string) {
	if token == "" {
		return
	}
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	binding, ok := s.authenticate(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeJSONRPC(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "failed to read request body"},
		})
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONRPC(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "invalid JSON-RPC payload"},
		})
		return
	}

	// JSON-RPC notification (no id)
	if len(req.ID) == 0 || string(req.ID) == "null" {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	w.Header().Set("Mcp-Session-Id", binding.Token)

	switch req.Method {
	case "initialize":
		writeJSONRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    "wxagd-mcp",
					"version": "0.1.0",
				},
			},
		})
	case "ping":
		writeJSONRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		})
	case "tools/list":
		writeJSONRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": s.listToolsForBinding(binding),
			},
		})
	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeJSONRPC(w, http.StatusOK, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid tools/call params"},
			})
			return
		}
		res := s.executeToolCall(r.Context(), binding, params.Name, params.Arguments)
		writeJSONRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		})
	default:
		writeJSONRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method %q not found", req.Method)},
		})
	}
}

func (s *Server) authenticate(r *http.Request) (SessionBinding, bool) {
	pathToken := ""
	if strings.HasPrefix(r.URL.Path, "/mcp/") {
		pathToken = strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/mcp/"))
	}

	headerToken := ""
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
			headerToken = strings.TrimSpace(auth[7:])
		}
	}

	token := pathToken
	if token == "" {
		token = headerToken
	} else if headerToken != "" && headerToken != token {
		return SessionBinding{}, false
	}

	if token == "" {
		return SessionBinding{}, false
	}

	s.mu.RLock()
	binding, ok := s.sessions[token]
	s.mu.RUnlock()
	return binding, ok
}

func (s *Server) listToolsForBinding(b SessionBinding) []toolDefinition {
	tools := adminTools(b)
	caps := b.Capabilities
	if _, ok := s.gateway.(NativeGateway); ok {
		tools = append(tools, nativeTools(b)...)
	}
	if _, ok := s.scheduleTarget(b); ok {
		tools = append(tools, scheduleTools()...)
	}

	if caps.SendText {
		tools = append(tools, toolDefinition{
			Name:        "wechat_send_text",
			Description: "Send text now. Supports quotes and mentions.",
			InputSchema: objectSchema(map[string]any{
				"text":             stringProp("Text."),
				"chat_id":          stringProp("Current chat by default. Admin may retarget."),
				"quote_message_id": stringProp("Message to quote."),
				"mention_user_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, []string{"text"}),
		})
	}
	if caps.SendText && caps.SendVoice && s.config != nil && s.state != nil && s.config().Peripherals.TTS.Enabled {
		tools = append(tools, toolDefinition{Name: "wechat_send_voice", Description: "Speak here, with text fallback. Never repeat or retry uncertain sends.", InputSchema: objectSchema(map[string]any{"text": stringProp("Short plain spoken reply.")}, []string{"text"})})
	}
	if caps.SendImage {
		tools = append(tools, toolDefinition{
			Name:        "wechat_send_image",
			Description: "Send a local or generated image.",
			InputSchema: objectSchema(map[string]any{
				"path":    stringProp("Local image file path."),
				"chat_id": stringProp("Defaults to this chat."),
				"caption": stringProp("Optional caption."),
			}, []string{"path"}),
		})
	}
	if caps.SendFile {
		tools = append(tools, toolDefinition{
			Name:        "wechat_send_file",
			Description: "Send a local file.",
			InputSchema: objectSchema(map[string]any{
				"path":     stringProp("Local file path."),
				"chat_id":  stringProp("Defaults to this chat."),
				"filename": stringProp("Optional display filename."),
			}, []string{"path"}),
		})
	}
	if b.Channel == "native" && caps.SendSticker && b.Hooks.Queue != nil {
		if b.Hooks.React != nil {
			tools = append(tools, toolDefinition{"wechat_react_sticker", "Queue a Saved reaction for this chat. Only give brief abstract hints, never chat history or identifiers. No match means you may reply in text.", objectSchema(map[string]any{
				"emotion": stringProp("Short emotion"), "description": stringProp("Short scene description"), "category": stringProp("Allowed category, required for category mode"),
			}, nil)})
		}
		tools = append(tools, toolDefinition{
			Name:        "wechat_send_sticker",
			Description: "Queue an exact native sticker for this chat after all text. Empty text sends just the sticker. [SKIP] discards it. Queued does not confirm delivery.",
			InputSchema: objectSchema(map[string]any{
				"source_kind": stringProp("Sticker source kind: saved | pack | prepared."),
				"sticker_id":  stringProp("Saved sticker ID or pack sticker ID."),
				"pack_id":     stringProp("Official sticker pack ID."),
				"prepared_id": stringProp("Prepared sticker ID."),
			}, []string{"source_kind"}),
		})
	}
	if s.historyAccount(b) != "" {
		tools = append(tools, historyTool())
	}
	if caps.ReadMessages {
		tools = append(tools,
			toolDefinition{
				Name:        "wechat_list_messages",
				Description: "Recent messages. Admin may retarget.",
				InputSchema: objectSchema(map[string]any{
					"chat_id": stringProp("Defaults to this chat."),
					"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
				}, nil),
			},
			toolDefinition{
				Name:        "wechat_get_message",
				Description: "Fetch by ID.",
				InputSchema: objectSchema(map[string]any{
					"message_id": stringProp("Message ID to retrieve."),
					"chat_id":    stringProp("Defaults to this chat."),
				}, []string{"message_id"}),
			},
		)
	}
	if caps.ListChats && b.Admin {
		tools = append(tools, toolDefinition{
			Name:        "wechat_list_chats",
			Description: "List chats (admin).",
			InputSchema: objectSchema(map[string]any{
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
			}, nil),
		})
	}

	if s.memory != nil {
		tools = append(tools,
			toolDefinition{
				Name:        "memory_search",
				Description: "Find scoped memories.",
				InputSchema: objectSchema(map[string]any{
					"query":        stringProp("Search query."),
					"history_only": map[string]any{"type": "boolean", "description": "Only for explicit questions about past facts. Returns expired versions only."},
					"limit":        map[string]any{"type": "integer", "minimum": 1, "maximum": 20},
					"scopes":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				}, []string{"query"}),
			},
			toolDefinition{
				Name:        "memory_save",
				Description: "Save one scoped fact.",
				InputSchema: objectSchema(map[string]any{
					"content":        stringProp("Concise factual memory statement."),
					"derived_from":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 8, "uniqueItems": true, "description": "For summaries, list every contributing memory ID. Use only same-speaker facts from the same audience."},
					"conflicts_with": stringProp("Current ID contradicted by an unconfirmed statement. Quote the exact claim as content. Ask for confirmation with 更正为： followed by the new statement."),
					"replaces":       stringProp("Current memory ID. Only when the speaker confirms with 更正为： followed by the exact new content."),
					"scope":          stringProp("Memory scope (defaults to current chat scope for public sessions)."),
					"category":       stringProp("Optional category such as fact, preference, or schedule."),
					"importance":     map[string]any{"type": "number", "minimum": 0, "maximum": 1},
				}, []string{"content"}),
			},
			toolDefinition{
				Name:        "memory_forget",
				Description: "Erase all versions and same-source facts only after exact speaker confirmation 遗忘：<memory_id>. Otherwise show the ID and ask the speaker to send /forget <memory_id>.",
				InputSchema: objectSchema(map[string]any{
					"memory_id": stringProp("Memory ID to delete."),
				}, []string{"memory_id"}),
			},
		)
	}

	if !b.Admin {
		// The target is fixed by the binding. Keep the server-side check even for
		// clients that cache a schema from an earlier administrator turn.
		for _, tool := range tools {
			if props, ok := tool.InputSchema["properties"].(map[string]any); ok {
				delete(props, "chat_id")
			}
		}
	}
	if b.DraftOnly {
		reads := tools[:0]
		for _, tool := range tools {
			if runtime.DraftTool(tool.Name) {
				reads = append(reads, tool)
			}
		}
		return reads
	}
	return tools
}

func (s *Server) executeToolCall(ctx context.Context, b SessionBinding, toolName string, args map[string]any) toolCallResult {
	start := time.Now()
	if args == nil {
		args = map[string]any{}
	}

	if b.Lifetime != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stop := context.AfterFunc(b.Lifetime, cancel)
		defer func() { stop(); cancel() }()
	}
	if ctx.Err() != nil || (b.Lifetime != nil && b.Lifetime.Err() != nil) || (b.Valid != nil && !b.Valid()) || !s.isToolPermitted(b, toolName) {
		s.recordToolAudit(ctx, b, toolName, "denied", "tool_not_permitted_for_profile_or_capabilities", time.Since(start))
		return structuredToolError("permission_denied", fmt.Sprintf("tool %q is not permitted in this session", toolName))
	}

	var (
		payload any
		errCode string
		err     error
	)

	switch toolName {
	case "wechat_contacts", "wechat_friend_requests", "wechat_discover_contact", "wechat_add_friend", "wechat_accept_friend", "wechat_forward":
		payload, errCode, err = callAdmin(ctx, b, toolName, args)
	case "wechat_search_messages", "wechat_get_contact", "wechat_get_group", "wechat_group_members", "wechat_recall_message", "wechat_download_media", "wechat_get_chat", "wechat_send_video", "wechat_send_media_batch", "wechat_send_contact_card", "wechat_send_share", "wechat_group_note", "wechat_pat", "wechat_list_stickers", "wechat_list_sticker_packs", "wechat_prepare_sticker":
		payload, errCode, err = s.callNative(ctx, b, toolName, args)
	case "schedule_create", "schedule_list", "schedule_delete", "schedule_edit", "schedule_pause", "schedule_resume", "schedule_history":
		payload, errCode, err = s.callSchedule(ctx, b, toolName, args)
	case "wechat_send_voice":
		payload, errCode, err = s.callSendVoice(ctx, b, args)
	case "wechat_send_text":
		payload, errCode, err = s.callSendText(ctx, b, args)
	case "wechat_send_image":
		payload, errCode, err = s.callSendImage(ctx, b, args)
	case "wechat_send_file":
		payload, errCode, err = s.callSendFile(ctx, b, args)
	case "wechat_react_sticker":
		payload, errCode, err = callReaction(ctx, b, args)
	case "wechat_send_sticker":
		payload, errCode, err = s.callSendSticker(ctx, b, args)
	case "wechat_group_history":
		payload, errCode, err = s.groupHistory(ctx, b, args)
	case "wechat_list_messages":
		payload, errCode, err = s.callListMessages(ctx, b, args)
	case "wechat_get_message":
		payload, errCode, err = s.callGetMessage(ctx, b, args)
	case "wechat_list_chats":
		payload, errCode, err = s.callListChats(ctx, b, args)
	case "memory_search":
		payload, errCode, err = s.callMemorySearch(ctx, b, args)
	case "memory_save":
		payload, errCode, err = s.callMemorySave(ctx, b, args)
	case "memory_forget":
		payload, errCode, err = s.callMemoryForget(ctx, b, args)
	default:
		s.recordToolAudit(ctx, b, toolName, "denied", "unknown_tool", time.Since(start))
		return structuredToolError("unknown_tool", fmt.Sprintf("unknown tool %q", toolName))
	}

	if res, ok := payload.(SendResult); ok && err == nil {
		if err = res.Check(); err != nil {
			errCode = mapGatewayErrCode(err)
		}
	}
	if err != nil {
		decision := "error"
		if errCode == "permission_denied" || errCode == "scope_forbidden" || errCode == "credential_denied" || errCode == "path_outside_allowlist" {
			decision = "denied"
		}
		s.recordToolAudit(ctx, b, toolName, decision, errCode, time.Since(start))
		return structuredToolError(errCode, "工具调用失败，请根据错误代码检查权限和请求状态。")
	}

	reason := "ok"
	if res, ok := payload.(SendResult); ok && res.Status == "skipped" {
		reason = "skipped"
	} else if toolName == "wechat_send_sticker" || toolName == "wechat_react_sticker" {
		reason = "queued"
	}
	s.recordToolAudit(ctx, b, toolName, "allowed", reason, time.Since(start))
	encoded, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return structuredToolError("encode_error", marshalErr.Error())
	}
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: string(encoded)}},
	}
}

func (s *Server) isToolPermitted(b SessionBinding, toolName string) bool {
	for _, def := range s.listToolsForBinding(b) {
		if def.Name == toolName {
			return true
		}
	}
	return false
}

func (s *Server) resolveTargetChatID(b SessionBinding, args map[string]any) (string, string, error) {
	reqChat := strings.TrimSpace(strArg(args, "chat_id"))
	if reqChat == "" {
		return b.ChatID, "", nil
	}
	if !b.Admin && reqChat != b.ChatID {
		return "", "permission_denied", errors.New("public chats cannot target a different chat_id")
	}
	return reqChat, "", nil
}

func (s *Server) callSendText(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	text := strArg(args, "text")
	if strings.TrimSpace(text) == "" {
		return nil, "invalid_arguments", errors.New("text must not be empty")
	}
	quote := strings.TrimSpace(strArg(args, "quote_message_id"))
	if b.Hooks.Text == nil && quote != "" && !b.Admin {
		msg, err := s.gateway.GetMessage(ctx, b.Channel, chatID, quote)
		if err != nil || msg.ChatID != chatID || msg.MessageID != quote {
			return nil, "permission_denied", errors.New("message unavailable")
		}
	}
	res, err := s.sendTurnText(ctx, b, SendTextRequest{
		ChatID:         chatID,
		Text:           text,
		QuoteMessageID: quote,
		MentionUserIDs: strSliceArg(args, "mention_user_ids"),
	})
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return res, "", nil
}

func (s *Server) callSendImage(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	if s.images == nil {
		return nil, "bridge_unavailable", errors.New("image bridge is not configured")
	}
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	dir := ""
	if b.OutputDir != nil {
		dir = b.OutputDir()
	}
	resolved, fromAllowlist, err := s.images.validateImage(b.Admin, b.ChatID, b.MediaSandboxDir, dir, strArg(args, "path"))
	if err != nil {
		return nil, mapBridgeErrCode(err), err
	}

	var original os.FileInfo
	if fromAllowlist {
		original, err = os.Lstat(resolved)
		if err != nil || !original.Mode().IsRegular() || original.ModTime().Before(b.StartedAt) {
			return nil, "permission_denied", errors.New("image not produced during this turn")
		}
	}
	res, sendErr := s.gateway.SendImage(ctx, b.Channel, SendImageRequest{
		ChatID:  chatID,
		Path:    resolved,
		Caption: strArg(args, "caption"),
	})
	if err := b.checkDelivery(chatID, "image", "", res, sendErr); err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	if original != nil {
		if current, statErr := os.Lstat(resolved); statErr != nil || !os.SameFile(original, current) || !current.ModTime().Equal(original.ModTime()) {
			return res, "", nil
		}
	}
	if cleanErr := s.images.CleanupIfTemp(resolved, fromAllowlist); cleanErr != nil {
		s.logger.Warn("failed to clean up temporary generated image", "path", resolved, "error", cleanErr)
	}
	return res, "", nil
}

func (s *Server) callSendFile(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	if s.images == nil {
		return nil, "bridge_unavailable", errors.New("media bridge is not configured")
	}
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	resolved, err := s.images.ValidateFileForSend(b.Admin, b.MediaSandboxDir, strArg(args, "path"))
	if err != nil {
		return nil, mapBridgeErrCode(err), err
	}
	res, sendErr := s.gateway.SendFile(ctx, b.Channel, SendFileRequest{
		ChatID:   chatID,
		Path:     resolved,
		Filename: strArg(args, "filename"),
	})
	if err := b.checkDelivery(chatID, "file", "", res, sendErr); err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return res, "", nil
}

func (s *Server) callSendSticker(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	sourceKind := strings.ToLower(strings.TrimSpace(strArg(args, "source_kind")))
	switch sourceKind {
	case "saved", "pack", "prepared":
	default:
		return nil, "invalid_arguments", errors.New("source_kind must be saved, pack, or prepared")
	}
	if chatID != b.ChatID || b.Hooks.Queue == nil {
		return nil, "permission_denied", context.Canceled
	}
	err = b.Hooks.Queue(ctx, SendStickerRequest{
		ChatID:     chatID,
		SourceKind: sourceKind,
		StickerID:  strArg(args, "sticker_id"),
		PackID:     strArg(args, "pack_id"),
		PreparedID: strArg(args, "prepared_id"),
	})
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return map[string]string{"status": "queued"}, "", nil
}

func (s *Server) callListMessages(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	limit := intArg(args, "limit", 20)
	msgs, err := s.gateway.ListMessages(ctx, b.Channel, chatID, limit)
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	for _, msg := range msgs {
		if msg.ChatID != chatID || chatID == "" {
			return nil, "permission_denied", errors.New("message unavailable")
		}
	}
	return map[string]any{"messages": msgs}, "", nil
}

func (s *Server) callGetMessage(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	chatID, code, err := s.resolveTargetChatID(b, args)
	if err != nil {
		return nil, code, err
	}
	msgID := strings.TrimSpace(strArg(args, "message_id"))
	if msgID == "" {
		return nil, "invalid_arguments", errors.New("message_id is required")
	}
	msg, err := s.gateway.GetMessage(ctx, b.Channel, chatID, msgID)
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	if msg.ChatID != chatID || msg.MessageID != msgID {
		return nil, "permission_denied", errors.New("message unavailable")
	}
	return msg, "", nil
}

func (s *Server) callListChats(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	limit := intArg(args, "limit", 20)
	chats, err := s.gateway.ListChats(ctx, b.Channel, limit)
	if err != nil {
		return nil, mapGatewayErrCode(err), err
	}
	return map[string]any{"chats": chats}, "", nil
}

func (s *Server) callMemorySearch(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	query := strings.TrimSpace(strArg(args, "query"))
	if query == "" {
		return nil, "invalid_arguments", errors.New("query is required")
	}
	access := memoryAccessForBinding(b, true)
	history, _ := args["history_only"].(bool)
	res, err := s.memory.Search(ctx, access, memory.SearchRequest{
		HistoryOnly: history,
		Query:       query,
		Scopes:      strSliceArg(args, "scopes"),
		Limit:       intArg(args, "limit", 5),
	})
	if err != nil {
		return nil, "memory_error", err
	}
	return res, "", nil
}

func (s *Server) callMemorySave(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	content := strings.TrimSpace(strArg(args, "content"))
	if content == "" {
		return nil, "invalid_arguments", errors.New("content is required")
	}
	if raw, ok := args["derived_from"]; ok {
		items, valid := raw.([]any)
		parents := strSliceArg(args, "derived_from")
		_, replace := args["replaces"]
		_, conflict := args["conflicts_with"]
		if !valid || len(items) != len(parents) || b.Audience == nil || replace || conflict {
			return nil, "scope_forbidden", memory.ErrScopeForbidden
		}
		saved, err := s.memory.Derive(ctx, *b.Audience, content, parents)
		if err != nil {
			return nil, "scope_forbidden", err
		}
		return saved, "", nil
	}
	if _, ok := args["conflicts_with"]; ok {
		_, alsoReplacing := args["replaces"]
		if b.Audience == nil || alsoReplacing {
			return nil, "scope_forbidden", memory.ErrScopeForbidden
		}
		id := strArg(args, "conflicts_with")
		if err := s.memory.FlagConflict(ctx, *b.Audience, id, content); err != nil {
			return nil, "scope_forbidden", err
		}
		return map[string]any{"pending_confirmation": true, "memory_id": id}, "", nil
	}
	if _, ok := args["replaces"]; ok {
		if b.Audience == nil || strings.TrimSpace(b.Audience.Text) != "更正为："+content {
			return nil, "scope_forbidden", memory.ErrScopeForbidden
		}
		saved, err := s.memory.Correct(ctx, *b.Audience, strArg(args, "replaces"), content)
		if err != nil {
			return nil, "scope_forbidden", err
		}
		return saved, "", nil
	}
	if b.Audience != nil {
		saved, err := s.memory.Remember(ctx, *b.Audience, content)
		if errors.Is(err, memory.ErrPendingConfirmation) {
			return map[string]any{"pending_confirmation": true, "memory_id": saved.ID}, "", nil
		}
		if err != nil {
			return nil, "scope_forbidden", err
		}
		return saved, "", nil
	}
	scope := strings.TrimSpace(strArg(args, "scope"))
	if scope == "" {
		if b.Admin {
			scope = memory.ScopeOwner
		} else {
			scope = memory.ChatScope(b.ChatID)
		}
	}
	access := memoryAccessForBinding(b, false)
	saved, err := s.memory.Save(ctx, access, memory.SaveRequest{
		Scope:      scope,
		Category:   strArg(args, "category"),
		Content:    content,
		Importance: floatArg(args, "importance", 0.5),
		Source:     b.Channel + ":" + b.ChatID,
		Actor:      b.SenderID,
	})
	if err != nil {
		if errors.Is(err, memory.ErrScopeForbidden) {
			return nil, "scope_forbidden", err
		}
		if errors.Is(err, memory.ErrInvalidScope) {
			return nil, "invalid_arguments", err
		}
		return nil, "memory_error", err
	}
	return saved, "", nil
}

func (s *Server) callMemoryForget(ctx context.Context, b SessionBinding, args map[string]any) (any, string, error) {
	memID := strings.TrimSpace(strArg(args, "memory_id"))
	if memID == "" {
		return nil, "invalid_arguments", errors.New("memory_id is required")
	}
	if b.Audience == nil || b.Audience.Source == "" || strings.TrimSpace(b.Audience.Text) != "遗忘："+memID {
		return nil, "scope_forbidden", memory.ErrScopeForbidden
	}
	access := memoryAccessForBinding(b, false)
	if err := s.memory.Delete(ctx, access, memID, b.Audience.Person); err != nil {
		if errors.Is(err, memory.ErrScopeForbidden) {
			return nil, "scope_forbidden", err
		}
		if errors.Is(err, memory.ErrNotFound) {
			return nil, "not_found", err
		}
		return nil, "memory_error", err
	}
	return map[string]any{"deleted": true, "memoryId": memID}, "", nil
}

func memoryAccessForBinding(b SessionBinding, allowAdminAll bool) memory.AccessContext {
	if b.Audience != nil {
		return b.Audience.Access()
	}
	if b.Admin {
		return memory.OwnerAccess(b.ChatID)
	}
	return memory.ChatAccess(b.ChatID)
}

func (s *Server) recordToolAudit(ctx context.Context, b SessionBinding, toolName, decision, reason string, dur time.Duration) {
	if s.audit == nil {
		return
	}
	_, _ = s.audit.RecordAudit(context.WithoutCancel(ctx), store.AuditLog{
		Channel:    b.Channel,
		ChatID:     b.ChatID,
		SenderID:   b.SenderID,
		Engine:     "mcp",
		ToolName:   toolName,
		Decision:   decision,
		Reason:     reason,
		DurationMS: dur.Milliseconds(),
	})
}

func structuredToolError(code, msg string) toolCallResult {
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"code":      code,
			"message":   msg,
			"retryable": false,
		},
	})
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: string(body)}},
		IsError: true,
	}
}

func mapGatewayErrCode(err error) string {
	var gwErr *GatewayError
	if errors.As(err, &gwErr) && gwErr.Code != "" {
		switch gwErr.Code {
		case "invalid_arguments", "daemon_paused", "permission_denied", "send_failed", "send_unconfirmed", "missing_context_token", "unsupported", "auth_required", "rate_limited", "not_found", "paused", "channel_unavailable":
			return gwErr.Code
		}
	}
	return "gateway_error"
}

func mapBridgeErrCode(err error) string {
	switch {
	case errors.Is(err, ErrCredentialDenied):
		return "credential_denied"
	case errors.Is(err, ErrPathOutsideAllowlist):
		return "path_outside_allowlist"
	case errors.Is(err, ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, ErrInvalidMediaFile):
		return "invalid_media_file"
	default:
		return "media_bridge_error"
	}
}

func writeJSONRPC(w http.ResponseWriter, status int, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

func generateToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func objectSchema(props map[string]any, required []string) map[string]any {
	s := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func stringProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func strArg(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

func strSliceArg(args map[string]any, key string) []string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func intArg(args map[string]any, key string, def int) int {
	raw, ok := args[key]
	if !ok || raw == nil {
		return def
	}
	switch v := raw.(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return def
	}
}

func floatArg(args map[string]any, key string, def float64) float64 {
	raw, ok := args[key]
	if !ok || raw == nil {
		return def
	}
	if v, ok := raw.(float64); ok {
		return v
	}
	return def
}
