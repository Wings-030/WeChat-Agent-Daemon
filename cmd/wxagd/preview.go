package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"wechat-agent-daemon/internal/usage"

	"wechat-agent-daemon/internal/backup"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/pipeline"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/scheduler"
	"wechat-agent-daemon/internal/store"
	"wechat-agent-daemon/internal/webui"
)

const (
	previewNativeAccount = "wxid_bot_demo"
	previewNativeOwner   = "wxid_owner_demo"
	previewOCBot         = "oc_bot_demo"
	previewOCOwner       = "oc_owner_demo"
)

type previewRuntime struct {
	config         func() *config.Config
	quotaReset     time.Time
	quotaRefreshed time.Time
	released       bool
	mu             sync.Mutex
	calls          int64
	tokens         int64
	elapsed        int64
}

func (r *previewRuntime) Name() string { return "agy" }

func (r *previewRuntime) Monitor() runtime.Monitor {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	models := []runtime.ModelOption{
		{ID: "gemini-4-neon-low", Name: "Gemini 4 Neon (Low)"},
		{ID: "gemini-4-neon-medium", Name: "Gemini 4 Neon (Medium)"},
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"},
		{ID: "gemini-4-neon-xhigh", Name: "Gemini 4 Neon (Extra High)"},
		{ID: "gemini-4-carbon-low", Name: "Gemini 4 Carbon (Low)"},
		{ID: "gemini-4-carbon-medium", Name: "Gemini 4 Carbon (Medium)"},
		{ID: "gemini-4-carbon-high", Name: "Gemini 4 Carbon (High)"},
		{ID: "gemini-4-hydrogen-low", Name: "Gemini 4 Hydrogen (Low)"},
		{ID: "gemini-4-hydrogen-medium", Name: "Gemini 4 Hydrogen (Medium)"},
		{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)"},
		{ID: "claude-opus-5-5-low", Name: "Claude Opus 5.5 (Low)"},
		{ID: "claude-opus-5-5-medium", Name: "Claude Opus 5.5 (Medium)"},
		{ID: "claude-opus-5-5-high", Name: "Claude Opus 5.5 (High)"},
		{ID: "claude-opus-5-5-xhigh", Name: "Claude Opus 5.5 (Extra High)"},
		{ID: "claude-sonnet-5-5-low", Name: "Claude Sonnet 5.5 (Low)"},
		{ID: "claude-sonnet-5-5-medium", Name: "Claude Sonnet 5.5 (Medium)"},
		{ID: "claude-sonnet-5-5-high", Name: "Claude Sonnet 5.5 (High)"},
	}
	ids := make([]string, len(models))
	for i, m := range models {
		ids[i] = m.ID
	}
	m := runtime.Monitor{
		Sampled: now.Add(-45 * time.Second).UnixMilli(),
		Stale:   false,
		Buckets: []runtime.QuotaBucket{
			{Group: "Gemini Models", Window: "5h", Remaining: 0.784, Reset: now.Add(3*time.Hour + 18*time.Minute).UTC().Format(time.RFC3339)},
			{Group: "Gemini Models", Window: "weekly", Remaining: 0.625, Reset: now.Add(92 * time.Hour).UTC().Format(time.RFC3339)},
			{Group: "Claude Models", Window: "5h", Remaining: 0.44, Reset: now.Add(2*time.Hour + 42*time.Minute).UTC().Format(time.RFC3339)},
			{Group: "Claude Models", Window: "weekly", Remaining: 0.285, Reset: now.Add(92 * time.Hour).UTC().Format(time.RFC3339)},
		},
		Models:       ids,
		ModelOptions: models,
		Usage: []runtime.UsageBucket{
			{Purpose: "dm", Model: ids[0], Calls: 102 + r.calls, Reported: 102 + r.calls, Reused: 83, Failures: 2, Input: 300000 + r.tokens, Output: 36250, Total: 336250 + r.tokens, ElapsedMS: 218400 + r.elapsed},
			{Purpose: "group", Model: ids[1], Calls: 40, Reported: 40, Reused: 31, Failures: 1, Input: 130000, Output: 20000, Total: 150000, ElapsedMS: 80000},
		},
		Calls:     142 + r.calls,
		Failures:  3,
		Tokens:    486250 + r.tokens,
		ElapsedMS: 298400 + r.elapsed,
		Active:    0,
	}
	if r.config != nil {
		m.QuotaDisabled = !r.config().Runtime.Agy.AutoQuota
	}
	if !r.quotaRefreshed.IsZero() {
		m.Sampled = r.quotaRefreshed.UnixMilli()
	}
	if now.Before(r.quotaReset) {
		b := &m.Buckets[3]
		b.Remaining = 0
		b.Reset = r.quotaReset.Format(time.RFC3339)
		if !m.QuotaDisabled {
			if r.released {
				m.Released = []string{b.Group}
			} else {
				m.Holds = []runtime.QuotaHold{{Group: b.Group, Windows: []string{"weekly"}, Reason: "exhausted", Until: r.quotaReset.UnixMilli(), CheckAt: r.quotaReset.UnixMilli()}}
			}
		}
	}
	return m
}

func (r *previewRuntime) RefreshQuota(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.quotaRefreshed = time.Now()
	r.quotaReset = time.Time{}
	return nil
}

func (r *previewRuntime) ReleaseQuota(group, model string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if group != "Claude Models" || model != "" || r.released || !time.Now().Before(r.quotaReset) || !r.config().Runtime.Agy.AutoQuota {
		return fmt.Errorf("no preview hold")
	}
	r.released = true
	return nil

}

func (r *previewRuntime) RunTurn(_ context.Context, spec runtime.SessionSpec, input runtime.PromptInput, _ func(runtime.TurnEvent)) (runtime.TurnResult, error) {
	r.mu.Lock()
	r.calls++
	r.tokens += 320
	r.elapsed += 840
	n := r.calls
	r.mu.Unlock()

	prompt := strings.TrimSpace(input.Text)
	if len([]rune(prompt)) > 36 {
		prompt = string([]rune(prompt)[:36]) + "…"
	}
	sid := fmt.Sprintf("preview-sess-%s-%d", spec.ChatID, n)
	reply := "收到，" + prompt + "。"
	switch {
	case strings.Contains(prompt, "早安"):
		reply = "早呀，今天出门记得带伞。\n九点半有站会，先吃个早餐吧。"
	case strings.Contains(prompt, "晚安"):
		reply = "今天就到这里吧，伸个懒腰，早点休息。\n晚安，明天见 🌙"
	case strings.Contains(prompt, "开会") || strings.Contains(prompt, "会议"):
		reply = "再过十五分钟开会，记得带上回归清单。\n有阻塞的需求我们先过一遍。"
	case strings.Contains(prompt, "桌游"):
		reply = "周五七点半，还是靠窗那桌。\n阿泽带游戏，还差一位，谁来？"
	case strings.Contains(prompt, "羽毛球"):
		reply = "周六下午两点，南山球馆三号场见！"
	}

	return runtime.TurnResult{
		SessionID:  sid,
		Text:       reply,
		StopReason: "end_turn",
	}, nil
}

func (r *previewRuntime) ResetSession(context.Context, string, string) error { return nil }
func (r *previewRuntime) CancelTurn(context.Context, string, string) error   { return nil }
func (r *previewRuntime) Close() error                                       { return nil }

type previewChannel struct {
	name      string
	accountID string
	detail    string
	chats     []mcp.ChatSummary
}

func (c *previewChannel) Name() string { return c.name }
func (c *previewChannel) Capabilities() mcp.Capabilities {
	return mcp.Capabilities{
		SendText:     true,
		SendImage:    true,
		SendFile:     true,
		SendVoice:    c.name == "native",
		SendSticker:  c.name == "native",
		SendQuote:    c.name == "native",
		ReadMessages: c.name == "native",
		ListChats:    true,
	}
}
func (c *previewChannel) Start(context.Context, channel.EventHandler) error { return nil }
func (c *previewChannel) Close() error                                      { return nil }
func (c *previewChannel) Status() channel.HealthStatus {
	return channel.HealthStatus{
		Channel:   c.name,
		Enabled:   true,
		Connected: true,
		AccountID: c.accountID,
		Detail:    c.detail,
		UpdatedAt: time.Now().UTC(),
	}
}
func (c *previewChannel) SendText(_ context.Context, req mcp.SendTextRequest) (mcp.SendResult, error) {
	return mcp.SendResult{MessageID: fmt.Sprintf("preview-msg-%d", time.Now().UnixNano()), Status: "sent"}, nil
}
func (c *previewChannel) SendImage(context.Context, mcp.SendImageRequest) (mcp.SendResult, error) {
	return mcp.SendResult{Status: "sent"}, nil
}
func (c *previewChannel) SendFile(context.Context, mcp.SendFileRequest) (mcp.SendResult, error) {
	return mcp.SendResult{Status: "sent"}, nil
}
func (c *previewChannel) SendSticker(context.Context, mcp.SendStickerRequest) (mcp.SendResult, error) {
	return mcp.SendResult{Status: "sent"}, nil
}
func (c *previewChannel) ListMessages(context.Context, string, int) ([]mcp.MessageSummary, error) {
	return nil, nil
}
func (c *previewChannel) GetMessage(context.Context, string, string) (mcp.MessageSummary, error) {
	return mcp.MessageSummary{}, nil
}
func (c *previewChannel) ListChats(context.Context, int) ([]mcp.ChatSummary, error) {
	out := make([]mcp.ChatSummary, len(c.chats))
	copy(out, c.chats)
	return out, nil
}
func (c *previewChannel) SendTyping(context.Context, string, bool) error { return nil }

type previewEnv struct {
	RootDir    string
	ConfigPath string
	CfgMgr     *config.Manager
	Store      *store.Store
	Memory     *memory.Store
	Sandbox    *media.Sandbox
	Backups    *backup.Manager
	Channels   *channel.Registry
	Runtime    *previewRuntime
	Pipeline   *pipeline.Engine
	Logger     *slog.Logger
	StartedAt  time.Time
}

func (e *previewEnv) Close() {
	if e.Pipeline != nil {
		e.Pipeline.Close()
	}
	if e.Memory != nil {
		_ = e.Memory.Close()
	}
	if e.Store != nil {
		_ = e.Store.Close()
	}
	if e.RootDir != "" {
		_ = os.RemoveAll(e.RootDir)
	}
}

func buildPreviewEnv(ctx context.Context, listenAddr string) (*previewEnv, error) {
	root, err := os.MkdirTemp("", "wxagd-preview-*")
	if err != nil {
		return nil, fmt.Errorf("create preview temp dir: %w", err)
	}
	env := &previewEnv{
		RootDir:   root,
		StartedAt: time.Now().UTC().Add(-(3*time.Hour + 24*time.Minute + 15*time.Second)),
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			env.Close()
		}
	}()

	dataDir := filepath.ToSlash(filepath.Join(root, "data"))
	cfgPath := filepath.Join(root, "config.yaml")
	env.ConfigPath = cfgPath

	rawCfg := fmt.Sprintf(`daemon:
  data_dir: %s
  backup_interval: 24h
  log_level: info
  log_format: text
  paused: false

admins:
  memory_owner: [%s, %s, %s, %s]
  native_ids:
    - %s
  weixinoc_ids:
    - %s

channels:
  native:
    enabled: true
    base_url: http://127.0.0.1:6174
    token: demo-native-token-placeholder
    account_id: %s
    consumer_id: wxagd-preview
    sse_idle_timeout: 45s
    event_window: 24h
  weixinoc:
    enabled: true
    base_url: https://ilinkai.weixin.qq.com
    cdn_base_url: https://novac2c.cdn.weixin.qq.com/c2c
    bot_token: demo-weixinoc-token-placeholder
    bot_id: %s
    poll_timeout: 40s

runtime:
  default_engine: agy
  global_concurrency: 5
  turn_timeout: 3m
  idle_process_ttl: 15m
  cold_start_history_limit: 20
  agy:
    binary_path: agy
    default_model: gemini-4-neon-high
    gemini_dir: %s/agy-gemini
    app_data_dir: wxagd-public
    cwd: %s

security:
  public_rate_limit_per_min: 12
  image_gen_rate_limit_per_hour: 6

access:
  dm_mode: whitelist
  dm_whitelist:
    - wxid_friend_alice
    - wxid_friend_bob
    - wxid_colleague_lin
    - wxid_su_design
    - wxid_fang_qa
  group_reply: quote
  group_replies: {"10001@chatroom": mention, "10005@chatroom": mention}
  group_mode: probability
  group_whitelist:
    - 10001@chatroom
    - 10002@chatroom
    - 10003@chatroom
    - 10005@chatroom
  wake_prefixes:
    - 小助手
    - 助手
  probability_reply:
    enabled: true
    probability: 0.2
    cooldown: 3m
    allowed_groups:
      - 10001@chatroom

pipeline:
  idle_review: 30m
  presets:
    早安问候: 自然地打个早安招呼，顺便关心一下今天的安排和天气。
    晚安打卡: 用轻松温柔的语气提醒早点休息，别熬夜看手机。
    桌游邀约: 在群里邀请一位朋友参加周五晚的桌游局。
    球馆集合: 提醒大家周六一起打羽毛球。
    会议提醒: 简短提醒 15 分钟后开会，提前准备好资料。
  commands:
    /hours: 工作日 09:30–18:30 在线，其他时间看到消息会第一时间回复。
    /about: 本机个人微信助手，支持日常问答、语音回复、记忆管理与定时提醒。
  debounce_window: 3s
  max_bubbles: 4
  long_text_threshold: 250
  strip_markdown: true
  strip_trailing_period: false
  delay_log_base: 2.0
  delay_min: 400ms
  delay_max: 3500ms
  delay_jitter_ratio: 0.2

peripherals:
  embedding:
    enabled: true
    base_url: https://dashscope.aliyuncs.com/compatible-mode/v1
    api_key: demo-embedding-placeholder
    model: text-embedding-v3
    timeout: 5s
  tts:
    enabled: true
    base_url: https://api.fish.audio
    api_key: demo-tts-placeholder
    model: s3-pro
    reference_id: voice-demo-01
    timeout: 20s
    max_chars: 100
    cooldown: 60s
    daily_limit: 30

webui:
  enabled: true
  listen_addr: %s

mcp:
  listen_addr: 127.0.0.1:0
`,
		dataDir,
		previewNativeAccount, previewNativeOwner, previewOCBot, previewOCOwner,
		previewNativeOwner,
		previewOCOwner,
		previewNativeAccount,
		previewOCBot,
		dataDir, root,
		listenAddr,
	)

	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0o600); err != nil {
		return nil, fmt.Errorf("write preview config: %w", err)
	}

	cfgMgr, err := config.NewManager(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("load preview config: %w", err)
	}
	env.CfgMgr = cfgMgr
	cfg := cfgMgr.Get()

	for _, dir := range []string{cfg.Daemon.DataDir, cfg.Daemon.MediaSandboxDir, cfg.Runtime.Agy.CWD} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}

	secretRegistry := logging.NewSecretRegistry(cfg.Secrets()...)
	logger, _, err := logging.New(logging.Options{Level: "info", Format: "text"}, secretRegistry)
	if err != nil {
		return nil, fmt.Errorf("init preview logger: %w", err)
	}
	env.Logger = logger

	coreStore, err := store.Open(ctx, cfg.Daemon.DBPath)
	if err != nil {
		return nil, fmt.Errorf("open preview core store: %w", err)
	}
	env.Store = coreStore

	memStore, err := memory.Open(ctx, cfg.Daemon.MemoryDBPath, memory.Options{
		Logger: logger.With("component", "memory"),
	})
	if err != nil {
		return nil, fmt.Errorf("open preview memory store: %w", err)
	}
	env.Memory = memStore

	sandbox, err := media.NewSandbox(cfg.Daemon.MediaSandboxDir, logger.With("component", "media"))
	if err != nil {
		return nil, fmt.Errorf("init preview sandbox: %w", err)
	}
	env.Sandbox = sandbox

	backups := &backup.Manager{
		Root:  filepath.Join(cfg.Daemon.DataDir, "backups"),
		Paths: [3]string{cfg.Daemon.DBPath, cfg.Daemon.MemoryDBPath, cfgPath},
	}
	env.Backups = backups

	chRegistry := channel.NewRegistry()
	chRegistry.Register(&previewChannel{
		name:      "native",
		accountID: previewNativeAccount,
		detail:    "SSE 实时流在线 · 延迟 18ms（测试预览）",
		chats:     previewChats(),
	})
	chRegistry.Register(&previewChannel{
		name:      "weixinoc",
		accountID: previewOCBot,
		detail:    "长轮询在线 · 已绑定管理员（测试预览）",
		chats: []mcp.ChatSummary{
			{ChatID: previewOCOwner, Name: "林晚星 (Weixin OC)", IsGroup: false},
		},
	})
	env.Channels = chRegistry

	rt := &previewRuntime{config: cfgMgr.Get, quotaReset: time.Now().Add(92 * time.Hour)}
	env.Runtime = rt

	pipeEngine := pipeline.NewEngine(pipeline.Options{
		Config:   cfgMgr.Get,
		Store:    coreStore,
		Memory:   memStore,
		Runtime:  rt,
		Channels: chRegistry,
		Sandbox:  sandbox,
		Logger:   logger.With("component", "pipeline"),
	})
	env.Pipeline = pipeEngine
	chRegistry.SetPauseGuard(pipeEngine.IsPaused)

	if err := seedPreviewData(ctx, env); err != nil {
		return nil, fmt.Errorf("seed preview data: %w", err)
	}
	cleanupOnErr = false
	return env, nil
}

func seedPreviewData(ctx context.Context, env *previewEnv) error {
	env.Store.RecordIncident(store.Incident{Feature: "draft", Model: "preview-model", Category: "permission", Stage: "request_permission", Reason: "draft_not_allowed", Source: "wxagd", Tool: "run_command", Kind: "execute", Trace: "preview-01", Outcome: "not_sent"})
	now := time.Now().UTC()
	cfg := env.CfgMgr.Get()

	var turns []usage.Turn
	for i := 39; i >= 0; i-- {
		at := now.Add(-time.Duration(i) * 3 * time.Hour).UnixMilli()
		id := fmt.Sprintf("sample-%02d", i)
		counts := usage.Counts{Input: new(int64(120 + i*7)), Read: new(int64(340 + i*23)), Write: new(int64(0)), Output: new(int64(60)), Total: new(int64(520 + i*30))}
		r := usage.Turn{ID: id, Trace: id, Engine: "agy", Model: "gemini-4-neon-high", Session: id,
			Target:  usage.Target{Channel: "native", Account: previewNativeAccount, Chat: previewNativeOwner, ChatType: "dm"},
			Purpose: "dm", Mode: "persistent", Reused: true, Status: "success", Started: at, Finished: at + 1200, Elapsed: 1200, Counts: counts,
			Reported: counts.Total, StepTotal: counts.Total, Source: "both", Quality: "matched", Steps: []usage.Step{{Index: 1, Model: "gemini-4-neon-high", Counts: counts}}}
		if i%3 == 0 {
			r.Task = "demo-task"
			r.Purpose = "scheduled"
			r.Mode = "ephemeral"
			r.Reused = false
		}
		turns = append(turns, r)
	}
	if err := env.Store.SaveUsage(ctx, turns); err != nil {
		return err
	}

	// 1. Seed active chat sessions.
	sessions := []store.ChatSession{
		{Channel: "native", ChatID: previewNativeOwner, Engine: "agy", AgentSessionID: "agy-sess-admin-native", ModelID: "gemini-4-neon-high", LastActiveAt: now.Add(-6 * time.Minute), LastReplyAt: now.Add(-6 * time.Minute)},
		{Channel: "weixinoc", ChatID: previewOCOwner, Engine: "agy", AgentSessionID: "agy-sess-admin-oc", ModelID: "gemini-4-neon-high", LastActiveAt: now.Add(-19 * time.Minute), LastReplyAt: now.Add(-19 * time.Minute)},
	}
	for _, cs := range sessions {
		if err := env.Store.UpsertChatSession(ctx, cs); err != nil {
			return err
		}
	}

	// 2. Seed realistic chat history across admin private and public sessions.
	chatLogs := []store.ChatLog{
		{Channel: "native", ChatID: previewNativeOwner, MessageID: "m-101", SenderID: previewNativeOwner, SenderName: "林晚星", Direction: "incoming", MsgType: "text", Content: "帮我记一下，下周二下午两点半去牙科复诊，提前半小时提醒我。", OccurredAt: now.Add(-90 * time.Minute)},
		{Channel: "native", ChatID: previewNativeOwner, MessageID: "m-102", SenderID: previewNativeAccount, SenderName: "助手", Direction: "outgoing", MsgType: "text", Content: "记好啦，已经存入你的私密记忆并设好下周二 14:00 的提醒。", OccurredAt: now.Add(-89 * time.Minute)},
		{Channel: "native", ChatID: previewNativeOwner, MessageID: "m-103", SenderID: previewNativeOwner, SenderName: "林晚星", Direction: "incoming", MsgType: "voice", Content: "[语音消息（8秒）]", OccurredAt: now.Add(-25 * time.Minute)},
		{Channel: "native", ChatID: previewNativeOwner, MessageID: "m-104", SenderID: previewNativeAccount, SenderName: "助手", Direction: "outgoing", MsgType: "text", Content: "听完啦，明天上海多云转小雨，气温 14~20°C，明早 08:30 我发消息提醒你带伞。", OccurredAt: now.Add(-24 * time.Minute)},
		{Channel: "native", ChatID: previewNativeOwner, MessageID: "m-105", SenderID: previewNativeOwner, SenderName: "林晚星", Direction: "incoming", MsgType: "text", Content: "对了，最近控糖了，以后点咖啡只喝无糖美式或燕麦拿铁。", OccurredAt: now.Add(-7 * time.Minute)},
		{Channel: "native", ChatID: previewNativeOwner, MessageID: "m-106", SenderID: previewNativeAccount, SenderName: "助手", Direction: "outgoing", MsgType: "text", Content: "收到，已更新你的咖啡偏好记录！", OccurredAt: now.Add(-6 * time.Minute)},

		{Channel: "weixinoc", ChatID: previewOCOwner, MessageID: "m-201", SenderID: previewOCOwner, SenderName: "林晚星", Direction: "incoming", MsgType: "text", Content: "OC 这边能正常收到消息吗？帮我看下本周站会定时任务开着没。", OccurredAt: now.Add(-20 * time.Minute)},
		{Channel: "weixinoc", ChatID: previewOCOwner, MessageID: "m-202", SenderID: previewOCBot, SenderName: "助手", Direction: "outgoing", MsgType: "text", Content: "一切正常！工作日 09:00 的站会提醒正在运行中，明早会准时推送。", OccurredAt: now.Add(-19 * time.Minute)},

		{Channel: "native", ChatID: "wxid_friend_alice", MessageID: "m-301", SenderID: "wxid_friend_alice", SenderName: "陈小雨", Direction: "incoming", MsgType: "text", Content: "这周六下午有空去打羽毛球吗？", OccurredAt: now.Add(-42 * time.Minute)},
		{Channel: "native", ChatID: "wxid_friend_alice", MessageID: "m-302", SenderID: previewNativeAccount, SenderName: "助手", Direction: "outgoing", MsgType: "text", Content: "周六下午可以呀，老地方南山球馆吗？", OccurredAt: now.Add(-41 * time.Minute)},

		{Channel: "native", ChatID: "10001@chatroom", MessageID: "m-401", SenderID: "wxid_friend_bob", SenderName: "阿泽", Direction: "incoming", MsgType: "text", Content: "@小助手 周末桌游推荐个 4 人德策游戏呗", OccurredAt: now.Add(-27 * time.Minute)},
		{Channel: "native", ChatID: "10001@chatroom", MessageID: "m-402", SenderID: previewNativeAccount, SenderName: "助手", Direction: "outgoing", MsgType: "text", Content: "4 人局推荐《勃艮第城堡》或者《方舟动物园》，节奏紧凑耐玩！", OccurredAt: now.Add(-26 * time.Minute)},
	}
	for _, entry := range chatLogs {
		entry.AccountID = previewNativeAccount
		if entry.Channel == "weixinoc" {
			entry.AccountID = previewOCBot
		}
		if _, err := env.Store.AppendChatLog(ctx, entry); err != nil {
			return err
		}
	}

	// 3. Seed tool execution and policy denial audit logs.
	audits := []store.AuditLog{
		{Channel: "native", ChatID: previewNativeOwner, SenderID: previewNativeOwner, Engine: "agy", ToolName: "memory_recall", Decision: "allowed", Reason: "administrator authorized", DurationMS: 18, CreatedAt: now.Add(-55 * time.Minute)},
		{Channel: "native", ChatID: previewNativeOwner, SenderID: previewNativeOwner, Engine: "agy", ToolName: "schedule_create", Decision: "allowed", Reason: "task created", DurationMS: 24, CreatedAt: now.Add(-50 * time.Minute)},
		{Channel: "native", ChatID: "10001@chatroom", SenderID: "wxid_friend_bob", Engine: "agy", ToolName: "search_web", Decision: "allowed", Reason: "public search allowlist", DurationMS: 640, CreatedAt: now.Add(-26 * time.Minute)},
		{Channel: "native", ChatID: "10001@chatroom", SenderID: "wxid_friend_bob", Engine: "agy", ToolName: "run_command", Decision: "denied", Reason: "shell execution forbidden in public chats", DurationMS: 1, CreatedAt: now.Add(-25 * time.Minute)},
		{Channel: "native", ChatID: "wxid_friend_alice", SenderID: "wxid_friend_alice", Engine: "agy", ToolName: "read_file", Decision: "denied", Reason: "path blocked by credential denylist", DurationMS: 1, CreatedAt: now.Add(-21 * time.Minute)},
		{Channel: "native", ChatID: "wxid_friend_alice", SenderID: "wxid_friend_alice", Engine: "agy", ToolName: "wechat_send_voice", Decision: "allowed", Reason: "tts synthesized (22 chars)", DurationMS: 1120, CreatedAt: now.Add(-18 * time.Minute)},
		{Channel: "weixinoc", ChatID: previewOCOwner, SenderID: previewOCOwner, Engine: "agy", ToolName: "schedule_list", Decision: "allowed", Reason: "administrator authorized", DurationMS: 9, CreatedAt: now.Add(-15 * time.Minute)},
		{Channel: "native", ChatID: "10002@chatroom", SenderID: "wxid_colleague_lin", Engine: "agy", ToolName: "wechat_open_red_packet", Decision: "denied", Reason: "financial tool hard-denied", DurationMS: 0, CreatedAt: now.Add(-10 * time.Minute)},
		{Channel: "native", ChatID: previewNativeOwner, SenderID: previewNativeOwner, Engine: "agy", ToolName: "memory_save", Decision: "allowed", Reason: "owner preference updated", DurationMS: 14, CreatedAt: now.Add(-6 * time.Minute)},
	}
	for _, a := range audits {
		if _, err := env.Store.RecordAudit(ctx, a); err != nil {
			return err
		}
	}

	// 4. Seed scheduled tasks and execution history.
	nativeAdminTarget := scheduler.Target{Channel: "native", Account: previewNativeAccount, Chat: previewNativeOwner, Owner: previewNativeOwner}
	ocAdminTarget := scheduler.Target{Channel: "weixinoc", Account: previewOCBot, Chat: previewOCOwner, Owner: previewOCOwner}
	groupTarget := scheduler.Target{Channel: "native", Account: previewNativeAccount, Chat: "10001@chatroom", Owner: previewNativeOwner}

	t1, err := env.Store.CreateTask(ctx, nativeAdminTarget, "提醒我今天 09:30 有产品站会，顺便简洁报一下上海天气和穿衣建议。", "", "0 9 * * 1-5", now.Add(-26*time.Hour))
	if err != nil {
		return err
	}
	// Simulate two past runs for task 1 by claiming and finishing it against historical timestamps.
	if claimed, err := env.Store.ClaimTask(ctx, now.Add(-2*time.Hour)); err == nil && claimed != nil {
		_ = env.Store.FinishTask(ctx, claimed.ID, "completed")
	}
	if _, err := env.Store.CreateTask(ctx, ocAdminTarget, "提醒我给家里打个电话，并核对下周出差航班与酒店预订。", now.Add(22*time.Hour).Format(time.RFC3339), "", now); err != nil {
		return err
	}
	t3, err := env.Store.CreateTask(ctx, nativeAdminTarget, "晚上十点提醒喝水、拉伸并准备休息，别熬夜写代码。", "", "0 22 * * *", now.Add(-48*time.Hour))
	if err != nil {
		return err
	}
	if claimed, err := env.Store.ClaimTask(ctx, now.Add(-1*time.Hour)); err == nil && claimed != nil {
		_ = env.Store.FinishTask(ctx, claimed.ID, "completed")
	}
	if err := env.Store.ManageTask(ctx, t3.ID, "pause"); err != nil {
		return err
	}
	if _, err := env.Store.CreateTask(ctx, groupTarget, "周五晚上在群里轻松问问大家这周末要不要约一局桌游。", "", "0 18 * * 5", now); err != nil {
		return err
	}
	_ = t1

	// 5. Seed pending learning samples so Memory Center displays pending consolidation count.
	winAdmin := memory.Window("native", previewNativeAccount, previewNativeOwner)
	winGroup := memory.Window("native", previewNativeAccount, "10001@chatroom")
	for i, s := range []store.Sample{
		{Window: winAdmin, Channel: "native", Account: previewNativeAccount, Chat: previewNativeOwner, Sender: previewNativeOwner, Message: "sample-1", Body: "最近打算把键盘换成静音红轴。"},
		{Window: winAdmin, Channel: "native", Account: previewNativeAccount, Chat: previewNativeOwner, Sender: previewNativeOwner, Message: "sample-2", Body: "下个月想去京都看红叶。"},
		{Window: winGroup, Channel: "native", Account: previewNativeAccount, Chat: "10001@chatroom", Sender: "wxid_friend_alice", Message: "sample-3", Body: "周六下午两点老地方集合打球！"},
		{Window: winGroup, Channel: "native", Account: previewNativeAccount, Chat: "10001@chatroom", Sender: "wxid_friend_bob", Message: "sample-4", Body: "我带勃艮第城堡豪华版过去。"},
	} {
		_ = i
		if err := env.Store.EnqueueSample(ctx, s); err != nil {
			return err
		}
	}

	// 6. Seed Memory Center (identities, global facts, owner private facts, version chains, pinned, expiring, shareable L1).
	pair := pipeline.VerifiedPair(cfg)
	owner := pair.Shared
	nativeID := memory.Identity{Channel: "native", Account: previewNativeAccount, User: previewNativeOwner}
	ocID := memory.Identity{Channel: "weixinoc", Account: previewOCBot, User: previewOCOwner}
	for _, obs := range []struct {
		id          memory.Identity
		chat, alias string
	}{
		{nativeID, previewNativeOwner, "林晚星"},
		{nativeID, "10001@chatroom", "晚星"},
		{ocID, previewOCOwner, "林晚星 (OC)"},
	} {
		if err := env.Memory.Observe(ctx, obs.id, owner, obs.chat, obs.alias); err != nil {
			return err
		}
	}

	// Global public memories.
	globalAccess := memory.OwnerAccess("preview-seed")
	for _, content := range []string{
		"助手对外统一使用简洁自然的中文日常口语，不堆砌客套词。",
		"产品研发日常群每周三下午 15:00 同步本周迭代进度与阻塞项。",
		"群聊回复优先简短自然，遇到长技术说明超过 250 字时整段发送。",
	} {
		if _, err := env.Memory.Save(ctx, globalAccess, memory.SaveRequest{
			Scope:    memory.ScopeGlobal,
			Category: "rule",
			Content:  content,
			Actor:    owner,
		}); err != nil {
			return err
		}
	}

	// Owner private memories via real Center APIs (so version chains, pins, expiry, and share/restrict all work!).
	seedPrivate := []memory.CenterChange{
		// 工作与技术星团
		{Action: "create", Content: "我习惯在晚上 10 点之后处理深度开发任务，重要日程提醒优先通过 WeChat Native 发送。", Pinned: true},
		{Action: "create", Content: "新加坡 VPS 内存只有 3.8 GiB，所有 Go 服务保持零 CGO 静态编译并严控常驻内存。"},
		{Action: "create", Content: "项目记忆检索继续采用 SQLite FTS5 加 DashScope text-embedding-v3 混合召回方案。"},
		{Action: "create", Content: "平时写代码偏爱静音红轴机械键盘和暗色极简界面。"},
		// 饮食与健康星团
		{Action: "create", Content: "我对芒果轻微过敏，以后推荐甜品或点外卖时请自动避开芒果类饮品和蛋糕。", Pinned: true},
		{Action: "create", Content: "平时喝拿铁偏爱标准糖和全脂奶。"},
		{Action: "create", Content: "我爱喝无糖冰美式"},
		{Action: "create", Content: "晚上八点之后尽量不再喝咖啡，改喝温水或无咖啡因花茶。"},
		// 日程与提醒星团
		{Action: "create", Content: "下周二下午 14:30 需要去牙科复诊，提醒我提前半小时出门。", Expires: now.Add(7 * 24 * time.Hour).UnixMilli()},
		{Action: "create", Content: "下个月计划去京都看红叶，需要提前两周核对航班与酒店预订。", Expires: now.Add(25 * 24 * time.Hour).UnixMilli()},
		{Action: "create", Content: "每周五晚上留出两小时给周末桌游小分队，不排加班会议。"},
		// 兴趣与社交星团
		{Action: "create", Content: "我喜欢打羽毛球和桌游"},
		{Action: "create", Content: "我喜欢德式策略桌游"},
		{Action: "create", Content: "周末打羽毛球常去南山球馆，一般和陈小雨、阿泽一起约双打。"},
		{Action: "create", Content: "桌游小分队最常开的是《勃艮第城堡》和《方舟动物园》四人局。"},
	}
	for _, ch := range seedPrivate {
		if err := env.Memory.ChangePrivate(ctx, pair, ch); err != nil {
			return err
		}
	}

	// Inspect to get IDs for correction and sharing.
	center, err := env.Memory.Inspect(ctx, pair, "", 0)
	if err != nil {
		return err
	}
	for _, entry := range center.Entries {
		switch entry.Content {
		case "平时喝拿铁偏爱标准糖和全脂奶。":
			if err := env.Memory.ChangePrivate(ctx, pair, memory.CenterChange{
				Action:  "correct",
				ID:      entry.ID,
				Content: "现在控糖了，点咖啡只喝无糖冰美式或无糖燕麦拿铁。",
			}); err != nil {
				return err
			}
		case "我喜欢打羽毛球和桌游", "我喜欢德式策略桌游":
			if err := env.Memory.ChangePrivate(ctx, pair, memory.CenterChange{
				Action:  "share",
				ID:      entry.ID,
				Confirm: entry.ID,
			}); err != nil {
				return err
			}
		}
	}

	// Seed other contacts' L3 DM memories and L2 group memories so the admin
	// constellation displays all contacts and groups on this WeChat account.
	aliceID := memory.Identity{Channel: "native", Account: previewNativeAccount, User: "wxid_friend_alice"}
	bobID := memory.Identity{Channel: "native", Account: previewNativeAccount, User: "wxid_friend_bob"}
	linID := memory.Identity{Channel: "native", Account: previewNativeAccount, User: "wxid_colleague_lin"}
	alicePerson := aliceID.ID()
	bobPerson := bobID.ID()
	linPerson := linID.ID()
	for _, obs := range []struct {
		id                  memory.Identity
		person, chat, alias string
	}{
		{aliceID, alicePerson, "wxid_friend_alice", "陈小雨"},
		{aliceID, alicePerson, "10001@chatroom", "陈小雨"},
		{bobID, bobPerson, "wxid_friend_bob", "阿泽"},
		{bobID, bobPerson, "10001@chatroom", "阿泽"},
		{linID, linPerson, "wxid_colleague_lin", "林产品"},
		{linID, linPerson, "10002@chatroom", "林产品"},
	} {
		if err := env.Memory.Observe(ctx, obs.id, obs.person, obs.chat, obs.alias); err != nil {
			return err
		}
	}

	aliceDM := memory.Window("native", previewNativeAccount, "wxid_friend_alice")
	bobDM := memory.Window("native", previewNativeAccount, "wxid_friend_bob")
	linDM := memory.Window("native", previewNativeAccount, "wxid_colleague_lin")
	groupBoard := memory.Window("native", previewNativeAccount, "10001@chatroom")
	groupDev := memory.Window("native", previewNativeAccount, "10002@chatroom")

	otherMems := []struct {
		aud  memory.Audience
		text string
	}{
		{memory.Audience{Person: alicePerson, Window: aliceDM, Source: "a-1", Text: "陈小雨周末常去南山球馆打羽毛球双打。"}, "陈小雨周末常去南山球馆打羽毛球双打。"},
		{memory.Audience{Person: alicePerson, Window: aliceDM, Source: "a-2", Text: "陈小雨平时点咖啡偏爱少冰燕麦抹茶拿铁。"}, "陈小雨平时点咖啡偏爱少冰燕麦抹茶拿铁。"},
		{memory.Audience{Person: alicePerson, Window: aliceDM, Source: "a-3", Text: "陈小雨下个月打算和朋友一起去京都旅游。"}, "陈小雨下个月打算和朋友一起去京都旅游。"},
		{memory.Audience{Person: bobPerson, Window: bobDM, Source: "b-1", Text: "阿泽收藏了《勃艮第城堡》豪华版和全套拓展。"}, "阿泽收藏了《勃艮第城堡》豪华版和全套拓展。"},
		{memory.Audience{Person: bobPerson, Window: bobDM, Source: "b-2", Text: "阿泽偏爱客制化静音红轴机械键盘和精酿啤酒。"}, "阿泽偏爱客制化静音红轴机械键盘和精酿啤酒。"},
		{memory.Audience{Person: linPerson, Window: linDM, Source: "l-1", Text: "林产品每周三下午组织产品研发同步会并跟进上线排期。"}, "林产品每周三下午组织产品研发同步会并跟进上线排期。"},
		{memory.Audience{Person: bobPerson, Window: groupBoard, Source: "g-1", Group: true, Text: "周末桌游小分队约定每周五晚 19:30 开四人德策桌游局。"}, "周末桌游小分队约定每周五晚 19:30 开四人德策桌游局。"},
		{memory.Audience{Person: alicePerson, Window: groupBoard, Source: "g-2", Group: true, Text: "桌游群里大家最想重开《方舟动物园》和《勃艮第城堡》。"}, "桌游群里大家最想重开《方舟动物园》和《勃艮第城堡》。"},
		{memory.Audience{Person: linPerson, Window: groupDev, Source: "g-3", Group: true, Text: "产品研发日常群确认新版本采用 Go 零 CGO 静态部署方案。"}, "产品研发日常群确认新版本采用 Go 零 CGO 静态部署方案。"},
	}
	for _, om := range otherMems {
		if _, err := env.Memory.Remember(ctx, om.aud, om.text); err != nil {
			return err
		}
	}

	if err := seedPreviewStickers(ctx, env, now); err != nil {
		return err
	}
	if err := seedPreviewScenes(ctx, env, now); err != nil {
		return err
	}

	// 7. Seed media sandbox cleanup report by pruning two expired demo temp files.
	for _, fname := range []string{"expired-voice.silk", "expired-img.png"} {
		if path, err := env.Sandbox.SaveBytes("native", previewNativeOwner, filepath.Ext(fname), []byte("preview-temp")); err == nil {
			old := now.Add(-36 * time.Hour)
			_ = os.Chtimes(path, old, old)
		}
	}
	if _, err := env.Sandbox.PruneOlderThan(now.Add(-24 * time.Hour)); err != nil {
		return err
	}

	// 8. Seed a real verified SQLite snapshot so Operations tab shows live backup entries and DB sizes.
	if _, err := env.Backups.Create(ctx); err != nil {
		return err
	}
	return nil
}

func runPreview(ctx context.Context, listenAddr string) error {
	env, err := buildPreviewEnv(ctx, listenAddr)
	if err != nil {
		return err
	}
	defer env.Close()

	webSrv := webui.NewServer(webui.Options{
		PreviewNative: env.previewNative,
		ListenAddr:    listenAddr,
		Version:       version + "-preview",
		StartedAt:     env.StartedAt,
		ConfigManager: env.CfgMgr,
		Sandbox:       env.Sandbox,
		Backups:       env.Backups,
		Store:         env.Store,
		Memory:        env.Memory,
		Pipeline:      env.Pipeline,
		Channels:      env.Channels,
		Logger:        env.Logger.With("component", "webui"),
	})
	if err := webSrv.Start(ctx); err != nil {
		return fmt.Errorf("start preview webui: %w", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = webSrv.Close(shutCtx)
	}()

	env.Logger.Info("wxagd test preview started",
		"webui_url", webSrv.BaseURL(),
		"preview_dir", env.RootDir,
	)
	<-ctx.Done()
	env.Logger.Info("wxagd test preview stopped")
	return nil
}

func (*previewRuntime) Draft(context.Context, runtime.SessionSpec, string) (string, error) {
	return "这是本地预览草稿，不会发送到微信。", nil
}
