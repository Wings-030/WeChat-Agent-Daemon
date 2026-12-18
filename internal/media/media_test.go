package media

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSandboxIsolationAndPrune(t *testing.T) {
	base := t.TempDir()
	sb, err := NewSandbox(base, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewSandbox failed: %v", err)
	}

	p1, err := sb.SaveBytes("native", "../evil@chatroom", ".png", []byte("pngdata"))
	if err != nil {
		t.Fatalf("SaveBytes failed: %v", err)
	}
	if !strings.HasPrefix(p1, base) || strings.Contains(p1, "..") {
		t.Fatalf("sandbox path escaped or was not sanitized: %s", p1)
	}

	// Mark file old and prune.
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(p1, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	p2, err := sb.SaveBytes("native", "chatB", "jpg", []byte("fresh"))
	if err != nil {
		t.Fatalf("SaveBytes fresh failed: %v", err)
	}

	removed, err := sb.PruneOlderThan(time.Now().Add(-24 * time.Hour))
	if err != nil {
		t.Fatalf("PruneOlderThan failed: %v", err)
	}
	if v := sb.LastCleanup(); v.Failed || v.Removed != 1 || v.At.IsZero() {
		t.Fatal(v)
	}
	if removed != 1 {
		t.Fatalf("expected 1 removed file, got %d", removed)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatalf("expected old file deleted")
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("expected fresh file kept, err=%v", err)
	}
}
