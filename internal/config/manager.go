package config

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Manager holds the active Config and coordinates atomic hot-reloads.
type Manager struct {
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
