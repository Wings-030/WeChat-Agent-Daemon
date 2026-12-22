package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"wechat-agent-daemon/internal/usage"

	"wechat-agent-daemon/internal/backup"
	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/channel/weixinoc"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/ops"
	"wechat-agent-daemon/internal/pipeline"
	"wechat-agent-daemon/internal/runtime"
	"wechat-agent-daemon/internal/runtime/agy"
	"wechat-agent-daemon/internal/store"
	"wechat-agent-daemon/internal/webui"
)

var (
	version   = "dev"
	commit    = "none"
	buildTime = "unknown"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "wxagd: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "configs/config.yaml", "path to YAML configuration file")
	exitAlert := flag.Bool("notify-exit", false, "systemd ExecStopPost failure notification")
	restore := flag.String("restore-backup", "", "offline restore from a local snapshot ID")
	checkConfig := flag.Bool("check-config", false, "validate configuration and exit")
	showVersion := flag.Bool("version", false, "print build version and exit")
	smokePrompt := flag.String("smoke-prompt", "", "run a single isolated agy smoke turn and exit")
	smokeAdmin := flag.Bool("smoke-admin", false, "grant administrator capabilities to -smoke-prompt")
	smokeChat := flag.String("smoke-chat", "smoke-test-chat", "chat ID for -smoke-prompt")
	smokeModel := flag.String("smoke-model", "", "override model ID for -smoke-prompt (defaults to runtime.agy.default_model)")
	preview := flag.Bool("preview", false, "run isolated WebUI test preview mode with seeded demo data")
	previewAddr := flag.String("preview-addr", "127.0.0.1:8765", "WebUI listen address for -preview mode")
	flag.Parse()
	endpoint := os.Getenv("WXAGD_ALERT_URL")
	os.Unsetenv("WXAGD_ALERT_URL")
	if *exitAlert {
		result := os.Getenv("SERVICE_RESULT")
		if result == "" || result == "success" {
			return nil
		}
		return ops.Notify(context.Background(), endpoint, "守护进程异常退出")
	}

	if *showVersion {
		fmt.Printf("wxagd %s (commit %s, built %s)\n", version, commit, buildTime)
		return nil
	}

	if *preview {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runPreview(ctx, *previewAddr)
	}

	startedAt := time.Now().UTC()

	cfgMgr, err := config.NewManager(*configPath)
	if err != nil {
		return err
	}
	cfg := cfgMgr.Get()

	if *checkConfig {
		fmt.Printf("config OK: %s (engine=%s)\n",
			*configPath, cfg.Runtime.DefaultEngine)
		return nil
	}

	secretRegistry := logging.NewSecretRegistry(cfg.Secrets()...)
	logger, levelVar, err := logging.New(logging.Options{
		Level:  cfg.Daemon.LogLevel,
		Format: cfg.Daemon.LogFormat,
	}, secretRegistry)
	if err != nil {
		return fmt.Errorf("init logger: %w", err)
	}

	for _, dir := range []string{
		cfg.Daemon.DataDir,
		cfg.Daemon.MediaSandboxDir,
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("ensure runtime directory %q: %w", dir, err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	backups := &backup.Manager{Root: filepath.Join(cfg.Daemon.DataDir, "backups"), Paths: [3]string{cfg.Daemon.DBPath, cfg.Daemon.MemoryDBPath, *configPath}}
	if *restore != "" {
		return backups.Restore(ctx, *restore)
	}
	coreStore, err := store.Open(ctx, cfg.Daemon.DBPath)
	if err != nil {
		return fmt.Errorf("open core store: %w", err)
	}
	defer func() {
		if closeErr := coreStore.Close(); closeErr != nil {
			logger.Error("close core store failed", "error", closeErr)
		}
	}()

	coreStore.SetIncidentRedactor(secretRegistry.Redact)
	logger, flushIncidents := incidentLogger(logger, coreStore)
	defer flushIncidents()
	memStore, err := memory.Open(ctx, cfg.Daemon.MemoryDBPath, memory.Options{
		Embedder: buildEmbedder(cfg),
		Logger:   logger.With("component", "memory"),
	})
	if err != nil {
		return fmt.Errorf("open memory store: %w", err)
	}
	defer func() {
		if closeErr := memStore.Close(); closeErr != nil {
			logger.Error("close memory store failed", "error", closeErr)
		}
	}()

	sandbox, err := media.NewSandbox(cfg.Daemon.MediaSandboxDir, logger.With("component", "media"))
	if err != nil {
		return fmt.Errorf("init media sandbox: %w", err)
	}

	policyEngine := runtime.NewPolicyEngine(cfg.Security, coreStore)
	imageBridge := mcp.NewImageBridge(mcp.ImageBridgeConfig{
		AllowlistDirs:      cfg.Runtime.Agy.ImageOutputAllowlist,
		CredentialDenylist: cfg.Security.EffectiveCredentialDenylist(),
		RateLimitPerHour:   cfg.Security.ImageGenRateLimitPerHour,
		AutoCleanup:        true,
	})

	var (
		chMu       sync.Mutex
		nativeCh   *native.Adapter
		weixinocCh *weixinoc.Adapter
		chRegistry = channel.NewRegistry()
		isSmoke    = strings.TrimSpace(*smokePrompt) != ""
	)

	mcpListenAddr := cfg.MCP.ListenAddr
	if isSmoke {
		mcpListenAddr = "127.0.0.1:0"
	}

	mcpSrv := mcp.NewServer(mcp.ServerOptions{
		Config: cfgMgr.Get, State: coreStore,
		ListenAddr: mcpListenAddr,
		Gateway:    chRegistry,
		Memory:     memStore,
		Images:     imageBridge,
		Audit:      coreStore,
		Logger:     logger.With("component", "mcp"),
	})
	if err := mcpSrv.Start(ctx); err != nil {
		return fmt.Errorf("start mcp server: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if closeErr := mcpSrv.Close(shutdownCtx); closeErr != nil {
			logger.Error("close mcp server failed", "error", closeErr)
		}
	}()

	recorder := usage.NewRecorder(coreStore, logger)
	defer recorder.Close()
	agyAdapter := agy.NewAdapter(agy.Options{
		Usage:  recorder,
		Config: cfgMgr.Get,
		Store:  coreStore,
		Policy: policyEngine,
		Logger: logger.With("component", "agy"),
	})
	defer func() {
		if closeErr := agyAdapter.Close(); closeErr != nil {
			logger.Error("close agy adapter failed", "error", closeErr)
		}
	}()

	if isSmoke {
		return runSmokeTurn(ctx, cfg, memStore, mcpSrv, agyAdapter, *smokePrompt, *smokeAdmin, *smokeChat, *smokeModel)
	}

	retentionCtx, stopRetention := context.WithCancel(ctx)
	retentionDone := make(chan struct{})
	go func() {
		defer close(retentionDone)
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			if u := cfgMgr.Get().Usage; u.Enabled {
				if err := coreStore.PruneUsage(retentionCtx, time.Now(), u.DetailDays, u.StepDays); err != nil && retentionCtx.Err() == nil {
					logger.Warn("usage retention failed")
				}
			}
			select {
			case <-retentionCtx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	defer func() { stopRetention(); <-retentionDone }()
	recoverCtx, stopRecovery := context.WithTimeout(ctx, 2*time.Second)
	agyAdapter.RecoverUsage(recoverCtx)
	stopRecovery()
	stopMonitor := agyAdapter.StartMonitor(ctx)
	defer stopMonitor()
	pipeEngine := pipeline.NewEngine(pipeline.Options{
		Config:   cfgMgr.Get,
		Store:    coreStore,
		Memory:   memStore,
		Runtime:  agyAdapter,
		MCP:      mcpSrv,
		Channels: chRegistry,
		Sandbox:  sandbox,
		Logger:   logger.With("component", "pipeline"),
	})
	defer pipeEngine.Close()

	chRegistry.SetPauseGuard(pipeEngine.IsPaused)

	// Initial startup and hot reload use the same adapter lifecycle.
	reconcile := func(prev, next *config.Config) error {
		chMu.Lock()
		defer chMu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, name := range []string{"native", "weixinoc"} {
			if prev != nil {
				if name == "native" && prev.Channels.Native == next.Channels.Native {
					continue
				}
				if name == "weixinoc" && prev.Channels.WeixinOC == next.Channels.WeixinOC {
					continue
				}
			}
			if old, ok := chRegistry.Get(name); ok {
				chRegistry.Unregister(name)
				pipeEngine.RevokeChannel(name)
				_ = old.Close()
				if name == "native" {
					nativeCh = nil
				} else {
					weixinocCh = nil
				}
				// Never replay the previous binding's queue after a disable or rebind.
				if prev != nil {
					n, o := prev.Channels.Native, prev.Channels.WeixinOC
					if name == "native" && (!next.Channels.Native.Enabled || n.AccountID != next.Channels.Native.AccountID || n.Token != next.Channels.Native.Token || n.BaseURL != next.Channels.Native.BaseURL) {
						if err := coreStore.DiscardPending(ctx, name, n.AccountID); err != nil {
							return err
						}
					}
					if name == "weixinoc" && (!next.Channels.WeixinOC.Enabled || o.BotID != next.Channels.WeixinOC.BotID || o.BotToken != next.Channels.WeixinOC.BotToken || o.BaseURL != next.Channels.WeixinOC.BaseURL) {
						if err := coreStore.DiscardPending(ctx, name, o.BotID); err != nil {
							return err
						}
					}
				}
			}
			var ch channel.Channel
			if name == "native" && next.Channels.Native.Enabled {
				nativeCh = native.New(native.Options{Config: next.Channels.Native, Store: coreStore, Sandbox: sandbox, Logger: logger.With("component", "channel.native"), DeferMedia: true})
				ch = nativeCh
			}
			if name == "weixinoc" && next.Channels.WeixinOC.Enabled {
				weixinocCh = weixinoc.New(weixinoc.Options{Config: next.Channels.WeixinOC, Store: coreStore, Sandbox: sandbox, Logger: logger.With("component", "channel.weixinoc"), DeferMedia: true})
				ch = weixinocCh
			}
			if ch != nil {
				chRegistry.Register(ch)
				if err := ch.Start(ctx, pipeEngine.Handler(name)); err != nil {
					chRegistry.Unregister(name)
					return fmt.Errorf("start channel %s: %w", name, err)
				}
			}
		}
		return nil
	}
	defer func() {
		chMu.Lock()
		defer chMu.Unlock()
		for _, ch := range chRegistry.All() {
			pipeEngine.RevokeChannel(ch.Name())
			_ = ch.Close()
		}
	}()
	if err := reconcile(nil, cfg); err != nil {
		return err
	}
	cfgMgr.OnChange(func(prev, next *config.Config) {
		if prev.Runtime.Agy.AutoQuota != next.Runtime.Agy.AutoQuota {
			agyAdapter.QuotaConfigChanged()
		}
		if prev.Daemon.Paused != next.Daemon.Paused {
			pipeEngine.SetPaused(next.Daemon.Paused)
		}
		if err := reconcile(prev, next); err != nil {
			logger.Error("reload channels", "error", err)
		}
	})

	backupCtx, stopBackups := context.WithCancel(ctx)
	backupDone := make(chan struct{})
	go func() {
		defer close(backupDone)
		timer := time.NewTicker(time.Minute)
		defer timer.Stop()
		for {
			if err := backups.Due(backupCtx, time.Duration(cfgMgr.Get().Daemon.BackupInterval)); err != nil && backupCtx.Err() == nil {
				logger.With("component", "backups").Error("scheduled snapshot failed")
			}
			select {
			case <-backupCtx.Done():
				return
			case <-timer.C:
			}
		}
	}()
	defer func() { stopBackups(); <-backupDone }()
	go ops.WatchNativeMail(ctx, logger, cfgMgr.Get, chRegistry)
	go ops.Watch(ctx, logger, endpoint, func() []string {
		c := cfgMgr.Get().Channels
		alerts := ops.Alerts(chRegistry.Statuses(), pipeEngine.Monitor(), c.Native.Enabled, c.WeixinOC.Enabled)
		if sandbox.LastCleanup().Failed {
			alerts = append(alerts, "媒体缓存巡检失败")
		}
		return alerts
	})
	var webSrv *webui.Server
	if cfg.WebUI.Enabled {
		webSrv = webui.NewServer(webui.Options{
			ListenAddr:    cfg.WebUI.ListenAddr,
			Version:       version,
			StartedAt:     startedAt,
			ConfigManager: cfgMgr,
			Sandbox:       sandbox,
			Backups:       backups,
			Store:         coreStore,
			Memory:        memStore,
			Pipeline:      pipeEngine,
			Channels:      chRegistry,
			NativeAdapter: func() *native.Adapter {
				chMu.Lock()
				defer chMu.Unlock()
				return nativeCh
			},
			WeixinOCGetter: func() *weixinoc.Adapter {
				chMu.Lock()
				defer chMu.Unlock()
				return weixinocCh
			},
			Logger: logger.With("component", "webui"),
		})
		if err := webSrv.Start(ctx); err != nil {
			return fmt.Errorf("start webui server: %w", err)
		}
		defer func() {
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if closeErr := webSrv.Close(shutCtx); closeErr != nil {
				logger.Error("close webui server failed", "error", closeErr)
			}
		}()
		if cfg.WebUI.AdminPasswordHash == "" {
			logger.Warn("WebUI uses its initial password; change it under Agent settings")
		}
	}

	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			now := time.Now()
			if err := coreStore.PruneIncidents(ctx, now); err != nil && ctx.Err() == nil {
				logger.Warn("prune incidents", "error", err)
			}
			if err := coreStore.PruneInbox(ctx, now); err != nil && ctx.Err() == nil {
				logger.Warn("prune inbox", "error", err)
			}
			if err := coreStore.PruneStickerHits(ctx, now); err != nil && ctx.Err() == nil {
				logger.Warn("prune sticker hits", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	go sandbox.StartCleanupLoop(ctx, 30*time.Minute, 24*time.Hour)

	cfgMgr.OnChange(func(_, next *config.Config) {
		secretRegistry.Replace(next.Secrets())
		if lvl, parseErr := logging.ParseLevel(next.Daemon.LogLevel); parseErr == nil {
			levelVar.Set(lvl)
		}
		memStore.SetEmbedder(buildEmbedder(next))
		pipeEngine.SetConcurrency(next.Runtime.GlobalConcurrency)
		policyEngine.UpdateConfig(next.Security)
		imageBridge.UpdateConfig(
			next.Runtime.Agy.ImageOutputAllowlist,
			next.Security.EffectiveCredentialDenylist(),
			next.Security.ImageGenRateLimitPerHour,
		)
	})

	go cfgMgr.Watch(ctx, 5*time.Second, logger)

	webuiURL := ""
	if webSrv != nil {
		webuiURL = webSrv.BaseURL()
	}

	logger.Info("wxagd daemon started",
		"version", version,
		"engine", agyAdapter.Name(),
		"mcp_url", mcpSrv.BaseURL(),
		"webui_url", webuiURL,
		"channels", len(chRegistry.All()),
		"paused", pipeEngine.IsPaused(),
		"db_path", cfg.Daemon.DBPath,
		"memory_db_path", cfg.Daemon.MemoryDBPath,
	)

	pipeEngine.RunSchedules(ctx)
	logger.Info("wxagd shutting down")
	return nil
}

func runSmokeTurn(
	ctx context.Context,
	cfg *config.Config,
	memStore *memory.Store,
	mcpSrv *mcp.Server,
	agyAdapter *agy.Adapter,
	prompt string,
	admin bool,
	chatID string,
	modelOverride string,
) error {
	modelID := strings.TrimSpace(modelOverride)
	if modelID == "" {
		modelID = cfg.Runtime.Agy.DefaultModel
	}

	chatSandbox := filepath.Join(cfg.Daemon.MediaSandboxDir, "smoke-"+chatID)
	if err := os.MkdirAll(chatSandbox, 0o750); err != nil {
		return fmt.Errorf("create smoke sandbox: %w", err)
	}

	memProfile, err := memStore.GetProfile(ctx)
	if err != nil {
		return fmt.Errorf("load memory profile: %w", err)
	}
	adminProfile := ""
	if admin {
		adminProfile = strings.TrimSpace(memProfile.Content)
	}

	spec := runtime.SessionSpec{
		TurnPermissions: runtime.TurnPermissions{Channel: "native", SenderID: "smoke-user", Admin: admin},
		ChatID:          chatID,
		ModelID:         modelID,
		SystemPrompt:    runtime.BuildSystemPrompt(cfg.Persona.SystemPrompt, admin),
		MediaSandboxDir: chatSandbox,
	}
	mcpSrv.AttachTurn(ctx, &spec, mcp.DefaultP0Capabilities(), mcp.TurnHooks{})

	res, err := agyAdapter.RunTurn(ctx, spec, runtime.PromptInput{Text: prompt, AdminProfile: adminProfile}, func(ev runtime.TurnEvent) {
		if ev.Type == runtime.EventToolCall && ev.Tool != nil {
			fmt.Fprintf(os.Stderr, "[tool_call] %s (%s)\n", ev.Tool.Name, ev.Tool.Kind)
		}
	})
	if err != nil {
		return fmt.Errorf("smoke turn failed: %w", err)
	}

	fmt.Printf("session=%s model=%s stop=%s duration=%s\n%s\n", res.SessionID, modelID, res.StopReason, res.Duration, res.Text)
	return nil
}

func buildEmbedder(cfg *config.Config) memory.Embedder {
	embCfg := cfg.Peripherals.Embedding
	if !embCfg.Enabled {
		return nil
	}
	return memory.NewOpenAICompatEmbedder(
		embCfg.BaseURL,
		embCfg.APIKey,
		embCfg.Model,
		embCfg.Timeout.Std(),
	)
}
