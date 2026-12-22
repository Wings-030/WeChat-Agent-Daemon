package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/prompt"
	"wechat-agent-daemon/internal/store"
)

const (
	channelName           = "native"
	defaultMaxDownloadLen = 30 << 20 // 30 MiB
)

// Options configures the agent-wechat-native v4.10.1 adapter.
type Options struct {
	DeferMedia bool
	Config     config.NativeChannelConfig
	Store      *store.Store
	Sandbox    *media.Sandbox
	Logger     *slog.Logger
}

// Adapter connects wxagd to agent-wechat-native over loopback HTTP/SSE.
type Adapter struct {
	deferMedia bool
	cfg        config.NativeChannelConfig
	baseURL    string
	store      *store.Store
	sandbox    *media.Sandbox
	logger     *slog.Logger
	httpClient *http.Client
	sseClient  *http.Client

	statusMu sync.RWMutex
	status   channel.HealthStatus

	runMu  sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// New creates a native channel Adapter.
func New(opts Options) *Adapter {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.Config.BaseURL), "/")
	return &Adapter{
		deferMedia: opts.DeferMedia,
		cfg:        opts.Config,
		baseURL:    baseURL,
		store:      opts.Store,
		sandbox:    opts.Sandbox,
		logger:     logger,
		httpClient: &http.Client{
			Timeout:       20 * time.Second,
			CheckRedirect: noRedirect,
		},
		sseClient: &http.Client{
			// No overall Timeout on streaming SSE; idle timeout is enforced per-line.
			CheckRedirect: noRedirect,
		},
		status: channel.HealthStatus{
			Channel:   channelName,
			Enabled:   opts.Config.Enabled,
			AccountID: opts.Config.AccountID,
			UpdatedAt: time.Now().UTC(),
		},
	}
}

// Name returns "native".
func (a *Adapter) Name() string {
	return channelName
}

// Capabilities declares P0 capabilities supported by agent-wechat-native.
func (a *Adapter) Capabilities() mcp.Capabilities {
	caps := mcp.DefaultP0Capabilities()
	caps.SendVoice = true
	return caps
}

// Status returns the current connection health snapshot.
func (a *Adapter) Status() channel.HealthStatus {
	a.statusMu.RLock()
	defer a.statusMu.RUnlock()
	return a.status
}

func (a *Adapter) setStatus(connected, authReq bool, detail string) {
	a.statusMu.Lock()
	a.status.Connected = connected
	a.status.AuthRequired = authReq
	a.status.Detail = detail
	a.status.UpdatedAt = time.Now().UTC()
	a.statusMu.Unlock()
}

// Start launches the auto-connect, cursor catch-up, and SSE event loop in the background.
func (a *Adapter) Start(ctx context.Context, handler channel.EventHandler) error {
	if !a.cfg.Enabled {
		return nil
	}
	a.runMu.Lock()
	defer a.runMu.Unlock()
	if a.cancel != nil {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	a.done = make(chan struct{})

	go a.eventLoop(runCtx, handler, a.done)
	return nil
}

// Close stops the background event loop cleanly.
func (a *Adapter) Close() error {
	a.runMu.Lock()
	cancel := a.cancel
	done := a.done
	a.cancel = nil
	a.done = nil
	a.runMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	return nil
}

// Health probes GET /health (unauthenticated).
func (a *Adapter) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/health", nil)
	if err != nil {
		return err
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("native: health check: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("native: health check HTTP %d", resp.StatusCode)
	}
	return nil
}

// Connect triggers POST /v1/accounts/{a}/connect using saved credentials.
func (a *Adapter) Connect(ctx context.Context) error {
	path := fmt.Sprintf("/v1/accounts/%s/connect", url.PathEscape(a.cfg.AccountID))
	_, err := a.doJSON(ctx, http.MethodPost, path, map[string]any{}, "")
	return err
}

// LookupSendByIdempotencyKey queries GET /v1/accounts/{a}/sends/by-idempotency-key.
func (a *Adapter) LookupSendByIdempotencyKey(ctx context.Context, key string) (mcp.SendResult, error) {
	path := fmt.Sprintf("/v1/accounts/%s/sends/by-idempotency-key?key=%s",
		url.PathEscape(a.cfg.AccountID), url.QueryEscape(key))
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return mcp.SendResult{}, err
	}
	res := decodeSendIntent(raw)
	res.IdempotencyKey = key
	return res, res.Check()
}

// SendText sends a text/quote/mention message with an Idempotency-Key.
func (a *Adapter) SendText(ctx context.Context, req mcp.SendTextRequest) (mcp.SendResult, error) {
	body := map[string]any{
		"kind":     "text",
		"threadId": req.ChatID,
		"text":     req.Text,
	}
	if strings.TrimSpace(req.QuoteMessageID) != "" {
		body["quote"] = map[string]any{"messageId": req.QuoteMessageID}
	}
	if len(req.MentionUserIDs) > 0 {
		body["mentions"] = map[string]any{"userIds": req.MentionUserIDs}
	}
	return a.submitSend(ctx, body, "txt")
}

// SendImage uploads a local image and sends it via POST /v1/accounts/{a}/sends.
func (a *Adapter) SendImage(ctx context.Context, req mcp.SendImageRequest) (mcp.SendResult, error) {
	sourceID, err := a.uploadFile(ctx, req.Path, filepath.Base(req.Path))
	if err != nil {
		return mcp.SendResult{}, err
	}
	body := map[string]any{
		"kind":         "image",
		"threadId":     req.ChatID,
		"sourceId":     sourceID,
		"imageQuality": "standard",
	}
	return a.submitMedia(ctx, body, "img", sourceID)
}

// SendFile uploads a local file and sends it via POST /v1/accounts/{a}/sends.
func (a *Adapter) SendFile(ctx context.Context, req mcp.SendFileRequest) (mcp.SendResult, error) {
	name := strings.TrimSpace(req.Filename)
	if name == "" {
		name = filepath.Base(req.Path)
	}
	sourceID, err := a.uploadFile(ctx, req.Path, name)
	if err != nil {
		return mcp.SendResult{}, err
	}
	body := map[string]any{
		"kind":     "file",
		"threadId": req.ChatID,
		"sourceId": sourceID,
	}
	return a.submitMedia(ctx, body, "file", sourceID)
}

// SendSticker sends a native sticker (saved, pack, or prepared).
func (a *Adapter) SendSticker(ctx context.Context, req mcp.SendStickerRequest) (mcp.SendResult, error) {
	source := map[string]any{"kind": req.SourceKind}
	if req.StickerID != "" {
		source["stickerId"] = req.StickerID
	}
	if req.PackID != "" {
		source["packId"] = req.PackID
	}
	if req.PreparedID != "" {
		source["preparationId"] = req.PreparedID
	}
	body := map[string]any{
		"kind":     "sticker",
		"threadId": req.ChatID,
		"source":   source,
	}
	return a.submitSend(ctx, body, "stk")
}

// MarkRead uses the observed version once. A stale read must not clear newer messages.
func (a *Adapter) MarkRead(ctx context.Context, chat string) error {
	path := fmt.Sprintf("/v1/accounts/%s/threads/%s", url.PathEscape(a.cfg.AccountID), url.PathEscape(chat))
	raw, err := a.doJSON(ctx, "GET", path, nil, "")
	if err != nil {
		return err
	}
	var thread struct {
		ID               string
		ReadStateVersion string
	}
	if json.Unmarshal(raw, &thread) != nil || thread.ID != chat || thread.ReadStateVersion == "" {
		return fmt.Errorf("native: missing thread version")
	}
	_, err = a.doJSON(ctx, "POST", path+"/read-state", map[string]string{"expectedVersion": thread.ReadStateVersion}, newIdempotencyKey("read"))
	return err
}

// SendTyping sends best-effort typing indicators on DMs.
func (a *Adapter) SendTyping(ctx context.Context, chatID string, typing bool) error {
	if strings.HasSuffix(chatID, "@chatroom") {
		return nil
	}
	path := fmt.Sprintf("/v1/accounts/%s/threads/%s/typing",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(chatID))
	_, err := a.doJSON(ctx, http.MethodPut, path, map[string]any{"active": typing}, "")
	return err
}

type pendingMedia struct {
	Duration      int
	ServerID      string
	IsImage       bool
	EmbeddedImage bool
}

func (a *Adapter) ResolveMedia(ctx context.Context, out *channel.InboundEvent) {
	if len(out.PendingMedia) == 0 || out.AccountID != a.cfg.AccountID {
		return
	}
	var pending pendingMedia
	_ = json.Unmarshal(out.PendingMedia, &pending)
	out.PendingMedia = nil
	if out.Kind == channel.KindImage || out.Kind == channel.KindVoice || out.Kind == channel.KindFile {
		out.Attachments = append(out.Attachments, a.downloadMessageMedia(ctx, out.MessageID, out.ChatID, out.Kind, pending.Duration))
	}
	q := out.Quote
	if q == nil || q.Recalled {
		return
	}
	if pending.ServerID != "" && a.store != nil {
		if id, err := a.store.LocalMessageID(ctx, channelName, out.AccountID, out.ChatID, pending.ServerID); err == nil {
			q.MessageID = id
		}
	}
	// Upstream marks a quoted image with a boolean and exposes its bytes through
	// the reply message's own media routes, not inline in the quote.
	if pending.EmbeddedImage {
		if att := a.downloadMessageMedia(ctx, out.MessageID, out.ChatID, channel.KindImage, 0); att.DownloadErr == "" && att.LocalPath != "" {
			q.ImagePath = att.LocalPath
			return
		}
	}
	if q.MessageID != "" && (pending.IsImage || q.Text == "") {
		if msg, err := a.GetMessage(ctx, out.ChatID, q.MessageID); err == nil && msg.Type == string(channel.KindImage) {
			if att := a.downloadMessageMedia(ctx, q.MessageID, out.ChatID, channel.KindImage, 0); att.DownloadErr == "" && att.LocalPath != "" {
				q.ImagePath = att.LocalPath
				return
			}
		}
	}
	if (pending.EmbeddedImage || pending.IsImage) && q.ImagePath == "" {
		q.Text += prompt.QuotedImageUnavailable
	}
}

func (a *Adapter) downloadMessageMedia(ctx context.Context, messageID, chatID string, kind channel.MessageKind, durationSec int) channel.MediaAttachment {
	att := channel.MediaAttachment{
		Kind:        kind,
		DurationSec: durationSec,
	}

	mediaPath := fmt.Sprintf("/v1/accounts/%s/messages/%s/media",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(messageID))
	raw, err := a.doJSON(ctx, http.MethodGet, mediaPath, nil, "")
	if err != nil {
		att.DownloadErr = err.Error()
		return att
	}

	var assetsResp struct {
		Items []mediaAsset `json:"items"`
	}
	if err := json.Unmarshal(raw, &assetsResp); err != nil {
		// Also try top-level JSON array shape.
		var arr []mediaAsset
		if json.Unmarshal(raw, &arr) == nil {
			assetsResp.Items = arr
		}
	}
	asset, ok := preferredMediaAsset(assetsResp.Items)
	if !ok {
		att.DownloadErr = "no media asset found"
		return att
	}
	assetID := asset.ID
	att.MimeType = asset.ContentType
	att.Filename = asset.Filename

	if asset.State != "available" {
		if transferErr := a.triggerAndWaitMediaTransfer(ctx, messageID, assetID); transferErr != nil {
			att.DownloadErr = transferErr.Error()
			return att
		}
	}

	contentPath := fmt.Sprintf("/v1/accounts/%s/media/%s/content",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(assetID))
	req, err := a.newAuthedRequest(ctx, http.MethodGet, contentPath, nil)
	if err != nil {
		att.DownloadErr = err.Error()
		return att
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		att.DownloadErr = err.Error()
		return att
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		att.DownloadErr = parseNativeError(resp.StatusCode, resp.Body).Error()
		return att
	}

	ct := resp.Header.Get("Content-Type")
	if ct != "" {
		att.MimeType = ct
	}
	ext := guessExtension(att.Filename, att.MimeType, kind)
	savedPath, _, err := a.sandbox.SaveReader(channelName, chatID, ext, resp.Body, defaultMaxDownloadLen)
	if err != nil {
		att.DownloadErr = err.Error()
		return att
	}
	att.LocalPath = savedPath
	return att
}

// mediaAsset is one attachment copy as returned by the upstream media routes.
type mediaAsset struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Variant     string `json:"variant"`
	State       string `json:"state"`
	ContentType string `json:"contentType"`
	Filename    string `json:"filename"`
}

// preferredMediaAsset picks the main copy instead of a small thumbnail, and
// prefers a copy whose bytes are already available.
func preferredMediaAsset(items []mediaAsset) (mediaAsset, bool) {
	var pending *mediaAsset
	for i := range items {
		item := &items[i]
		if item.ID == "" || item.Variant == "thumbnail" {
			continue
		}
		if item.State == "available" {
			return *item, true
		}
		if pending == nil {
			pending = item
		}
	}
	if pending != nil {
		return *pending, true
	}
	for _, item := range items {
		if item.ID != "" {
			return item, true
		}
	}
	return mediaAsset{}, false
}

// mediaJob is the subset of the upstream MediaJob needed to wait for a download.
type mediaJob struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Reason string `json:"reason"`
}

func (j mediaJob) done() bool {
	switch j.State {
	case "available", "succeeded", "completed":
		return true
	}
	return false
}

func (j mediaJob) failure() error {
	switch j.State {
	case "failed", "cancelled", "expired", "unsupported", "needs_review", "partial":
		if j.Reason != "" {
			return fmt.Errorf("media transfer %s: %s", j.State, j.Reason)
		}
		return fmt.Errorf("media transfer %s", j.State)
	}
	return nil
}

func (a *Adapter) triggerAndWaitMediaTransfer(ctx context.Context, messageID, assetID string) error {
	path := fmt.Sprintf("/v1/accounts/%s/messages/%s/media-transfers",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(messageID))
	raw, err := a.doJSON(ctx, http.MethodPost, path, map[string]any{
		"messageId": messageID,
		"assetId":   assetID,
		"quality":   "best",
	}, "")
	if err != nil {
		return err
	}
	var job mediaJob
	if err := json.Unmarshal(raw, &job); err != nil || job.ID == "" {
		return fmt.Errorf("native: invalid media transfer response")
	}
	if job.done() {
		return nil
	}
	if err := job.failure(); err != nil {
		return err
	}

	pollPath := fmt.Sprintf("/v1/accounts/%s/media-jobs/%s",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(job.ID))
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if !sleepCtx(ctx, 250*time.Millisecond) {
			return ctx.Err()
		}
		jRaw, err := a.doJSON(ctx, http.MethodGet, pollPath, nil, "")
		if err != nil {
			return err
		}
		var state mediaJob
		if err := json.Unmarshal(jRaw, &state); err != nil {
			return err
		}
		if state.ID != "" && state.ID != job.ID {
			return fmt.Errorf("native: media transfer job identity mismatch")
		}
		if state.done() {
			return nil
		}
		if err := state.failure(); err != nil {
			return err
		}
	}
	return fmt.Errorf("media transfer job %s timed out", job.ID)
}

func (a *Adapter) uploadFile(ctx context.Context, filePath, filename string) (string, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", fmt.Errorf("native: read upload file: %w", err)
	}
	return a.uploadBytes(ctx, data, filename)
}

func (a *Adapter) SendVoice(ctx context.Context, chat string, audio []byte, valid func() bool) (mcp.SendResult, error) {
	source, err := a.uploadBytes(ctx, audio, "voice.mp3")
	if err != nil {
		return mcp.SendResult{Status: "failed"}, err
	}
	if ctx.Err() != nil || !valid() {
		a.deleteUploadBestEffort(source)
		return mcp.SendResult{Status: "unknown"}, context.Canceled
	}
	return a.submitMedia(ctx, map[string]any{"threadId": chat, "kind": "voice", "sourceId": source}, "voice", source)
}

func (a *Adapter) uploadBytes(ctx context.Context, data []byte, filename string) (string, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return "", fmt.Errorf("native: create multipart file: %w", err)
	}
	if _, err := part.Write(data); err != nil {
		return "", fmt.Errorf("native: write multipart file: %w", err)
	}
	if err := mw.Close(); err != nil {
		return "", fmt.Errorf("native: close multipart: %w", err)
	}

	path := fmt.Sprintf("/v1/accounts/%s/uploads", url.PathEscape(a.cfg.AccountID))
	req, err := a.newAuthedRequest(ctx, http.MethodPost, path, &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("native: upload file: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", parseNativeError(resp.StatusCode, resp.Body)
	}

	var uploaded struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&uploaded); err != nil || uploaded.ID == "" {
		return "", fmt.Errorf("native: invalid upload response")
	}
	return uploaded.ID, nil
}

func (a *Adapter) submitMedia(ctx context.Context, body map[string]any, kind, sourceID string) (mcp.SendResult, error) {
	res, err := a.submitSend(ctx, body, kind)
	if res.Status == "failed" || res.Status == "cancelled" {
		a.deleteUploadBestEffort(sourceID)
	}
	return res, err
}

func (a *Adapter) deleteUploadBestEffort(uploadID string) {
	if uploadID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	path := fmt.Sprintf("/v1/accounts/%s/uploads/%s",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(uploadID))
	_, _ = a.doJSON(ctx, http.MethodDelete, path, nil, "")
}

func (a *Adapter) newAuthedRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	if token := a.cfg.NativeToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else if a.cfg.UsesLocalToken() {
		return nil, errors.New("未找到本机 Agent WeChat 登录凭据，请使用同一 Linux 用户启动 wx 服务")
	}
	return req, nil
}

func (a *Adapter) doJSON(ctx context.Context, method, path string, body any, idempotencyKey string) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("native: marshal request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := a.newAuthedRequest(ctx, method, path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
		req.GetBody = nil // never replay a send on a reused connection
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("native: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseNativeError(resp.StatusCode, resp.Body)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

func parseNativeError(status int, body io.Reader) error {
	raw, _ := io.ReadAll(io.LimitReader(body, 64<<10))
	var parsed struct {
		Error *struct {
			Code      string `json:"code"`
			Retryable bool   `json:"retryable"`
			Reason    string `json:"reason"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &parsed) == nil && parsed.Error != nil && parsed.Error.Code != "" {
		return &mcp.GatewayError{
			Code:      parsed.Error.Code,
			Message:   parsed.Error.Reason,
			Retryable: parsed.Error.Retryable,
		}
	}
	code := "native_http_" + strconv.Itoa(status)
	if status == http.StatusNotFound {
		code = "not_found"
	} else if status == http.StatusGone {
		code = "event_cursor_expired"
	} else if status == http.StatusUnauthorized || status == http.StatusForbidden {
		code = "auth_required"
	}
	return &mcp.GatewayError{
		Code:      code,
		Message:   strings.TrimSpace(string(raw)),
		Retryable: false,
	}
}

func decodeSendIntent(raw []byte) mcp.SendResult {
	var intent struct {
		ID        string `json:"id"`
		MessageID string `json:"messageId"`
		Status    string `json:"status"`
		State     string `json:"state"`
		Result    struct {
			MessageID string `json:"messageId"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &intent) != nil || (intent.ID == "" && intent.MessageID == "") {
		return mcp.SendResult{Status: "unknown"}
	}
	if intent.Status == "" {
		intent.Status = intent.State
	}
	// Media jobs report "available" once delivered; nested result.messageId
	// carries the WeChat message id for sticker and batch sends.
	if intent.Status == "available" {
		intent.Status = "succeeded"
	}
	if intent.MessageID == "" {
		intent.MessageID = intent.Result.MessageID
	}
	return mcp.SendResult{MessageID: intent.MessageID, TaskID: intent.ID, Status: intent.Status}
}

// submitSend issues exactly one POST. Only status queries may be repeated.
func (a *Adapter) submitSend(ctx context.Context, body map[string]any, kind string) (mcp.SendResult, error) {
	key := newIdempotencyKey(kind)
	base := "/v1/accounts/" + url.PathEscape(a.cfg.AccountID)
	raw, err := a.doJSON(ctx, http.MethodPost, base+"/sends", body, key)
	res := decodeSendIntent(raw)
	res.IdempotencyKey = key
	if err == nil && res.TaskID != "" {
		path := base + "/sends/" + url.PathEscape(res.TaskID)
		// Slow WeChat acknowledgements took longer than the old fixed 5s window
		// and made delivered messages look unconfirmed; the window is now
		// configurable with a generous default.
		window := a.cfg.SendConfirmTimeout.Std()
		if window <= 0 {
			window = 20 * time.Second
		}
		poll, cancel := context.WithTimeout(ctx, window)
		defer cancel()
		for res.Status == "queued" || res.Status == "submitting" || res.Status == "running" || res.Status == "pending" {
			select {
			case <-poll.Done():
				err = poll.Err()
			case <-time.After(250 * time.Millisecond):
				raw, err = a.doJSON(poll, http.MethodGet, path, nil, "")
			}
			if err != nil {
				var gw *mcp.GatewayError
				if kind != "txt" && errors.As(err, &gw) && gw.Code == "not_found" && strings.Contains(path, "/sends/") {
					path = base + "/media-jobs/" + url.PathEscape(res.TaskID)
					continue
				}
				break
			}
			next := decodeSendIntent(raw)
			if next.TaskID != res.TaskID {
				res.Status = "unknown"
				break
			}
			next.IdempotencyKey = key
			res = next
		}
	}
	if err != nil || res.Check() != nil {
		a.logger.Warn("native send not confirmed", "idempotency_key", key, "task_id", res.TaskID)
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if err != nil {
			res.Status = "unknown"
		}
		return res, res.Check()
	}
	return res, nil
}

func isAuthErr(err error) bool {
	var gwErr *mcp.GatewayError
	return errors.As(err, &gwErr) && (gwErr.Code == "auth_required" || gwErr.Code == "unauthorized")
}

func newIdempotencyKey(prefix string) string {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("wxagd-%s-%d-%s", prefix, time.Now().UTC().UnixMilli(), hex.EncodeToString(raw[:]))
}

func guessExtension(filename, mimeType string, kind channel.MessageKind) string {
	if ext := filepath.Ext(filename); ext != "" {
		return ext
	}
	if mimeType != "" {
		if mediaType, _, err := mime.ParseMediaType(mimeType); err == nil {
			if exts, _ := mime.ExtensionsByType(mediaType); len(exts) > 0 {
				return exts[0]
			}
		}
	}
	switch kind {
	case channel.KindImage:
		return ".jpg"
	case channel.KindVoice:
		return ".silk"
	default:
		return ".bin"
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
