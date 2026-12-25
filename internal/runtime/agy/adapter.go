package agy

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/usage"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

// Options configures the Antigravity ACP runtime adapter.
type Options struct {
	Usage          usage.Sink
	Config         func() *config.Config
	Store          *store.Store
	Policy         *runtime.PolicyEngine
	Logger         *slog.Logger
	CommandFactory CommandFactory
}

type activeTurn struct {
	runtime.SessionSpec
	canUseMCPTool func(string) bool
}

type managedProc struct {
	reused       bool
	cursor       promptCursor
	systemPrompt string
	mcpKey       string
	active       atomic.Pointer[activeTurn]
	client       *acpClient
	sessionID    string
	cwd          string
	modelID      string
	lastUsed     time.Time
	busy         bool
}

// Adapter implements runtime.AgentRuntime for Antigravity CLI (`agy acp --stdio`).
type Adapter struct {
	sink       usage.Sink
	stats      monitor
	cfgFn      func() *config.Config
	store      *store.Store
	policy     *runtime.PolicyEngine
	logger     *slog.Logger
	cmdFactory CommandFactory

	locksMu   sync.Mutex
	chatLocks map[string]*sync.Mutex

	procMu    sync.Mutex
	processes map[string]*managedProc

	stopReap  chan struct{}
	reapDone  chan struct{}
	closeMu   sync.Mutex
	closed    bool
	temporary map[string]context.CancelFunc // Per-chat lock permits one active turn.
}

// NewAdapter constructs an Adapter and launches its background idle-process reaper.
func NewAdapter(opts Options) *Adapter {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	a := &Adapter{
		sink:       opts.Usage,
		cfgFn:      opts.Config,
		store:      opts.Store,
		policy:     opts.Policy,
		logger:     logger,
		cmdFactory: opts.CommandFactory,
		chatLocks:  make(map[string]*sync.Mutex),
		processes:  make(map[string]*managedProc),
		temporary:  make(map[string]context.CancelFunc),
		stopReap:   make(chan struct{}),
		reapDone:   make(chan struct{}),
	}
	go a.reapLoop()
	return a
}

// Name returns the runtime identifier ("agy").
func (a *Adapter) Name() string {
	return "agy"
}

// RunTurn executes a single conversational turn for a WeChat chat, reusing
// long-lived sessions and recovering via session/load or cold-start history.
func (a *Adapter) RunTurn(
	ctx context.Context,
	spec runtime.SessionSpec,
	input runtime.PromptInput,
	onEvent func(runtime.TurnEvent),
) (result runtime.TurnResult, turnErr error) {
	start := time.Now()
	purpose := spec.Purpose
	if purpose == "" {
		purpose = "dm"
		if spec.Audience != nil && spec.Audience.Group {
			purpose = "group"
		}
	}
	lock := a.lockForChat(spec.Channel, spec.ChatID)
	lock.Lock()
	defer lock.Unlock()

	cfg := a.cfgFn()
	model := strings.TrimSpace(spec.ModelID)
	if model == "" {
		model = strings.TrimSpace(cfg.Runtime.Agy.DefaultModel)
	}
	if err := a.preflight(ctx, purpose, model, spec.TraceID); err != nil {
		return runtime.TurnResult{}, err
	}
	call := a.begin(purpose, model)
	call.bind(spec, spec.Ephemeral)
	if spec.TraceID != "" {
		call.trace = spec.TraceID
	}
	defer func() {
		if turnErr == nil {
			a.finish(call, call.checkStop())
		} else {
			a.finish(call, turnErr)
		}
	}()
	turnCtx, cancel, err := a.turnContext(ctx, spec, cfg.Runtime.TurnTimeout.Std())
	if err != nil {
		return runtime.TurnResult{}, err
	}
	defer cancel()

	turn := activeTurn{SessionSpec: spec}
	turn.TraceID, turn.Purpose, turn.ModelID = call.trace, purpose, model
	cwd := a.resolveCWD(cfg)
	if err := os.MkdirAll(cwd, 0o750); err != nil {
		return runtime.TurnResult{}, fmt.Errorf("agy: ensure cwd %q: %w", cwd, err)
	}

	call.stage = "process_start"
	mp, err := a.ensureProcess(turnCtx, cfg, spec, cwd)
	if err != nil {
		return runtime.TurnResult{}, err
	}

	var window *transcriptWindow
	if spec.Ephemeral {
		defer func() {
			mp.closeSession()
			window.collect(call)
			if isSafeSessionID(mp.sessionID) {
				a.cleanSessionCache(cfg, mp.sessionID)
			}
		}()
	} else {
		defer a.setBusy(mp, false)
	}
	if spec.BindMCP != nil {
		call.stage = "mcp_bind"
		key, server, release, bindErr := spec.BindMCP(mp.mcpKey)
		if bindErr != nil {
			return runtime.TurnResult{}, fmt.Errorf("agy: activate MCP: %w", bindErr)
		}
		defer release()
		mp.mcpKey = key
		if server.Name == "wxagd" {
			turn.canUseMCPTool = server.CanUseTool
		}
		spec.MCPServers = append(spec.MCPServers, server)
	}
	mp.active.Store(&turn)
	defer mp.active.Store(nil)

	call.stage = "session"
	recovered, err := a.ensureSession(turnCtx, spec, mp, cwd, model)
	if err != nil {
		if errors.Is(err, runtime.ErrProcessExited) {
			a.evictProcess(spec.Channel, spec.ChatID, mp)
		}
		return runtime.TurnResult{}, err
	}

	call.turn.Session = mp.sessionID
	call.reused, call.model = mp.reused, mp.modelID
	if spec.SetOutputDir != nil && isSafeSessionID(mp.sessionID) {
		spec.SetOutputDir(filepath.Join(cfg.Runtime.Agy.GeminiDir, cfg.Runtime.Agy.AppDataDir, "brain", mp.sessionID))
	}
	input, nextCursor := mp.cursor.prepare(spec, input, recovered)
	promptText := runtime.BuildTurnPrompt(input)
	if recovered {
		coldLogs := spec.ColdStartHistory
		if len(coldLogs) == 0 && a.store != nil && cfg.Runtime.ColdStartHistoryLimit > 0 {
			if loadedLogs, logErr := a.store.ListRecentChatLogs(turnCtx, spec.Channel, spec.ChatID, cfg.Runtime.ColdStartHistoryLimit); logErr == nil {
				coldLogs = loadedLogs
			}
		}
		if input.RecoverText != nil {
			input.Text = input.RecoverText(coldLogs)
			promptText = runtime.BuildTurnPrompt(input)
		} else if hist := runtime.FormatColdStartHistory(coldLogs); hist != "" {
			promptText = prompt.History(hist, promptText)
		}
	}

	var (
		textBuf   strings.Builder
		toolCalls []runtime.ToolCallSummary
	)

	// ACP session/load has no systemPromptAppend parameter. Refresh the
	// instructions on load and on the first turn after a persona change.
	if mp.systemPrompt != spec.SystemPrompt {
		promptText = prompt.SystemUpdate(spec.SystemPrompt, promptText)
	}
	if err := turnCtx.Err(); err != nil {
		return runtime.TurnResult{}, err
	}
	if spec.Valid != nil && !spec.Valid() {
		return runtime.TurnResult{}, context.Canceled
	}
	if a.QuotaBlocked(mp.modelID) {
		return runtime.TurnResult{}, errQuotaPaused
	}
	call.stage = "prompt"
	window = a.startUsage(cfg, call)
	if !spec.Ephemeral {
		defer window.collect(call)
	}
	stopReason, usage, promptErr := mp.client.SessionPrompt(turnCtx, mp.sessionID, promptText, input.Images, input.Audio, func(u SessionUpdate) {
		a.observeTool(call, u)
		switch u.Type {
		case "agent_thought_chunk":
			if onEvent != nil && u.Text != "" {
				onEvent(runtime.TurnEvent{Type: runtime.EventThought, Text: u.Text})
			}
		case "agent_message_chunk":
			if u.Text != "" {
				textBuf.WriteString(u.Text)
				if onEvent != nil {
					onEvent(runtime.TurnEvent{Type: runtime.EventTextDelta, Text: u.Text})
				}
			}
		case "tool_call":
			if u.Tool != nil {
				toolCalls = append(toolCalls, *u.Tool)
				if onEvent != nil {
					onEvent(runtime.TurnEvent{Type: runtime.EventToolCall, Tool: u.Tool})
				}
			}
		case "tool_call_update":
			if u.Tool != nil {
				toolCalls = mergeToolCallUpdate(toolCalls, *u.Tool)
				if onEvent != nil {
					onEvent(runtime.TurnEvent{Type: runtime.EventToolUpdate, Tool: u.Tool})
				}
			}
		case "usage_update":
			if u.Usage != nil && onEvent != nil {
				onEvent(runtime.TurnEvent{Type: runtime.EventUsage, Usage: u.Usage})
			}
		}
	})

	call.stop = stopReason
	call.usage = usage
	if promptErr != nil {
		if turnCtx.Err() != nil {
			cancelCtx, cancelTimeout := context.WithTimeout(context.Background(), 500*time.Millisecond)
			_ = mp.client.SessionCancel(cancelCtx, mp.sessionID)
			cancelTimeout()
			a.evictProcess(spec.Channel, spec.ChatID, mp)
			if errors.Is(turnCtx.Err(), context.DeadlineExceeded) {
				return runtime.TurnResult{}, runtime.ErrTurnTimeout
			}
			return runtime.TurnResult{}, turnCtx.Err()
		}
		if errors.Is(promptErr, runtime.ErrProcessExited) {
			a.evictProcess(spec.Channel, spec.ChatID, mp)
		}
		return runtime.TurnResult{}, promptErr
	}

	now := time.Now().UTC()
	a.procMu.Lock()
	completed := turnCtx.Err() == nil && (stopReason == "" || stopReason == "end_turn")
	if completed {
		mp.cursor = nextCursor
		mp.systemPrompt = spec.SystemPrompt
	}
	mp.lastUsed = now
	a.procMu.Unlock()

	if completed && !spec.Ephemeral && a.store != nil {
		_ = a.store.UpsertChatSession(context.Background(), store.ChatSession{
			Channel:        spec.Channel,
			ChatID:         spec.ChatID,
			Engine:         a.Name(),
			AgentSessionID: mp.sessionID,
			ModelID:        mp.modelID,
			PromptHash:     promptDigest(spec.SystemPrompt),
			LastActiveAt:   now,
		})
	}

	if onEvent != nil {
		onEvent(runtime.TurnEvent{Type: runtime.EventDone})
	}

	return runtime.TurnResult{
		SessionID:  mp.sessionID,
		Text:       textBuf.String(),
		StopReason: stopReason,
		ToolCalls:  toolCalls,
		Usage:      usage,
		Duration:   time.Since(start),
	}, nil
}

// ResetSession terminates any active session/process for the chat, deletes its
// DB mapping, and removes retired conversation and brain cache directories.
func (a *Adapter) ResetSession(ctx context.Context, channel, chatID string) error {
	cfg := a.cfgFn()
	lock := a.lockForChat(channel, chatID)
	lock.Lock()
	defer lock.Unlock()

	var sessionID string

	if a.store != nil {
		if cs, err := a.store.GetChatSession(ctx, channel, chatID); err == nil {
			sessionID = cs.AgentSessionID
		}
	}

	key := chatKey(channel, chatID)
	a.procMu.Lock()
	mp := a.processes[key]
	delete(a.processes, key)
	a.procMu.Unlock()

	if mp != nil {
		if sessionID == "" {
			sessionID = mp.sessionID
		}
		mp.closeSession()
	}

	if a.store != nil {
		a.recoverTail(ctx, cfg, sessionID)
		if err := a.store.DeleteChatSession(ctx, channel, chatID); err != nil {
			return err
		}
	}

	if isSafeSessionID(sessionID) {
		a.cleanSessionCache(cfg, sessionID)
	}
	return nil
}

// CancelTurn requests cancellation of an active turn without acquiring the per-chat turn lock.
func (a *Adapter) CancelTurn(ctx context.Context, channel, chatID string) error {
	key := chatKey(channel, chatID)
	a.closeMu.Lock()
	stop := a.temporary[key]
	a.closeMu.Unlock()
	if stop != nil {
		stop()
		return nil
	}
	a.procMu.Lock()
	mp := a.processes[key]
	a.procMu.Unlock()
	if mp == nil || mp.sessionID == "" || !mp.client.IsAlive() {
		return runtime.ErrSessionNotFound
	}
	return mp.client.SessionCancel(ctx, mp.sessionID)
}

// Close stops the idle reaper and terminates all managed ACP child processes.
func (a *Adapter) Close() error {
	a.closeMu.Lock()
	if a.closed {
		a.closeMu.Unlock()
		return nil
	}
	a.closed = true
	for _, stop := range a.temporary {
		stop()
	}
	a.closeMu.Unlock()

	close(a.stopReap)
	<-a.reapDone

	a.procMu.Lock()
	procs := make([]*managedProc, 0, len(a.processes))
	for k, mp := range a.processes {
		procs = append(procs, mp)
		delete(a.processes, k)
	}
	a.procMu.Unlock()

	for _, mp := range procs {
		_ = mp.client.Close()
	}
	return nil
}

func (mp *managedProc) closeSession() {
	if mp.sessionID != "" && mp.client.IsAlive() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = mp.client.SessionClose(closeCtx, mp.sessionID)
		cancel()
	}
	_ = mp.client.Close()
}

func (a *Adapter) ensureProcess(ctx context.Context, cfg *config.Config, spec runtime.SessionSpec, cwd string) (*managedProc, error) {
	if spec.Ephemeral {
		return a.startProcess(ctx, cfg, cwd)
	}
	key := chatKey(spec.Channel, spec.ChatID)

	a.procMu.Lock()
	existing := a.processes[key]
	reusable := existing != nil && existing.client.IsAlive() && (existing.mcpKey != "") == (spec.BindMCP != nil)
	if reusable {
		existing.busy = true
	}
	a.procMu.Unlock()

	if reusable {
		return existing, nil
	}
	if existing != nil {
		a.evictProcess(spec.Channel, spec.ChatID, existing)
	}

	mp, err := a.startProcess(ctx, cfg, cwd)
	if err != nil {
		return nil, err
	}
	a.procMu.Lock()
	a.processes[key] = mp
	a.procMu.Unlock()
	return mp, nil
}

func (a *Adapter) startProcess(ctx context.Context, cfg *config.Config, cwd string) (*managedProc, error) {
	args := buildCLIArgs(cfg.Runtime.Agy)
	geminiDataDir := filepath.Join(cfg.Runtime.Agy.GeminiDir, cfg.Runtime.Agy.AppDataDir)
	_ = os.MkdirAll(geminiDataDir, 0o750)

	mp := &managedProc{cwd: cwd, lastUsed: time.Now().UTC(), busy: true}
	permCallback := func(permCtx context.Context, params PermissionParams) bool {
		spec := mp.active.Load()
		if spec == nil {
			return a.denied("agy", "", "", params, "no_active_turn")
		}
		deny := func(reason string) bool { return a.denied(spec.Purpose, spec.ModelID, spec.TraceID, params, reason) }
		if spec.Valid != nil && !spec.Valid() {
			return deny("binding_expired")
		}
		if a.policy == nil {
			return spec.Admin || deny("no_policy")
		}
		dec := a.policy.Evaluate(permCtx, runtime.PermissionRequest{
			TurnPermissions: spec.TurnPermissions,
			ChatID:          spec.ChatID,
			Engine:          a.Name(),
			ToolName:        params.ToolCall.Name,
			ToolKind:        params.ToolCall.Kind,
			CanUseMCPTool:   spec.canUseMCPTool,
			Args:            params.ToolCall.Args,
			MediaSandboxDir: spec.MediaSandboxDir,
		})
		return dec.Allowed || deny(dec.Reason)
	}

	client, err := startACPClient(ctx, a.cmdFactory, cfg.Runtime.Agy.BinaryPath, args, cwd, permCallback, a.logger)
	if err != nil {
		return nil, err
	}

	mp.client = client
	return mp, nil
}

func (a *Adapter) ensureSession(ctx context.Context, spec runtime.SessionSpec, mp *managedProc, cwd, desiredModel string) (recovered bool, err error) {
	applyModel := func() error {
		if desiredModel == "" || desiredModel == mp.modelID {
			return nil
		}
		if err := mp.client.SessionSetModel(ctx, mp.sessionID, desiredModel); err != nil {
			return fmt.Errorf("agy: set model %q: %w", desiredModel, err)
		}
		mp.modelID = desiredModel
		a.logger.Debug("agy session model set", "channel", spec.Channel, "chat_id", spec.ChatID, "model", desiredModel)
		return nil
	}

	mp.reused = mp.sessionID != ""
	if mp.reused {
		return false, applyModel()
	}

	if !spec.Ephemeral && a.store != nil {
		if cs, getErr := a.store.GetChatSession(ctx, spec.Channel, spec.ChatID); getErr == nil {
			if cs.Engine == a.Name() && strings.TrimSpace(cs.AgentSessionID) != "" {
				loadErr := mp.client.SessionLoad(ctx, cs.AgentSessionID, cwd, spec.MCPServers)
				if loadErr == nil {
					mp.reused = true
					mp.sessionID = cs.AgentSessionID
					// Only trust model selections acknowledged by this process.
					mp.modelID = ""
					if cs.PromptHash == promptDigest(spec.SystemPrompt) {
						mp.systemPrompt = spec.SystemPrompt
					}
					return false, applyModel()
				}
				if errors.Is(loadErr, runtime.ErrQuotaExceeded) || errors.Is(loadErr, runtime.ErrAuthRequired) || ctx.Err() != nil {
					return false, loadErr
				}
				a.logger.Warn("agy session/load failed; recovering with fresh session and cold-start history",
					"channel", spec.Channel, "chat_id", spec.ChatID, "session_id", cs.AgentSessionID, "error", loadErr)
				recovered = true
			} else if cs.Engine != "" && cs.Engine != a.Name() {
				recovered = true
			}
		}
	}

	sid, err := mp.client.SessionNew(ctx, cwd, spec.MCPServers, spec.SystemPrompt)
	if err != nil {
		return false, err
	}
	mp.sessionID = sid
	mp.systemPrompt = spec.SystemPrompt
	if err := applyModel(); err != nil {
		return false, err
	}

	if !spec.Ephemeral && a.store != nil {
		now := time.Now().UTC()
		_ = a.store.UpsertChatSession(ctx, store.ChatSession{
			Channel:        spec.Channel,
			ChatID:         spec.ChatID,
			Engine:         a.Name(),
			AgentSessionID: sid,
			ModelID:        mp.modelID,
			PromptHash:     promptDigest(spec.SystemPrompt),
			LastActiveAt:   now,
		})
	}
	return recovered, nil
}

func (a *Adapter) evictProcess(channel, chatID string, target *managedProc) {
	key := chatKey(channel, chatID)
	a.procMu.Lock()
	cur := a.processes[key]
	if cur == target {
		delete(a.processes, key)
	}
	a.procMu.Unlock()
	if target != nil {
		_ = target.client.Close()
	}
}

func promptDigest(prompt string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(prompt)))
}

func (a *Adapter) setBusy(mp *managedProc, busy bool) {
	a.procMu.Lock()
	mp.busy = busy
	mp.lastUsed = time.Now().UTC()
	a.procMu.Unlock()
}

func (a *Adapter) reapLoop() {
	defer close(a.reapDone)
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-a.stopReap:
			return
		case <-ticker.C:
			cfg := a.cfgFn()
			ttl := cfg.Runtime.IdleProcessTTL.Std()
			if ttl <= 0 {
				continue
			}
			now := time.Now().UTC()
			var expired []struct {
				key string
				mp  *managedProc
			}
			a.procMu.Lock()
			for k, mp := range a.processes {
				if !mp.busy && now.Sub(mp.lastUsed) >= ttl {
					expired = append(expired, struct {
						key string
						mp  *managedProc
					}{key: k, mp: mp})
					delete(a.processes, k)
				}
			}
			a.procMu.Unlock()
			for _, item := range expired {
				_ = item.mp.client.Close()
			}
		}
	}
}

func (a *Adapter) lockForChat(channel, chatID string) *sync.Mutex {
	key := chatKey(channel, chatID)
	a.locksMu.Lock()
	defer a.locksMu.Unlock()
	m, ok := a.chatLocks[key]
	if !ok {
		m = &sync.Mutex{}
		a.chatLocks[key] = m
	}
	return m
}

// Temporary processes stay out of the reusable pool, but must remain cancellable.
func (a *Adapter) turnContext(ctx context.Context, spec runtime.SessionSpec, timeout time.Duration) (context.Context, context.CancelFunc, error) {
	a.closeMu.Lock()
	defer a.closeMu.Unlock()
	if a.closed {
		return nil, nil, runtime.ErrSessionClosed
	}
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	if !spec.Ephemeral {
		return ctx, cancel, nil
	}
	key := chatKey(spec.Channel, spec.ChatID)
	a.temporary[key] = cancel
	return ctx, func() {
		cancel()
		a.closeMu.Lock()
		delete(a.temporary, key)
		a.closeMu.Unlock()
	}, nil
}

func (a *Adapter) resolveCWD(cfg *config.Config) string {
	if cwd := strings.TrimSpace(cfg.Runtime.Agy.CWD); cwd != "" {
		return cwd
	}
	return "."
}

// cleanSessionCache removes the on-disk cache for one session in the single
// agy account directory used by every chat.
func (a *Adapter) cleanSessionCache(cfg *config.Config, sessionID string) {
	geminiDir := strings.TrimSpace(cfg.Runtime.Agy.GeminiDir)
	appDataDir := strings.TrimSpace(cfg.Runtime.Agy.AppDataDir)
	if geminiDir == "" || appDataDir == "" {
		return
	}
	base := filepath.Join(geminiDir, appDataDir)
	convDB := filepath.Join(base, "conversations", sessionID+".db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(convDB + suffix)
	}
	brainDir := filepath.Join(base, "brain", sessionID)
	_ = os.RemoveAll(brainDir)
}

// buildCLIArgs launches agy against the single account directory. Every tool
// call is gated by the live permission callback (administrator ID = full
// access, everyone else = restricted), never by separate logins.
func buildCLIArgs(agyCfg config.AgyConfig) []string {
	return []string{
		"acp",
		"--stdio",
		"--gemini-dir", agyCfg.GeminiDir,
		"--app-data-dir", agyCfg.AppDataDir,
		"--include-default-customizations=true",
	}
}

func chatKey(channel, chatID string) string {
	return channel + "\x00" + chatID
}

func isSafeSessionID(sid string) bool {
	if sid == "" || sid == "." || sid == ".." {
		return false
	}
	return !strings.ContainsAny(sid, `/\`) && !strings.Contains(sid, "..")
}

func mergeToolCallUpdate(list []runtime.ToolCallSummary, upd runtime.ToolCallSummary) []runtime.ToolCallSummary {
	if upd.ID != "" {
		for i := range list {
			if list[i].ID == upd.ID {
				if upd.Status != "" {
					list[i].Status = upd.Status
				}
				if upd.Name != "" {
					list[i].Name = upd.Name
				}
				if upd.Kind != "" {
					list[i].Kind = upd.Kind
				}
				return list
			}
		}
	}
	return append(list, upd)
}
