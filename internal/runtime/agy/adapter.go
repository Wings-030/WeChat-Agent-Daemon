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

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/store"
)

// Options configures the Antigravity ACP runtime adapter.
type Options struct {
	Config         func() *config.Config
	Store          *store.Store
	Policy         *runtime.PolicyEngine
	Logger         *slog.Logger
	CommandFactory CommandFactory
}

type managedProc struct {
	systemPrompt string
	mcpKey       string
	active       atomic.Pointer[runtime.SessionSpec]
	client       *acpClient
	profile      runtime.Profile
	sessionID    string
	cwd          string
	modelID      string
	lastUsed     time.Time
	busy         bool
}

// Adapter implements runtime.AgentRuntime for Antigravity CLI (`agy acp --stdio`).
type Adapter struct {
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

	stopReap chan struct{}
	reapDone chan struct{}
	closeMu  sync.Mutex
	closed   bool
}

// NewAdapter constructs an Adapter and launches its background idle-process reaper.
func NewAdapter(opts Options) *Adapter {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	a := &Adapter{
		cfgFn:      opts.Config,
		store:      opts.Store,
		policy:     opts.Policy,
		logger:     logger,
		cmdFactory: opts.CommandFactory,
		chatLocks:  make(map[string]*sync.Mutex),
		processes:  make(map[string]*managedProc),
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
	a.stats.Lock()
	a.stats.data.Active++
	a.stats.Unlock()
	defer func() {
		a.stats.Lock()
		defer a.stats.Unlock()
		d := &a.stats.data
		d.Active--
		d.Calls++
		d.ElapsedMS += time.Since(start).Milliseconds()
		if turnErr != nil {
			d.Failures++
		}
		d.Tokens += result.Usage.TotalTokens
	}()
	cfg := a.cfgFn()

	lock := a.lockForChat(spec.Channel, spec.ChatID)
	lock.Lock()
	defer lock.Unlock()

	if a.isClosed() {
		return runtime.TurnResult{}, runtime.ErrSessionClosed
	}

	turnCtx := ctx
	var cancel context.CancelFunc
	if cfg.Runtime.TurnTimeout.Std() > 0 {
		turnCtx, cancel = context.WithTimeout(ctx, cfg.Runtime.TurnTimeout.Std())
		defer cancel()
	}

	// A room has one public ACP session. Only the live permission callback
	// receives the sender's elevated grant, never session storage or CLI flags.
	turn := spec
	if spec.Profile == runtime.ProfileAdminGroup {
		if spec.Channel != "native" || !strings.HasSuffix(spec.ChatID, "@chatroom") || runtime.DetermineProfile(cfg.Admins, spec.Channel, spec.SenderID, true) != spec.Profile || spec.Valid == nil || !spec.Valid() || a.policy == nil {
			return runtime.TurnResult{}, runtime.ErrPermissionDenied
		}
		spec.Profile = runtime.ProfileChatPublic
	}
	cwd := a.resolveCWD(cfg, spec.Profile)
	if spec.Profile == runtime.ProfileChatPublic {
		if err := os.MkdirAll(cwd, 0o750); err != nil {
			return runtime.TurnResult{}, fmt.Errorf("agy: ensure sandbox cwd %q: %w", cwd, err)
		}
	}

	mp, err := a.ensureProcess(turnCtx, cfg, spec, cwd)
	if err != nil {
		return runtime.TurnResult{}, err
	}

	defer a.setBusy(mp, false)
	if spec.BindMCP != nil {
		key, server, release, bindErr := spec.BindMCP(mp.mcpKey)
		if bindErr != nil {
			return runtime.TurnResult{}, fmt.Errorf("agy: activate MCP: %w", bindErr)
		}
		defer release()
		mp.mcpKey = key
		spec.MCPServers = append(spec.MCPServers, server)
	}
	mp.active.Store(&turn)
	defer mp.active.Store(nil)

	recovered, err := a.ensureSession(turnCtx, cfg, spec, mp, cwd)
	if err != nil {
		if errors.Is(err, runtime.ErrProcessExited) {
			a.evictProcess(spec.Channel, spec.ChatID, mp)
		}
		return runtime.TurnResult{}, err
	}

	if spec.SetOutputDir != nil && spec.Profile == runtime.ProfileChatPublic && isSafeSessionID(mp.sessionID) {
		spec.SetOutputDir(filepath.Join(cfg.Runtime.Agy.PublicGeminiDir, cfg.Runtime.Agy.PublicAppDataDir, "brain", mp.sessionID))
	}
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
			if promptText != "" {
				promptText = "[Recovered chat history]\n" + hist + "\n\n" + promptText
			} else {
				promptText = "[Recovered chat history]\n" + hist
			}
		}
	}

	var (
		textBuf   strings.Builder
		toolCalls []runtime.ToolCallSummary
	)

	// ACP session/load has no systemPromptAppend parameter. Refresh the
	// instructions on load and on the first turn after a persona change.
	if mp.systemPrompt != spec.SystemPrompt {
		promptText = "[Updated system prompt]\n" + spec.SystemPrompt + "\n[User message]\n" + promptText
	}
	if spec.Valid != nil && !spec.Valid() {
		return runtime.TurnResult{}, context.Canceled
	}
	stopReason, usage, promptErr := mp.client.SessionPrompt(turnCtx, mp.sessionID, promptText, input.Images, input.Audio, func(u SessionUpdate) {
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
	mp.lastUsed = now
	mp.systemPrompt = spec.SystemPrompt
	a.procMu.Unlock()

	if a.store != nil {
		_ = a.store.UpsertChatSession(context.Background(), store.ChatSession{
			Channel:        spec.Channel,
			ChatID:         spec.ChatID,
			Engine:         a.Name(),
			Profile:        string(spec.Profile),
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

	var (
		sessionID string
		profile   runtime.Profile
	)

	if a.store != nil {
		if cs, err := a.store.GetChatSession(ctx, channel, chatID); err == nil {
			sessionID = cs.AgentSessionID
			profile = runtime.Profile(cs.Profile)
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
		if profile == "" {
			profile = mp.profile
		}
		if mp.sessionID != "" && mp.client.IsAlive() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = mp.client.SessionClose(closeCtx, mp.sessionID)
			cancel()
		}
		_ = mp.client.Close()
	}

	if a.store != nil {
		if err := a.store.DeleteChatSession(ctx, channel, chatID); err != nil {
			return err
		}
	}

	if isSafeSessionID(sessionID) {
		a.cleanSessionCache(cfg, profile, sessionID)
	}
	return nil
}

// CancelTurn requests cancellation of an active turn without acquiring the per-chat turn lock.
func (a *Adapter) CancelTurn(ctx context.Context, channel, chatID string) error {
	key := chatKey(channel, chatID)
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

func (a *Adapter) ensureProcess(ctx context.Context, cfg *config.Config, spec runtime.SessionSpec, cwd string) (*managedProc, error) {
	key := chatKey(spec.Channel, spec.ChatID)

	a.procMu.Lock()
	existing := a.processes[key]
	reusable := existing != nil && existing.profile == spec.Profile && existing.client.IsAlive() && (existing.mcpKey != "") == (spec.BindMCP != nil)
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

	args := buildCLIArgs(cfg.Runtime.Agy, spec.Profile)
	if spec.Profile == runtime.ProfileChatPublic {
		geminiDataDir := filepath.Join(cfg.Runtime.Agy.PublicGeminiDir, cfg.Runtime.Agy.PublicAppDataDir)
		_ = os.MkdirAll(geminiDataDir, 0o750)
	}

	mp := &managedProc{profile: spec.Profile, cwd: cwd, lastUsed: time.Now().UTC(), busy: true}
	permCallback := func(permCtx context.Context, params PermissionParams) bool {
		spec := mp.active.Load()
		if spec == nil || (spec.Valid != nil && !spec.Valid()) {
			return false
		}
		if a.policy == nil {
			return spec.Profile == runtime.ProfileAdminPrivate
		}
		dec := a.policy.Evaluate(permCtx, runtime.PermissionRequest{
			Channel:         spec.Channel,
			ChatID:          spec.ChatID,
			SenderID:        spec.SenderID,
			Profile:         spec.Profile,
			Engine:          a.Name(),
			ToolName:        params.ToolCall.Name,
			ToolKind:        params.ToolCall.Kind,
			Args:            params.ToolCall.Args,
			MediaSandboxDir: spec.MediaSandboxDir,
		})
		return dec.Allowed
	}

	client, err := startACPClient(ctx, a.cmdFactory, cfg.Runtime.Agy.BinaryPath, args, cwd, permCallback, a.logger)
	if err != nil {
		return nil, err
	}

	mp.client = client

	a.procMu.Lock()
	a.processes[key] = mp
	a.procMu.Unlock()
	return mp, nil
}

func (a *Adapter) ensureSession(ctx context.Context, cfg *config.Config, spec runtime.SessionSpec, mp *managedProc, cwd string) (recovered bool, err error) {
	desiredModel := strings.TrimSpace(spec.ModelID)
	if desiredModel == "" {
		desiredModel = strings.TrimSpace(cfg.Runtime.Agy.DefaultModel)
	}

	if mp.sessionID != "" {
		if desiredModel != "" && desiredModel != mp.modelID {
			if setErr := mp.client.SessionSetModel(ctx, mp.sessionID, desiredModel); setErr != nil {
				return false, fmt.Errorf("agy: set model %q: %w", desiredModel, setErr)
			}
			mp.modelID = desiredModel
		}
		return false, nil
	}

	if a.store != nil {
		if cs, getErr := a.store.GetChatSession(ctx, spec.Channel, spec.ChatID); getErr == nil {
			if cs.Engine == a.Name() && cs.Profile == string(spec.Profile) && strings.TrimSpace(cs.AgentSessionID) != "" {
				loadErr := mp.client.SessionLoad(ctx, cs.AgentSessionID, cwd, spec.MCPServers)
				if loadErr == nil {
					mp.sessionID = cs.AgentSessionID
					mp.modelID = cs.ModelID
					if cs.PromptHash == promptDigest(spec.SystemPrompt) {
						mp.systemPrompt = spec.SystemPrompt
					}
					if desiredModel != "" && desiredModel != mp.modelID {
						if setErr := mp.client.SessionSetModel(ctx, mp.sessionID, desiredModel); setErr != nil {
							return false, fmt.Errorf("agy: set model %q: %w", desiredModel, setErr)
						}
						mp.modelID = desiredModel
					}
					return false, nil
				}
				if errors.Is(loadErr, runtime.ErrAuthRequired) || ctx.Err() != nil {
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
	if desiredModel != "" {
		if setErr := mp.client.SessionSetModel(ctx, sid, desiredModel); setErr != nil {
			return false, fmt.Errorf("agy: set model %q: %w", desiredModel, setErr)
		}
		mp.modelID = desiredModel
	}

	if a.store != nil {
		now := time.Now().UTC()
		_ = a.store.UpsertChatSession(ctx, store.ChatSession{
			Channel:        spec.Channel,
			ChatID:         spec.ChatID,
			Engine:         a.Name(),
			Profile:        string(spec.Profile),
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

func (a *Adapter) isClosed() bool {
	a.closeMu.Lock()
	defer a.closeMu.Unlock()
	return a.closed
}

func (a *Adapter) resolveCWD(cfg *config.Config, profile runtime.Profile) string {
	if profile == runtime.ProfileAdminPrivate {
		if strings.TrimSpace(cfg.Runtime.Agy.AdminCWD) != "" {
			return cfg.Runtime.Agy.AdminCWD
		}
		return "."
	}
	return cfg.Runtime.Agy.PublicSandboxCWD
}

func (a *Adapter) cleanSessionCache(cfg *config.Config, profile runtime.Profile, sessionID string) {
	type dirPair struct {
		geminiDir  string
		appDataDir string
	}
	var dirs []dirPair
	switch profile {
	case runtime.ProfileAdminPrivate:
		dirs = append(dirs, dirPair{cfg.Runtime.Agy.AdminGeminiDir, cfg.Runtime.Agy.AdminAppDataDir})
	case runtime.ProfileChatPublic:
		dirs = append(dirs, dirPair{cfg.Runtime.Agy.PublicGeminiDir, cfg.Runtime.Agy.PublicAppDataDir})
	default:
		dirs = append(dirs,
			dirPair{cfg.Runtime.Agy.PublicGeminiDir, cfg.Runtime.Agy.PublicAppDataDir},
			dirPair{cfg.Runtime.Agy.AdminGeminiDir, cfg.Runtime.Agy.AdminAppDataDir},
		)
	}

	for _, d := range dirs {
		if strings.TrimSpace(d.geminiDir) == "" || strings.TrimSpace(d.appDataDir) == "" {
			continue
		}
		base := filepath.Join(d.geminiDir, d.appDataDir)
		convDB := filepath.Join(base, "conversations", sessionID+".db")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(convDB + suffix)
		}
		brainDir := filepath.Join(base, "brain", sessionID)
		_ = os.RemoveAll(brainDir)
	}
}

func buildCLIArgs(agyCfg config.AgyConfig, profile runtime.Profile) []string {
	if profile == runtime.ProfileAdminPrivate {
		return []string{
			"acp",
			"--stdio",
			"--gemini-dir", agyCfg.AdminGeminiDir,
			"--app-data-dir", agyCfg.AdminAppDataDir,
			"--include-default-customizations=true",
			"--dangerously-skip-permissions",
		}
	}
	return []string{
		"acp",
		"--stdio",
		"--gemini-dir", agyCfg.PublicGeminiDir,
		"--app-data-dir", agyCfg.PublicAppDataDir,
		"--include-default-customizations=false",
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
