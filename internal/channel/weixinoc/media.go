package weixinoc

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/prompt"
)

type ocMediaRef struct {
	FullURL           string `json:"full_url,omitempty"`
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
					q.Text += prompt.QuotedImageUnavailable
				}
			}
			out.Quote = q
		}
		switch item.Type {
		case 2:
			out.Kind = channel.KindImage
			if !out.IsFromSelf && item.ImageItem != nil {
				att := a.downloadCDNMedia(ctx, out.ChatID, channel.KindImage, item.ImageItem.Media, item.ImageItem.AESKey, ".jpg", 0)
				out.Attachments = append(out.Attachments, att)
			}
		case 3:
			out.Kind = channel.KindVoice
			if item.VoiceItem != nil {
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

// Only fetch provider URLs on the configured CDN or a Weixin CDN host.
// A signed URL is untrusted input and must never redirect to another service.
func (a *Adapter) trustedCDNURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") &&
		strings.HasSuffix(strings.ToLower(u.Hostname()), ".cdn.weixin.qq.com") {
		return true
	}
	base, err := url.Parse(a.cdnBaseURL)
	return err == nil && u.Scheme == base.Scheme && strings.EqualFold(u.Host, base.Host) &&
		strings.HasPrefix(path.Clean(u.Path), strings.TrimRight(base.Path, "/")+"/")
}

// fetchCDN returns a log-safe reason and whether a second GET may help.
// Never propagate raw transport errors: they can contain the signed URL.
func (a *Adapter) fetchCDN(ctx context.Context, raw string, hasFallback bool) ([]byte, string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, "invalid_url", false
	}
	client := http.Client{
		Transport:     a.httpClient.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	transportFailure := func(err error) ([]byte, string, bool) {
		if errors.Is(err, context.Canceled) {
			return nil, "cancelled", false
		}
		if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
			return nil, "timeout", true
		}
		return nil, "network", true
	}
	resp, err := client.Do(req)
	if err != nil {
		return transportFailure(err)
	}
	defer resp.Body.Close()
	if code := resp.StatusCode; code != http.StatusOK {
		return nil, fmt.Sprintf("http_%d", code), hasFallback || code == http.StatusRequestTimeout || code >= 500
	}
	if resp.ContentLength > defaultMaxDownloadLen {
		return nil, "too_large", false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, defaultMaxDownloadLen+1))
	if err != nil {
		return transportFailure(err)
	}
	if len(data) > defaultMaxDownloadLen {
		return nil, "too_large", false
	}
	if len(data) == 0 {
		return nil, "empty_body", true
	}
	return data, "", false
}

func (a *Adapter) downloadCDNBytes(ctx context.Context, ref *ocMediaRef) ([]byte, string) {
	var fallback string
	if param := strings.TrimSpace(ref.EncryptQueryParam); param != "" {
		fallback = a.cdnBaseURL + "/download?encrypted_query_param=" + url.QueryEscape(param)
	}
	target := strings.TrimSpace(ref.FullURL)
	if !a.trustedCDNURL(target) {
		if fallback == "" {
			return nil, "missing_or_untrusted_url"
		}
		target = fallback
	}

	// Bound the entire download, including one fallback or transient retry.
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	alternate := fallback != "" && fallback != target
	first := ctx
	if alternate {
		var stop context.CancelFunc
		first, stop = context.WithTimeout(ctx, 30*time.Second)
		defer stop()
	}
	data, reason, retry := a.fetchCDN(first, target, alternate)
	if !retry || ctx.Err() != nil {
		return data, reason
	}
	if alternate {
		target = fallback
	}
	a.logger.Debug("weixinoc retrying media download", "reason", reason, "fallback", alternate)
	if !sleepCtx(ctx, 250*time.Millisecond) {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, "timeout"
		}
		return nil, "cancelled"
	}
	data, reason, _ = a.fetchCDN(ctx, target, false)
	return data, reason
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
	att := channel.MediaAttachment{Kind: kind, DurationSec: durationSec}
	fail := func(reason string) channel.MediaAttachment {
		att.DownloadErr = reason
		a.logger.Warn("weixinoc media download failed", "kind", kind, "class", reason)
		return att
	}
	if a.sandbox == nil {
		return fail("missing_sandbox")
	}
	if ref == nil {
		return fail("missing_media")
	}
	data, reason := a.downloadCDNBytes(ctx, ref)
	if reason != "" {
		return fail(reason)
	}

	// iLink also serves unencrypted images. Never treat a failed decrypt as plaintext.
	plain := data
	if kind == channel.KindImage && overrideHexKey == "" && ref.AESKey == "" && ref.EncryptType == 0 {
		if !strings.HasPrefix(http.DetectContentType(data), "image/") {
			return fail("invalid_plain_image")
		}
	} else {
		key, err := parseInboundAESKey(overrideHexKey, ref.AESKey)
		if err != nil {
			return fail("invalid_key")
		}
		plain, err = decryptAES128ECB(data, key)
		if err != nil {
			return fail("decrypt_failed")
		}
	}
	if kind == channel.KindImage {
		att.MimeType = http.DetectContentType(plain)
	}
	saved, err := a.sandbox.SaveBytes(channelName, chatID, ext, plain)
	if err != nil {
		return fail("save_failed")
	}
	att.LocalPath = saved
	return att
}
