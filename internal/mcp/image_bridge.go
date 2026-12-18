package mcp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"wechat-agent-daemon/internal/runtime"
)

const defaultMaxMediaBytes int64 = 20 << 20 // 20 MiB

var (
	// ErrPathOutsideAllowlist indicates a chat_public media path escaped allowed directories.
	ErrPathOutsideAllowlist = errors.New("mcp: path outside allowed directories")
	// ErrRateLimited indicates chat_public nanobanana bridge rate limit was exceeded.
	ErrRateLimited = errors.New("mcp: image generation bridge rate limited")
	// ErrCredentialDenied indicates a path matched the global credential denylist.
	ErrCredentialDenied = errors.New("mcp: credential path denied")
	// ErrInvalidMediaFile indicates a missing, non-regular, empty, oversized, or unsupported file.
	ErrInvalidMediaFile = errors.New("mcp: invalid media file")
)

var allowedImageExts = map[string]struct{}{
	".png":  {},
	".jpg":  {},
	".jpeg": {},
	".webp": {},
	".gif":  {},
}

// ImageBridgeConfig configures nanobanana/media path validation and cleanup.
type ImageBridgeConfig struct {
	AllowlistDirs      []string
	CredentialDenylist []string
	MaxBytes           int64
	RateLimitPerHour   int
	AutoCleanup        bool
}

// ImageBridge validates media paths for outbound WeChat sends, enforces
// allowlist confinement, rate-limits chat_public generated images, and cleans up
// temporary generated outputs.
type ImageBridge struct {
	mu                 sync.RWMutex
	allowlistDirs      []string
	credentialDenylist []string
	maxBytes           int64
	rateLimitPerHour   int
	autoCleanup        bool
	limiter            *runtime.SlidingWindowLimiter
	now                func() time.Time
}

// NewImageBridge creates an ImageBridge with the given configuration.
func NewImageBridge(cfg ImageBridgeConfig) *ImageBridge {
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxMediaBytes
	}
	return &ImageBridge{
		allowlistDirs:      cleanNonEmptyDirs(cfg.AllowlistDirs),
		credentialDenylist: append([]string(nil), cfg.CredentialDenylist...),
		maxBytes:           maxBytes,
		rateLimitPerHour:   cfg.RateLimitPerHour,
		autoCleanup:        cfg.AutoCleanup,
		limiter:            runtime.NewSlidingWindowLimiter(),
		now:                time.Now,
	}
}

// UpdateConfig updates allowlist directories, denylist patterns, and rate limits.
func (b *ImageBridge) UpdateConfig(allowlistDirs, credentialDenylist []string, rateLimitPerHour int) {
	b.mu.Lock()
	b.allowlistDirs = cleanNonEmptyDirs(allowlistDirs)
	b.credentialDenylist = append([]string(nil), credentialDenylist...)
	b.rateLimitPerHour = rateLimitPerHour
	b.mu.Unlock()
}

// SetClock overrides the clock used for hourly rate limiting (for tests).
func (b *ImageBridge) SetClock(nowFn func() time.Time) {
	if nowFn == nil {
		return
	}
	b.mu.Lock()
	b.now = nowFn
	b.mu.Unlock()
}

// ValidateForSend validates an image path before sending to WeChat.
// It returns the resolved path and whether it originated from a configured
// nanobanana output allowlist directory.
func (b *ImageBridge) ValidateForSend(profile runtime.Profile, chatID, mediaSandboxDir, rawPath string) (string, bool, error) {
	return b.validateImage(profile, chatID, mediaSandboxDir, "", rawPath)
}

func (b *ImageBridge) validateImage(profile runtime.Profile, chatID, mediaSandboxDir, outputDir, rawPath string) (string, bool, error) {
	b.mu.RLock()
	allowlistDirs := b.allowlistDirs
	denylist := b.credentialDenylist
	maxBytes := b.maxBytes
	rateLimit := b.rateLimitPerHour
	nowFn := b.now
	b.mu.RUnlock()

	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", false, fmt.Errorf("%w: empty path", ErrInvalidMediaFile)
	}
	if runtime.IsCredentialPath(rawPath, denylist) {
		return "", false, ErrCredentialDenied
	}

	resolved, err := resolveRegularFile(rawPath, maxBytes)
	if err != nil {
		return "", false, err
	}
	if runtime.IsCredentialPath(resolved, denylist) {
		return "", false, ErrCredentialDenied
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	if _, ok := allowedImageExts[ext]; !ok {
		return "", false, fmt.Errorf("%w: unsupported image extension %q", ErrInvalidMediaFile, ext)
	}

	// A configured root alone never establishes ownership. Only the runtime
	// can bind a public session's output directory. Reject redirected roots.
	owned := false
	if outputDir != "" && profile == runtime.ProfileChatPublic {
		abs, err := filepath.Abs(outputDir)
		real, resolveErr := filepath.EvalSymlinks(abs)
		if err == nil && resolveErr == nil && real == abs {
			_, owned = runtime.IsPathWithinDir(resolved, real)
		}
	}
	fromAllowlist := owned && isWithinAnyDir(resolved, allowlistDirs)
	inSandbox := false
	if strings.TrimSpace(mediaSandboxDir) != "" {
		_, inSandbox = runtime.IsPathWithinDir(resolved, mediaSandboxDir)
	}

	if profile != runtime.ProfileAdminPrivate {
		if !fromAllowlist && !inSandbox {
			return "", false, fmt.Errorf("%w: %s", ErrPathOutsideAllowlist, rawPath)
		}
		if fromAllowlist && rateLimit > 0 {
			if !b.limiter.Allow("img:"+chatID, rateLimit, time.Hour, nowFn()) {
				return "", false, ErrRateLimited
			}
		}
	}

	return resolved, fromAllowlist, nil
}

// ValidateFileForSend validates a generic file attachment path before sending.
func (b *ImageBridge) ValidateFileForSend(profile runtime.Profile, mediaSandboxDir, rawPath string) (string, error) {
	b.mu.RLock()
	denylist := b.credentialDenylist
	maxBytes := b.maxBytes
	b.mu.RUnlock()

	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalidMediaFile)
	}
	if runtime.IsCredentialPath(rawPath, denylist) {
		return "", ErrCredentialDenied
	}

	resolved, err := resolveRegularFile(rawPath, maxBytes)
	if err != nil {
		return "", err
	}
	if runtime.IsCredentialPath(resolved, denylist) {
		return "", ErrCredentialDenied
	}

	if profile != runtime.ProfileAdminPrivate {

		inSandbox := false
		if strings.TrimSpace(mediaSandboxDir) != "" {
			_, inSandbox = runtime.IsPathWithinDir(resolved, mediaSandboxDir)
		}
		if !inSandbox {
			return "", fmt.Errorf("%w: %s", ErrPathOutsideAllowlist, rawPath)
		}
	}
	return resolved, nil
}

// CleanupIfTemp removes resolvedPath when AutoCleanup is enabled and the file
// came from a nanobanana output allowlist directory.
func (b *ImageBridge) CleanupIfTemp(resolvedPath string, fromAllowlist bool) error {
	b.mu.RLock()
	autoCleanup := b.autoCleanup
	b.mu.RUnlock()

	if !autoCleanup || !fromAllowlist || strings.TrimSpace(resolvedPath) == "" {
		return nil
	}
	if err := os.Remove(resolvedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func resolveRegularFile(rawPath string, maxBytes int64) (string, error) {
	abs, err := filepath.Abs(rawPath)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidMediaFile, err)
	}
	resolved := abs
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		resolved = realPath
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidMediaFile, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: path is not a regular file", ErrInvalidMediaFile)
	}
	if info.Size() <= 0 {
		return "", fmt.Errorf("%w: file is empty", ErrInvalidMediaFile)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return "", fmt.Errorf("%w: file exceeds max size %d bytes", ErrInvalidMediaFile, maxBytes)
	}
	return resolved, nil
}

func isWithinAnyDir(resolved string, dirs []string) bool {
	for _, dir := range dirs {
		if _, ok := runtime.IsPathWithinDir(resolved, dir); ok {
			return true
		}
	}
	return false
}

func cleanNonEmptyDirs(dirs []string) []string {
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}
