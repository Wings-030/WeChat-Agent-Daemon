package native

import (
	"bufio"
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

// StartQRLogin initiates an interactive QR login operation for WebUI.
func (a *Adapter) StartQRLogin(ctx context.Context, forceQR bool) (channel.QRLoginSession, error) {
	path := fmt.Sprintf("/v1/accounts/%s/auth/login", url.PathEscape(a.cfg.AccountID))
	body := map[string]any{
		"allowQr":        true,
		"forceQr":        forceQR,
		"timeoutSeconds": 180,
	}
	raw, err := a.doJSON(ctx, http.MethodPost, path, body, newIdempotencyKey("login"))
	if err != nil {
		return channel.QRLoginSession{}, err
	}
	var op loginOperation
	if err := json.Unmarshal(raw, &op); err != nil {
		return channel.QRLoginSession{}, fmt.Errorf("native: decode login op: %w", err)
	}
	return channel.QRLoginSession{
		OperationID: op.ID,
		Status:      op.state(),
	}, nil
}

// PollAccountOperation polls GET /v1/accounts/{a}/account-operations/{id}.
func (a *Adapter) PollAccountOperation(ctx context.Context, opID string) (string, error) {
	path := fmt.Sprintf("/v1/accounts/%s/account-operations/%s",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(opID))
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return "", err
	}
	var op loginOperation
	if err := json.Unmarshal(raw, &op); err != nil {
		return "", fmt.Errorf("native: decode op status: %w", err)
	}
	return op.state(), nil
}

// GetLoginQR fetches the PNG QR code for an awaiting_scan operation.
func (a *Adapter) GetLoginQR(ctx context.Context, opID string) ([]byte, error) {
	path := fmt.Sprintf("/v1/accounts/%s/account-operations/%s/qr",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(opID))
	req, err := a.newAuthedRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("native: fetch qr: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseNativeError(resp.StatusCode, resp.Body)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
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

// ListMessages queries GET /v1/accounts/{a}/threads/{thread}/messages.
func (a *Adapter) ListMessages(ctx context.Context, chatID string, limit int) ([]mcp.MessageSummary, error) {
	return a.searchMessages(ctx, chatID, limit, "")
}
func (a *Adapter) searchMessages(ctx context.Context, chatID string, limit int, query string) ([]mcp.MessageSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	path := fmt.Sprintf("/v1/accounts/%s/threads/%s/messages?limit=%d",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(chatID), limit)
	if query != "" {
		path += "&search=" + url.QueryEscape(query)
	}
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []nativeMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("native: decode messages: %w", err)
	}
	out := make([]mcp.MessageSummary, 0, len(resp.Items))
	for _, m := range resp.Items {
		if m.Deleted {
			continue
		}
		if chatID == "" || m.ThreadID != chatID {
			return nil, &mcp.GatewayError{Code: "permission_denied", Message: "message unavailable"}
		}
		if m.Recall == nil {
			out = append(out, m.toSummary())
		}
	}
	return out, nil
}

// GetMessage fetches GET /v1/accounts/{a}/messages/{id}.
func (a *Adapter) GetMessage(ctx context.Context, chatID, messageID string) (mcp.MessageSummary, error) {
	msg, err := a.fetchMessage(ctx, messageID)
	if err != nil {
		return mcp.MessageSummary{}, err
	}
	if msg.Recall != nil || strings.TrimSpace(chatID) == "" || msg.ThreadID != chatID || msg.ID != messageID {
		return mcp.MessageSummary{}, &mcp.GatewayError{Code: "permission_denied", Message: "message unavailable"}
	}
	return msg.toSummary(), nil
}

// ListChats fetches GET /v1/accounts/{a}/threads.
func (a *Adapter) ListChats(ctx context.Context, limit int) ([]mcp.ChatSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	path := fmt.Sprintf("/v1/accounts/%s/threads?limit=%d",
		url.PathEscape(a.cfg.AccountID), limit)
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []struct {
			ID          string `json:"id"`
			Kind        string `json:"kind"`
			DisplayName string `json:"displayName"`
			Deleted     bool   `json:"deleted"`
			LastMessage *struct {
				CreatedAt string `json:"createdAt"`
			} `json:"lastMessage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("native: decode threads: %w", err)
	}
	out := make([]mcp.ChatSummary, 0, len(resp.Items))
	for _, t := range resp.Items {
		if t.Deleted {
			continue
		}
		var ts time.Time
		if t.LastMessage != nil && t.LastMessage.CreatedAt != "" {
			ts, _ = time.Parse(time.RFC3339, t.LastMessage.CreatedAt)
		}
		out = append(out, mcp.ChatSummary{
			ChatID:     t.ID,
			Name:       t.DisplayName,
			IsGroup:    t.Kind == "group" || strings.HasSuffix(t.ID, "@chatroom"),
			LastActive: ts,
		})
	}
	return out, nil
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

func (a *Adapter) eventLoop(ctx context.Context, handler channel.EventHandler, done chan struct{}) {
	defer close(done)

	// Reuse an existing upstream login without triggering another connection.
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	account, err := a.Account(probe)
	cancel()
	if err != nil || !account.Authenticated || account.Connection != "online" {
		if err := a.Connect(ctx); err != nil {
			a.logger.Warn("native startup connect returned non-fatal error", "error", err)
		}
	}

	for {
		if err := channel.ReplayPending(ctx, a.store, channelName, a.cfg.AccountID, handler); err != nil {
			a.logger.Error("recover native inbox", "error", err)
			if !sleepCtx(ctx, time.Second) {
				return
			}
			continue
		}
		break
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			a.setStatus(false, false, "stopped")
			return
		}

		cursor, readErr := a.loadCursor(ctx)
		if readErr != nil {
			a.logger.Error("read native cursor", "error", readErr)
			if !sleepCtx(ctx, backoff) {
				return
			}
			continue
		}
		if cursor == "" {
			cursor, readErr = a.resetCursorToNewest(ctx)
			if readErr != nil {
				a.setStatus(false, isAuthErr(readErr), readErr.Error())
				a.logger.Warn("native event boundary failed; retrying", "backoff", backoff, "error", readErr)
				if !sleepCtx(ctx, backoff) {
					return
				}
				backoff = minDuration(backoff*2, 30*time.Second)
				continue
			}
			backoff = time.Second
		}
		nextCursor, catchErr := a.catchUpEvents(ctx, cursor, handler)
		if catchErr != nil {
			if isCursorExpired(catchErr) {
				a.logger.Warn("native event cursor expired during catch-up; moving to newest event")
				if _, err := a.resetCursorToNewest(ctx); err != nil {
					a.logger.Error("reset native cursor", "error", err)
					if !sleepCtx(ctx, backoff) {
						return
					}
					backoff = minDuration(backoff*2, 30*time.Second)
				}
				continue
			}
			a.setStatus(false, isAuthErr(catchErr), catchErr.Error())
			a.logger.Warn("native catch-up failed; retrying", "backoff", backoff, "error", catchErr)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = minDuration(backoff*2, 30*time.Second)
			continue
		}
		cursor = nextCursor

		streamErr := a.consumeSSE(ctx, cursor, handler)
		if ctx.Err() != nil {
			a.setStatus(false, false, "stopped")
			return
		}
		if isCursorExpired(streamErr) {
			a.logger.Warn("native event cursor expired on SSE; moving to newest event")
			if _, err := a.resetCursorToNewest(ctx); err != nil {
				a.logger.Error("reset native cursor", "error", err)
				if !sleepCtx(ctx, backoff) {
					return
				}
				backoff = minDuration(backoff*2, 30*time.Second)
			}
			backoff = time.Second
			continue
		}
		if streamErr != nil {
			a.setStatus(false, isAuthErr(streamErr), streamErr.Error())
			a.logger.Warn("native SSE disconnected; reconnecting", "backoff", backoff, "error", streamErr)
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = minDuration(backoff*2, 30*time.Second)
	}
}

// resetCursorToNewest starts a fresh consumer at the end of the upstream event
// log. Upstream rejects the default after=0 once older events have been dropped,
// so a missing or expired cursor must not be replayed from zero.
func (a *Adapter) resetCursorToNewest(ctx context.Context) (string, error) {
	path := fmt.Sprintf("/v1/accounts/%s/events?newest=true&limit=1", url.PathEscape(a.cfg.AccountID))
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return "", err
	}
	var page struct {
		Items      []nativeEvent `json:"items"`
		NextCursor string        `json:"nextCursor"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return "", fmt.Errorf("native: decode event boundary: %w", err)
	}
	cursor := page.NextCursor
	if cursor == "" && len(page.Items) > 0 {
		cursor = page.Items[len(page.Items)-1].Cursor
	}
	if cursor == "" {
		cursor = "0"
	}
	if err := a.saveCursor(ctx, cursor); err != nil {
		return "", err
	}
	a.ackCursorBestEffort(ctx, cursor)
	return cursor, nil
}

func (a *Adapter) catchUpEvents(ctx context.Context, cursor string, handler channel.EventHandler) (string, error) {
	for {
		q := url.Values{}
		if cursor != "" {
			q.Set("after", cursor)
		}
		q.Set("limit", "200")
		path := fmt.Sprintf("/v1/accounts/%s/events?%s", url.PathEscape(a.cfg.AccountID), q.Encode())
		raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return cursor, err
		}
		var page struct {
			Items      []nativeEvent `json:"items"`
			NextCursor string        `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return cursor, fmt.Errorf("native: decode events page: %w", err)
		}
		a.setStatus(true, false, "connected")
		for _, ev := range page.Items {
			if err := a.handleNativeEvent(ctx, ev, handler); err != nil {
				return cursor, err
			}
			if ev.Cursor != "" {
				cursor = ev.Cursor
				a.ackCursorBestEffort(ctx, cursor)
			}
		}
		if page.NextCursor != "" && page.NextCursor != cursor {
			cursor = page.NextCursor
			if err := a.saveCursor(ctx, cursor); err != nil {
				return cursor, err
			}
			a.ackCursorBestEffort(ctx, cursor)
		}
		if len(page.Items) < 200 {
			return cursor, nil
		}
	}
}

func (a *Adapter) consumeSSE(ctx context.Context, cursor string, handler channel.EventHandler) error {
	path := fmt.Sprintf("/v1/accounts/%s/events/stream", url.PathEscape(a.cfg.AccountID))
	if cursor != "" {
		path += "?after=" + url.QueryEscape(cursor)
	}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := a.newAuthedRequest(reqCtx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if cursor != "" {
		req.Header.Set("Last-Event-ID", cursor)
	}

	resp, err := a.sseClient.Do(req)
	if err != nil {
		return fmt.Errorf("native: sse connect: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusGone {
		return &mcp.GatewayError{Code: "event_cursor_expired", Message: "SSE cursor expired (410)", Retryable: true}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseNativeError(resp.StatusCode, resp.Body)
	}

	a.setStatus(true, false, "streaming")

	idleTimeout := a.cfg.SSEIdleTimeout.Std()
	if idleTimeout <= 0 {
		idleTimeout = 45 * time.Second
	}

	var (
		idleTimer = time.AfterFunc(idleTimeout, func() {
			cancel()
		})
		reader    = bufio.NewReaderSize(resp.Body, 64*1024)
		eventName string
		eventID   string
		dataLines []string
	)
	defer idleTimer.Stop()

	flush := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			eventID = ""
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		curName := eventName
		curID := eventID
		eventName = ""
		eventID = ""
		dataLines = dataLines[:0]

		if curName == "error" {
			var errObj struct {
				Code   string `json:"code"`
				Reason string `json:"reason"`
				Error  *struct {
					Code   string `json:"code"`
					Reason string `json:"reason"`
				} `json:"error"`
			}
			_ = json.Unmarshal([]byte(payload), &errObj)
			code := errObj.Code
			reason := errObj.Reason
			if errObj.Error != nil {
				code = errObj.Error.Code
				reason = errObj.Error.Reason
			}
			if code == "" {
				code = "sse_error"
			}
			return &mcp.GatewayError{Code: code, Message: reason, Retryable: true}
		}

		var ev nativeEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return fmt.Errorf("native SSE malformed event payload: %w", err)
		}
		if ev.Cursor == "" {
			ev.Cursor = curID
		}
		if err := a.handleNativeEvent(ctx, ev, handler); err != nil {
			return err
		}
		if ev.Cursor != "" {
			a.ackCursorBestEffort(ctx, ev.Cursor)
		}
		return nil
	}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			idleTimer.Reset(idleTimeout)
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case trimmed == "":
				if flushErr := flush(); flushErr != nil {
					return flushErr
				}
			case strings.HasPrefix(trimmed, ":"):
				// SSE comment heartbeat; timer already reset.
			case strings.HasPrefix(trimmed, "event:"):
				eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "id:"):
				eventID = strings.TrimSpace(strings.TrimPrefix(trimmed, "id:"))
			case strings.HasPrefix(trimmed, "data:"):
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if reqCtx.Err() != nil {
				return fmt.Errorf("native: sse idle timeout (%s)", idleTimeout)
			}
			if errors.Is(err, io.EOF) {
				if flushErr := flush(); flushErr != nil {
					return flushErr
				}
				return io.EOF
			}
			return fmt.Errorf("native: sse read: %w", err)
		}
	}
}

type nativeEvent struct {
	ID      string          `json:"id"`
	Cursor  string          `json:"cursor"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
	Data    json.RawMessage `json:"data"`
}

func (e nativeEvent) body() json.RawMessage {
	if len(e.Payload) > 0 {
		return e.Payload
	}
	return e.Data
}

func (a *Adapter) handleNativeEvent(ctx context.Context, ev nativeEvent, handler channel.EventHandler) error {
	commit := func(events ...channel.InboundEvent) error {
		cur := store.ChannelCursor{Channel: channelName, AccountID: a.cfg.AccountID, Cursor: ev.Cursor}
		return channel.Receive(ctx, a.store, cur, events, nil, a.cfg.EventWindow.Std(), handler)
	}
	switch ev.Kind {
	case "message.committed":
		var p struct {
			Direction string `json:"direction"`
			MessageID string `json:"messageId"`
			ThreadID  string `json:"threadId"`
		}
		if err := json.Unmarshal(ev.body(), &p); err != nil || p.MessageID == "" {
			return fmt.Errorf("native: invalid committed event at cursor %s", ev.Cursor)
		}
		msg, err := a.fetchMessage(ctx, p.MessageID)
		if err != nil {
			return fmt.Errorf("native: fetch committed message %s: %w", p.MessageID, err)
		}
		if msg.ID == "" {
			msg.ID = p.MessageID
		}
		if msg.ThreadID == "" {
			msg.ThreadID = p.ThreadID
		}
		if msg.ID != p.MessageID || msg.ThreadID == "" || (p.ThreadID != "" && p.ThreadID != msg.ThreadID) {
			return fmt.Errorf("native: inconsistent message ownership")
		}
		inEv := a.convertMessage(ctx, ev, msg, p.Direction)
		if msg.Recall != nil {
			inEv.Type = channel.EventRecalled
			inEv.Text = ""
		}
		return commit(inEv)

	case "message.recalled":
		var p struct {
			MessageID string `json:"messageId"`
			ServerID  string `json:"serverId"`
			ThreadID  string `json:"threadId"`
		}
		if err := json.Unmarshal(ev.body(), &p); err != nil {
			return err
		}
		return commit(channel.InboundEvent{
			Type:      channel.EventRecalled,
			Channel:   channelName,
			AccountID: a.cfg.AccountID,
			EventID:   ev.Cursor,
			MessageID: p.MessageID, ServerID: p.ServerID,
			ChatID:     p.ThreadID,
			IsGroup:    strings.HasSuffix(p.ThreadID, "@chatroom"),
			OccurredAt: time.Now().UTC(),
		})

	case "account.connection":
		var p struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(ev.body(), &p); err != nil {
			return err
		}
		switch p.State {
		case "renewed", "connected":
			a.setStatus(true, false, p.State)
		case "auth_required":
			a.setStatus(false, true, p.State)
		default:
			a.setStatus(false, false, p.State)
		}
		return commit(channel.InboundEvent{
			Type:            channel.EventConnection,
			Channel:         channelName,
			AccountID:       a.cfg.AccountID,
			EventID:         ev.Cursor,
			ConnectionState: p.State,
			OccurredAt:      time.Now().UTC(),
		})
	}
	return commit()
}

type nativeMessage struct {
	AccountID      string    `json:"accountId"`
	Body           string    `json:"body"`
	Recall         *struct{} `json:"recall"`
	Deleted        bool      `json:"deleted"`
	ID             string    `json:"id"`
	ServerID       string    `json:"serverId"`
	ThreadID       string    `json:"threadId"`
	Direction      string    `json:"direction"`
	SenderID       string    `json:"senderId"`
	SenderName     string    `json:"senderName"`
	Type           int       `json:"type"`
	AppMessageType int       `json:"appMessageType"`
	Summary        *struct {
		Kind        string `json:"kind"`
		FromID      string `json:"fromId"`
		PattedID    string `json:"pattedId"`
		TargetsSelf bool   `json:"targetsSelf"`
	} `json:"summary"`
	Text        string `json:"text"`
	Content     string `json:"content"`
	DurationSec int    `json:"durationSeconds"`
	CreatedAt   string `json:"createdAt"`
	TimestampMS int64  `json:"timestampMs"`
	Mentions    *struct {
		State   string   `json:"state"`
		UserIDs []string `json:"userIds"`
		Self    *bool    `json:"self"`
		All     *bool    `json:"all"`
	} `json:"mentions"`
	Quote *struct {
		ServerID      string `json:"serverId"`
		MessageID     string `json:"messageId"`
		State         string `json:"state"`
		SenderID      string `json:"senderId"`
		SenderName    string `json:"senderName"`
		EmbeddedText  string `json:"embeddedText"`
		EmbeddedImage bool   `json:"embeddedImage"`
		Type          int    `json:"type"`
	} `json:"quote"`
}

func (m nativeMessage) resolvedText() string {
	if m.Recall != nil {
		return ""
	}
	if m.Body != "" {
		return m.Body
	}
	if m.Text != "" {
		return m.Text
	}
	return m.Content
}

func (m nativeMessage) resolvedTime() time.Time {
	if m.TimestampMS > 0 {
		return time.UnixMilli(m.TimestampMS).UTC()
	}
	if m.CreatedAt != "" {
		if ts, err := time.Parse(time.RFC3339, m.CreatedAt); err == nil {
			return ts.UTC()
		}
	}
	return time.Now().UTC()
}

func (m nativeMessage) kind() channel.MessageKind {
	switch m.Type {
	case 1:
		return channel.KindText
	case 3:
		return channel.KindImage
	case 34:
		return channel.KindVoice
	case 43:
		return channel.KindVideo
	case 47:
		return channel.KindSticker
	case 49:
		switch m.AppMessageType {
		case 6:
			return channel.KindFile
		case 57:
			return channel.KindText
		case 62:
			return channel.KindPat
		default:
			return channel.KindOther
		}
	default:
		return channel.KindOther
	}
}

// Group pats can have no top-level sender. Never infer identities from
// display names, rendered sentences or a member's customizable pat suffix.
func (m nativeMessage) patSender() string {
	s := m.Summary
	if m.Type != 49 || m.AppMessageType != 62 || s == nil || s.Kind != "pat" || !safeID(s.FromID) || !safeID(s.PattedID) || strings.HasSuffix(s.FromID, "@chatroom") || (m.SenderID != "" && m.SenderID != s.FromID) {
		return ""
	}
	return s.FromID
}

func (m nativeMessage) toSummary() mcp.MessageSummary {
	return mcp.MessageSummary{
		MessageID:  m.ID,
		ChatID:     m.ThreadID,
		SenderID:   m.SenderID,
		SenderName: m.SenderName,
		Type:       string(m.kind()),
		Text:       m.resolvedText(),
		Timestamp:  m.resolvedTime(),
	}
}

func (a *Adapter) convertMessage(ctx context.Context, ev nativeEvent, m nativeMessage, eventDirection string) channel.InboundEvent {
	dir := m.Direction
	if dir == "" {
		dir = eventDirection
	}
	eventKey := m.ID
	if eventKey == "" {
		eventKey = ev.Cursor
	}
	kind := m.kind()

	out := channel.InboundEvent{
		Type:      channel.EventMessage,
		Channel:   channelName,
		AccountID: a.cfg.AccountID,
		EventID:   eventKey,
		MessageID: m.ID, ServerID: m.ServerID,
		ChatID:     m.ThreadID,
		IsGroup:    strings.HasSuffix(m.ThreadID, "@chatroom"),
		SenderID:   m.SenderID,
		SenderName: m.SenderName,
		IsFromSelf: strings.EqualFold(dir, "outgoing"),
		Kind:       kind,
		Text:       m.resolvedText(),
		OccurredAt: m.resolvedTime(),
	}

	if m.Mentions != nil {
		if m.Mentions.Self != nil {
			out.MentionsSelf = *m.Mentions.Self
		}
		if m.Mentions.All != nil {
			out.MentionsAll = *m.Mentions.All
		}
	}

	if kind == channel.KindPat && out.IsGroup {
		sender := m.patSender()
		out.MentionsSelf = sender != "" && m.Summary.TargetsSelf && !out.IsFromSelf && sender != m.Summary.PattedID
		out.MentionsAll = false
		if sender != "" {
			out.SenderID = sender
		}
		if out.MentionsSelf {
			out.Text = fmt.Sprintf(prompt.Text("pat_event"), sender)
		} else {
			out.Text = fmt.Sprintf(prompt.Text("pat_context"), out.Text)
		}
	}

	if m.Quote != nil {
		q := &channel.QuoteInfo{
			MessageID:  m.Quote.MessageID,
			SenderID:   m.Quote.SenderID,
			SenderName: m.Quote.SenderName,
			Recalled:   strings.EqualFold(m.Quote.State, "recalled"),
		}
		if q.MessageID == "" {
			q.MessageID = m.Quote.ServerID
		}
		if !q.Recalled {
			q.Text = m.Quote.EmbeddedText
		}
		out.Quote = q
	}

	if !out.IsFromSelf && a.sandbox != nil && (out.Quote != nil || kind == channel.KindImage || kind == channel.KindVoice || kind == channel.KindFile) {
		pending := pendingMedia{Duration: m.DurationSec}
		if m.Quote != nil && !out.Quote.Recalled {
			pending.EmbeddedImage = m.Quote.EmbeddedImage
			pending.IsImage = m.Quote.Type == 3
			if m.Quote.MessageID == "" {
				pending.ServerID = m.Quote.ServerID
			}
		}
		out.PendingMedia, _ = json.Marshal(pending)
		if !a.deferMedia {
			a.ResolveMedia(ctx, &out)
		}
	}
	return out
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

func (a *Adapter) fetchMessage(ctx context.Context, messageID string) (nativeMessage, error) {
	path := fmt.Sprintf("/v1/accounts/%s/messages/%s",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(messageID))
	raw, err := a.doJSON(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nativeMessage{}, err
	}
	var msg nativeMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nativeMessage{}, fmt.Errorf("native: decode message %s: %w", messageID, err)
	}
	if msg.AccountID != "" && msg.AccountID != a.cfg.AccountID {
		return nativeMessage{}, denied
	}
	return msg, nil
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

func (a *Adapter) loadCursor(ctx context.Context) (string, error) {
	if a.store == nil {
		return "", nil
	}
	cur, err := a.store.GetCursor(ctx, channelName, a.cfg.AccountID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	return cur.Cursor, err
}
func (a *Adapter) saveCursor(ctx context.Context, cursor string) error {
	if a.store == nil {
		return nil
	}
	return a.store.SaveCursor(ctx, store.ChannelCursor{Channel: channelName, AccountID: a.cfg.AccountID, Cursor: cursor})
}

func (a *Adapter) ackCursorBestEffort(ctx context.Context, cursor string) {
	if a.store == nil || cursor == "" || strings.TrimSpace(a.cfg.ConsumerID) == "" {
		return
	}
	path := fmt.Sprintf("/v1/accounts/%s/consumers/%s/ack",
		url.PathEscape(a.cfg.AccountID), url.PathEscape(a.cfg.ConsumerID))
	if _, err := a.doJSON(ctx, http.MethodPost, path, map[string]any{"cursor": cursor}, ""); err != nil {
		a.logger.Warn("native cursor acknowledgement failed", "error", err)
	}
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

func isCursorExpired(err error) bool {
	var gwErr *mcp.GatewayError
	return errors.As(err, &gwErr) && gwErr.Code == "event_cursor_expired"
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
