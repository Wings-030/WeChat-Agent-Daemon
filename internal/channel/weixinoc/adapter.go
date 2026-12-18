package weixinoc

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
		Ret     *int `json:"ret"`
		ErrCode *int `json:"errcode"`
	}
	if err != nil || json.Unmarshal(raw, &resp) != nil || (resp.Ret == nil && resp.ErrCode == nil) {
		a.logger.Warn("weixinoc send not confirmed", "client_id", clientID)
		res := mcp.SendResult{MessageID: clientID, Status: "unknown"}
		return res, res.Check()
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
	return mcp.SendResult{MessageID: clientID, Status: "sent"}, nil
}

type uploadedCDNMedia struct {
	encryptedParam string
	aesKeyB64      string
	rawSize        int64
	cipherSize     int64
}

func (a *Adapter) uploadMedia(ctx context.Context, toUserID, filePath string, mediaType int) (uploadedCDNMedia, error) {
	plain, err := os.ReadFile(filePath)
	if err != nil {
		return uploadedCDNMedia{}, fmt.Errorf("weixinoc: read media file: %w", err)
	}
	aesKey := make([]byte, 16)
	if _, err := rand.Read(aesKey); err != nil {
		return uploadedCDNMedia{}, err
	}
	aesKeyHex := hex.EncodeToString(aesKey)
	fileKey := randomHex(16)

	cipherBytes, err := encryptAES128ECB(plain, aesKey)
	if err != nil {
		return uploadedCDNMedia{}, err
	}
	md5Sum := md5.Sum(plain)

	raw, err := a.doPostJSON(ctx, a.httpClient, "/ilink/bot/getuploadurl", map[string]any{
		"filekey":       fileKey,
		"media_type":    mediaType,
		"to_user_id":    toUserID,
		"rawsize":       len(plain),
		"rawfilemd5":    hex.EncodeToString(md5Sum[:]),
		"filesize":      len(cipherBytes),
		"no_need_thumb": true,
		"aeskey":        aesKeyHex,
		"base_info":     baseInfo(),
	})
	if err != nil {
		return uploadedCDNMedia{}, err
	}

	var urlResp struct {
		UploadFullURL string `json:"upload_full_url"`
		UploadParam   string `json:"upload_param"`
	}
	if err := json.Unmarshal(raw, &urlResp); err != nil {
		return uploadedCDNMedia{}, fmt.Errorf("weixinoc: decode getuploadurl: %w", err)
	}

	uploadURL := strings.TrimSpace(urlResp.UploadFullURL)
	if uploadURL == "" && urlResp.UploadParam != "" {
		uploadURL = fmt.Sprintf("%s/upload?encrypted_query_param=%s&filekey=%s",
			a.cdnBaseURL, url.QueryEscape(urlResp.UploadParam), url.QueryEscape(fileKey))
	}
	if uploadURL == "" {
		return uploadedCDNMedia{}, fmt.Errorf("weixinoc: getuploadurl returned empty upload url")
	}

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(cipherBytes))
	if err != nil {
		return uploadedCDNMedia{}, err
	}
	upReq.Header.Set("Content-Type", "application/octet-stream")
	upResp, err := a.httpClient.Do(upReq)
	if err != nil {
		return uploadedCDNMedia{}, fmt.Errorf("weixinoc: cdn upload: %w", err)
	}
	defer upResp.Body.Close()
	if upResp.StatusCode < 200 || upResp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(upResp.Body, 4096))
		return uploadedCDNMedia{}, fmt.Errorf("weixinoc: cdn upload HTTP %d: %s", upResp.StatusCode, strings.TrimSpace(string(body)))
	}

	encParam := strings.TrimSpace(upResp.Header.Get("x-encrypted-param"))
	if encParam == "" {
		return uploadedCDNMedia{}, fmt.Errorf("weixinoc: cdn upload missing x-encrypted-param header")
	}
	return uploadedCDNMedia{
		encryptedParam: encParam,
		aesKeyB64:      base64.StdEncoding.EncodeToString([]byte(aesKeyHex)),
		rawSize:        int64(len(plain)),
		cipherSize:     int64(len(cipherBytes)),
	}, nil
}

func (a *Adapter) pollLoop(ctx context.Context, handler channel.EventHandler, done chan struct{}) {
	defer close(done)
	for {
		err := channel.ReplayPending(ctx, a.store, channelName, a.accountKey(), handler)
		if err == nil {
			break
		}
		a.logger.Error("recover weixinoc inbox", "error", err)
		if !sleepCtx(ctx, time.Second) {
			return
		}
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			a.setStatus(false, false, "stopped")
			return
		}

		syncBuf, readErr := a.loadSyncBuf(ctx)
		if readErr != nil {
			a.logger.Error("read weixinoc cursor", "error", readErr)
			if !sleepCtx(ctx, backoff) {
				return
			}
			continue
		}
		raw, err := a.doPostJSON(ctx, a.pollClient, "/ilink/bot/getupdates", map[string]any{
			"base_info":       baseInfo(),
			"get_updates_buf": syncBuf,
		})
		if err != nil {
			if ctx.Err() != nil {
				a.setStatus(false, false, "stopped")
				return
			}
			a.setStatus(false, false, err.Error())
			a.logger.Warn("weixinoc getupdates failed; retrying", "backoff", backoff, "error", err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = minDuration(backoff*2, 30*time.Second)
			continue
		}

		var resp struct {
			Ret           int         `json:"ret"`
			ErrCode       int         `json:"errcode"`
			ErrMsg        string      `json:"errmsg"`
			GetUpdatesBuf string      `json:"get_updates_buf"`
			Msgs          []ocMessage `json:"msgs"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			a.logger.Warn("weixinoc decode getupdates failed", "error", err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			continue
		}

		errCode := resp.Ret
		if errCode == 0 {
			errCode = resp.ErrCode
		}
		if errCode == errCodeSessionTimeout {
			a.logger.Warn("weixinoc session timeout (-14); clearing sync_buf and context tokens")
			if err := a.clearSessionState(ctx); err != nil {
				a.logger.Error("reset weixinoc session", "error", err)
			}
			a.setStatus(false, false, "session_timeout_reset")
			backoff = time.Second
			if !sleepCtx(ctx, time.Second) {
				return
			}
			continue
		}
		if errCode != 0 {
			a.setStatus(false, errCode == -1, fmt.Sprintf("errcode=%d %s", errCode, resp.ErrMsg))
			a.logger.Warn("weixinoc getupdates returned error", "errcode", errCode, "errmsg", resp.ErrMsg)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = minDuration(backoff*2, 30*time.Second)
			continue
		}

		events := make([]channel.InboundEvent, 0, len(resp.Msgs))
		tokens := make(map[string]string)
		for i, msg := range resp.Msgs {
			if msg.FromUserID != "" && msg.ContextToken != "" {
				tokens[msg.FromUserID] = msg.ContextToken
			}
			if msg.MsgID == "" && msg.ClientID == "" {
				// Stable across retries of a page, even when two entries are identical.
				data, _ := json.Marshal(msg)
				msg.MsgID = fmt.Sprintf("oc-%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%s", syncBuf, i, data))))
			}
			events = append(events, a.convertMessage(ctx, msg))
		}
		cur := store.ChannelCursor{Channel: channelName, AccountID: a.accountKey(), SyncBuf: resp.GetUpdatesBuf}
		if cur.SyncBuf == syncBuf {
			cur.SyncBuf = ""
		}
		if len(events) > 0 || cur.SyncBuf != "" {
			if err := channel.Receive(ctx, a.store, cur, events, tokens, 24*time.Hour, handler); err != nil {
				a.logger.Error("weixinoc delivery failed", "error", err)
				a.setStatus(false, false, "inbox unavailable")
				if !sleepCtx(ctx, backoff) {
					return
				}
				backoff = minDuration(backoff*2, 30*time.Second)
				continue
			}
		}
		backoff = time.Second
		a.setStatus(true, false, "polling")
	}
}

type ocMediaRef struct {
	EncryptQueryParam string `json:"encrypt_query_param"`
	AESKey            string `json:"aes_key"`
	EncryptType       int    `json:"encrypt_type"`
}

type ocItem struct {
	Type     int `json:"type"`
	TextItem *struct {
		Text string `json:"text"`
	} `json:"text_item"`
	RefMsg *struct {
		Title       string  `json:"title"`
		MessageItem *ocItem `json:"message_item"`
	} `json:"ref_msg"`
	ImageItem *struct {
		Media  *ocMediaRef `json:"media"`
		AESKey string      `json:"aeskey"`
	} `json:"image_item"`
	VoiceItem *struct {
		Media    *ocMediaRef `json:"media"`
		Text     string      `json:"text"`
		Playtime int         `json:"playtime"`
	} `json:"voice_item"`
	FileItem *struct {
		Media    *ocMediaRef `json:"media"`
		FileName string      `json:"file_name"`
		Len      string      `json:"len"`
	} `json:"file_item"`
	VideoItem *struct {
		Media *ocMediaRef `json:"media"`
	} `json:"video_item"`
}

type ocMessage struct {
	MsgID        string   `json:"msg_id"`
	ClientID     string   `json:"client_id"`
	FromUserID   string   `json:"from_user_id"`
	ToUserID     string   `json:"to_user_id"`
	MessageType  int      `json:"message_type"`
	CreateTimeMS int64    `json:"create_time_ms"`
	ContextToken string   `json:"context_token"`
	ItemList     []ocItem `json:"item_list"`
}

func (a *Adapter) convertMessage(ctx context.Context, msg ocMessage) channel.InboundEvent {
	msgID := msg.MsgID
	if msgID == "" {
		msgID = msg.ClientID
	}
	if msgID == "" {
		data, _ := json.Marshal(msg)
		msgID = fmt.Sprintf("oc-%x", sha256.Sum256(data))
	}
	ts := time.Now().UTC()
	if msg.CreateTimeMS > 0 {
		ts = time.UnixMilli(msg.CreateTimeMS).UTC()
	}

	out := channel.InboundEvent{
		Type:       channel.EventMessage,
		Channel:    channelName,
		AccountID:  a.cfg.BotID,
		EventID:    msgID,
		MessageID:  msgID,
		ChatID:     msg.FromUserID,
		IsGroup:    strings.HasSuffix(msg.FromUserID, "@chatroom"),
		SenderID:   msg.FromUserID,
		IsFromSelf: msg.MessageType == 2 || (a.cfg.BotID != "" && msg.FromUserID == a.cfg.BotID),
		Kind:       channel.KindText,
		OccurredAt: ts,
	}

	if !out.IsFromSelf {
		// Keep command text available to pause controls before media resolution.
		var text []string
		for _, item := range msg.ItemList {
			if item.Type == 1 && item.TextItem != nil {
				text = append(text, item.TextItem.Text)
			}
		}
		out.Text = strings.Join(text, "\n")
		out.PendingMedia, _ = json.Marshal(msg.ItemList)
		if !a.deferMedia {
			a.ResolveMedia(ctx, &out)
		}
	}
	return out
}

func (a *Adapter) ResolveMedia(ctx context.Context, out *channel.InboundEvent) {
	if len(out.PendingMedia) == 0 || out.AccountID != a.cfg.BotID {
		return
	}
	var items []ocItem
	if json.Unmarshal(out.PendingMedia, &items) != nil {
		return
	}
	out.PendingMedia = nil

	for _, item := range items {
		if item.RefMsg != nil && item.RefMsg.MessageItem != nil {
			ref := item.RefMsg.MessageItem
			q := &channel.QuoteInfo{}
			if ref.TextItem != nil {
				q.Text = ref.TextItem.Text
			}
			if img := ref.ImageItem; img != nil {
				att := a.downloadCDNMedia(ctx, out.ChatID, channel.KindImage, img.Media, img.AESKey, ".jpg", 0)
				q.ImagePath = att.LocalPath
				if q.ImagePath == "" {
					q.Text += "[引用图片下载失败]"
				}
			}
			out.Quote = q
		}
		switch item.Type {
		case 2:
			out.Kind = channel.KindImage
			if !out.IsFromSelf && item.ImageItem != nil && item.ImageItem.Media != nil {
				att := a.downloadCDNMedia(ctx, out.ChatID, channel.KindImage, item.ImageItem.Media, item.ImageItem.AESKey, ".jpg", 0)
				out.Attachments = append(out.Attachments, att)
			}
		case 3:
			out.Kind = channel.KindVoice
			if item.VoiceItem != nil {
				if strings.TrimSpace(item.VoiceItem.Text) != "" {
					out.VoiceTranscript = strings.TrimSpace(item.VoiceItem.Text)
				}
				durSec := item.VoiceItem.Playtime / 1000
				if durSec == 0 && item.VoiceItem.Playtime > 0 && item.VoiceItem.Playtime < 1000 {
					durSec = item.VoiceItem.Playtime
				}
				if !out.IsFromSelf && item.VoiceItem.Media != nil {
					att := a.downloadCDNMedia(ctx, out.ChatID, channel.KindVoice, item.VoiceItem.Media, "", ".silk", durSec)
					out.Attachments = append(out.Attachments, att)
				}
			}
		case 4:
			out.Kind = channel.KindFile
			if !out.IsFromSelf && item.FileItem != nil && item.FileItem.Media != nil {
				ext := filepath.Ext(item.FileItem.FileName)
				att := a.downloadCDNMedia(ctx, out.ChatID, channel.KindFile, item.FileItem.Media, "", ext, 0)
				att.Filename = item.FileItem.FileName
				out.Attachments = append(out.Attachments, att)
			}
		case 5:
			out.Kind = channel.KindVideo
			if !out.IsFromSelf && item.VideoItem != nil && item.VideoItem.Media != nil {
				att := a.downloadCDNMedia(ctx, out.ChatID, channel.KindVideo, item.VideoItem.Media, "", ".mp4", 0)
				out.Attachments = append(out.Attachments, att)
			}
		}
	}

}

func (a *Adapter) downloadCDNMedia(
	ctx context.Context,
	chatID string,
	kind channel.MessageKind,
	ref *ocMediaRef,
	overrideHexKey string,
	ext string,
	durationSec int,
) channel.MediaAttachment {
	att := channel.MediaAttachment{
		Kind:        kind,
		DurationSec: durationSec,
	}
	if a.sandbox == nil {
		att.DownloadErr = "media sandbox not configured"
		return att
	}
	if ref == nil || strings.TrimSpace(ref.EncryptQueryParam) == "" {
		att.DownloadErr = "missing encrypt_query_param"
		return att
	}

	dlURL := fmt.Sprintf("%s/download?encrypted_query_param=%s",
		a.cdnBaseURL, url.QueryEscape(ref.EncryptQueryParam))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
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
		att.DownloadErr = fmt.Sprintf("cdn download HTTP %d", resp.StatusCode)
		return att
	}
	cipherBytes, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxDownloadLen))
	if err != nil {
		att.DownloadErr = err.Error()
		return att
	}

	key, err := parseInboundAESKey(overrideHexKey, ref.AESKey)
	if err != nil {
		att.DownloadErr = err.Error()
		return att
	}
	plain, err := decryptAES128ECB(cipherBytes, key)
	if err != nil {
		att.DownloadErr = err.Error()
		return att
	}
	saved, err := a.sandbox.SaveBytes(channelName, chatID, ext, plain)
	if err != nil {
		att.DownloadErr = err.Error()
		return att
	}
	att.LocalPath = saved
	return att
}

func (a *Adapter) accountKey() string {
	if strings.TrimSpace(a.cfg.BotID) != "" {
		return a.cfg.BotID
	}
	return "default"
}

func (a *Adapter) loadSyncBuf(ctx context.Context) (string, error) {
	if a.store == nil {
		return "", nil
	}
	cur, err := a.store.GetCursor(ctx, channelName, a.accountKey())
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	return cur.SyncBuf, err
}

func (a *Adapter) clearSessionState(ctx context.Context) error {
	if a.store == nil {
		return nil
	}
	return a.store.ResetPollingSession(ctx, channelName, a.accountKey())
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
