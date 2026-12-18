package media

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestWhisperSTTClientAndFormatting(t *testing.T) {
	var seenModel, seenAuth, seenFile string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/audio/transcriptions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		seenModel = r.FormValue("model")
		f, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer f.Close()
		seenFile = hdr.Filename
		_ = json.NewEncoder(w).Encode(map[string]string{"text": "晚上一起吃火锅吗"})
	}))
	defer srv.Close()

	audioPath := filepath.Join(t.TempDir(), "voice.wav")
	if err := os.WriteFile(audioPath, []byte("RIFFfakewav"), 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}

	client := NewWhisperSTTClient(srv.URL+"/v1", "stt-secret-key", "FunAudioLLM/SenseVoiceSmall", 5*time.Second)
	txt, err := client.Transcribe(context.Background(), audioPath)
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if seenAuth != "Bearer stt-secret-key" || seenModel != "FunAudioLLM/SenseVoiceSmall" || seenFile != "voice.wav" {
		t.Fatalf("unexpected multipart fields: auth=%q model=%q file=%q", seenAuth, seenModel, seenFile)
	}
	if got := FormatVoiceTranscript(6, txt); got != `[语音消息（6秒）："晚上一起吃火锅吗"]` {
		t.Fatalf("unexpected transcript format: %q", got)
	}

	// Failure path must not leak API key and provides clean fallback text.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream down", http.StatusBadGateway)
	}))
	defer errSrv.Close()

	errClient := NewWhisperSTTClient(errSrv.URL+"/v1", "do-not-leak-stt-key", "FunAudioLLM/SenseVoiceSmall", 2*time.Second)
	_, err = errClient.Transcribe(context.Background(), audioPath)
	if err == nil || strings.Contains(err.Error(), "do-not-leak-stt-key") {
		t.Fatalf("unexpected error result: %v", err)
	}
	if fb := FormatVoiceFallback(6); fb != "[语音消息（6秒，转写失败）]" {
		t.Fatalf("unexpected fallback: %q", fb)
	}
}
