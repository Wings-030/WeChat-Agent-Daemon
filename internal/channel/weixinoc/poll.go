package weixinoc

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/store"
)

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

		events, tokens, cur := a.convertPage(ctx, syncBuf, resp.GetUpdatesBuf, resp.Msgs)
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

func (a *Adapter) convertPage(ctx context.Context, syncBuf, next string, msgs []ocMessage) ([]channel.InboundEvent, map[string]string, store.ChannelCursor) {
	events := make([]channel.InboundEvent, 0, len(msgs))
	tokens := make(map[string]string)
	for i, msg := range msgs {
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
	cur := store.ChannelCursor{Channel: channelName, AccountID: a.accountKey(), SyncBuf: next}
	if cur.SyncBuf == syncBuf {
		cur.SyncBuf = ""
	}
	return events, tokens, cur
}
