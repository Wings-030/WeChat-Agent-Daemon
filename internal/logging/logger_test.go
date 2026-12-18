package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestLoggerRedactsSensitiveKeysAndGroups(t *testing.T) {
	var buf bytes.Buffer
	reg := NewSecretRegistry("my-super-secret-value-123")
	logger, _, err := New(Options{
		Level:  "debug",
		Format: "json",
		Writer: &buf,
	}, reg)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	logger.With("api_key", "raw-key-value", "safe_attr", "visible").
		WithGroup("auth").
		Info("authenticated",
			slog.String("access_token", "tok-999"),
			slog.Group("nested",
				slog.String("context_token", "ctx-abc"),
				slog.String("aesKey", "0123456789abcdef"),
				slog.String("user", "alice"),
			),
		)

	out := buf.String()
	for _, leaked := range []string{"raw-key-value", "tok-999", "ctx-abc", "0123456789abcdef"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("expected secret %q to be redacted, got: %s", leaked, out)
		}
	}

	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid json output: %v; raw=%s", err, out)
	}
	if parsed["api_key"] != redactedValue {
		t.Fatalf("expected api_key=%q, got %v", redactedValue, parsed["api_key"])
	}
	if parsed["safe_attr"] != "visible" {
		t.Fatalf("expected safe_attr=visible, got %v", parsed["safe_attr"])
	}
	auth := parsed["auth"].(map[string]any)
	if auth["access_token"] != redactedValue {
		t.Fatalf("expected auth.access_token redacted, got %v", auth["access_token"])
	}
	nested := auth["nested"].(map[string]any)
	if nested["context_token"] != redactedValue || nested["aesKey"] != redactedValue {
		t.Fatalf("expected nested secrets redacted, got %v", nested)
	}
	if nested["user"] != "alice" {
		t.Fatalf("expected nested.user=alice, got %v", nested["user"])
	}
}

func TestLoggerRedactsValuesAndErrors(t *testing.T) {
	var buf bytes.Buffer
	reg := NewSecretRegistry("custom-bot-secret-9876", "short")
	logger, _, err := New(Options{
		Level:  "info",
		Format: "text",
		Writer: &buf,
	}, reg)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	errVal := errors.New("http call failed: Authorization Bearer abc.def_123/456== url=https://cdn.example/dl?encrypted_query_param=XYZ999&token=T123")
	logger.Error("request failed using sk-1234567890abcdef and custom-bot-secret-9876 (short stays)",
		"err", errVal,
	)

	out := buf.String()
	for _, leaked := range []string{
		"abc.def_123/456==",
		"XYZ999",
		"T123",
		"sk-1234567890abcdef",
		"custom-bot-secret-9876",
	} {
		if strings.Contains(out, leaked) {
			t.Fatalf("expected %q to be redacted, got: %s", leaked, out)
		}
	}

	if !strings.Contains(out, "Bearer [REDACTED]") {
		t.Fatalf("expected Bearer [REDACTED] in output: %s", out)
	}
	if !strings.Contains(out, "[REDACTED_KEY]") {
		t.Fatalf("expected [REDACTED_KEY] in output: %s", out)
	}
	if !strings.Contains(out, "encrypted_query_param=[REDACTED]") || !strings.Contains(out, "token=[REDACTED]") {
		t.Fatalf("expected query params redacted in output: %s", out)
	}
	if !strings.Contains(out, "(short stays)") {
		t.Fatalf("expected short string (<6 chars) not to be redacted: %s", out)
	}
}

func TestLoggerLevelSwitchAndReplaceSecrets(t *testing.T) {
	var buf bytes.Buffer
	reg := NewSecretRegistry("old-secret-111111")
	logger, levelVar, err := New(Options{
		Level:  "warn",
		Format: "json",
		Writer: &buf,
	}, reg)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	logger.Info("should not appear at warn level")
	if buf.Len() != 0 {
		t.Fatalf("expected empty buffer at warn level, got: %s", buf.String())
	}

	levelVar.Set(slog.LevelDebug)
	reg.Replace([]string{"new-secret-222222"})

	logger.Debug("debug with old-secret-111111 and new-secret-222222")
	out := buf.String()
	if !strings.Contains(out, "old-secret-111111") {
		t.Fatalf("expected replaced old secret not to be redacted: %s", out)
	}
	if strings.Contains(out, "new-secret-222222") {
		t.Fatalf("expected new secret to be redacted: %s", out)
	}
}
