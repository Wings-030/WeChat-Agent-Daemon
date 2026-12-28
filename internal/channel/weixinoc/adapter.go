package weixinoc

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/config"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/media"
	"wechat-agent-daemon/internal/store"
)

const (
	channelName           = "weixinoc"
	defaultMaxDownloadLen = 30 << 20
	errCodeSessionTimeout = -14
)

// Options configures the weixin_oc (ilinkai) channel adapter.
type Options struct {
	DeferMedia bool
	Config     config.WeixinOCChannelConfig
	Store      *store.Store
	Sandbox    *media.Sandbox
	Logger     *slog.Logger
}

// Adapter connects wxagd to the ilinkai.weixin.qq.com long-polling protocol.
type Adapter struct {
	deferMedia bool
	cfg        config.WeixinOCChannelConfig
	baseURL    string
	cdnBaseURL string
	store      *store.Store
	sandbox    *media.Sandbox
	logger     *slog.Logger
	httpClient *http.Client
	pollClient *http.Client

	statusMu sync.RWMutex
	status   channel.HealthStatus

	runMu  sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// New constructs a weixin_oc Adapter.
func New(opts Options) *Adapter {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	pollTimeout := opts.Config.PollTimeout.Std()
	if pollTimeout < 35*time.Second {
		pollTimeout = 40 * time.Second
	}
	return &Adapter{
		deferMedia: opts.DeferMedia,
		cfg:        opts.Config,
		baseURL:    strings.TrimRight(strings.TrimSpace(opts.Config.BaseURL), "/"),
		cdnBaseURL: strings.TrimRight(strings.TrimSpace(opts.Config.CDNBaseURL), "/"),
		store:      opts.Store,
		sandbox:    opts.Sandbox,
		logger:     logger,
		httpClient: &http.Client{Timeout: 20 * time.Second},
		pollClient: &http.Client{Timeout: pollTimeout + 10*time.Second},
		status: channel.HealthStatus{
			Channel:   channelName,
			Enabled:   opts.Config.Enabled,
			AccountID: opts.Config.BotID,
			UpdatedAt: time.Now().UTC(),
		},
	}
}

// Name returns "weixinoc".
func (a *Adapter) Name() string {
	return channelName
}

// Capabilities declares the protocol-supported capabilities of weixin_oc.
func (a *Adapter) Capabilities() mcp.Capabilities {
	return mcp.Capabilities{
		SendText:     true,
		SendQuote:    false,
		SendImage:    true,
		SendFile:     true,
		SendSticker:  false,
		ReadMessages: false,
		ListChats:    false,
	}
}

// Status returns the current health status snapshot.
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

// Start begins long-polling ilink/bot/getupdates only when channels.weixinoc.enabled is true.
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

	go a.pollLoop(runCtx, handler, a.done)
	return nil
}

// Close stops the long-polling loop cleanly.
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

// GetLoginQRCode calls GET ilink/bot/get_bot_qrcode?bot_type=3 (unauthenticated).
func (a *Adapter) GetLoginQRCode(ctx context.Context) (channel.QRLoginSession, error) {
	raw, err := a.doGet(ctx, a.httpClient, "/ilink/bot/get_bot_qrcode?bot_type=3", nil)
	if err != nil {
		return channel.QRLoginSession{}, err
	}
	var resp struct {
		QRCode           string `json:"qrcode"`
		QRCodeImgContent string `json:"qrcode_img_content"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return channel.QRLoginSession{}, fmt.Errorf("weixinoc: decode qrcode: %w", err)
	}
	return channel.QRLoginSession{
		OperationID: resp.QRCode,
		QRCodeURL:   resp.QRCodeImgContent,
		Status:      "wait",
	}, nil
}

// PollQRCodeStatus calls GET ilink/bot/get_qrcode_status?qrcode=... with iLink-App-ClientVersion: 1.
func (a *Adapter) PollQRCodeStatus(ctx context.Context, qrCode string) (status, botToken, botID, userID, baseURL string, err error) {
	path := "/ilink/bot/get_qrcode_status?qrcode=" + url.QueryEscape(qrCode)
	raw, err := a.doGet(ctx, a.pollClient, path, map[string]string{"iLink-App-ClientVersion": "1"})
	if err != nil {
		return "", "", "", "", "", err
	}
	var resp struct {
		Status      string `json:"status"`
		BotToken    string `json:"bot_token"`
		ILinkBotID  string `json:"ilink_bot_id"`
		ILinkUserID string `json:"ilink_user_id"`
		BaseURL     string `json:"baseurl"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", "", "", "", "", fmt.Errorf("weixinoc: decode qr status: %w", err)
	}
	return resp.Status, resp.BotToken, resp.ILinkBotID, resp.ILinkUserID, resp.BaseURL, nil
}

// SendText sends a text message using the peer's persisted context_token.
func (a *Adapter) SendText(ctx context.Context, req mcp.SendTextRequest) (mcp.SendResult, error) {
	item := map[string]any{
		"type": 1,
		"text_item": map[string]any{
			"text": req.Text,
		},
	}
	return a.sendItems(ctx, req.ChatID, []map[string]any{item})
}

// SendImage encrypts and uploads a local image to CDN, then sends it via sendmessage.
func (a *Adapter) SendImage(ctx context.Context, req mcp.SendImageRequest) (mcp.SendResult, error) {
	up, err := a.uploadMedia(ctx, req.ChatID, req.Path, 1)
	if err != nil {
		return mcp.SendResult{}, err
	}
	item := map[string]any{
		"type": 2,
		"image_item": map[string]any{
			"media": map[string]any{
				"encrypt_query_param": up.encryptedParam,
				"aes_key":             up.aesKeyB64,
				"encrypt_type":        1,
			},
			"mid_size": up.cipherSize,
		},
	}
	return a.sendItems(ctx, req.ChatID, []map[string]any{item})
}

// SendFile encrypts and uploads a local file to CDN, then sends it via sendmessage.
func (a *Adapter) SendFile(ctx context.Context, req mcp.SendFileRequest) (mcp.SendResult, error) {
	up, err := a.uploadMedia(ctx, req.ChatID, req.Path, 3)
	if err != nil {
		return mcp.SendResult{}, err
	}
	name := strings.TrimSpace(req.Filename)
	if name == "" {
		name = filepath.Base(req.Path)
	}
	item := map[string]any{
		"type": 4,
		"file_item": map[string]any{
			"media": map[string]any{
				"encrypt_query_param": up.encryptedParam,
				"aes_key":             up.aesKeyB64,
				"encrypt_type":        1,
			},
			"file_name": name,
			"len":       strconv.FormatInt(up.rawSize, 10),
		},
	}
	return a.sendItems(ctx, req.ChatID, []map[string]any{item})
}

// SendSticker is unsupported by weixin_oc.
func (a *Adapter) SendSticker(_ context.Context, _ mcp.SendStickerRequest) (mcp.SendResult, error) {
	return mcp.SendResult{}, &mcp.GatewayError{
		Code:      "unsupported_capability",
		Message:   "weixin_oc does not support native WeChat stickers",
		Retryable: false,
	}
}

// ListMessages is unsupported by weixin_oc.
func (a *Adapter) ListMessages(_ context.Context, _ string, _ int) ([]mcp.MessageSummary, error) {
	return nil, &mcp.GatewayError{
		Code:      "unsupported_capability",
		Message:   "weixin_oc does not support message history queries",
		Retryable: false,
	}
}

// GetMessage is unsupported by weixin_oc.
func (a *Adapter) GetMessage(_ context.Context, _, _ string) (mcp.MessageSummary, error) {
	return mcp.MessageSummary{}, &mcp.GatewayError{
		Code:      "unsupported_capability",
		Message:   "weixin_oc does not support single message retrieval",
		Retryable: false,
	}
}

// ListChats is unsupported by weixin_oc.
func (a *Adapter) ListChats(_ context.Context, _ int) ([]mcp.ChatSummary, error) {
	return nil, &mcp.GatewayError{
		Code:      "unsupported_capability",
		Message:   "weixin_oc does not support chat enumeration",
		Retryable: false,
	}
}

// SendTyping acquires a typing_ticket via getconfig and posts sendtyping.
func (a *Adapter) SendTyping(ctx context.Context, chatID string, typing bool) error {
	ctxTok, err := a.loadContextToken(ctx, chatID)
	if err != nil {
		return nil
	}
	raw, err := a.doPostJSON(ctx, a.httpClient, "/ilink/bot/getconfig", map[string]any{
		"ilink_user_id": chatID,
		"context_token": ctxTok,
		"base_info":     baseInfo(),
	})
	if err != nil {
		return err
	}
	var cfgResp struct {
		TypingTicket string `json:"typing_ticket"`
	}
	if err := json.Unmarshal(raw, &cfgResp); err != nil || cfgResp.TypingTicket == "" {
		return nil
	}
	statusVal := 2
	if typing {
		statusVal = 1
	}
	_, err = a.doPostJSON(ctx, a.httpClient, "/ilink/bot/sendtyping", map[string]any{
		"ilink_user_id": chatID,
		"typing_ticket": cfgResp.TypingTicket,
		"status":        statusVal,
		"base_info":     baseInfo(),
	})
	return err
}

func (a *Adapter) sendItems(ctx context.Context, peerID string, items []map[string]any) (mcp.SendResult, error) {
	ctxTok, err := a.loadContextToken(ctx, peerID)
	if err != nil {
		return mcp.SendResult{}, &mcp.GatewayError{
			Code:      "missing_context_token",
			Message:   fmt.Sprintf("no persisted context_token for peer %q; wait for an inbound message first", peerID),
			Retryable: false,
		}
	}
	clientID := randomHex(16)
	payload := map[string]any{
		"base_info": baseInfo(),
		"msg": map[string]any{
			"from_user_id":  "",
			"to_user_id":    peerID,
			"client_id":     clientID,
			"message_type":  2,
			"message_state": 2,
			"context_token": ctxTok,
			"item_list":     items,
		},
	}
	raw, err := a.doPostJSON(ctx, a.httpClient, "/ilink/bot/sendmessage", payload)
	var resp struct {
		Ret       *int        `json:"ret"`
		ErrCode   *int        `json:"errcode"`
		MessageID json.Number `json:"message_id"`
	}
	unknown := func(reason string) (mcp.SendResult, error) {
		a.logger.Warn("weixinoc send not confirmed", "client_id", clientID, "reason", reason)
		res := mcp.SendResult{MessageID: clientID, Status: "unknown"}
		return res, res.Check()
	}
	if err != nil {
		return unknown("request_failed")
	}
	if json.Unmarshal(raw, &resp) != nil {
		return unknown("invalid_response")
	}
	code := 0
	if resp.Ret != nil {
		code = *resp.Ret
	}
	if code == 0 && resp.ErrCode != nil {
		code = *resp.ErrCode
	}
	if code != 0 {
		return mcp.SendResult{}, &mcp.GatewayError{
			Code:      fmt.Sprintf("weixinoc_err_%d", code),
			Message:   "渠道拒绝发送",
			Retryable: false,
		}
	}
	// iLink can acknowledge a send with only a uint64 message_id, quoted or bare.
	// Explicit errors above take precedence even when the ID is present.
	if resp.MessageID != "" {
		id, err := strconv.ParseUint(resp.MessageID.String(), 10, 64)
		if err != nil || id == 0 {
			return unknown("invalid_message_id")
		}
		return mcp.SendResult{MessageID: resp.MessageID.String(), Status: "sent"}, nil
	}
	if resp.Ret == nil && resp.ErrCode == nil {
		return unknown("missing_receipt")
	}
	return mcp.SendResult{MessageID: clientID, Status: "sent"}, nil
}

func (a *Adapter) accountKey() string {
	if strings.TrimSpace(a.cfg.BotID) != "" {
		return a.cfg.BotID
	}
	return "default"
}

func (a *Adapter) loadContextToken(ctx context.Context, peerID string) (string, error) {
	if a.store == nil {
		return "", fmt.Errorf("store not configured")
	}
	return a.store.GetContextToken(ctx, channelName, a.accountKey(), peerID)
}

func (a *Adapter) doGet(ctx context.Context, client *http.Client, path string, extraHeaders map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	setCommonHeaders(req, "")
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("weixinoc: GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("weixinoc: GET %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

func (a *Adapter) doPostJSON(ctx context.Context, client *http.Client, path string, body any) ([]byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	setCommonHeaders(req, a.cfg.BotToken)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("weixinoc: POST %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("weixinoc: POST %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

func setCommonHeaders(req *http.Request, botToken string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("AuthorizationType", "ilink_bot_token")
	req.Header.Set("X-WECHAT-UIN", randomWeChatUIN())
	if strings.TrimSpace(botToken) != "" {
		req.Header.Set("Authorization", "Bearer "+botToken)
	}
}

func baseInfo() map[string]string {
	return map[string]string{"channel_version": "wxagd"}
}

func randomWeChatUIN() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	v := binary.BigEndian.Uint32(b[:])
	return base64.StdEncoding.EncodeToString([]byte(strconv.FormatUint(uint64(v), 10)))
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
