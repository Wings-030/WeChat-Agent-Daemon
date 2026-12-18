package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const (
	redactedValue = "[REDACTED]"
	redactedKey   = "[REDACTED_KEY]"
)

var (
	sensitiveKeyFragments = []string{
		"token",
		"secret",
		"password",
		"passwd",
		"api_key",
		"apikey",
		"authorization",
		"cookie",
		"credential",
		"oauth",
		"aes_key",
		"aeskey",
		"private_key",
		"context_token",
	}

	bearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/-]+=*`)
	skKeyPattern  = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	queryPattern  = regexp.MustCompile(`(?i)(token|api_key|apikey|secret|encrypted_query_param)=([^&\s"']+)`)
)

// Options configures structured logging output.
type Options struct {
	Level  string
	Format string
	Writer io.Writer
}

// SecretRegistry stores known runtime secrets that must be scrubbed from log
// messages and attribute values.
type SecretRegistry struct {
	mu      sync.RWMutex
	secrets []string
}

// NewSecretRegistry creates a SecretRegistry preloaded with the given secrets.
func NewSecretRegistry(secrets ...string) *SecretRegistry {
	r := &SecretRegistry{}
	r.Register(secrets...)
	return r
}

// Register adds one or more secrets to the registry, ignoring empty strings
// and strings shorter than 6 characters to avoid redacting normal words.
func (r *SecretRegistry) Register(secrets ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	seen := make(map[string]struct{}, len(r.secrets)+len(secrets))
	for _, s := range r.secrets {
		seen[s] = struct{}{}
	}
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) < 6 {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			r.secrets = append(r.secrets, s)
		}
	}
	sortSecretsLongestFirst(r.secrets)
}

// Replace atomically replaces all registered secrets with the provided slice.
func (r *SecretRegistry) Replace(secrets []string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	seen := make(map[string]struct{}, len(secrets))
	next := make([]string, 0, len(secrets))
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) < 6 {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			next = append(next, s)
		}
	}
	sortSecretsLongestFirst(next)
	r.secrets = next
}

func (r *SecretRegistry) snapshot() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.secrets) == 0 {
		return nil
	}
	out := make([]string, len(r.secrets))
	copy(out, r.secrets)
	return out
}

func sortSecretsLongestFirst(s []string) {
	sort.Slice(s, func(i, j int) bool {
		if len(s[i]) != len(s[j]) {
			return len(s[i]) > len(s[j])
		}
		return s[i] < s[j]
	})
}

// ParseLevel parses a log level string into slog.Level.
func ParseLevel(level string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("invalid log level %q", level)
	}
}

// New constructs a slog.Logger with secret redaction and a dynamic LevelVar.
func New(opts Options, registry *SecretRegistry) (*slog.Logger, *slog.LevelVar, error) {
	lvl, err := ParseLevel(opts.Level)
	if err != nil {
		return nil, nil, err
	}

	levelVar := &slog.LevelVar{}
	levelVar.Set(lvl)

	writer := opts.Writer
	if writer == nil {
		writer = os.Stdout
	}

	handlerOpts := &slog.HandlerOptions{
		Level: levelVar,
	}

	var base slog.Handler
	switch strings.ToLower(strings.TrimSpace(opts.Format)) {
	case "", "json":
		base = slog.NewJSONHandler(writer, handlerOpts)
	case "text":
		base = slog.NewTextHandler(writer, handlerOpts)
	default:
		return nil, nil, fmt.Errorf("invalid log format %q", opts.Format)
	}

	if registry == nil {
		registry = NewSecretRegistry()
	}

	return slog.New(NewRedactingHandler(base, registry)), levelVar, nil
}

// RedactingHandler wraps a slog.Handler and redacts sensitive keys, secret
// literals, bearer tokens, API keys, and sensitive URL query parameters.
type RedactingHandler struct {
	inner    slog.Handler
	registry *SecretRegistry
}

// NewRedactingHandler returns a slog.Handler wrapper performing redaction.
func NewRedactingHandler(inner slog.Handler, registry *SecretRegistry) *RedactingHandler {
	return &RedactingHandler{
		inner:    inner,
		registry: registry,
	}
}

func (h *RedactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *RedactingHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, h.redactString(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(h.sanitizeAttr(a))
		return true
	})
	return h.inner.Handle(ctx, clean)
}

func (h *RedactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	sanitized := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		sanitized[i] = h.sanitizeAttr(a)
	}
	return &RedactingHandler{
		inner:    h.inner.WithAttrs(sanitized),
		registry: h.registry,
	}
}

func (h *RedactingHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &RedactingHandler{
		inner:    h.inner.WithGroup(name),
		registry: h.registry,
	}
}

func (h *RedactingHandler) sanitizeAttr(a slog.Attr) slog.Attr {
	if a.Key == "" && a.Value.Kind() == slog.KindGroup {
		return slog.Attr{Key: a.Key, Value: h.sanitizeValue(a.Value)}
	}
	if isSensitiveKey(a.Key) {
		return slog.String(a.Key, redactedValue)
	}
	return slog.Attr{
		Key:   a.Key,
		Value: h.sanitizeValue(a.Value),
	}
}

func (h *RedactingHandler) sanitizeValue(v slog.Value) slog.Value {
	resolved := v.Resolve()
	switch resolved.Kind() {
	case slog.KindString:
		return slog.StringValue(h.redactString(resolved.String()))
	case slog.KindGroup:
		group := resolved.Group()
		out := make([]slog.Attr, len(group))
		for i, a := range group {
			out[i] = h.sanitizeAttr(a)
		}
		return slog.GroupValue(out...)
	case slog.KindAny:
		if err, ok := resolved.Any().(error); ok && err != nil {
			return slog.StringValue(h.redactString(err.Error()))
		}
		return resolved
	default:
		return resolved
	}
}

func (h *RedactingHandler) redactString(s string) string {
	if s == "" {
		return s
	}
	return h.registry.Redact(s)
}

// Redact applies the same value filters to administrator-facing diagnostics.
func (r *SecretRegistry) Redact(s string) string {
	for _, secret := range r.snapshot() {
		if strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, redactedValue)
		}
	}
	s = bearerPattern.ReplaceAllString(s, "Bearer "+redactedValue)
	s = skKeyPattern.ReplaceAllString(s, redactedKey)
	s = queryPattern.ReplaceAllString(s, "${1}="+redactedValue)
	return s
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, frag := range sensitiveKeyFragments {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}
