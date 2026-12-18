package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wechat-agent-daemon/internal/store"
)

const (
	stickerSyncTimeout     = 5 * time.Minute
	stickerSyncPollDelay   = time.Second
	stickerDownloadDelay   = 500 * time.Millisecond
	stickerDownloadWorkers = 4
)

func (a *Adapter) savedRequest(ctx context.Context, ep *endpoint, q ManagementRequest) (any, error) {
	switch q.Action {
	case "sticker_sync":
		return map[string]string{"scope": "saved"}, nil
	case "sticker_download":
		if !safeID(q.ID) {
			return nil, invalid
		}
		return map[string]string{"stickerId": q.ID}, nil
	case "sticker_preview":
		raw, e := a.doJSON(ctx, "GET", a.root()+"custom-stickers/"+url.PathEscape(q.ID), nil, "")
		var item struct {
			ID       string
			Original struct{ ID, State string }
		}
		if e != nil || json.Unmarshal(raw, &item) != nil || item.ID != q.ID || item.Original.State != "available" || !safeID(item.Original.ID) {
			return nil, invalid
		}
		ep.path = "media/" + url.PathEscape(item.Original.ID) + "/content"
	case "sticker_move", "sticker_delete":
		if q.Version == "" || len(q.Version) > 512 || strings.ContainsAny(q.Version, "*\r\n\" ,") {
			return nil, invalid
		}
		if q.Action == "sticker_move" {
			var pos struct {
				After *string `json:"afterId"`
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(q.Data, &fields) != nil || fields["afterId"] == nil || json.Unmarshal(q.Data, &pos) != nil || pos.After != nil && (!safeID(*pos.After) || *pos.After == q.ID) {
				return nil, invalid
			}
			return map[string]any{"position": pos}, nil
		}
	case "sticker_add":
		var src struct{ MessageID, AssetID, PreparationID string }
		if json.Unmarshal(q.Data, &src) != nil {
			return nil, invalid
		}
		if src.PreparationID != "" {
			if !safeID(src.PreparationID) || src.MessageID != "" || src.AssetID != "" {
				return nil, invalid
			}
			raw, e := a.doJSON(ctx, "GET", a.root()+"sticker-preparations/"+url.PathEscape(src.PreparationID), nil, "")
			var job struct{ ID, AccountID, State string }
			if e != nil || json.Unmarshal(raw, &job) != nil || job.ID != src.PreparationID || job.AccountID != q.Account || job.State != "available" && job.State != "succeeded" {
				return nil, invalid
			}
			return map[string]any{"source": map[string]string{"kind": "prepared", "preparationId": src.PreparationID}}, nil
		}
		if !safeID(src.MessageID) || !safeID(src.AssetID) || !safeID(q.ID) {
			return nil, invalid
		}
		msg, e := a.fetchMessage(ctx, src.MessageID)
		if e != nil || msg.ID != src.MessageID || msg.ThreadID != q.ID || msg.Direction != "incoming" || msg.Type != 47 || msg.Recall != nil {
			return nil, invalid
		}
		raw, e := a.doJSON(ctx, "GET", a.root()+"messages/"+url.PathEscape(msg.ID)+"/media", nil, "")
		type asset struct{ ID, Kind string }
		var page struct{ Items []asset }
		if e != nil || json.Unmarshal(raw, &page) != nil && json.Unmarshal(raw, &page.Items) != nil {
			return nil, invalid
		}
		for _, v := range page.Items {
			if v.ID == src.AssetID && v.Kind == "sticker" {
				return map[string]any{"source": map[string]string{"kind": "message", "messageId": msg.ID, "assetId": v.ID}}, nil
			}
		}
		return nil, invalid
	}
	return nil, nil
}

// runStickerSync finishes a saved-sticker sync by downloading every original
// that is still missing, so previews and sticker sends work right away.
func (a *Adapter) runStickerSync(ctx context.Context, op store.NativeOperation) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stickerSyncTimeout)
	defer cancel()
	final := "failed"
	defer func() {
		op.State = final
		if _, err := a.store.UpdateNativeOperation(context.WithoutCancel(ctx), op); err != nil {
			a.logger.Warn("native sticker sync finish failed", "error", err)
		}
	}()
	if jobID, err := a.upstreamStickerSync(ctx, op); err != nil {
		a.logger.Warn("native sticker sync request failed", "error", err)
	} else if jobID != "" {
		op.UpstreamID = jobID
		if _, err := a.store.UpdateNativeOperation(context.WithoutCancel(ctx), op); err != nil {
			a.logger.Warn("native sticker sync progress failed", "error", err)
		}
	}
	pending, err := a.pendingStickerDownloads(ctx)
	if err != nil {
		a.logger.Warn("native sticker list failed", "error", err)
		return
	}
	if len(pending) == 0 {
		final = "available"
		return
	}
	var failed atomic.Int32
	jobs := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < stickerDownloadWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				if !a.downloadSticker(ctx, op.RequestID, id) {
					failed.Add(1)
				}
			}
		}()
	}
	for _, id := range pending {
		jobs <- id
	}
	close(jobs)
	wg.Wait()
	if failed.Load() > 0 {
		final = "partial"
		return
	}
	final = "available"
}

func (a *Adapter) upstreamStickerSync(ctx context.Context, op store.NativeOperation) (string, error) {
	raw, err := a.doJSON(ctx, "POST", a.root()+"sticker-syncs", map[string]string{"scope": "saved"}, op.RequestID)
	if err != nil {
		return "", err
	}
	var job struct{ ID, AccountID, State string }
	if json.Unmarshal(raw, &job) != nil || !safeID(job.ID) || job.AccountID != op.Account {
		return "", errors.New("invalid sticker sync job")
	}
	for {
		switch job.State {
		case "available", "succeeded", "accepted":
			return job.ID, nil
		case "queued", "pending", "running":
		default:
			return job.ID, fmt.Errorf("sticker sync job %s", job.State)
		}
		select {
		case <-ctx.Done():
			return job.ID, ctx.Err()
		case <-time.After(stickerSyncPollDelay):
		}
		raw, err = a.doJSON(ctx, "GET", a.root()+"media-jobs/"+url.PathEscape(job.ID), nil, "")
		if err != nil {
			return job.ID, err
		}
		if json.Unmarshal(raw, &job) != nil {
			return job.ID, errors.New("invalid sticker sync job")
		}
	}
}

// pendingStickerDownloads lists saved stickers whose original content has not
// been fetched yet.
func (a *Adapter) pendingStickerDownloads(ctx context.Context) ([]string, error) {
	raw, err := a.doJSON(ctx, "GET", a.root()+"custom-stickers", nil, "")
	if err != nil {
		return nil, err
	}
	var page struct {
		Items []struct{ ID string }
	}
	if json.Unmarshal(raw, &page) != nil {
		return nil, errors.New("invalid sticker list")
	}
	var pending []string
	for _, item := range page.Items {
		if !safeID(item.ID) {
			continue
		}
		raw, err := a.doJSON(ctx, "GET", a.root()+"custom-stickers/"+url.PathEscape(item.ID), nil, "")
		if err != nil {
			return nil, err
		}
		var detail struct {
			ID       string
			Original *struct{ ID, State string }
		}
		if json.Unmarshal(raw, &detail) != nil || detail.ID != item.ID {
			return nil, errors.New("invalid sticker detail")
		}
		if detail.Original != nil && detail.Original.State == "available" {
			continue
		}
		pending = append(pending, item.ID)
	}
	return pending, nil
}

// downloadSticker enqueues one original download and follows it to the end.
func (a *Adapter) downloadSticker(ctx context.Context, requestID, stickerID string) bool {
	sum := sha256.Sum256([]byte("sticker-download:" + requestID + ":" + stickerID))
	raw, err := a.doJSON(ctx, "POST", a.root()+"sticker-downloads", map[string]string{"stickerId": stickerID}, hex.EncodeToString(sum[:]))
	if err != nil {
		a.logger.Warn("native sticker download request failed", "sticker", stickerID, "error", err)
		return false
	}
	var job struct{ ID, AccountID, State string }
	if json.Unmarshal(raw, &job) != nil || !safeID(job.ID) || job.AccountID != a.cfg.AccountID {
		return false
	}
	for {
		switch job.State {
		case "available", "succeeded", "accepted":
			return true
		case "queued", "pending", "running":
		default:
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(stickerDownloadDelay):
		}
		raw, err = a.doJSON(ctx, "GET", a.root()+"media-jobs/"+url.PathEscape(job.ID), nil, "")
		if err != nil {
			return false
		}
		if json.Unmarshal(raw, &job) != nil {
			return false
		}
	}
}
