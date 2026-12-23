package native

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
	"wechat-agent-daemon/internal/store"
)

type stickerAsset struct {
	ID, Kind, Variant, State, SHA256, AccountID, MessageID, JobID string
	Retryable                                                     bool
}

// The message event can precede both its media row and the original bytes.
// Request at most one download and always re-read the verified metadata.
func (a *Adapter) stickerOriginal(ctx context.Context, h store.StickerHit, valid func() bool) (stickerAsset, error) {
	path := a.root() + "messages/" + url.PathEscape(h.Message) + "/media"
	requested := false
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 && !sleepCtx(ctx, 250*time.Millisecond) {
			return stickerAsset{}, ctx.Err()
		}
		if !valid() {
			return stickerAsset{}, denied
		}
		raw, err := a.doJSON(ctx, "GET", path, nil, "")
		if err != nil {
			return stickerAsset{}, err
		}
		var page struct{ Items []stickerAsset }
		if json.Unmarshal(raw, &page) != nil && json.Unmarshal(raw, &page.Items) != nil {
			return stickerAsset{}, invalid
		}
		var pending stickerAsset
		for _, v := range page.Items {
			if v.Kind != "sticker" || v.AccountID != h.Account || v.MessageID != h.Message || v.Variant == "thumbnail" || !safeID(v.ID) {
				continue
			}
			if v.State == "available" && len(v.SHA256) == 64 {
				return v, nil
			}
			if v.State == "pending" || v.Retryable {
				pending = v
			}
		}
		if pending.ID != "" && !requested {
			if !valid() {
				return stickerAsset{}, denied
			}
			requested = true
			attempt = 0 // allow metadata to catch up even when the asset appeared late
			if pending.State == "pending" && safeID(pending.JobID) {
				err = a.waitMediaJob(ctx, mediaJob{ID: pending.JobID, State: "pending"})
			} else {
				err = a.triggerAndWaitMediaTransfer(ctx, h.Message, pending.ID)
			}
			if err != nil {
				return stickerAsset{}, err
			}
		}
	}
	return stickerAsset{}, invalid
}

func (a *Adapter) stickerHit(ctx context.Context, h store.StickerHit, valid func() bool) (store.StickerHit, error) {
	if !safeID(h.Message) || h.Account != a.cfg.AccountID {
		return h, denied
	}
	v, err := a.stickerOriginal(ctx, h, valid)
	if err != nil {
		return h, err
	}
	req, e := a.newAuthedRequest(ctx, "GET", a.root()+"media/"+url.PathEscape(v.ID)+"/content", nil)
	if e != nil {
		return h, e
	}
	resp, e := a.httpClient.Do(req)
	if e != nil {
		return h, e
	}
	defer resp.Body.Close()
	// SHA-256 groups verified original bytes. MD5 is only a legacy Saved lookup alias.
	digest, alias := sha256.New(), md5.New()
	n, e := io.Copy(io.MultiWriter(digest, alias), io.LimitReader(resp.Body, (12<<20)+1))
	if resp.StatusCode != 200 || e != nil || n == 0 || n > 12<<20 || fmt.Sprintf("%x", digest.Sum(nil)) != v.SHA256 {
		return h, invalid
	}
	h.Asset, h.Hash, h.Content = v.ID, v.SHA256, fmt.Sprintf("%x", alias.Sum(nil))
	return h, nil
}

func (a *Adapter) RefreshSaved(ctx context.Context, account string) error {
	if account != a.cfg.AccountID || a.store == nil {
		return denied
	}
	raw, e := a.doJSON(ctx, "GET", a.root()+"custom-stickers", nil, "")
	var snap struct {
		Items                []store.Sticker
		Revision, NextCursor string
	}
	if e != nil || json.Unmarshal(raw, &snap) != nil || snap.Revision == "" || snap.NextCursor != "" {
		return invalid
	}
	return a.store.SyncSaved(ctx, account, snap.Items)
}

func (a *Adapter) ObserveSticker(ctx context.Context, h store.StickerHit, valid func() bool) {
	if !valid() || a.store == nil {
		return
	}
	p, e := a.store.StickerSettings(ctx, h.Account)
	if e != nil || !p.AutoSave {
		return
	}
	h, e = a.stickerHit(ctx, h, valid)
	if e != nil {
		a.logger.Warn("sticker observation failed", "stage", "original", "reason", store.ErrorClass(e))
		return
	}
	p, e = a.store.StickerSettings(ctx, h.Account)
	if e != nil || !p.AutoSave || !valid() {
		return
	}
	counted, e := a.store.CountSticker(ctx, h, p)
	if e != nil || !counted {
		return
	}
	sources, reason, e := a.store.StickerSources(ctx, h, p)
	if e != nil || reason == "" || !valid() || a.RefreshSaved(ctx, h.Account) != nil {
		return
	}
	items, e := a.store.Saved(ctx, h.Account)
	if e != nil {
		return
	}
	for _, x := range items {
		if (strings.EqualFold(x.ID, h.Content) || x.ID == h.Hash) && (!x.Removed || x.Excluded) {
			return
		}
	}
	key := newIdempotencyKey("autosave")
	for _, src := range sources {
		msg, err := a.fetchMessage(ctx, src.Message)
		if err != nil || msg.ID != src.Message || msg.ThreadID != src.Chat || msg.Recall != nil || msg.Type != 47 || msg.Direction != "incoming" {
			continue
		}
		actual, err := a.stickerHit(ctx, src, valid)
		if err != nil || actual.Hash != h.Hash {
			continue
		}
		stillValid := func() bool {
			if !valid() {
				return false
			}
			settings, e := a.store.StickerSettings(ctx, h.Account)
			if e != nil || !settings.AutoSave || slices.Contains(settings.Exclude, h.Hash) || slices.Contains(settings.Exclude, h.Content) {
				return false
			}
			_, hit, e := a.store.StickerSources(ctx, h, settings)
			return e == nil && hit != ""
		}
		if !stillValid() {
			return
		}
		ok, e := a.store.ClaimCollection(ctx, h, reason, key, p.Daily)
		if e != nil || !ok {
			return
		}
		data, _ := json.Marshal(map[string]string{"messageId": src.Message, "assetId": actual.Asset})
		auth := Authority{Account: h.Account, Actor: "daemon", Entry: "frequency", Allowed: Read | Media | Send, Valid: stillValid}
		out, e := a.Manage(ctx, auth, ManagementRequest{Action: "sticker_add", Account: h.Account, ID: src.Chat, RequestID: key, Data: data})
		if e != nil && out.Operation == nil {
			// Preparation failed before any native operation was submitted.
			_ = a.store.ReleaseUnsubmittedCollection(context.WithoutCancel(ctx), h, key)
			return
		}
		for e == nil && out.Operation != nil {
			switch out.Operation.State {
			case "available", "succeeded", "accepted":
				_ = a.RefreshSaved(ctx, h.Account)
				return
			case "queued", "running", "pending":
				if !sleepCtx(ctx, time.Second) {
					return
				}
				out, e = a.pollManagement(ctx, *out.Operation)
			default:
				return
			}
		}
		return
	}
}
