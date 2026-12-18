package media

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// Sandbox manages per-chat isolated temporary media directories and periodic cleanup.
type CleanupReport struct {
	At      time.Time
	Removed int
	Failed  bool
}

func (s *Sandbox) LastCleanup() CleanupReport {
	if s != nil {
		if v := s.report.Load(); v != nil {
			return *v
		}
	}
	return CleanupReport{}
}

type Sandbox struct {
	report  atomic.Pointer[CleanupReport]
	baseDir string
	logger  *slog.Logger
}

// NewSandbox creates a Sandbox rooted at baseDir.
func NewSandbox(baseDir string, logger *slog.Logger) (*Sandbox, error) {
	if strings.TrimSpace(baseDir) == "" {
		return nil, fmt.Errorf("media: sandbox baseDir must not be empty")
	}
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("media: resolve sandbox baseDir: %w", err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("media: create sandbox baseDir %q: %w", abs, err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Sandbox{baseDir: abs, logger: logger}, nil
}

// ChatDir returns (and creates) the isolated temporary media directory for a chat.
func (s *Sandbox) ChatDir(channel, chatID string) (string, error) {
	ch := sanitizePathSegment(channel)
	cid := sanitizePathSegment(chatID)
	// Two distinct IDs must never collapse to the same sanitized name.
	if cid != chatID || len(cid) > 180 {
		cid = fmt.Sprintf("~%x", sha256.Sum256([]byte(chatID)))
	}
	dir := filepath.Join(s.baseDir, ch, cid)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("media: create chat sandbox %q: %w", dir, err)
	}
	return dir, nil
}

// SaveBytes writes data into the chat's isolated sandbox using a collision-free filename.
func (s *Sandbox) SaveBytes(channel, chatID, ext string, data []byte) (string, error) {
	dir, err := s.ChatDir(channel, chatID)
	if err != nil {
		return "", err
	}
	cleanExt := sanitizeExt(ext)
	name, err := randomFilename(cleanExt)
	if err != nil {
		return "", err
	}
	target := filepath.Join(dir, name)
	if err := os.WriteFile(target, data, 0o600); err != nil {
		return "", fmt.Errorf("media: write sandbox file: %w", err)
	}
	return target, nil
}

// SaveReader streams up to maxBytes from r into the chat's isolated sandbox.
func (s *Sandbox) SaveReader(channel, chatID, ext string, r io.Reader, maxBytes int64) (string, int64, error) {
	dir, err := s.ChatDir(channel, chatID)
	if err != nil {
		return "", 0, err
	}
	cleanExt := sanitizeExt(ext)
	name, err := randomFilename(cleanExt)
	if err != nil {
		return "", 0, err
	}
	target := filepath.Join(dir, name)
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, fmt.Errorf("media: create sandbox file: %w", err)
	}

	var src io.Reader = r
	if maxBytes > 0 {
		src = io.LimitReader(r, maxBytes+1)
	}
	n, copyErr := io.Copy(f, src)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(target)
		return "", 0, fmt.Errorf("media: write sandbox stream: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(target)
		return "", 0, fmt.Errorf("media: close sandbox file: %w", closeErr)
	}
	if maxBytes > 0 && n > maxBytes {
		_ = os.Remove(target)
		return "", 0, fmt.Errorf("media: file exceeds max size %d bytes", maxBytes)
	}
	return target, n, nil
}

// PruneOlderThan removes temporary files older than cutoff and prunes empty subdirectories.
func (s *Sandbox) PruneOlderThan(cutoff time.Time) (removed int, result error) {
	defer func() { s.report.Store(&CleanupReport{At: time.Now(), Removed: removed, Failed: result != nil}) }()
	failed := false
	var dirs []string
	err := filepath.WalkDir(s.baseDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			failed = failed || !os.IsNotExist(walkErr)
			return nil
		}
		if d.IsDir() {
			if path != s.baseDir {
				dirs = append(dirs, path)
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			failed = failed || !os.IsNotExist(err)
			return nil
		}
		if info.ModTime().Before(cutoff) {
			if err := os.Remove(path); err == nil {
				removed++
			} else if !os.IsNotExist(err) {
				failed = true
			}
		}
		return nil
	})
	if err != nil {
		return removed, fmt.Errorf("media: prune sandbox: %w", err)
	}
	// Remove empty leaf directories in reverse depth order.
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i])
	}
	if failed {
		return removed, errors.New("some sandbox files could not be inspected or removed")
	}
	return removed, nil
}

// StartCleanupLoop periodically prunes temporary media files older than ttl.
func (s *Sandbox) StartCleanupLoop(ctx context.Context, interval, ttl time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Minute
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := s.PruneOlderThan(time.Now().Add(-ttl))
			if err != nil {
				s.logger.Warn("media sandbox cleanup failed", "error", err)
			} else if n > 0 {
				s.logger.Info("media sandbox cleaned expired files", "removed", n)
			}
		}
	}
}

func sanitizePathSegment(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "unknown"
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == '@' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return "unknown"
	}
	return out
}

func sanitizeExt(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext == "" {
		return ".bin"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	for _, r := range ext[1:] {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return ".bin"
		}
	}
	if len(ext) > 10 {
		return ".bin"
	}
	return ext
}

func randomFilename(ext string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("media: generate filename: %w", err)
	}
	return fmt.Sprintf("%d-%s%s", time.Now().UTC().UnixMilli(), hex.EncodeToString(raw[:]), ext), nil
}
