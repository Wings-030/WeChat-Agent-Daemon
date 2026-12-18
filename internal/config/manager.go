package config

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"
)

// Manager holds the active Config and coordinates atomic hot-reloads.
type Manager struct {
	reloadMu  sync.Mutex // Publish snapshots and apply their callbacks in order.
	path      string
	current   atomic.Pointer[Config]
	mu        sync.Mutex
	lastHash  [sha256.Size]byte
	callbacks []func(oldCfg, newCfg *Config)
}

// NewManager loads and validates the initial configuration from path.
func NewManager(path string) (*Manager, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		path:     path,
		lastHash: sha256.Sum256(data),
	}
	m.current.Store(cfg)
	return m, nil
}

// Get returns the active configuration snapshot.
func (m *Manager) Get() *Config {
	return m.current.Load()
}

// Path returns the managed configuration file path.
func (m *Manager) Path() string {
	return m.path
}

// SaveAndReload validates next, atomically persists it to disk, swaps the
// active snapshot, and notifies all OnChange callbacks.
func (m *Manager) SaveAndReload(next *Config) (*Config, error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	if next == nil {
		return nil, fmt.Errorf("config must not be nil")
	}
	encoded, err := yaml.Marshal(next)
	if err != nil {
		return nil, fmt.Errorf("marshal config yaml: %w", err)
	}
	// Re-parse to guarantee identical defaults and validation invariants.
	validated, err := Parse(encoded)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	dir := filepath.Dir(m.path)
	if dir != "" && dir != "." {
		if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("create config directory: %w", mkErr)
		}
	}
	tmpPath := m.path + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0o600); err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("write temp config: %w", err)
	}
	if err := os.Rename(tmpPath, m.path); err != nil {
		_ = os.Remove(tmpPath)
		m.mu.Unlock()
		return nil, fmt.Errorf("replace config file: %w", err)
	}

	prev := m.current.Swap(validated)
	m.lastHash = sha256.Sum256(encoded)
	callbacks := make([]func(oldCfg, newCfg *Config), len(m.callbacks))
	copy(callbacks, m.callbacks)
	m.mu.Unlock()

	for _, fn := range callbacks {
		fn(prev, validated)
	}
	return validated, nil
}

// OnChange registers a callback invoked after a successful configuration reload.
func (m *Manager) OnChange(fn func(oldCfg, newCfg *Config)) {
	if fn == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.callbacks = append(m.callbacks, fn)
}

// Reload re-reads and validates the configuration file. If validation fails,
// the previous active configuration remains unchanged.
func (m *Manager) Reload() (*Config, error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.mu.Lock()
	data, err := os.ReadFile(m.path)
	if err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("read config %q: %w", m.path, err)
	}
	next, err := Parse(data)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	prev := m.current.Swap(next)
	m.lastHash = sha256.Sum256(data)
	callbacks := make([]func(oldCfg, newCfg *Config), len(m.callbacks))
	copy(callbacks, m.callbacks)
	m.mu.Unlock()

	for _, fn := range callbacks {
		fn(prev, next)
	}
	return next, nil
}

// Watch polls the configuration file on the given interval and triggers Reload
// whenever its content hash changes.
func (m *Manager) Watch(ctx context.Context, interval time.Duration, logger *slog.Logger) {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			data, err := os.ReadFile(m.path)
			if err != nil {
				if logger != nil {
					logger.Warn("config watch read failed", "path", m.path, "error", err)
				}
				continue
			}
			sum := sha256.Sum256(data)
			m.mu.Lock()
			changed := sum != m.lastHash
			m.mu.Unlock()
			if !changed {
				continue
			}
			if _, err := m.Reload(); err != nil {
				if logger != nil {
					logger.Error("config hot-reload rejected; keeping previous config", "error", err)
				}
				continue
			}
			if logger != nil {
				logger.Info("config hot-reloaded", "path", m.path)
			}
		}
	}
}
