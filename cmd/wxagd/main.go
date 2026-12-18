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

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/channel/native"
	"wechat-agent-daemon/internal/channel/weixinoc"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/memory"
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
	checkConfig := flag.Bool("check-config", false, "validate configuration and exit")
	showVersion := flag.Bool("version", false, "print build version and exit")
	smokePrompt := flag.String("smoke-prompt", "", "run a single isolated agy smoke turn and exit")
	smokeProfile := flag.String("smoke-profile", string(runtime.ProfileChatPublic), "capability profile for -smoke-prompt (chat_public|admin_private)")
	smokeChat := flag.String("smoke-chat", "smoke-test-chat", "chat ID for -smoke-prompt")
	smokeModel := flag.String("smoke-model", "", "override model ID for -smoke-prompt (defaults to runtime.agy.default_model)")
	flag.Parse()

	if *showVersion {
		fmt.Printf("wxagd %s (commit %s, built %s)\n", version, commit, buildTime)
		return nil
	}

	startedAt := time.Now().UTC()

	cfgMgr, err := config.NewManager(*configPath)
	if err != nil {
		return err
	}
	cfg := cfgMgr.Get()

	if *checkConfig {
		fmt.Printf("config OK: %s (engine=%s, shadow=%v)\n",
			*configPath, cfg.Runtime.DefaultEngine, cfg.Shadow.Enabled)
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
		cfg.Runtime.Agy.PublicSandboxCWD,
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("ensure runtime directory %q: %w", dir, err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	coreStore, err := store.Open(ctx, cfg.Daemon.DBPath)
	if err != nil {
		return fmt.Errorf("open core store: %w", err)
	}
	defer func() {
		if closeErr := coreStore.Close(); closeErr != nil {
			logger.Error("close core store failed", "error", closeErr)
		}
	}()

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

	if !isSmoke {
		if cfg.Channels.Native.Enabled {
			nativeCh = native.New(native.Options{
				Config:  cfg.Channels.Native,
				Store:   coreStore,
				Sandbox: sandbox,
				Logger:  logger.With("component", "channel.native"),
			})
			chRegistry.Register(nativeCh)
		}
		if cfg.Channels.WeixinOC.Enabled {
			weixinocCh = weixinoc.New(weixinoc.Options{
				Config:  cfg.Channels.WeixinOC,
				Store:   coreStore,
				Sandbox: sandbox,
				Logger:  logger.With("component", "channel.weixinoc"),
			})
			chRegistry.Register(weixinocCh)
		}
	}

	mcpListenAddr := cfg.MCP.ListenAddr
	if isSmoke {
		mcpListenAddr = "127.0.0.1:0"
	}

	mcpSrv := mcp.NewServer(mcp.ServerOptions{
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

	agyAdapter := agy.NewAdapter(agy.Options{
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
		return runSmokeTurn(ctx, cfg, memStore, mcpSrv, agyAdapter, *smokePrompt, *smokeProfile, *smokeChat, *smokeModel)
	}

	pipeEngine := pipeline.NewEngine(pipeline.Options{
		Config:   cfgMgr.Get,
		Store:    coreStore,
		Memory:   memStore,
		Runtime:  agyAdapter,
		MCP:      mcpSrv,
		Channels: chRegistry,
		Sandbox:  sandbox,
		STT:      buildSTT(cfg),
		Logger:   logger.With("component", "pipeline"),
	})
	defer pipeEngine.Close()

	chRegistry.SetOutboundGuards(pipeEngine.IsShadowChat, pipeEngine.IsPaused, func(chName, chatID, kind, summary string) {
		_, _ = coreStore.RecordShadow(context.Background(), store.ShadowRecord{
			Channel:       chName,
			ChatID:        chatID,
			SenderID:      "mcp_tool",
			TriggerReason: "mcp_outbound_" + kind,
			DraftReply:    summary,
			BubblesJSON:   "[]",
			ToolCallsJSON: "[]",
		})
	})

	for _, ch := range chRegistry.All() {
		if startErr := ch.Start(ctx, pipeEngine.HandleEvent); startErr != nil {
			return fmt.Errorf("start channel %s: %w", ch.Name(), startErr)
		}
	}
	defer func() {
		chMu.Lock()
		n, oc := nativeCh, weixinocCh
		chMu.Unlock()
		if n != nil {
			_ = n.Close()
		}
		if oc != nil {
			_ = oc.Close()
		}
	}()

	toggleWeixinOC := func(_ context.Context, enabled bool) error {
		next := *cfgMgr.Get()
		next.Channels.WeixinOC.Enabled = enabled
		saved, saveErr := cfgMgr.SaveAndReload(&next)
		if saveErr != nil {
			return saveErr
		}

		chMu.Lock()
		defer chMu.Unlock()
		if !enabled {
			if weixinocCh != nil {
				_ = weixinocCh.Close()
				weixinocCh = nil
			}
			chRegistry.Unregister("weixinoc")
			return nil
		}
		if weixinocCh != nil {
			_ = weixinocCh.Close()
		}
		oc := weixinoc.New(weixinoc.Options{
			Config:  saved.Channels.WeixinOC,
			Store:   coreStore,
			Sandbox: sandbox,
			Logger:  logger.With("component", "channel.weixinoc"),
		})
		if startErr := oc.Start(ctx, pipeEngine.HandleEvent); startErr != nil {
			return startErr
		}
		weixinocCh = oc
		chRegistry.Register(oc)
		return nil
	}

	var webSrv *webui.Server
	if cfg.WebUI.Enabled {
		webSrv = webui.NewServer(webui.Options{
			ListenAddr:    cfg.WebUI.ListenAddr,
			AdminToken:    cfg.WebUI.AdminToken,
			Version:       version,
			StartedAt:     startedAt,
			ConfigManager: cfgMgr,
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
			ToggleWeixinOC: toggleWeixinOC,
			Logger:         logger.With("component", "webui"),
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
		if webSrv.TokenWasGenerated() {
			logger.Warn("webui.admin_token is empty; generated an ephemeral session secret — configure webui.admin_token in config.yaml to sign in")
		}
	}

	go sandbox.StartCleanupLoop(ctx, 30*time.Minute, 24*time.Hour)

	cfgMgr.OnChange(func(_, next *config.Config) {
		secretRegistry.Replace(next.Secrets())
		if lvl, parseErr := logging.ParseLevel(next.Daemon.LogLevel); parseErr == nil {
			levelVar.Set(lvl)
		}
		memStore.SetEmbedder(buildEmbedder(next))
		pipeEngine.SetSTT(buildSTT(next))
		pipeEngine.SetPaused(next.Daemon.Paused)
		policyEngine.UpdateConfig(next.Security)
		imageBridge.UpdateConfig(
			next.Runtime.Agy.ImageOutputAllowlist,
			next.Security.EffectiveCredentialDenylist(),
			next.Security.ImageGenRateLimitPerHour,
		)
		if webSrv != nil {
			webSrv.UpdateAdminToken(next.WebUI.AdminToken)
		}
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
		"shadow", cfg.Shadow.Enabled,
		"paused", pipeEngine.IsPaused(),
		"db_path", cfg.Daemon.DBPath,
		"memory_db_path", cfg.Daemon.MemoryDBPath,
	)

	<-ctx.Done()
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
	rawProfile string,
	chatID string,
	modelOverride string,
) error {
	profile := runtime.ProfileChatPublic
	if strings.TrimSpace(rawProfile) == string(runtime.ProfileAdminPrivate) {
		profile = runtime.ProfileAdminPrivate
	}

	modelID := strings.TrimSpace(modelOverride)
	if modelID == "" {
		modelID = cfg.Runtime.Agy.DefaultModel
	}

	chatSandbox := filepath.Join(cfg.Daemon.MediaSandboxDir, "smoke-"+chatID)
	if err := os.MkdirAll(chatSandbox, 0o750); err != nil {
		return fmt.Errorf("create smoke sandbox: %w", err)
	}

	tok, mcpURL, err := mcpSrv.RegisterSession(mcp.SessionBinding{
		Channel:         "native",
		ChatID:          chatID,
		SenderID:        "smoke-user",
		Profile:         profile,
		MediaSandboxDir: chatSandbox,
		Capabilities:    mcp.DefaultP0Capabilities(),
	})
	if err != nil {
		return fmt.Errorf("register smoke mcp session: %w", err)
	}
	defer mcpSrv.UnregisterSession(tok)

	memProfile, err := memStore.GetProfile(ctx)
	if err != nil {
		return fmt.Errorf("load memory profile: %w", err)
	}

	spec := runtime.SessionSpec{
		Channel:         "native",
		ChatID:          chatID,
		SenderID:        "smoke-user",
		Profile:         profile,
		ModelID:         modelID,
		SystemPrompt:    runtime.BuildSystemPrompt(cfg.Persona.SystemPrompt, memProfile, profile),
		MediaSandboxDir: chatSandbox,
		MCPServers: []runtime.MCPServerSpec{
			{Name: "wxagd", URL: mcpURL},
		},
	}

	res, err := agyAdapter.RunTurn(ctx, spec, runtime.PromptInput{Text: prompt}, func(ev runtime.TurnEvent) {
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

func buildSTT(cfg *config.Config) media.Transcriber {
	sttCfg := cfg.Peripherals.STT
	if !sttCfg.Enabled {
		return nil
	}
	return media.NewWhisperSTTClient(
		sttCfg.BaseURL,
		sttCfg.APIKey,
		sttCfg.Model,
		sttCfg.Timeout.Std(),
	)
}
