package native

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/mcp"
	"wechat-agent-daemon/internal/prompt"
)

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
	return a.waitMediaJob(ctx, job)
}

func (a *Adapter) waitMediaJob(ctx context.Context, job mediaJob) error {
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
