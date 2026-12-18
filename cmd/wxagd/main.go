package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/logging"
	"wechat-agent-daemon/internal/memory"
	"wechat-agent-daemon/internal/store"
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
	flag.Parse()

	if *showVersion {
		fmt.Printf("wxagd %s (commit %s, built %s)\n", version, commit, buildTime)
		return nil
	}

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

	cfgMgr.OnChange(func(_, next *config.Config) {
		secretRegistry.Replace(next.Secrets())
		if lvl, parseErr := logging.ParseLevel(next.Daemon.LogLevel); parseErr == nil {
			levelVar.Set(lvl)
		}
		memStore.SetEmbedder(buildEmbedder(next))
	})

	go cfgMgr.Watch(ctx, 5*time.Second, logger)

	logger.Info("wxagd foundation started",
		"version", version,
		"engine", cfg.Runtime.DefaultEngine,
		"shadow", cfg.Shadow.Enabled,
		"paused", cfg.Daemon.Paused,
		"db_path", cfg.Daemon.DBPath,
		"memory_db_path", cfg.Daemon.MemoryDBPath,
	)

	<-ctx.Done()
	logger.Info("wxagd shutting down")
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
