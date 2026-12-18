package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Transcriber converts inbound voice audio files into text.
type Transcriber interface {
	Transcribe(ctx context.Context, audioPath string) (string, error)
}

// WhisperSTTClient calls an OpenAI Whisper-compatible /audio/transcriptions
// endpoint (default SiliconFlow FunAudioLLM/SenseVoiceSmall).
type WhisperSTTClient struct {
	endpoint string
	apiKey   string
	model    string
	client   *http.Client
}

// NewWhisperSTTClient constructs a Whisper-compatible STT client.
func NewWhisperSTTClient(baseURL, apiKey, model string, timeout time.Duration) *WhisperSTTClient {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return &WhisperSTTClient{
		endpoint: trimmed + "/audio/transcriptions",
		apiKey:   strings.TrimSpace(apiKey),
		model:    strings.TrimSpace(model),
		client:   &http.Client{Timeout: timeout},
	}
}

// Transcribe uploads audioPath as multipart/form-data and returns the transcribed text.
func (c *WhisperSTTClient) Transcribe(ctx context.Context, audioPath string) (string, error) {
	if c == nil || c.endpoint == "/audio/transcriptions" || c.apiKey == "" || c.model == "" {
		return "", fmt.Errorf("stt: incomplete client configuration")
	}

	audioBytes, err := os.ReadFile(audioPath)
	if err != nil {
		return "", fmt.Errorf("stt: read audio file: %w", err)
	}
	if len(audioBytes) == 0 {
		return "", fmt.Errorf("stt: audio file is empty")
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	if err := mw.WriteField("model", c.model); err != nil {
		return "", fmt.Errorf("stt: write model field: %w", err)
	}
	part, err := mw.CreateFormFile("file", filepath.Base(audioPath))
	if err != nil {
		return "", fmt.Errorf("stt: create file part: %w", err)
	}
	if _, err := part.Write(audioBytes); err != nil {
		return "", fmt.Errorf("stt: write file payload: %w", err)
	}
	if err := mw.Close(); err != nil {
		return "", fmt.Errorf("stt: finalize multipart: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, &body)
	if err != nil {
		return "", fmt.Errorf("stt: create request: %w", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("stt: request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("stt: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("stt: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		// Some compatible endpoints may return plain text when requested/fallback.
		text := strings.TrimSpace(string(respBytes))
		if text != "" && !strings.HasPrefix(text, "{") {
			return text, nil
		}
		return "", fmt.Errorf("stt: decode response: %w", err)
	}
	return strings.TrimSpace(parsed.Text), nil
}

// FormatVoiceTranscript formats a transcribed inbound voice message for the text pipeline.
func FormatVoiceTranscript(durationSec int, transcript string) string {
	transcript = strings.TrimSpace(transcript)
	if transcript == "" {
		return FormatVoiceFallback(durationSec)
	}
	if durationSec > 0 {
		return fmt.Sprintf("[语音消息（%d秒）：\"%s\"]", durationSec, transcript)
	}
	return fmt.Sprintf("[语音消息：\"%s\"]", transcript)
}

// FormatVoiceFallback returns the non-blocking placeholder when STT fails or is disabled.
func FormatVoiceFallback(durationSec int) string {
	if durationSec > 0 {
		return fmt.Sprintf("[语音消息（%d秒，转写失败）]", durationSec)
	}
	return "[语音消息转写失败]"
}
